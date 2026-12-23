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

func newActivityServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /activity", srv.ActivityPage)
	mux.HandleFunc("GET /treasury", srv.TreasuryList)
	mux.HandleFunc("POST /treasury/wallets", srv.TreasuryWalletCreate)
	mux.HandleFunc("GET /expenses", srv.ExpensesList)
	mux.HandleFunc("POST /expenses", srv.ExpenseCreate)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func seedActivityRows(t *testing.T, sqldb *sql.DB) {
	t.Helper()
	stmts := []string{
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000001', 1, 'invoice.finalise', 'invoice', 'invAAA', 1, '2026-12-01T10:00:00.000Z')`,
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000002', 1, 'expense.create', 'expense', 'expBBB', 1, '2026-12-05T10:00:00.000Z')`,
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000003', 1, 'invoice.customer', 'invoice', 'invCCC', 1, '2026-12-06T10:00:00.000Z')`,
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

func TestActivityAnonymousAndWorkshopGate(t *testing.T) {
	sqldb := openTestDB(t)
	seedActivityRows(t, sqldb)
	seedRoleUser(t, sqldb, "0123456789abcdef01234551", "ws-act", "workshop")
	seedRoleUser(t, sqldb, "0123456789abcdef01234552", "mgr-act", "management")
	ts := newActivityServer(t, sqldb)

	status, _, location := getCustomers(t, ts, "/activity", nil)
	if status != http.StatusFound || location != "/login" {
		t.Fatalf("anon = %d -> %q, want 302 /login", status, location)
	}

	ws := loginAs(t, ts, "ws-act")
	status, body, _ := getCustomers(t, ts, "/activity", ws)
	if status != http.StatusForbidden {
		t.Fatalf("workshop = %d, want 403; body: %s", status, body)
	}
	if strings.Contains(body, "invAAA") || strings.Contains(body, "expBBB") {
		t.Fatalf("workshop 403 leaks activity rows: %s", body)
	}

	mgr := loginAs(t, ts, "mgr-act")
	status, body, _ = getCustomers(t, ts, "/activity", mgr)
	if status != http.StatusOK {
		t.Fatalf("management = %d; body: %s", status, body)
	}
	for _, want := range []string{"invAAA", "expBBB", "invCCC", "invoice.finalise", "expense.create", "عدّل عميل فاتورة"} {
		if !strings.Contains(body, want) {
			t.Fatalf("activity page missing %q; body: %s", want, body)
		}
	}
	// The shell live/validate clients are external same-origin scripts
	// (CSP-safe); strip them so the ban still catches inline/other scripts.
	body = strings.ReplaceAll(body, `<script src="/static/live.js" defer></script>`, "")
	body = strings.ReplaceAll(body, `<script src="/static/validate.js" defer></script>`, "")
	for _, banned := range []string{"<style", "style=", "<script"} {
		if strings.Contains(body, banned) {
			t.Fatalf("activity page contains %q (CSP); body: %s", banned, body)
		}
	}
}

// Filters actually filter server-side and are preserved in the form.
func TestActivityHandlerFiltersPreserved(t *testing.T) {
	sqldb := openTestDB(t)
	seedActivityRows(t, sqldb)
	seedRoleUser(t, sqldb, "0123456789abcdef01234552", "mgr-act", "management")
	ts := newActivityServer(t, sqldb)
	mgr := loginAs(t, ts, "mgr-act")

	status, body, _ := getCustomers(t, ts,
		"/activity?action=expense.create&table=expense&q=expBBB&from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("filtered = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "expBBB") || strings.Contains(body, "invAAA") {
		t.Fatalf("filter did not narrow rows; body: %s", body)
	}
	for _, want := range []string{
		`name="from" value="2026-12-01"`, `name="to" value="2026-12-31"`,
		`name="q" value="expBBB"`, `value="expense.create" selected`,
		`value="expense" selected`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("filter form missing %q; body: %s", want, body)
		}
	}

	// Bad date / bad user: 422, form echoed, no silent wrong period.
	for _, path := range []string{
		"/activity?from=banana", "/activity?from=2026-12-31&to=2026-12-01",
		"/activity?user=abc", "/activity?user=-1",
	} {
		status, body, _ = getCustomers(t, ts, path, mgr)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("%s = %d, want 422; body: %s", path, status, body)
		}
	}
}

// Creating a wallet and an expense writes activity rows visible in the
// list (and login itself is logged, without any secret).
func TestActivityWiringWalletExpenseLogin(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234552", "mgr-act", "management")
	ts := newActivityServer(t, sqldb)
	mgr := loginAs(t, ts, "mgr-act")

	var logins int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM activity_log WHERE action = 'auth.login'`).Scan(&logins); err != nil || logins != 1 {
		t.Fatalf("auth.login rows = %d err=%v, want 1", logins, err)
	}

	_, body, _ := getCustomers(t, ts, "/treasury", mgr)
	csrf := extractCSRFToken(t, body)
	status, body, _ := postCustomerForm(t, ts, "/treasury/wallets", url.Values{
		"csrf_token": {csrf}, "name": {"خزنة النشاط"}, "kind": {"cash"},
		"opening_balance": {"100"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("create wallet = %d; body: %s", status, body)
	}

	var walletPublicID string
	if err := sqldb.QueryRow(
		`SELECT public_id FROM wallets WHERE name = 'خزنة النشاط'`).Scan(&walletPublicID); err != nil {
		t.Fatal(err)
	}
	_, body, _ = getCustomers(t, ts, "/expenses", mgr)
	csrf = extractCSRFToken(t, body)
	status, body, _ = postCustomerForm(t, ts, "/expenses", url.Values{
		"csrf_token": {csrf}, "label": {"حبر"}, "amount": {"40"}, "wallet": {walletPublicID},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("create expense = %d; body: %s", status, body)
	}

	for action, entity := range map[string]string{
		"wallet.create": "wallet", "expense.create": "expense",
	} {
		var n int
		if err := sqldb.QueryRow(
			`SELECT COUNT(*) FROM activity_log WHERE action = ? AND entity = ?`,
			action, entity).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s rows = %d err=%v, want 1", action, n, err)
		}
		status, body, _ = getCustomers(t, ts, "/activity?action="+action, mgr)
		if status != http.StatusOK || !strings.Contains(body, action) {
			t.Fatalf("GET /activity?action=%s = %d; body: %s", action, status, body)
		}
	}
	// The password never lands in the log.
	var leaked int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM activity_log WHERE action LIKE ? OR entity_public_id LIKE ?`,
		"%"+testPassword+"%", "%"+testPassword+"%").Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("secret in activity_log: %d err=%v", leaked, err)
	}
}
