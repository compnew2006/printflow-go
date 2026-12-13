package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/handler"
)

// EgyPrint item 6 handler tests: dashboard simple-mode tile hiding +
// hide-amounts masking + setup checklist + obligation reminders,
// installation calendar page, obligations page (create/pay).

func newSimpleServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("POST /preferences", srv.PreferencesUpdate)
	mux.HandleFunc("GET /installation-calendar", srv.InstallationCalendarPage)
	mux.HandleFunc("POST /installation-calendar/{publicID}", srv.InstallationDateSet)
	mux.HandleFunc("GET /obligations", srv.ObligationsPage)
	mux.HandleFunc("POST /obligations", srv.ObligationCreate)
	mux.HandleFunc("POST /obligations/{publicID}/pay", srv.ObligationPay)
	mux.HandleFunc("POST /obligations/{publicID}/delete", srv.ObligationDelete)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func TestSimpleModeHideAmountsAndChecklistOnDashboard(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newSimpleServer(t, sqldb)
	cookie := loginSession(t, ts)

	_, body, _ := getCustomers(t, ts, "/", cookie)
	for _, want := range []string{"الخزينة", "قائمة تجهيز المطبعة", "الوضع البسيط", "إخفاء المبالغ", "تقويم التركيب", "الالتزامات المتكررة"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard missing %q", want)
		}
	}
	csrf := extractCSRFToken(t, body)
	status, _, loc := postCustomerForm(t, ts, "/preferences", url.Values{
		"csrf_token": {csrf}, "simple_mode": {"1"}, "hide_amounts": {"1"},
	}, cookie)
	if status != http.StatusSeeOther || loc != "/" {
		t.Fatalf("POST /preferences = %d -> %q, want 303 /", status, loc)
	}
	_, body, _ = getCustomers(t, ts, "/", cookie)
	// Advanced accounting tiles hidden in simple mode; core stays.
	for _, hidden := range []string{`class="tile" href="/treasury"`, `class="tile" href="/reports"`, `class="tile" href="/expenses"`, `class="tile" href="/assets"`} {
		if strings.Contains(body, hidden) {
			t.Fatalf("simple mode still shows %s", hidden)
		}
	}
	for _, shown := range []string{`href="/pos"`, `href="/customers"`, `href="/installation-calendar"`, `href="/obligations"`} {
		if !strings.Contains(body, shown) {
			t.Fatalf("simple mode hides core %s", shown)
		}
	}
	// Money KPIs masked.
	if !strings.Contains(body, "•••") {
		t.Fatalf("hide-amounts did not mask KPI money: %s", body)
	}
}

func TestObligationsPageCreatePayAndReminder(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newSimpleServer(t, sqldb)
	cookie := loginSession(t, ts)

	_, body, _ := getCustomers(t, ts, "/obligations", cookie)
	csrf := extractCSRFToken(t, body)
	due := time.Now().AddDate(0, 0, 2).Format("2006-01-02")
	status, _, _ := postCustomerForm(t, ts, "/obligations", url.Values{
		"csrf_token": {csrf}, "label": {"إيجار المحل"}, "amount": {"5000"},
		"period": {"monthly"}, "next_due": {due}, "remind_days": {"7"},
	}, cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("create obligation = %d", status)
	}
	_, body, _ = getCustomers(t, ts, "/obligations", cookie)
	for _, want := range []string{"إيجار المحل", "5000.00", due, "قرب يستحق"} {
		if !strings.Contains(body, want) {
			t.Fatalf("obligations page missing %q: %s", want, body)
		}
	}
	// Dashboard reminder surfaces it.
	_, body, _ = getCustomers(t, ts, "/", cookie)
	if !strings.Contains(body, "التزامات قربت تستحق") {
		t.Fatalf("dashboard missing obligation reminder: %s", body)
	}
	// Pay advances and records expense.
	var pub string
	if err := sqldb.QueryRow(`SELECT public_id FROM recurring_obligations`).Scan(&pub); err != nil {
		t.Fatal(err)
	}
	_, body, _ = getCustomers(t, ts, "/obligations", cookie)
	if !strings.Contains(body, `name="expected_due" value="`+due+`"`) {
		t.Fatalf("pay form missing expected_due guard for %s: %s", due, body)
	}
	csrf = extractCSRFToken(t, body)
	status, _, _ = postCustomerForm(t, ts, "/obligations/"+pub+"/pay",
		url.Values{"csrf_token": {csrf}, "expected_due": {due}}, cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("pay = %d", status)
	}
	var expenses int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM expenses WHERE amount = 500000`).Scan(&expenses); err != nil || expenses != 1 {
		t.Fatalf("expense rows = %d, %v; want 1", expenses, err)
	}
	// Double-click / replay of the same period: 422, no second expense.
	_, body, _ = getCustomers(t, ts, "/obligations", cookie)
	csrf = extractCSRFToken(t, body)
	status, body, _ = postCustomerForm(t, ts, "/obligations/"+pub+"/pay",
		url.Values{"csrf_token": {csrf}, "expected_due": {due}}, cookie)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "اتدفع خلاص") {
		t.Fatalf("replay pay = %d, want 422 already-paid: %s", status, body)
	}
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM expenses WHERE amount = 500000`).Scan(&expenses); err != nil || expenses != 1 {
		t.Fatalf("expense rows after replay = %d, %v; want 1", expenses, err)
	}
}

