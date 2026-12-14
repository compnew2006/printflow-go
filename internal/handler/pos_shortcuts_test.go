// Tests for the POS gap batch (EgyPrint audit 2026-12-14): F2/F9 +
// numpad + dimension/returns dialogs (static/pos.js, CSP-safe),
// category chips, installation date at checkout, shift detail tabs
// and the POS reports page — all reusing the existing POS data.
package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

func newPOSShortcutsServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /pos", srv.POSPage)
	mux.HandleFunc("GET /pos/reports", srv.POSReportsPage)
	mux.HandleFunc("GET /pos/shifts/{shiftID}", srv.POSShiftDetail)
	mux.HandleFunc("POST /pos/products", srv.POSProductCreate)
	mux.HandleFunc("POST /pos/shifts/open", srv.POSShiftOpen)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/lines", srv.POSLineAdd)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/checkout", srv.POSCheckout)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/refund", srv.POSRefund)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/close", srv.POSShiftClose)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func TestPOSShortcutsChipsDialogsInstallDateDetailReports(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234561", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234562", "employee", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234563", "workshop", "workshop")
	ts := newPOSShortcutsServer(t, sqldb)

	mgmt := loginAs(t, ts, "management")
	_, body := getPage(t, ts, "/pos", mgmt)
	csrf := extractCSRFToken(t, body)
	for _, prod := range []url.Values{
		{"csrf_token": {csrf}, "name": {"كروت شخصية"}, "kind": {"unit"}, "price": {"10"}},
		{"csrf_token": {csrf}, "name": {"بانر خارجي"}, "kind": {"area"}, "price": {"50"}},
	} {
		if status, _ := posPost(t, ts, "/pos/products", prod, mgmt); status != http.StatusSeeOther {
			t.Fatalf("create product %v = %d, want 303", prod["name"], status)
		}
	}

	emp := loginAs(t, ts, "employee")
	_, body = getPage(t, ts, "/pos", emp)
	csrf = extractCSRFToken(t, body)
	status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"100"},
	}, emp)
	if status != http.StatusSeeOther {
		t.Fatalf("open shift = %d, want 303", status)
	}
	shiftID := strings.Split(strings.Split(loc, "shift=")[1], "&")[0]

	// Page carries the CSP-safe client, shortcut hints, search id
	// (F2 target), numpad keys, dimension dialog, category chips,
	// installation-date field, reports + shift-detail links.
	_, body = getPage(t, ts, "/pos?shift="+shiftID, emp)
	for _, want := range []string{
		`<script src="/static/pos.js" defer></script>`,
		"F2", "F9", `id="pos-product-search"`,
		`data-pos-key="1"`, `data-pos-key="C"`,
		`<dialog`, "المقاس", `name="width_m"`,
		"cat=meter", "cat=paper", "cat=finishing",
		`name="installation_date"`, `name="sale_caption"`, `maxlength="80"`, `href="/pos/reports"`,
		`href="/pos/shifts/` + shiftID + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("pos page missing %q; body: %s", want, body)
		}
	}
	if strings.Contains(body, "<script>") {
		t.Fatalf("pos page carries an inline script (CSP)")
	}

	// Category chips filter server-side (derived from source/kind).
	_, body = getPage(t, ts, "/pos?shift="+shiftID+"&cat=meter", emp)
	if !strings.Contains(body, "بانر خارجي") || strings.Contains(body, "كروت شخصية") {
		t.Fatalf("cat=meter should show only the area product; body: %s", body)
	}
	_, body = getPage(t, ts, "/pos?shift="+shiftID+"&cat=paper", emp)
	if strings.Contains(body, "بانر خارجي") {
		t.Fatalf("cat=paper should hide POS products; body: %s", body)
	}
	_, body = getPage(t, ts, "/pos?shift="+shiftID+"&cat=bogus", emp)
	if !strings.Contains(body, "بانر خارجي") || !strings.Contains(body, "كروت شخصية") {
		t.Fatalf("unknown cat should fall back to all; body: %s", body)
	}

	// Returns search lives in a dialog for refund holders, reusing
	// the existing rq search + refund POST.
	_, mgmtBody := getPage(t, ts, "/pos?shift="+shiftID, mgmt)
	for _, want := range []string{`id="pos-returns-dialog"`, `name="rq"`} {
		if !strings.Contains(mgmtBody, want) {
			t.Fatalf("management pos page missing %q", want)
		}
	}

	// Sell the unit product; a bad installation date is refused
	// before anything is sold, a good one lands on the work order.
	var cardsID string
	if err := sqldb.QueryRow(`SELECT public_id FROM pos_products WHERE name = 'كروت شخصية'`).Scan(&cardsID); err != nil {
		t.Fatal(err)
	}
	_, body = getPage(t, ts, "/pos?shift="+shiftID, emp)
	csrf = extractCSRFToken(t, body)
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/lines", url.Values{
		"csrf_token": {csrf}, "source": {"product"}, "product": {cardsID}, "qty": {"2"},
	}, emp); status != http.StatusSeeOther {
		t.Fatalf("add line = %d, want 303", status)
	}
	_, body = getPage(t, ts, "/pos?shift="+shiftID, emp)
	csrf = extractCSRFToken(t, body)
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"},
		"installation_date": {"20-12-2026"},
	}, emp); status != http.StatusUnprocessableEntity {
		t.Fatalf("checkout bad installation_date = %d, want 422", status)
	}
	var sales int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM pos_sales`).Scan(&sales); err != nil || sales != 0 {
		t.Fatalf("pos_sales after refused checkout = %d, %v; want 0", sales, err)
	}
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"}, "tendered": {"50"},
		"installation_date": {"2026-12-20"}, "sale_caption": {"  بانر   مدخل المحل "},
	}, emp); status != http.StatusSeeOther {
		t.Fatalf("checkout with installation_date = %d, want 303", status)
	}
	var caption string
	if err := sqldb.QueryRow(
		`SELECT i.caption FROM invoices i JOIN pos_sales ps ON ps.invoice_id = i.id WHERE ps.kind = 'sale'`,
	).Scan(&caption); err != nil || caption != "بانر مدخل المحل" {
		t.Fatalf("invoice caption = %q, %v; want whitespace-collapsed statement", caption, err)
	}
	var installDate string
	if err := sqldb.QueryRow(
		`SELECT COALESCE(o.installation_date, '') FROM orders o
		 JOIN pos_sales ps ON ps.invoice_id = o.invoice_id WHERE ps.kind = 'sale'`,
	).Scan(&installDate); err != nil || installDate != "2026-12-20" {
		t.Fatalf("order installation_date = %q, %v; want 2026-12-20", installDate, err)
	}

	// Shift detail: tabs + operations + by-method + reconciliation;
	// unknown shift is 404, workshop (no pos.view) is 403.
	status, body = getPage(t, ts, "/pos/shifts/"+shiftID, emp)
	if status != http.StatusOK {
		t.Fatalf("shift detail = %d; body: %s", status, body)
	}
	for _, want := range []string{"العمليات", "حسب وسيلة الدفع", "المطابقة", "كاشير 1", "22.80", "بانر مدخل المحل"} {
		if !strings.Contains(body, want) {
			t.Fatalf("shift detail missing %q; body: %s", want, body)
		}
	}
	if status, _ := getPage(t, ts, "/pos/shifts/"+shiftID+"?tab=methods", emp); status != http.StatusOK {
		t.Fatalf("shift detail tab=methods = %d, want 200", status)
	}
	if status, _ := getPage(t, ts, "/pos/shifts/nope-nope", emp); status != http.StatusNotFound {
		t.Fatalf("unknown shift detail = %d, want 404", status)
	}
	ws := loginAs(t, ts, "workshop")
	if status, _ := getPage(t, ts, "/pos/shifts/"+shiftID, ws); status != http.StatusForbidden {
		t.Fatalf("workshop shift detail = %d, want 403", status)
	}
	if status, _ := getPage(t, ts, "/pos/reports", ws); status != http.StatusForbidden {
		t.Fatalf("workshop pos reports = %d, want 403", status)
	}

	// POS reports aggregate existing pos_sales by method/terminal/day.
	status, body = getPage(t, ts, "/pos/reports", emp)
	if status != http.StatusOK {
		t.Fatalf("pos reports = %d; body: %s", status, body)
	}
	for _, want := range []string{"حسب وسيلة الدفع", "حسب نقطة البيع", "حسب اليوم", "كاش", "كاشير 1", "22.80"} {
		if !strings.Contains(body, want) {
			t.Fatalf("pos reports missing %q; body: %s", want, body)
		}
	}
	if status, _ := getPage(t, ts, "/pos/reports?from=2026-12-31&to=2026-12-01", emp); status != http.StatusUnprocessableEntity {
		t.Fatalf("pos reports from>to = %d, want 422", status)
	}
	if status, body := getPage(t, ts, "/pos/reports?from=2020-01-01&to=2020-01-31", emp); status != http.StatusOK || strings.Contains(body, "22.80") {
		t.Fatalf("pos reports empty period = %d, should not carry the sale; body: %s", status, body)
	}
}
