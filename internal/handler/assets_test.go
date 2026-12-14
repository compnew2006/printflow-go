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

func newAssetsCostsServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /expenses", srv.ExpensesList)
	mux.HandleFunc("GET /assets", srv.AssetsList)
	mux.HandleFunc("POST /assets", srv.AssetCreate)
	mux.HandleFunc("GET /costs", srv.CostsList)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// assertNoInline pins the CSP contract (default-src 'self'): no
// inline style/script anywhere on the page. The same-origin
// external clients are allowed — the shell loads live.js on every
// page, kanban/pos on theirs (same allowlist as templates_test).
func assertNoInline(t *testing.T, body string) {
	t.Helper()
	rest := body
	for _, allowed := range []string{
		`<script src="/static/live.js" defer></script>`,
		`<script src="/static/kanban.js" defer></script>`,
		`<script src="/static/pos.js" defer></script>`,
	} {
		rest = strings.ReplaceAll(rest, allowed, "")
	}
	for _, banned := range []string{"<style", "style=", "<script"} {
		if strings.Contains(rest, banned) {
			t.Fatalf("page contains %q (CSP would block it); body: %s", banned, body)
		}
	}
}

// TestAssetsEmptyStateAndCreate: the clean empty state (exact Arabic +
// 0.00), then create (strict EGP, PRG, activity log) and exact total;
// invalid input is 422 Arabic and stores nothing.
func TestAssetsEmptyStateAndCreate(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234551", "mgr-assets", "management")
	ts := newAssetsCostsServer(t, sqldb)
	cookie := loginAs(t, ts, "mgr-assets")

	status, body, _ := getCustomers(t, ts, "/assets", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /assets status = %d, want 200; body: %s", status, body)
	}
	for _, want := range []string{"لا توجد أصول مسجلة", "0.00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("empty assets page missing %q; body: %s", want, body)
		}
	}
	assertNoInline(t, body)
	csrf := extractCSRFToken(t, body)

	status, body, location := postCustomerForm(t, ts, "/assets", url.Values{
		"csrf_token":  {csrf},
		"name":        {"ماكينة قص"},
		"value":       {"125000.50"},
		"acquired_at": {"2026-01-15"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/assets" {
		t.Fatalf("create status/location = %d/%q, want 303 /assets; body: %s", status, location, body)
	}
	var value int64
	var branchID int64
	if err := sqldb.QueryRow(
		"SELECT value, branch_id FROM fixed_assets WHERE name = 'ماكينة قص'",
	).Scan(&value, &branchID); err != nil {
		t.Fatal(err)
	}
	if value != 12500050 || branchID != 1 {
		t.Fatalf("stored value/branch = %d/%d, want 12500050/1", value, branchID)
	}
	var activity int
	if err := sqldb.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'asset.create' AND entity = 'asset'",
	).Scan(&activity); err != nil {
		t.Fatal(err)
	}
	if activity != 1 {
		t.Fatalf("activity asset.create rows = %d, want 1", activity)
	}

	status, body, _ = getCustomers(t, ts, "/assets", cookie)
	if status != http.StatusOK || !strings.Contains(body, "ماكينة قص") ||
		!strings.Contains(body, "125000.50") || strings.Contains(body, "لا توجد أصول مسجلة") {
		t.Fatalf("assets list after create status = %d; body: %s", status, body)
	}

	for _, form := range []url.Values{
		{"csrf_token": {csrf}, "name": {"   "}, "value": {"10"}},
		{"csrf_token": {csrf}, "name": {"أصل"}, "value": {"-5"}},
		{"csrf_token": {csrf}, "name": {"أصل"}, "value": {"abc"}},
		{"csrf_token": {csrf}, "name": {"أصل"}, "value": {"1,000"}},
		{"csrf_token": {csrf}, "name": {"أصل"}, "value": {"10.999"}},
		{"csrf_token": {csrf}, "name": {"أصل"}, "value": {"10"}, "acquired_at": {"2026-02-30"}},
	} {
		status, body, _ = postCustomerForm(t, ts, "/assets", form, cookie)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("invalid create %v status = %d, want 422; body: %s", form, status, body)
		}
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM fixed_assets").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("fixed_assets rows = %d, want 1 (invalid creates stored nothing)", n)
	}
}