func TestInstallationCalendarPage(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newSimpleServer(t, sqldb)
	cookie := loginSession(t, ts)
	if _, err := sqldb.Exec(`INSERT INTO customers (public_id, name) VALUES ('c-inst','كافيه')`); err != nil {
		t.Fatal(err)
	}
	var custID int64
	_ = sqldb.QueryRow(`SELECT id FROM customers WHERE public_id='c-inst'`).Scan(&custID)
	if _, err := sqldb.Exec(`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id) VALUES ('i-inst','INV-9',?,'finalised',1,1)`, custID); err != nil {
		t.Fatal(err)
	}
	var invID int64
	_ = sqldb.QueryRow(`SELECT id FROM invoices WHERE public_id='i-inst'`).Scan(&invID)
	if _, err := sqldb.Exec(`INSERT INTO orders (public_id, invoice_id, stage_id, branch_id) VALUES ('o-inst',?,1,1)`, invID); err != nil {
		t.Fatal(err)
	}
	month := time.Now().Format("2006-01")
	date := month + "-20"
	_, body, _ := getCustomers(t, ts, "/installation-calendar?month="+month, cookie)
	if !strings.Contains(body, "تقويم التركيب") || !strings.Contains(body, "كافيه") {
		t.Fatalf("calendar missing unscheduled order: %s", body)
	}
	csrf := extractCSRFToken(t, body)
	status, _, _ := postCustomerForm(t, ts, "/installation-calendar/o-inst",
		url.Values{"csrf_token": {csrf}, "installation_date": {date}, "month": {month}}, cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("set date = %d", status)
	}
	_, body, _ = getCustomers(t, ts, "/installation-calendar?month="+month, cookie)
	if !strings.Contains(body, date) {
		t.Fatalf("calendar missing scheduled date %s: %s", date, body)
	}
}

// Review blocker (PR #142): the setup checklist and the obligations
// banner are permission-gated. A workshop user (no expenses.view, no
// customers/treasury/users/…) sees neither the banner nor checklist
// steps linking to screens they cannot open.
func TestDashboardChecklistAndBannerPermissionGated(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newSimpleServer(t, sqldb)
	due := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	if _, err := sqldb.Exec(`INSERT INTO recurring_obligations (public_id,label,amount,period,next_due,remind_days,branch_id,created_by) VALUES ('ob-ws','إيجار',500000,'monthly',?,7,1,1)`, due); err != nil {
		t.Fatal(err)
	}
	seedRoleUser(t, sqldb, "0123456789abcdef01234591", "ws-simple", "workshop")
	cookie := loginAs(t, ts, "ws-simple")
	_, body, _ := getCustomers(t, ts, "/", cookie)
	for _, banned := range []string{"التزامات قربت تستحق", "قائمة تجهيز المطبعة", "ضيف محفظة خزينة", "ضيف مستخدم تاني معاك", "سجّل التزام متكرر", "ضيف أول عميل"} {
		if strings.Contains(body, banned) {
			t.Fatalf("workshop dashboard leaks %q", banned)
		}
	}
}

