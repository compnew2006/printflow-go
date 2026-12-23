package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// Stage 10 F7: GET /reports/vat (page) + GET /reports/vat.csv.
// Same gates as the reports page (CanSeePricing + reports.view +
// management.pricing.view, branch scope); CSV adds reports.export.

func newVATServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /reports/vat", srv.VATReportPage)
	mux.HandleFunc("GET /reports/vat.csv", srv.VATReportCSV)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// Dec 2026: output VAT 28.00 (subtotal 200.00), recorded input 14.00,
// net 14.00. Comparison Oct31-Nov30: output 14.00, input 7.00, net 7.00.
func seedVATPageData(t *testing.T, sqldb *sql.DB) {
	t.Helper()
	stmts := []string{
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (1, 'طباعة', 1, 20000, 20000, 1)`,
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (2, 'inv000000000000000000002', '2', 'finalised', 1, '2026-11-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (2, 'طباعة', 1, 10000, 10000, 1)`,
		`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
		 VALUES (1, 'wal000000000000000000001', 'خزينة', 'cash', 100000, 1)`,
		`INSERT INTO expenses (public_id, label, amount, vat_amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000001', 'ورق', 11400, 1400, 1, '2026-12-11T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, vat_amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000002', 'ورق', 5700, 700, 1, '2026-11-11T12:00:00.000Z')`,
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
}

func TestVATReportPageAndCSV(t *testing.T) {
	sqldb := openTestDB(t)
	seedVATPageData(t, sqldb)
	seedRoleUser(t, sqldb, "0123456789abcdef01234541", "ws-vat", "workshop")
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "mgr-vat", "management")
	ts := newVATServer(t, sqldb)

	ws := loginAs(t, ts, "ws-vat")
	for _, path := range []string{"/reports/vat?from=2026-12-01&to=2026-12-31", "/reports/vat.csv?from=2026-12-01&to=2026-12-31"} {
		status, body, _ := getCustomers(t, ts, path, ws)
		if status != http.StatusForbidden || strings.Contains(body, "28.00") {
			t.Fatalf("workshop %s = %d, want 403 without numbers; body: %s", path, status, body)
		}
	}

	mgr := loginAs(t, ts, "mgr-vat")
	status, body, _ := getCustomers(t, ts, "/reports/vat?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("management page = %d; body: %s", status, body)
	}
	for _, want := range []string{"28.00", "14.00", "7.00", "2026-10-31", "2026-11-30", "/reports/vat.csv?from=2026-12-01"} {
		if !strings.Contains(body, want) {
			t.Fatalf("vat page missing %q; body: %s", want, body)
		}
	}
	// The shell live/validate clients are external same-origin scripts
	// (CSP-safe); strip them so the ban still catches inline/other scripts.
	body = strings.ReplaceAll(body, `<script src="/static/live.js" defer></script>`, "")
	body = strings.ReplaceAll(body, `<script src="/static/validate.js" defer></script>`, "")
	for _, banned := range []string{"<style", "style=", "<script"} {
		if strings.Contains(body, banned) {
			t.Fatalf("vat page contains %q (CSP); body: %s", banned, body)
		}
	}

	status, header, csvBody := getExport(t, ts, "/reports/vat.csv?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("csv = %d; body: %s", status, csvBody)
	}
	if ct := header.Get("Content-Type"); !strings.Contains(ct, "text/csv") {
		t.Fatalf("csv content type %q", ct)
	}
	_, byKey, _ := parseExportCSV(t, csvBody)
	want := map[string][2]string{
		"ضريبة القيمة المضافة|ضريبة المخرجات":         {"28.00", "14.00"},
		"ضريبة القيمة المضافة|ضريبة المدخلات المسجلة": {"14.00", "7.00"},
		"ضريبة القيمة المضافة|الصافي المستحق":         {"14.00", "7.00"},
	}
	for key, vals := range want {
		rec, ok := byKey[key]
		if !ok {
			t.Fatalf("csv missing %q; rows: %v", key, byKey)
		}
		if rec[3] != vals[0] || rec[4] != vals[1] {
			t.Fatalf("csv %q = current %q prev %q, want %q / %q", key, rec[3], rec[4], vals[0], vals[1])
		}
	}

	// Empty period renders zeros; bad dates are 422.
	status, body, _ = getCustomers(t, ts, "/reports/vat?from=2025-01-01&to=2025-01-31", mgr)
	if status != http.StatusOK || !strings.Contains(body, "0.00") {
		t.Fatalf("empty period = %d; body: %s", status, body)
	}
	status, _, _ = getCustomers(t, ts, "/reports/vat?from=2026-12-31&to=2026-12-01", mgr)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("bad period = %d, want 422", status)
	}
}
