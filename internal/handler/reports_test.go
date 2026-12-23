package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/handler"
)

func newReportsServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /reports", srv.ReportsPage)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// seedReportPageData: current period Dec 2026 grand 228.00 (subtotal
// 200.00, cost 120.00), comparison period Oct 31-Nov 30 grand 114.00
// — exactly +100.0%. Plus a wallet, movements and an expense.
func seedReportPageData(t *testing.T, sqldb *sql.DB) {
	t.Helper()
	stmts := []string{
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', NULL, 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'طباعة', 1, 20000, 20000, '{"cost_piasters":12000}', 1)`,
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (2, 'inv000000000000000000002', '2', NULL, 'finalised', 1, '2026-11-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (2, 'طباعة', 1, 10000, 10000, '{"cost_piasters":6000}', 1)`,
		`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
		 VALUES (1, 'wal000000000000000000001', 'خزينة', 'cash', 100000, 1)`,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at)
		 VALUES (1, 'in', 22800, 'تحصيل عميل', 1, '2026-12-10T12:00:00.000Z')`,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at)
		 VALUES (1, 'out', 3000, 'مصروف: ورق', 1, '2026-12-11T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000001', 'ورق', 3000, 1, '2026-12-11T12:00:00.000Z')`,
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
}

func TestReportsAnonymousRedirects(t *testing.T) {
	ts := newReportsServer(t, openTestDB(t))
	status, _, location := getCustomers(t, ts, "/reports", nil)
	if status != http.StatusFound || location != "/login" {
		t.Fatalf("anon = %d -> %q, want 302 /login", status, location)
	}
}

// Reports contain profit: CanSeePricing gate — workshop and designer
// get 403, management gets the numbers.
func TestReportsPricingGate(t *testing.T) {
	sqldb := openTestDB(t)
	seedReportPageData(t, sqldb)
	seedRoleUser(t, sqldb, "0123456789abcdef01234541", "ws-rep", "workshop")
	seedRoleUser(t, sqldb, "0123456789abcdef01234542", "des-rep", "designer")
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "mgr-rep", "management")
	ts := newReportsServer(t, sqldb)

	for _, login := range []string{"ws-rep", "des-rep"} {
		cookie := loginAs(t, ts, login)
		status, body, _ := getCustomers(t, ts, "/reports?from=2026-12-01&to=2026-12-31", cookie)
		if status != http.StatusForbidden {
			t.Fatalf("%s = %d, want 403; body: %s", login, status, body)
		}
		if strings.Contains(body, "228.00") {
			t.Fatalf("%s 403 body leaks numbers: %s", login, body)
		}
	}

	mgr := loginAs(t, ts, "mgr-rep")
	status, body, _ := getCustomers(t, ts, "/reports?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("management = %d; body: %s", status, body)
	}
	for _, want := range []string{
		"228.00",                                 // current grand
		"114.00",                                 // comparison grand
		"&#43;100.0%",                            // equal-period change (+ escaped by html/template)
		"2026-10-31",                             // comparison period start (31 days, B6)
		"2026-11-30",                             // comparison period end
		"وارد يدوي", "صادر مصروفات", "صادر يدوي", // B8 components
		"خزينة", // wallet reconciliation
		"<svg",  // server-rendered bars
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("reports page missing %q; body: %s", want, body)
		}
	}
	// The summary note must attribute sales to invoice lines PLUS
	// the stored payment fee, not to the lines alone.
	if !strings.Contains(body, "مضاف عليها رسوم الدفع المسجلة على الفاتورة") {
		t.Fatalf("reports note does not attribute sales incl. fees; body: %s", body)
	}
	if strings.Contains(body, "محسوبين من بنود الفواتير المقفولة نفسها") {
		t.Fatalf("reports note still claims sales come from invoice lines only; body: %s", body)
	}
	// CSP default-src 'self': no inline style or script, ever.
	// The shell live/validate clients are external same-origin scripts
	// (CSP-safe); strip them so the ban still catches inline/other scripts.
	body = strings.ReplaceAll(body, `<script src="/static/live.js" defer></script>`, "")
	body = strings.ReplaceAll(body, `<script src="/static/validate.js" defer></script>`, "")
	for _, banned := range []string{"<style", "style=", "<script"} {
		if strings.Contains(body, banned) {
			t.Fatalf("reports page contains %q (CSP would block it); body: %s", banned, body)
		}
	}
}