// The banner is expenses.view + branch-scoped: an employee in
// branch 1 is not reminded about branch 2's obligation, and is
// reminded about branch 1's.
func TestDashboardBannerBranchScopedForExpensesViewer(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newSimpleServer(t, sqldb)
	if _, err := sqldb.Exec(`INSERT INTO branches (id, public_id, name) VALUES (2,'branch2x','فرع تاني')`); err != nil {
		t.Fatal(err)
	}
	due := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	if _, err := sqldb.Exec(`INSERT INTO recurring_obligations (public_id,label,amount,period,next_due,remind_days,branch_id,created_by) VALUES ('ob-b2','إيجار فرع تاني',500000,'monthly',?,7,2,1)`, due); err != nil {
		t.Fatal(err)
	}
	seedRoleUser(t, sqldb, "0123456789abcdef01234592", "emp-simple", "employee")
	cookie := loginAs(t, ts, "emp-simple")
	_, body, _ := getCustomers(t, ts, "/", cookie)
	if strings.Contains(body, "التزامات قربت تستحق") {
		t.Fatalf("branch-1 employee reminded about branch-2 obligation: %s", body)
	}
	if _, err := sqldb.Exec(`INSERT INTO recurring_obligations (public_id,label,amount,period,next_due,remind_days,branch_id,created_by) VALUES ('ob-b1','إيجار',500000,'monthly',?,7,1,1)`, due); err != nil {
		t.Fatal(err)
	}
	_, body, _ = getCustomers(t, ts, "/", cookie)
	if !strings.Contains(body, "التزامات قربت تستحق: 1") {
		t.Fatalf("branch-1 employee missing own-branch banner (count 1): %s", body)
	}
}

// Simple mode suppresses advanced links everywhere on the dashboard,
// including the checklist (treasury/users steps), not just the tiles.
func TestSimpleModeSuppressesAdvancedChecklistLinks(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newSimpleServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body, _ := getCustomers(t, ts, "/", cookie)
	csrf := extractCSRFToken(t, body)
	status, _, _ := postCustomerForm(t, ts, "/preferences", url.Values{
		"csrf_token": {csrf}, "simple_mode": {"1"},
	}, cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("POST /preferences = %d", status)
	}
	_, body, _ = getCustomers(t, ts, "/", cookie)
	for _, banned := range []string{`href="/treasury"`, `href="/users"`, "ضيف محفظة خزينة", "ضيف مستخدم تاني معاك"} {
		if strings.Contains(body, banned) {
			t.Fatalf("simple mode still shows advanced link/step %q", banned)
		}
	}
	if !strings.Contains(body, "قائمة تجهيز المطبعة") {
		t.Fatalf("simple mode dropped the whole checklist: %s", body)
	}
}

// A view-only user (expenses.view without expenses.create) must not
// be shown add/pay/delete controls the server would refuse
// (Instinct #142 note); a creator still sees them.
func TestObligationsButtonsHiddenWithoutCreate(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234561", "viewer", "employee")
	var viewerID int64
	if err := sqldb.QueryRow(`SELECT id FROM users WHERE login = 'viewer'`).Scan(&viewerID); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		"INSERT INTO permissions (user_id, screen, operation, allowed) VALUES (?, 'expenses', 'create', 0)",
		viewerID); err != nil {
		t.Fatal(err)
	}
	ts := newSimpleServer(t, sqldb)
	admin := loginSession(t, ts)
	_, body, _ := getCustomers(t, ts, "/obligations", admin)
	csrf := extractCSRFToken(t, body)
	due := time.Now().AddDate(0, 0, 2).Format("2006-01-02")
	if status, _, _ := postCustomerForm(t, ts, "/obligations", url.Values{
		"csrf_token": {csrf}, "label": {"إيجار"}, "amount": {"100"},
		"period": {"monthly"}, "next_due": {due}, "remind_days": {"7"},
	}, admin); status != http.StatusSeeOther {
		t.Fatalf("admin create obligation = %d", status)
	}
	_, body, _ = getCustomers(t, ts, "/obligations", admin)
	for _, want := range []string{"ضيف الالتزام", ">ادفع<", ">احذف<"} {
		if !strings.Contains(body, want) {
			t.Fatalf("creator obligations page missing %q", want)
		}
	}
	viewer := loginAs(t, ts, "viewer")
	status, body, _ := getCustomers(t, ts, "/obligations", viewer)
	if status != http.StatusOK || !strings.Contains(body, "إيجار") {
		t.Fatalf("viewer obligations = %d, want 200 with the row: %s", status, body)
	}
	for _, hidden := range []string{"ضيف الالتزام", ">ادفع<", ">احذف<", `action="/obligations"`} {
		if strings.Contains(body, hidden) {
			t.Fatalf("view-only obligations page still shows %q", hidden)
		}
	}
}
