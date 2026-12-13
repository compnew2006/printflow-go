package handler_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/handler"
)

// BOM surface (EgyPrint item 4): pos.manage creates/deletes BOM lines
// on /pos (employee 403), and /reports shows job profitability.
func TestBOMSurfaceAndJobProfitabilityReport(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234561", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234562", "employee", "employee")
	stmts := []string{
		`INSERT INTO papers (id, public_id, kind, gsm, width_mm, height_mm, price_per_sheet)
		 VALUES (1, 'paper0000000000000000001', 'كوشيه', 300, 700, 1000, 600)`,
		`INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (1, 1, 100)`,
		`INSERT INTO pos_products (id, public_id, name, kind, price, branch_id)
		 VALUES (1, 'prod00000000000000000001', 'بانر', 'area', 5000, 1)`,
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /pos", srv.POSPage)
	mux.HandleFunc("POST /pos/bom", srv.POSBOMCreate)
	mux.HandleFunc("POST /pos/bom/{bomID}/delete", srv.POSBOMDelete)
	mux.HandleFunc("GET /reports", srv.ReportsPage)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	mgmt := loginAs(t, ts, "management")
	status, body := getPage(t, ts, "/pos", mgmt)
	if status != http.StatusOK || !strings.Contains(body, "خامات المنتج (BOM)") || !strings.Contains(body, "بانر") {
		t.Fatalf("GET /pos = %d; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)

	emp := loginAs(t, ts, "employee")
	_, empBody := getPage(t, ts, "/pos", emp)
	empCSRF := extractCSRFToken(t, empBody)
	if strings.Contains(empBody, "خامات المنتج (BOM)") {
		t.Fatal("employee sees BOM manage section")
	}
	if status, _ := posPost(t, ts, "/pos/bom", url.Values{
		"csrf_token": {empCSRF}, "product": {"prod00000000000000000001"},
		"paper": {"paper0000000000000000001"}, "basis": {"per_m2"}, "qty": {"0.5"}, "waste_pct": {"10"},
	}, emp); status != http.StatusForbidden {
		t.Fatalf("employee create BOM = %d, want 403", status)
	}

	if status, _ := posPost(t, ts, "/pos/bom", url.Values{
		"csrf_token": {csrf}, "product": {"prod00000000000000000001"},
		"paper": {"paper0000000000000000001"}, "basis": {"per_m2"}, "qty": {"0.5"}, "waste_pct": {"10"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("management create BOM = %d, want 303", status)
	}
	_, body = getPage(t, ts, "/pos", mgmt)
	if !strings.Contains(body, "لكل متر مربع") || !strings.Contains(body, "كوشيه 300 جرام") {
		t.Fatalf("BOM line missing on /pos; body: %s", body)
	}

	// Seed a finalised job today: revenue 100.00, material 36.00
	// (6 sheets x 6.00), other cost 10.00 -> profit 54.00.
	var bomID int64
	if err := sqldb.QueryRow(`SELECT id FROM product_bom_lines`).Scan(&bomID); err != nil {
		t.Fatal(err)
	}
	seed := []string{
		`INSERT INTO invoices (id, public_id, number, status, created_by, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 'finalised', 1, 1)`,
		`INSERT INTO invoice_lines (id, invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 1, 'بانر', 1, 10000, 10000, '{"cost_piasters":1000}', 1)`,
	}
	for _, stmt := range seed {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sqldb.Exec(
		`INSERT INTO stock_consumptions (public_id, invoice_id, invoice_line_id, bom_line_id, product_id, paper_id, branch_id, basis, qty_sheets, unit_cost, total_cost)
		 VALUES ('cons00000000000000000001', 1, 1, ?, 1, 1, 1, 'per_m2', 6, 600, 3600)`, bomID); err != nil {
		t.Fatal(err)
	}
	today := time.Now().Format("2006-01-02")
	status, body = getPage(t, ts, "/reports?from="+today+"&to="+today, mgmt)
	if status != http.StatusOK {
		t.Fatalf("GET /reports = %d; body: %s", status, body)
	}
	for _, want := range []string{"ربحية الشغلانات", "100.00", "36.00", "10.00", "54.00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("reports missing %q; body: %s", want, body)
		}
	}
	// Workshop-pricing gate already covers reports; employee has no
	// reports.view/pricing either.
	if status, _ := getPage(t, ts, "/reports?from="+today+"&to="+today, emp); status != http.StatusForbidden {
		t.Fatalf("employee GET /reports = %d, want 403", status)
	}
}
