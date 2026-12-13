// POS customer picker + effective-price preview: the grid's main
// price is server-computed for the previewed level (?level=) or,
// once a customer is linked to the cart, for that customer's level
// (the customer wins over the level picker, like line pricing).
package handler_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// urlValues builds a form from key/value pairs (test shorthand).
func urlValues(pairs ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		v.Set(pairs[i], pairs[i+1])
	}
	return v
}

func queryEscape(s string) string { return url.QueryEscape(s) }

func TestPOSCustomerPickerAndPricePreview(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234552", "employee", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234553", "workshop", "workshop")
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500})
	ctx := context.Background()
	trade, wholesale := money.Piaster(4000), money.Piaster(3000)
	prod, err := st.CreatePOSProduct(ctx, store.POSProduct{
		Name: "فينيل معاينة", Kind: store.POSProductUnit, Price: 5000,
		PriceTrade: &trade, PriceWholesale: &wholesale, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	cust, err := st.AddCustomer(ctx, store.Customer{Name: "تاجر المعاينة", PriceLevel: store.PriceLevelTrade})
	if err != nil {
		t.Fatal(err)
	}
	ts := newPOSServer(t, sqldb)
	emp := loginAs(t, ts, "employee")
	_, body := getPage(t, ts, "/pos", emp)
	csrf := extractCSRFToken(t, body)
	status, loc := posPost(t, ts, "/pos/shifts/open", urlValues(
		"csrf_token", csrf, "terminal", "000000000000000000000301", "opening_float", "0"), emp)
	if status != http.StatusSeeOther {
		t.Fatalf("open shift = %d loc %q", status, loc)
	}
	shiftID := strings.Split(strings.Split(loc, "shift=")[1], "&")[0]
	customerPath := "/pos/shifts/" + shiftID + "/customer"

	// Default preview is retail; ?level=trade previews the trade
	// price as the card's selling price before anything is added.
	_, body = getPage(t, ts, "/pos?shift="+shiftID, emp)
	if !strings.Contains(body, "سعر البيع: 50.00 جنيه (قطاعي)") {
		t.Fatalf("retail preview missing; body: %s", body)
	}
	_, body = getPage(t, ts, "/pos?shift="+shiftID+"&level=trade", emp)
	if !strings.Contains(body, "سعر البيع: 40.00 جنيه (تجاري)") {
		t.Fatalf("trade preview missing; body: %s", body)
	}
	if !strings.Contains(body, `<option value="trade" selected>تجاري</option>`) {
		t.Fatalf("card level select not preselected to preview level; body: %s", body)
	}

	// Customer search (cq) feeds the picker options.
	_, body = getPage(t, ts, "/pos?shift="+shiftID+"&cq="+queryEscape("تاجر"), emp)
	csrf = extractCSRFToken(t, body)
	if !strings.Contains(body, `action="`+customerPath+`"`) ||
		!strings.Contains(body, `<option value="`+strconv.FormatInt(cust.ID, 10)+`"`) ||
		!strings.Contains(body, "تاجر المعاينة") {
		t.Fatalf("customer picker/search missing; body: %s", body)
	}

	// Workshop (no pos.sell) cannot link; unknown customer is 422.
	ws := loginAs(t, ts, "workshop")
	_, wsBody := getPage(t, ts, "/", ws)
	wsCSRF := extractCSRFToken(t, wsBody)
	if status, _ := posPost(t, ts, customerPath, urlValues(
		"csrf_token", wsCSRF, "customer_id", strconv.FormatInt(cust.ID, 10)), ws); status != http.StatusForbidden {
		t.Fatalf("workshop link customer = %d, want 403", status)
	}
	if status, _ := posPost(t, ts, customerPath, urlValues(
		"csrf_token", csrf, "customer_id", "99999"), emp); status != http.StatusUnprocessableEntity {
		t.Fatalf("unknown customer link = %d, want 422", status)
	}

	// Link the trade customer: preview follows the customer and
	// wins over a conflicting ?level=wholesale.
	if status, _ := posPost(t, ts, customerPath, urlValues(
		"csrf_token", csrf, "customer_id", strconv.FormatInt(cust.ID, 10)), emp); status != http.StatusSeeOther {
		t.Fatalf("link customer = %d, want 303", status)
	}
	_, body = getPage(t, ts, "/pos?shift="+shiftID+"&level=wholesale", emp)
	if !strings.Contains(body, "تاجر المعاينة") ||
		!strings.Contains(body, "سعر البيع: 40.00 جنيه (تجاري)") {
		t.Fatalf("customer-level preview missing (customer must win); body: %s", body)
	}
	csrf = extractCSRFToken(t, body)

	// Adding with a posted wholesale level still charges trade.
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/lines", urlValues(
		"csrf_token", csrf, "source", "product", "product", prod.PublicID,
		"qty", "1", "price_level", "wholesale"), emp); status != http.StatusSeeOther {
		t.Fatalf("add line = %d, want 303", status)
	}
	var unitPrice int64
	if err := sqldb.QueryRow(`SELECT unit_price FROM invoice_lines`).Scan(&unitPrice); err != nil || unitPrice != 4000 {
		t.Fatalf("line unit_price = %d err %v, want 4000 (trade)", unitPrice, err)
	}

	// Checkout finalises an invoice carrying the linked customer.
	_, body = getPage(t, ts, "/pos?shift="+shiftID, emp)
	csrf = extractCSRFToken(t, body)
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/checkout", urlValues(
		"csrf_token", csrf, "method", "000000000000000000000311", "tendered", ""), emp); status != http.StatusSeeOther {
		t.Fatalf("checkout = %d, want 303", status)
	}
	var linkedID int64
	if err := sqldb.QueryRow(`SELECT COALESCE(customer_id, 0) FROM invoices WHERE status = 'finalised'`).Scan(&linkedID); err != nil || linkedID != cust.ID {
		t.Fatalf("finalised invoice customer = %d err %v, want %d", linkedID, err, cust.ID)
	}
}
