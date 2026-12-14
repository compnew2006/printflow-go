package handler_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"printflow-go/internal/handler"
	"printflow-go/internal/store"
)

// Customer picker: the production writer for invoices.customer_id.
// Work-order page picks (or clears) the draft's customer, the invoice
// page can change it while draft, finalise locks it, and the linked
// customer then drives portal / debt / profile with no test-data SQL.
func newCustomerPickerServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders/new", srv.WorkOrderNew)
	mux.HandleFunc("POST /work-orders/new/lines", srv.WorkOrderAddLine)
	mux.HandleFunc("POST /work-orders/new/customer", srv.WorkOrderSetCustomer)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("GET /invoices/{publicID}/print", srv.InvoicePrintView)
	mux.HandleFunc("POST /invoices/{publicID}/customer", srv.InvoiceSetCustomer)
	mux.HandleFunc("POST /invoices/{publicID}/finalise", srv.InvoiceFinalise)
	mux.HandleFunc("GET /customers/{publicID}", srv.CustomerProfile)
	mux.HandleFunc("GET /p/{token}", srv.PortalPage)
	mux.HandleFunc("GET /p/{token}/invoices/{publicID}", srv.PortalInvoicePage)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func postCustomerPicker(t *testing.T, ts *httptest.Server, path, csrf, customerID string, cookie *http.Cookie) (int, string) {
	t.Helper()
	form := url.Values{"csrf_token": {csrf}, "customer_id": {customerID}}
	resp := postForm(t, ts.URL+path, form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func draftCustomerID(t *testing.T, sqldb *sql.DB, invoiceID int64) sql.NullInt64 {
	t.Helper()
	var v sql.NullInt64
	if err := sqldb.QueryRow("SELECT customer_id FROM invoices WHERE id = ?", invoiceID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWorkOrderCustomerPickerEndToEnd(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newCustomerPickerServer(t, sqldb)
	st := portalStore(sqldb)
	ctx := context.Background()
	custA, err := st.AddCustomer(ctx, store.Customer{Name: "عميل ألفا", Phone: "01000000001"})
	if err != nil {
		t.Fatal(err)
	}
	custB, err := st.AddCustomer(ctx, store.Customer{Name: "عميل بيتا"})
	if err != nil {
		t.Fatal(err)
	}
	cookie := loginSession(t, ts)

	// Picker renders with walk-in (none) selected and both customers.
	status, body := getWorkOrder(t, ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("GET work order status = %d; body: %s", status, body)
	}
	for _, want := range []string{
		`action="/work-orders/new/customer"`, `name="customer_id"`,
		"عميل ألفا", "عميل بيتا", "من غير عميل",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("work-order page missing %q; body: %s", want, body)
		}
	}
	var draftID int64
	var publicID string
	if err := sqldb.QueryRow(
		"SELECT id, public_id FROM invoices WHERE status = 'draft' ORDER BY id DESC LIMIT 1",
	).Scan(&draftID, &publicID); err != nil {
		t.Fatal(err)
	}
	if draftCustomerID(t, sqldb, draftID).Valid {
		t.Fatal("fresh draft already linked to a customer")
	}

	// Pick A on the work-order page.
	status, body = postCustomerPicker(t, ts, "/work-orders/new/customer",
		extractCSRFToken(t, body), strconv.FormatInt(custA.ID, 10), cookie)
	if status != http.StatusOK || !strings.Contains(body, "عميل ألفا") {
		t.Fatalf("pick A status = %d; body: %s", status, body)
	}
	if got := draftCustomerID(t, sqldb, draftID); !got.Valid || got.Int64 != custA.ID {
		t.Fatalf("stored customer_id = %+v, want %d", got, custA.ID)
	}
	// Reload: A is the selected option.
	_, body = getWorkOrder(t, ts, cookie)
	selectedA := `value="` + strconv.FormatInt(custA.ID, 10) + `" selected`
	if !strings.Contains(body, selectedA) {
		t.Fatalf("reloaded page does not select A (%q); body: %s", selectedA, body)
	}

	// Foreign / malformed ids: 422 Arabic, stored value untouched.
	for _, bad := range []string{"999999", "abc", "-1"} {
		_, page := getWorkOrder(t, ts, cookie)
		status, body = postCustomerPicker(t, ts, "/work-orders/new/customer",
			extractCSRFToken(t, page), bad, cookie)
		if status != http.StatusUnprocessableEntity || !strings.Contains(body, "العميل") {
			t.Fatalf("bad customer %q status = %d; body: %s", bad, status, body)
		}
		if got := draftCustomerID(t, sqldb, draftID); !got.Valid || got.Int64 != custA.ID {
			t.Fatalf("bad customer %q changed stored value to %+v", bad, got)
		}
	}

	// Add a line, then change the customer on the invoice page (draft).
	_, body = getWorkOrder(t, ts, cookie)
	form := url.Values{
		"csrf_token": {extractCSRFToken(t, body)},
		"tab":        {"services"},
		"label":      {"فلايرز العميل"},
		"qty":        {"1"},
		"unit_price": {"100.00"},
		"profit_pct": {"0"},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add line status = %d; body: %s", resp.StatusCode, respBody)
	}
	status, body = getInvoice(t, ts, publicID, cookie)
	if status != http.StatusOK || !strings.Contains(body, "العميل: عميل ألفا") ||
		!strings.Contains(body, `action="/invoices/`+publicID+`/customer"`) {
		t.Fatalf("invoice page status = %d; body: %s", status, body)
	}
	status, _ = postCustomerPicker(t, ts, "/invoices/"+publicID+"/customer",
		extractCSRFToken(t, body), strconv.FormatInt(custB.ID, 10), cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("invoice-page change status = %d, want 303", status)
	}
	if got := draftCustomerID(t, sqldb, draftID); !got.Valid || got.Int64 != custB.ID {
		t.Fatalf("after invoice-page change customer_id = %+v, want %d", got, custB.ID)
	}
	// Clear back to walk-in on the work-order page, then re-pick A.
	_, body = getWorkOrder(t, ts, cookie)
	status, _ = postCustomerPicker(t, ts, "/work-orders/new/customer",
		extractCSRFToken(t, body), "", cookie)
	if status != http.StatusOK || draftCustomerID(t, sqldb, draftID).Valid {
		t.Fatalf("clear status = %d, stored = %+v", status, draftCustomerID(t, sqldb, draftID))
	}
	_, body = getWorkOrder(t, ts, cookie)
	if status, _ = postCustomerPicker(t, ts, "/work-orders/new/customer",
		extractCSRFToken(t, body), strconv.FormatInt(custA.ID, 10), cookie); status != http.StatusOK {
		t.Fatalf("re-pick A status = %d", status)
	}

	// Print copy names the customer; finalise locks the link.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/invoices/"+publicID+"/print", nil)
	req.AddCookie(cookie)
	printResp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	printBody, _ := io.ReadAll(printResp.Body)
	printResp.Body.Close()
	if !strings.Contains(string(printBody), "العميل: عميل ألفا") {
		t.Fatalf("print copy missing customer; body: %s", printBody)
	}
	_, body = getInvoice(t, ts, publicID, cookie)
	resp = postForm(t, ts.URL+"/invoices/"+publicID+"/finalise",
		url.Values{"csrf_token": {extractCSRFToken(t, body)}}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("finalise status = %d, want 303", resp.StatusCode)
	}
	status, body = getInvoice(t, ts, publicID, cookie)
	if status != http.StatusOK || !strings.Contains(body, "العميل: عميل ألفا") ||
		strings.Contains(body, `action="/invoices/`+publicID+`/customer"`) {
		t.Fatalf("finalised invoice page status = %d; body: %s", status, body)
	}
	// Locked: changing after finalise is 422 and changes nothing.
	_, woBody := getWorkOrder(t, ts, cookie) // fresh draft; only for a CSRF token
	status, body = postCustomerPicker(t, ts, "/invoices/"+publicID+"/customer",
		extractCSRFToken(t, woBody), strconv.FormatInt(custB.ID, 10), cookie)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "اتقفلت") {
		t.Fatalf("locked change status = %d; body: %s", status, body)
	}
	if got := draftCustomerID(t, sqldb, draftID); !got.Valid || got.Int64 != custA.ID {
		t.Fatalf("locked attempt changed customer_id to %+v", got)
	}

	// Debt / statement / profile reflect the linked invoice (114.00).
	debt, err := st.TotalCustomerDebt(ctx, store.BranchScope{CrossBranch: true})
	if err != nil || debt != 11400 {
		t.Fatalf("TotalCustomerDebt = %d, %v; want 11400", debt, err)
	}
	statement, err := st.Statement(ctx, custA.ID, store.BranchScope{CrossBranch: true})
	if err != nil || len(statement) == 0 {
		t.Fatalf("Statement = %+v, %v; want the finalised invoice", statement, err)
	}
	status, body, _ = getCustomers(t, ts, "/customers/"+custA.PublicID, cookie)
	if status != http.StatusOK || !strings.Contains(body, "114.00") {
		t.Fatalf("customer profile status = %d; body: %s", status, body)
	}

	// Portal: A's link lists the invoice and its page names A.
	raw, _, err := st.IssuePortalToken(ctx, custA.ID, 1, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ = getPortal(t, ts, "/p/"+raw)
	if status != http.StatusOK || !strings.Contains(body, "عميل ألفا") {
		t.Fatalf("portal page status = %d; body: %s", status, body)
	}
	status, body, _ = getPortal(t, ts, "/p/"+raw+"/invoices/"+publicID)
	if status != http.StatusOK || !strings.Contains(body, "العميل: <strong>عميل ألفا</strong>") ||
		!strings.Contains(body, "فلايرز العميل") {
		t.Fatalf("portal invoice status = %d; body: %s", status, body)
	}
	// B's portal cannot see A's invoice.
	rawB, _, err := st.IssuePortalToken(ctx, custB.ID, 1, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if status, _, _ = getPortal(t, ts, "/p/"+rawB+"/invoices/"+publicID); status != http.StatusNotFound {
		t.Fatalf("foreign portal invoice status = %d, want 404", status)
	}

	// Walk-in still finalises: the fresh draft from the locked test
	// has no customer; add a line and close it.
	_, body = getWorkOrder(t, ts, cookie)
	form = url.Values{
		"csrf_token": {extractCSRFToken(t, body)},
		"tab":        {"services"},
		"label":      {"شغل عابر"},
		"qty":        {"1"},
		"unit_price": {"50.00"},
		"profit_pct": {"0"},
	}
	resp = postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("walk-in add line status = %d", resp.StatusCode)
	}
	var walkID int64
	var walkPublic string
	if err := sqldb.QueryRow(
		"SELECT id, public_id FROM invoices WHERE status = 'draft' ORDER BY id DESC LIMIT 1",
	).Scan(&walkID, &walkPublic); err != nil {
		t.Fatal(err)
	}
	if draftCustomerID(t, sqldb, walkID).Valid {
		t.Fatal("walk-in draft unexpectedly linked")
	}
	_, body = getInvoice(t, ts, walkPublic, cookie)
	if !strings.Contains(body, "العميل: من غير عميل") {
		t.Fatalf("walk-in invoice page does not say so; body: %s", body)
	}
	resp = postForm(t, ts.URL+"/invoices/"+walkPublic+"/finalise",
		url.Values{"csrf_token": {extractCSRFToken(t, body)}}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("walk-in finalise status = %d, want 303", resp.StatusCode)
	}
	var walkStatus string
	if err := sqldb.QueryRow("SELECT status FROM invoices WHERE id = ?", walkID).Scan(&walkStatus); err != nil {
		t.Fatal(err)
	}
	if walkStatus != "finalised" || draftCustomerID(t, sqldb, walkID).Valid {
		t.Fatalf("walk-in after finalise: status %q customer %+v", walkStatus, draftCustomerID(t, sqldb, walkID))
	}
}

// Permission + CSRF + branch: invoices.create is required, a missing
// CSRF token is refused, and a branch-2 user can pick a tenant-shared
// customer (customers carry no branch_id) onto their branch-2 draft.
func TestWorkOrderCustomerPickerGatesAndBranch(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newCustomerPickerServer(t, sqldb)
	st := portalStore(sqldb)
	cust, err := st.AddCustomer(context.Background(), store.Customer{Name: "عميل مشترك"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddCustomer(context.Background(), store.Customer{Name: "عميل تاني مخفي"}); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		"INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')",
	); err != nil {
		t.Fatal(err)
	}
	seedRoleUser(t, sqldb, "0123456789abcdef01234521", "branch2-emp", "employee")
	if _, err := sqldb.Exec("UPDATE users SET branch_id = 2 WHERE login = 'branch2-emp'"); err != nil {
		t.Fatal(err)
	}
	cookie := loginAs(t, ts, "branch2-emp")
	status, body := getWorkOrder(t, ts, cookie)
	if status != http.StatusOK || !strings.Contains(body, "عميل مشترك") {
		t.Fatalf("branch-2 work order status = %d; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)

	// No CSRF token: refused, nothing stored.
	resp := postForm(t, ts.URL+"/work-orders/new/customer",
		url.Values{"customer_id": {strconv.FormatInt(cust.ID, 10)}}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no-CSRF status = %d, want 403", resp.StatusCode)
	}
	// Branch-2 user picks the tenant-shared customer.
	status, body = postCustomerPicker(t, ts, "/work-orders/new/customer",
		csrf, strconv.FormatInt(cust.ID, 10), cookie)
	if status != http.StatusOK {
		t.Fatalf("branch-2 pick status = %d; body: %s", status, body)
	}
	var branchID int64
	var linked sql.NullInt64
	if err := sqldb.QueryRow(
		"SELECT branch_id, customer_id FROM invoices WHERE status = 'draft' ORDER BY id DESC LIMIT 1",
	).Scan(&branchID, &linked); err != nil {
		t.Fatal(err)
	}
	if branchID != 2 || !linked.Valid || linked.Int64 != cust.ID {
		t.Fatalf("branch-2 draft branch/customer = %d/%+v, want 2/%d", branchID, linked, cust.ID)
	}

	// Deny invoices.create: the picker POST is 403 and changes nothing.
	empID := userIDByLogin(t, sqldb, "branch2-emp")
	if _, err := sqldb.Exec(
		"INSERT INTO permissions (user_id, screen, operation, allowed) VALUES (?, 'invoices', 'create', 0)",
		empID); err != nil {
		t.Fatal(err)
	}
	// Denied: neither page renders the picker forms, and customer
	// names from the list never reach the denied user (the invoice
	// page still names its own linked customer — that is the
	// invoice's data, not the list).
	_, body = getWorkOrder(t, ts, cookie)
	for _, banned := range []string{
		"عميل مشترك", "عميل تاني مخفي",
		`action="/work-orders/new/customer"`, `action="/work-orders/new/discount"`,
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("denied work-order page leaks %q; body: %s", banned, body)
		}
	}
	var draftPublic string
	if err := sqldb.QueryRow(
		"SELECT public_id FROM invoices WHERE status = 'draft' ORDER BY id DESC LIMIT 1",
	).Scan(&draftPublic); err != nil {
		t.Fatal(err)
	}
	status, body = getInvoice(t, ts, draftPublic, cookie)
	if status != http.StatusOK || !strings.Contains(body, "العميل: عميل مشترك") {
		t.Fatalf("denied invoice page status = %d; body: %s", status, body)
	}
	for _, banned := range []string{
		"عميل تاني مخفي",
		`action="/invoices/` + draftPublic + `/customer"`,
		`action="/invoices/` + draftPublic + `/discount"`,
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("denied invoice page leaks %q; body: %s", banned, body)
		}
	}
	_, body = getWorkOrder(t, ts, cookie)
	status, _ = postCustomerPicker(t, ts, "/work-orders/new/customer",
		extractCSRFToken(t, body), "", cookie)
	if status != http.StatusForbidden {
		t.Fatalf("denied invoices.create status = %d, want 403", status)
	}
	if err := sqldb.QueryRow(
		"SELECT customer_id FROM invoices WHERE status = 'draft' ORDER BY id DESC LIMIT 1",
	).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if !linked.Valid || linked.Int64 != cust.ID {
		t.Fatalf("denied attempt changed customer_id to %+v", linked)
	}
}
