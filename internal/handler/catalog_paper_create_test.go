package handler_test

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/handler"
)

// Fix 1+6 (owner review 2026-12-14): a fresh tenant's /catalog/papers
// page had no add form at all, so no paper could ever be created from
// the UI and offset pricing was impossible; and the work-order draft
// had no clear final save/finalise action after the discount form.
// This test walks the whole fresh-tenant path: add كوشيه 150g 70×100cm
// @ 6.00 from the catalog form, duplicate rejected in Arabic, edit
// price/stock, then an offset line (qty 1000, 8/sheet, SM102, 1
// colour, waste 5, profit 20%) = cost 1010.00, discount 10% + VAT 14%
// = grand 1243.51, and the «احفظ واقفل الفاتورة» button posting to the
// existing finalise endpoint actually closes the invoice.
func newCatalogPaperServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	srv.UploadsDir = t.TempDir() // legacy mode: catalog resolves via uploadStore
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /catalog/papers", srv.CatalogPapersPage)
	mux.HandleFunc("POST /catalog/papers", srv.CatalogPaperCreate)
	mux.HandleFunc("POST /catalog/papers/{publicID}/edit", srv.CatalogPaperUpdate)
	mux.HandleFunc("GET /work-orders/new", srv.WorkOrderNew)
	mux.HandleFunc("POST /work-orders/new/lines", srv.WorkOrderAddLine)
	mux.HandleFunc("POST /work-orders/new/discount", srv.WorkOrderSetDiscount)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("POST /invoices/{publicID}/finalise", srv.InvoiceFinalise)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func getCatalog(t *testing.T, ts *httptest.Server, cookie *http.Cookie) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/catalog/papers", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func postCatalogForm(t *testing.T, ts *httptest.Server, path string, form url.Values, cookie *http.Cookie) (int, string, http.Header) {
	t.Helper()
	resp := postForm(t, ts.URL+path, form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

func TestFreshTenantAddsPaperThenOffsetFinalise(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newCatalogPaperServer(t, sqldb)
	cookie := loginSession(t, ts)

	// Fresh tenant: catalog is empty but carries the add form.
	status, body := getCatalog(t, ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /catalog/papers = %d, want 200; body: %s", status, body)
	}
	for _, want := range []string{
		`action="/catalog/papers"`, `name="kind"`, `name="gsm"`,
		`name="width_cm"`, `name="height_cm"`, `name="price_per_sheet"`,
		`name="stock_sheets"`, "ضيف صنف ورق",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("catalog page missing %q; body: %s", want, body)
		}
	}
	csrf := extractCSRFToken(t, body)

	// No CSRF token: refused, nothing stored.
	noCSRF := url.Values{
		"kind": {"كوشيه"}, "gsm": {"150"}, "width_cm": {"70"},
		"height_cm": {"100"}, "price_per_sheet": {"6"}, "stock_sheets": {"0"},
	}
	if status, _, _ := postCatalogForm(t, ts, "/catalog/papers", noCSRF, cookie); status != http.StatusForbidden {
		t.Fatalf("POST create without CSRF = %d, want 403", status)
	}

	// Add كوشيه 150g, 70×100 cm, 6.00 EGP/sheet.
	form := url.Values{
		"csrf_token": {csrf}, "kind": {"كوشيه"}, "gsm": {"150"},
		"width_cm": {"70"}, "height_cm": {"100"},
		"price_per_sheet": {"6"}, "stock_sheets": {"0"},
	}
	status, body, header := postCatalogForm(t, ts, "/catalog/papers", form, cookie)
	if status != http.StatusSeeOther || header.Get("Location") != "/catalog/papers" {
		t.Fatalf("POST create = %d Location %q, want 303 /catalog/papers; body: %s",
			status, header.Get("Location"), body)
	}
	var paperID int64
	var paperPublicID string
	var widthMM, heightMM int
	var price int64
	if err := sqldb.QueryRow(
		`SELECT id, public_id, width_mm, height_mm, price_per_sheet FROM papers WHERE kind = 'كوشيه'`,
	).Scan(&paperID, &paperPublicID, &widthMM, &heightMM, &price); err != nil {
		t.Fatal(err)
	}
	if widthMM != 700 || heightMM != 1000 || price != 600 {
		t.Fatalf("stored paper = %d×%dmm @ %d piasters, want 700×1000 @ 600", widthMM, heightMM, price)
	}

	// Duplicate identity at another price: 422 Arabic, still one row.
	form.Set("price_per_sheet", "7.50")
	status, body, _ = postCatalogForm(t, ts, "/catalog/papers", form, cookie)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "موجود") {
		t.Fatalf("duplicate create = %d, want 422 mentioning موجود; body: %s", status, body)
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM papers").Scan(&n); err != nil || n != 1 {
		t.Fatalf("papers = %d (%v), want exactly 1", n, err)
	}

	// Invalid input: 422, nothing stored.
	bad := url.Values{
		"csrf_token": {csrf}, "kind": {"دوبلكس"}, "gsm": {"0"},
		"width_cm": {"70"}, "height_cm": {"100"},
		"price_per_sheet": {"6"}, "stock_sheets": {"0"},
	}
	if status, _, _ := postCatalogForm(t, ts, "/catalog/papers", bad, cookie); status != http.StatusUnprocessableEntity {
		t.Fatalf("POST create gsm=0 = %d, want 422", status)
	}

	// Offset line on the new paper: qty 1000, 8 pcs/sheet, SM102,
	// 1 colour, waste 5, profit 20%, no finishing.
	var machineID string
	if err := sqldb.QueryRow("SELECT id FROM machines WHERE name = 'SM102'").Scan(&machineID); err != nil {
		t.Fatal(err)
	}
	_, woBody := getWorkOrder(t, ts, cookie)
	line := url.Values{
		"csrf_token":       {extractCSRFToken(t, woBody)},
		"tab":              {"offset"},
		"label":            {"فلايرز"},
		"qty":              {"1000"},
		"paper_id":         {itoa(paperID)},
		"machine_id":       {machineID},
		"colours":          {"1"},
		"pieces_per_sheet": {"8"},
		"waste_sheets":     {"5"},
		"profit_pct":       {"20"},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", line, []*http.Cookie{cookie})
	lineBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add offset line = %d; body: %s", resp.StatusCode, lineBody)
	}
	for _, want := range []string{"1010.00", "1212.00"} {
		if !strings.Contains(string(lineBody), want) {
			t.Fatalf("offset draft missing %q; body: %s", want, lineBody)
		}
	}

	// Discount 10%: grand 1243.51, and a clear finalise button+link.
	status, body = postDiscountForm(t, ts, "/work-orders/new/discount",
		extractCSRFToken(t, string(lineBody)), "10", cookie)
	if status != http.StatusOK {
		t.Fatalf("set discount = %d; body: %s", status, body)
	}
	var invoicePublicID string
	if err := sqldb.QueryRow(
		"SELECT public_id FROM invoices WHERE status = 'draft' ORDER BY id DESC LIMIT 1",
	).Scan(&invoicePublicID); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"1243.51", "احفظ واقفل الفاتورة",
		`action="/invoices/` + invoicePublicID + `/finalise"`,
		`href="/invoices/` + invoicePublicID + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("discounted draft missing %q; body: %s", want, body)
		}
	}

	// The button's endpoint actually closes the invoice.
	fin := url.Values{"csrf_token": {extractCSRFToken(t, body)}}
	resp = postForm(t, ts.URL+"/invoices/"+invoicePublicID+"/finalise", fin, []*http.Cookie{cookie})
	finBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("finalise = %d, want 303; body: %s", resp.StatusCode, finBody)
	}
	var invStatus string
	if err := sqldb.QueryRow("SELECT status FROM invoices WHERE public_id = ?", invoicePublicID).Scan(&invStatus); err != nil {
		t.Fatal(err)
	}
	if invStatus != "finalised" {
		t.Fatalf("invoice status = %q, want finalised", invStatus)
	}

	// Edit the paper's price/stock from the catalog page.
	_, body = getCatalog(t, ts, cookie)
	edit := url.Values{
		"csrf_token":      {extractCSRFToken(t, body)},
		"price_per_sheet": {"6.50"}, "stock_sheets": {"200"},
	}
	status, body, header = postCatalogForm(t, ts, "/catalog/papers/"+paperPublicID+"/edit", edit, cookie)
	if status != http.StatusSeeOther || header.Get("Location") != "/catalog/papers" {
		t.Fatalf("POST edit = %d Location %q, want 303 /catalog/papers; body: %s",
			status, header.Get("Location"), body)
	}
	var stock int
	if err := sqldb.QueryRow("SELECT price_per_sheet, stock_sheets FROM papers WHERE id = ?", paperID).Scan(&price, &stock); err != nil {
		t.Fatal(err)
	}
	if price != 650 || stock != 200 {
		t.Fatalf("edited paper = %d piasters / %d sheets, want 650 / 200", price, stock)
	}
	// Entered stock is the branch's real balance, not display-only.
	var branchQty int
	if err := sqldb.QueryRow(
		"SELECT qty FROM branch_stock WHERE paper_id = ? AND branch_id = 1", paperID,
	).Scan(&branchQty); err != nil || branchQty != 200 {
		t.Fatalf("branch_stock = %d (%v), want 200", branchQty, err)
	}
	_, body = getCatalog(t, ts, cookie)
	for _, want := range []string{"6.50", `action="/catalog/papers/` + paperPublicID + `/edit"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("catalog after edit missing %q; body: %s", want, body)
		}
	}

	// Unknown paper edit: 404.
	if status, _, _ := postCatalogForm(t, ts, "/catalog/papers/ffffffffffffffffffffffff/edit", edit, cookie); status != http.StatusNotFound {
		t.Fatalf("POST edit unknown paper = %d, want 404", status)
	}
}

// The create/edit POSTs carry the same gate as the page
// (inventory.view): an employee without it can neither see the page
// nor add a paper behind it.
func TestCatalogPaperCreatePermissionGate(t *testing.T) {
	sqldb := openTestDB(t)
	hash, err := auth.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		`INSERT INTO users (public_id, login, password_hash, name, role, must_change)
		 VALUES ('emp000000000000000000001', 'emp1', ?, 'emp1', 'employee', 0)`, hash,
	); err != nil {
		t.Fatal(err)
	}
	ts := newCatalogPaperServer(t, sqldb)
	resp := postLogin(t, ts, "emp1", testPassword)
	resp.Body.Close()
	var empCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			empCookie = c
		}
	}
	if empCookie == nil {
		t.Fatalf("employee login status = %d, no session cookie", resp.StatusCode)
	}
	if status, _ := getCatalog(t, ts, empCookie); status != http.StatusForbidden {
		t.Fatalf("employee GET /catalog/papers = %d, want 403", status)
	}
	// A valid CSRF token for the employee session (home logout form).
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(empCookie)
	homeResp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	homeBody, _ := io.ReadAll(homeResp.Body)
	homeResp.Body.Close()
	form := url.Values{
		"csrf_token": {extractCSRFToken(t, string(homeBody))},
		"kind":       {"كوشيه"}, "gsm": {"150"}, "width_cm": {"70"},
		"height_cm": {"100"}, "price_per_sheet": {"6"}, "stock_sheets": {"0"},
	}
	if status, _, _ := postCatalogForm(t, ts, "/catalog/papers", form, empCookie); status != http.StatusForbidden {
		t.Fatalf("employee POST create = %d, want 403", status)
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM papers").Scan(&n); err != nil || n != 0 {
		t.Fatalf("papers = %d (%v), want 0", n, err)
	}
}