// Bad dates are a 422 with an Arabic message (documented choice);
// no dates defaults to the current month.
func TestReportsBadDatesAndDefaultMonth(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "mgr-rep", "management")
	ts := newReportsServer(t, sqldb)
	mgr := loginAs(t, ts, "mgr-rep")

	for _, path := range []string{
		"/reports?from=banana&to=2026-12-31",
		"/reports?from=2026-12-31&to=2026-12-01",
		"/reports?from=2026-02-30&to=2026-03-01",
	} {
		status, body, _ := getCustomers(t, ts, path, mgr)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("%s = %d, want 422; body: %s", path, status, body)
		}
	}

	status, body, _ := getCustomers(t, ts, "/reports", mgr)
	if status != http.StatusOK {
		t.Fatalf("default = %d; body: %s", status, body)
	}
	now := time.Now()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
	monthEnd := time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
	if !strings.Contains(body, monthStart) || !strings.Contains(body, monthEnd) {
		t.Fatalf("default month %s..%s not shown; body: %s", monthStart, monthEnd, body)
	}
	// Empty comparison period: % change is —, never a divide-by-zero.
	if !strings.Contains(body, "—") {
		t.Fatalf("empty comparison must show — for %% change; body: %s", body)
	}
}

// TopServices amounts are gross line sums (before discount and VAT),
// unlike the summary «المبيعات قبل الضريبة» row, which is net of
// discount — the table header and the cost-unknown note must say so.
func TestReportsTopServicesHeaderGrossLabel(t *testing.T) {
	sqldb := openTestDB(t)
	seedReportPageData(t, sqldb)
	// One cost-unknown finalised line in the period (50.00 gross).
	for _, stmt := range []string{
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (3, 'inv000000000000000000003', '3', NULL, 'finalised', 1, '2026-12-12T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (3, 'خدمة مجهولة التكلفة', 1, 5000, 5000, '{}', 1)`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
	ts := newReportsServer(t, sqldb)
	cookie := loginSession(t, ts)
	status, body, _ := getCustomers(t, ts, "/reports?from=2026-12-01&to=2026-12-31", cookie)
	if status != http.StatusOK {
		t.Fatalf("reports status = %d; body: %s", status, body)
	}
	for _, want := range []string{
		"<th class=\"num\">المبيعات قبل الخصم والضريبة (جنيه)</th>", // TopServices header: gross
		"<td>المبيعات قبل الضريبة (جنيه)</td>",                      // summary row: net, unchanged
		"فيه 1 بند — تكلفة غير معروفة: لا مسجلة في التسعير ولا خامة مخصومة من المخزون (المبيعات قبل الخصم والضريبة 50.00 جنيه) — وبره حساب الربح خالص من غير تخمين", // cost-unknown note: gross + count form
		// Job profitability, same basis: the unknown-only job shows
		// unknown/excluded (count + gross), never zero-cost profit.
		"<th class=\"num\">تكلفة غير معروفة (بره الحساب) (جنيه)</th>",
		"<td class=\"num\">غير معروف — بره الحساب</td><td class=\"num\">1 بند — 50.00</td>",
		"وبره إيراد وربح الشغلانات خالص من غير تخمين، زي مجمل الربح فوق بالظبط",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("reports page missing %q; body: %s", want, body)
		}
	}
	if strings.Contains(body, "بتتحسب بصفر") {
		t.Fatalf("reports page still counts unknown cost at zero; body: %s", body)
	}
}