// TestAssetsCostsAnonymousAndPermissionGates: anon 302; a role without
// assets.view / external_costs.view (employee) gets 403 on both pages
// and on POST /assets; an explicit deny row blocks management too
// (the Task 32 switches are wired now, not labelled unwired).
func TestAssetsCostsAnonymousAndPermissionGates(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234552", "emp-assets", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234553", "mgr-denied", "management")
	var mgrID int64
	if err := sqldb.QueryRow("SELECT id FROM users WHERE login = 'mgr-denied'").Scan(&mgrID); err != nil {
		t.Fatal(err)
	}
	for _, screen := range []string{"assets", "external_costs"} {
		if _, err := sqldb.Exec(
			"INSERT INTO permissions (user_id, screen, operation, allowed) VALUES (?, ?, 'view', 0)",
			mgrID, screen,
		); err != nil {
			t.Fatal(err)
		}
	}
	ts := newAssetsCostsServer(t, sqldb)

	for _, path := range []string{"/assets", "/costs"} {
		status, _, location := getCustomers(t, ts, path, nil)
		if status != http.StatusFound || location != "/login" {
			t.Fatalf("anon %s = %d -> %q, want 302 /login", path, status, location)
		}
	}

	emp := loginAs(t, ts, "emp-assets")
	for _, path := range []string{"/assets", "/costs"} {
		status, body, _ := getCustomers(t, ts, path, emp)
		if status != http.StatusForbidden {
			t.Fatalf("employee %s = %d, want 403; body: %s", path, status, body)
		}
	}
	// CSRF token from a page the employee may see (expenses.view).
	status, body, _ := getCustomers(t, ts, "/expenses", emp)
	if status != http.StatusOK {
		t.Fatalf("employee /expenses = %d; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)
	status, body, _ = postCustomerForm(t, ts, "/assets", url.Values{
		"csrf_token": {csrf}, "name": {"أصل"}, "value": {"10"},
	}, emp)
	if status != http.StatusForbidden {
		t.Fatalf("employee POST /assets = %d, want 403; body: %s", status, body)
	}

	mgr := loginAs(t, ts, "mgr-denied")
	for _, path := range []string{"/assets", "/costs"} {
		status, body, _ := getCustomers(t, ts, path, mgr)
		if status != http.StatusForbidden {
			t.Fatalf("denied management %s = %d, want 403; body: %s", path, status, body)
		}
	}
}

// TestCostsEmptyStateAndExternalLines: exact empty state, then seeded
// external lines appear with the exact total; the period filter and
// branch scope exclude the rest; bad dates are 422 Arabic.
func TestCostsEmptyStateAndExternalLines(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234554", "mgr-costs", "management")
	ts := newAssetsCostsServer(t, sqldb)
	cookie := loginAs(t, ts, "mgr-costs")

	status, body, _ := getCustomers(t, ts, "/costs?from=2026-12-01&to=2026-12-31", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /costs status = %d, want 200; body: %s", status, body)
	}
	for _, want := range []string{"لا توجد تكاليف شغل خارجي", "لا توجد فواتير بها بنود يدوية في الفترة المحددة", "0.00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("empty costs page missing %q; body: %s", want, body)
		}
	}
	assertNoInline(t, body)

	stmts := []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')`,
		`INSERT INTO invoices (id, public_id, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000201', 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'طباعة خارجية', 1, 50000, 999, '{"tab":"external","qty":250,"external_cost_piasters":40000,"cost_piasters":50000}', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'تجليد خارجي', 2, 10000, 999, '{"tab":"external"}', 1)`,
		`INSERT INTO invoices (id, public_id, status, created_by, created_at, branch_id)
		 VALUES (2, 'inv000000000000000000202', 'finalised', 1, '2026-11-20T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (2, 'خارجي نوفمبر', 1, 90000, 90000, '{"tab":"external","qty":10,"external_cost_piasters":90000,"cost_piasters":99000}', 1)`,
		`INSERT INTO invoices (id, public_id, status, created_by, created_at, branch_id)
		 VALUES (3, 'inv000000000000000000203', 'finalised', 1, '2026-12-12T12:00:00.000Z', 2)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (3, 'خارجي فرع تاني', 1, 11000, 11000, '{"tab":"external","qty":7,"external_cost_piasters":11000,"cost_piasters":12100}', 2)`,
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}

	status, body, _ = getCustomers(t, ts, "/costs?from=2026-12-01&to=2026-12-31", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /costs seeded status = %d; body: %s", status, body)
	}
	for _, want := range []string{"طباعة خارجية", "400.00", "<td>250</td>", "تجليد خارجي", "غير معروف", "مش محسوبة في الإجمالي"} {
		if !strings.Contains(body, want) {
			t.Fatalf("costs page missing %q; body: %s", want, body)
		}
	}
	for _, banned := range []string{"خارجي نوفمبر", "خارجي فرع تاني", "لا توجد تكاليف شغل خارجي", "500.00", "600.00", "200.00"} {
		if strings.Contains(body, banned) {
			t.Fatalf("costs page must not contain %q; body: %s", banned, body)
		}
	}

	// November period sees only the November line.
	status, body, _ = getCustomers(t, ts, "/costs?from=2026-11-01&to=2026-11-30", cookie)
	if status != http.StatusOK || !strings.Contains(body, "خارجي نوفمبر") ||
		!strings.Contains(body, "900.00") || strings.Contains(body, "طباعة خارجية") {
		t.Fatalf("November costs status = %d; body: %s", status, body)
	}

	for _, path := range []string{
		"/costs?from=2026-13-01&to=2026-12-31",
		"/costs?from=2026-12-31&to=2026-12-01",
		"/costs?from=abc&to=2026-12-31",
	} {
		status, body, _ = getCustomers(t, ts, path, cookie)
		if status != http.StatusUnprocessableEntity || !strings.Contains(body, "تاريخ") {
			t.Fatalf("bad dates %s status = %d, want 422 Arabic; body: %s", path, status, body)
		}
	}
}
