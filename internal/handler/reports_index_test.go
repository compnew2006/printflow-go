package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// Reports index: /reports carries the grouped index (sales /
// customers / inventory / finance / production) linking the
// existing summary + VAT reports and the operational reports, each
// operational report one uniform page + CSV under the same gates
// as /reports (CanSeePricing + reports.view + pricing.view; CSV
// adds reports.export).

func newReportsIndexServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /reports", srv.ReportsPage)
	mux.HandleFunc("GET /reports/vat", srv.VATReportPage)
	mux.HandleFunc("GET /reports/{slug}", srv.ReportDetailPage)
	mux.HandleFunc("GET /reports/{slug}/export.csv", srv.ReportDetailCSV)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func TestReportsIndexGroupedLinks(t *testing.T) {
	sqldb := openTestDB(t)
	seedReportPageData(t, sqldb)
	seedRoleUser(t, sqldb, "0123456789abcdef01234551", "mgr-idx", "management")
	ts := newReportsIndexServer(t, sqldb)
	cookie := loginAs(t, ts, "mgr-idx")

	status, body, _ := getCustomers(t, ts, "/reports?from=2026-12-01&to=2026-12-31", cookie)
	if status != http.StatusOK {
		t.Fatalf("reports = %d; body: %s", status, body)
	}
	for _, want := range []string{
		// The five groups.
		"المبيعات", "العملاء", "المخزون", "المالية", "الإنتاج",
		// Existing reports stay linked with the period carried over.
		"/reports/vat?from=2026-12-01",
		// Operational reports.
		"/reports/top-products?from=2026-12-01",
		"/reports/pos-summary?from=2026-12-01",
		"/reports/sales-by-day?from=2026-12-01",
		"/reports/sales-by-user?from=2026-12-01",
		"/reports/payments-summary?from=2026-12-01",
		"/reports/purchases-summary?from=2026-12-01",
		"/reports/customer-balances",
		"/reports/low-stock",
		"/reports/expenses-summary?from=2026-12-01",
		"/reports/supplier-balances",
		"/reports/stage-counts",
		// Summary itself is still on the page below the index.
		"228.00",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("reports index missing %q; body: %s", want, body)
		}
	}
}

func TestReportDetailPageAndCSV(t *testing.T) {
	sqldb := openTestDB(t)
	seedReportPageData(t, sqldb)
	seedRoleUser(t, sqldb, "0123456789abcdef01234552", "mgr-det", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234553", "ws-det", "workshop")
	ts := newReportsIndexServer(t, sqldb)
	mgr := loginAs(t, ts, "mgr-det")

	// Period report: seeded طباعة 200.00 in December.
	status, body, _ := getCustomers(t, ts, "/reports/top-products?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK || !strings.Contains(body, "طباعة") || !strings.Contains(body, "200.00") {
		t.Fatalf("top-products = %d; body: %s", status, body)
	}
	// The shell live/validate clients are external same-origin scripts
	// (CSP-safe); strip them so the ban still catches inline/other scripts.
	body = strings.ReplaceAll(body, `<script src="/static/live.js" defer></script>`, "")
	body = strings.ReplaceAll(body, `<script src="/static/validate.js" defer></script>`, "")
	for _, banned := range []string{"<style", "style=", "<script"} {
		if strings.Contains(body, banned) {
			t.Fatalf("detail page contains %q (CSP)", banned)
		}
	}
	// CSV mirrors the page table, BOM + Arabic header.
	status, body, _ = getCustomers(t, ts, "/reports/top-products/export.csv?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK || !strings.HasPrefix(body, "\ufeff") ||
		!strings.Contains(body, "طباعة") || !strings.Contains(body, "200.00") {
		t.Fatalf("top-products csv = %d; body: %q", status, body)
	}
	// Snapshot report needs no period.
	status, body, _ = getCustomers(t, ts, "/reports/stage-counts", mgr)
	if status != http.StatusOK || !strings.Contains(body, "جديد") {
		t.Fatalf("stage-counts = %d; body: %s", status, body)
	}
	// Unknown slug is a 404, bad period a 422 — never a silent default.
	status, _, _ = getCustomers(t, ts, "/reports/nope", mgr)
	if status != http.StatusNotFound {
		t.Fatalf("unknown slug = %d, want 404", status)
	}
	status, _, _ = getCustomers(t, ts, "/reports/top-products?from=2026-12-31&to=2026-12-01", mgr)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("bad period = %d, want 422", status)
	}
	// Workshop: pricing gate, no numbers leak.
	ws := loginAs(t, ts, "ws-det")
	status, body, _ = getCustomers(t, ts, "/reports/top-products?from=2026-12-01&to=2026-12-31", ws)
	if status != http.StatusForbidden || strings.Contains(body, "200.00") {
		t.Fatalf("workshop detail = %d; body: %s", status, body)
	}
	status, body, _ = getCustomers(t, ts, "/reports/top-products/export.csv?from=2026-12-01&to=2026-12-31", ws)
	if status != http.StatusForbidden || strings.Contains(body, "200.00") {
		t.Fatalf("workshop csv = %d; body: %s", status, body)
	}
	// Anonymous redirects to login.
	status, _, location := getCustomers(t, ts, "/reports/top-products", nil)
	if status != http.StatusFound || location != "/login" {
		t.Fatalf("anon = %d -> %q, want 302 /login", status, location)
	}
}
