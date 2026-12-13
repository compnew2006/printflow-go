package handler_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// EgyPrint item 3 exact example on the invoice draft: qty 2,
// 200x100 cm, 50 EGP/m², profit 0 -> gross 200, VAT 28, grand 228.
func TestSizedAreaLineInvoiceDraftExample(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	_, body := getWorkOrder(t, ts, admin)
	csrf := extractCSRFToken(t, body)
	if !strings.Contains(body, `name="tab" value="sized"`) {
		t.Fatal("work order page missing sized section")
	}
	status, body, _ := postCustomerForm(t, ts, "/work-orders/new/lines", url.Values{
		"csrf_token": {csrf}, "tab": {"sized"}, "mode": {"area"},
		"label": {"بانر"}, "qty": {"2"}, "length_cm": {"200"}, "width_cm": {"100"},
		"unit_price": {"50"}, "profit_pct": {"0"},
	}, admin)
	if status != http.StatusOK {
		t.Fatalf("add sized line = %d; body: %s", status, body)
	}
	for _, want := range []string{"200.00", "28.00", "228.00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page missing %s; body: %s", want, body)
		}
	}
	var lineTotal int64
	var pricingJSON string
	if err := sqldb.QueryRow(`SELECT line_total, pricing_json FROM invoice_lines`).Scan(&lineTotal, &pricingJSON); err != nil {
		t.Fatal(err)
	}
	if lineTotal != 20000 || !strings.Contains(pricingJSON, `"mode":"area"`) {
		t.Fatalf("line = %d %s, want 20000 area", lineTotal, pricingJSON)
	}
	// CSRF: missing token refused, no second line.
	status, _, _ = postCustomerForm(t, ts, "/work-orders/new/lines", url.Values{
		"tab": {"sized"}, "mode": {"area"}, "label": {"x"}, "qty": {"1"},
		"length_cm": {"100"}, "width_cm": {"100"}, "unit_price": {"50"}, "profit_pct": {"0"},
	}, admin)
	if status != http.StatusForbidden {
		t.Fatalf("no-CSRF add = %d, want 403", status)
	}
	var n int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM invoice_lines`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("lines = %d, %v; want 1", n, err)
	}
}

// Linear variant + min billable area through the same form.
func TestSizedLinearAndMinAreaForm(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	_, body := getWorkOrder(t, ts, admin)
	csrf := extractCSRFToken(t, body)
	// 3 x 2.5m x 40 = 300.
	status, body, _ := postCustomerForm(t, ts, "/work-orders/new/lines", url.Values{
		"csrf_token": {csrf}, "tab": {"sized"}, "mode": {"linear"},
		"label": {"رول"}, "qty": {"3"}, "length_cm": {"250"},
		"unit_price": {"40"}, "profit_pct": {"0"},
	}, admin)
	if status != http.StatusOK || !strings.Contains(body, "300.00") {
		t.Fatalf("linear = %d; body: %s", status, body)
	}
	// 50x50cm billed at min 1m² x 50 = 50 -> gross 350.
	status, body, _ = postCustomerForm(t, ts, "/work-orders/new/lines", url.Values{
		"csrf_token": {csrf}, "tab": {"sized"}, "mode": {"area"},
		"label": {"صغير"}, "qty": {"1"}, "length_cm": {"50"}, "width_cm": {"50"},
		"unit_price": {"50"}, "min_area_m2": {"1"}, "profit_pct": {"0"},
	}, admin)
	if status != http.StatusOK || !strings.Contains(body, "350.00") {
		t.Fatalf("min area = %d; body: %s", status, body)
	}
	// Bad mode/dims -> 422, nothing stored.
	status, _, _ = postCustomerForm(t, ts, "/work-orders/new/lines", url.Values{
		"csrf_token": {csrf}, "tab": {"sized"}, "mode": {"volume"},
		"label": {"x"}, "qty": {"1"}, "length_cm": {"10"}, "unit_price": {"5"}, "profit_pct": {"0"},
	}, admin)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("bad mode = %d, want 422", status)
	}
}

// Exact quote example: qty 3, 100x50 cm, unit 80 EGP/m² -> total 120,
// posted total ignored.
func TestQuotationSizedLineExample(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newQuotationsServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	_, body, _ := getCustomers(t, ts, "/quotations", admin)
	csrf := extractCSRFToken(t, body)
	validUntil := time.Now().AddDate(0, 0, 30).Format("2006-01-02")
	status, body, _ := postCustomerForm(t, ts, "/quotations", url.Values{
		"csrf_token": {csrf}, "customer_name": {"عميل مقاس"}, "total": {"9999"},
		"valid_until": {validUntil},
		"label_1":     {"بانر"}, "mode_1": {"area"}, "qty_1": {"3"},
		"length_cm_1": {"100"}, "width_cm_1": {"50"}, "unit_price_1": {"80"},
	}, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("create quote with line = %d; body: %s", status, body)
	}
	var total int64
	if err := sqldb.QueryRow(`SELECT total FROM quotations WHERE customer_name = 'عميل مقاس'`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 12000 {
		t.Fatalf("quote total = %d, want 12000", total)
	}
	var lineTotal int64
	if err := sqldb.QueryRow(`SELECT line_total FROM quotation_lines`).Scan(&lineTotal); err != nil || lineTotal != 12000 {
		t.Fatalf("line total = %d, %v; want 12000", lineTotal, err)
	}
}

// Price level end-to-end: trade customer + catalog product on a
// quote line resolves the trade price; posted unit price ignored.
func TestQuotationProductLineTradeLevel(t *testing.T) {
	sqldb := openTestDB(t)
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500})
	ctx := context.Background()
	trade := money.Piaster(4000)
	prod, err := st.CreatePOSProduct(ctx, store.POSProduct{
		Name: "فينيل", Kind: store.POSProductArea, Price: 5000, PriceTrade: &trade, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	cust, err := st.AddCustomer(ctx, store.Customer{Name: "تاجر", PriceLevel: store.PriceLevelTrade})
	if err != nil {
		t.Fatal(err)
	}
	ts := newQuotationsServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	_, body, _ := getCustomers(t, ts, "/quotations", admin)
	csrf := extractCSRFToken(t, body)
	validUntil := time.Now().AddDate(0, 0, 30).Format("2006-01-02")
	status, body, _ := postCustomerForm(t, ts, "/quotations", url.Values{
		"csrf_token": {csrf}, "customer_id": {strconv.FormatInt(cust.ID, 10)},
		"valid_until": {validUntil},
		"label_1":     {"فينيل"}, "mode_1": {"area"}, "qty_1": {"2"},
		"length_cm_1": {"200"}, "width_cm_1": {"100"},
		"product_1": {"product|" + prod.PublicID}, "unit_price_1": {"1"},
	}, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("create = %d; body: %s", status, body)
	}
	var total int64
	if err := sqldb.QueryRow(`SELECT total FROM quotations`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 16000 {
		t.Fatalf("total = %d, want 16000 (2 x 2m² x trade 40)", total)
	}
}

// Work-order sized form: product minimum area is a floor — a smaller
// posted min_area_m2 cannot undercut it.
func TestSizedFormProductMinAreaFloor(t *testing.T) {
	sqldb := openTestDB(t)
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500})
	prod, err := st.CreatePOSProduct(context.Background(), store.POSProduct{
		Name: "بانر بحد أدنى", Kind: store.POSProductArea, Price: 5000,
		MinAreaM2: 2, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	ts := newWorkOrderServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	_, body := getWorkOrder(t, ts, admin)
	csrf := extractCSRFToken(t, body)
	// 50x50cm, posted min 0.5, product min 2 -> billed 2 m² x 50 = 100.
	status, body, _ := postCustomerForm(t, ts, "/work-orders/new/lines", url.Values{
		"csrf_token": {csrf}, "tab": {"sized"}, "mode": {"area"},
		"label": {"صغير"}, "qty": {"1"}, "length_cm": {"50"}, "width_cm": {"50"},
		"product": {"product|" + prod.PublicID}, "min_area_m2": {"0.5"}, "profit_pct": {"0"},
	}, admin)
	if status != http.StatusOK {
		t.Fatalf("add sized line = %d; body: %s", status, body)
	}
	var lineTotal int64
	var pricingJSON string
	if err := sqldb.QueryRow(`SELECT line_total, pricing_json FROM invoice_lines`).Scan(&lineTotal, &pricingJSON); err != nil {
		t.Fatal(err)
	}
	if lineTotal != 10000 || !strings.Contains(pricingJSON, `"min_area_m2":2`) {
		t.Fatalf("line = %d %s, want 10000 with min_area_m2 2 (product floor)", lineTotal, pricingJSON)
	}
}

// Customer create: a non-retail price_level needs customers.edit
// (same gate as the profile price-level update) — an employee with
// customers.create but no customers.edit gets 403 and nothing is
// stored; retail create still works, and an editor may set trade.
func TestCustomerCreateNonRetailLevelNeedsEdit(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234571", "emp-level", "employee")
	ts := newCustomerServer(t, sqldb)
	emp := loginAs(t, ts, "emp-level")
	_, body, _ := getCustomers(t, ts, "/customers", emp)
	csrf := extractCSRFToken(t, body)

	status, _, _ := postCustomerForm(t, ts, "/customers", url.Values{
		"csrf_token": {csrf}, "name": {"تاجر ممنوع"}, "price_level": {"trade"},
	}, emp)
	if status != http.StatusForbidden {
		t.Fatalf("employee create trade customer = %d, want 403", status)
	}
	var n int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM customers WHERE name = 'تاجر ممنوع'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("forbidden create stored %d rows (%v), want 0", n, err)
	}
	// Retail (explicit or default) needs only customers.create.
	for _, form := range []url.Values{
		{"csrf_token": {csrf}, "name": {"قطاعي صريح"}, "price_level": {"retail"}},
		{"csrf_token": {csrf}, "name": {"قطاعي افتراضي"}},
	} {
		status, body, _ = postCustomerForm(t, ts, "/customers", form, emp)
		if status != http.StatusSeeOther {
			t.Fatalf("employee create retail %v = %d, want 303; body: %s", form["name"], status, body)
		}
	}
	// Admin holds customers.edit: trade at create is stored.
	admin := loginAs(t, ts, "admin")
	_, body, _ = getCustomers(t, ts, "/customers", admin)
	adminCSRF := extractCSRFToken(t, body)
	status, body, _ = postCustomerForm(t, ts, "/customers", url.Values{
		"csrf_token": {adminCSRF}, "name": {"تاجر مسموح"}, "price_level": {"trade"},
	}, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("admin create trade customer = %d, want 303; body: %s", status, body)
	}
	var level string
	if err := sqldb.QueryRow(`SELECT price_level FROM customers WHERE name = 'تاجر مسموح'`).Scan(&level); err != nil || level != "trade" {
		t.Fatalf("stored level = %q (%v), want trade", level, err)
	}
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM customers WHERE price_level != 'retail'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("non-retail customers = %d (%v), want exactly the admin-created one", n, err)
	}
}
