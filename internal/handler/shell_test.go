package handler_test

// App shell (owner priority 2026-12-14): every authenticated page
// carries the same side menu + top bar + back/breadcrumb, rendered
// from the shared layout partials and applied at the auth choke
// point (RequireAuth / requireSuperAdmin). The menu is grouped,
// permission-filtered and simple-mode aware; the super-admin sees
// the platform menu only, never dead tenant links.

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// newShellServer wires the representative authenticated pages the
// way cmd/server/main.go does (legacy single-DB mode).
func newShellServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	srv.UploadsDir = t.TempDir() // catalog page needs it in legacy mode
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("/change-password", srv.ChangePassword)
	mux.HandleFunc("GET /customers", srv.CustomersList)
	mux.HandleFunc("GET /suppliers", srv.SuppliersList)
	mux.HandleFunc("GET /expenses", srv.ExpensesList)
	mux.HandleFunc("GET /treasury", srv.TreasuryList)
	mux.HandleFunc("GET /employees", srv.EmployeesList)
	mux.HandleFunc("GET /counters", srv.CountersList)
	mux.HandleFunc("GET /quotations", srv.QuotationsList)
	mux.HandleFunc("GET /reports", srv.ReportsPage)
	mux.HandleFunc("GET /reports/vat", srv.VATReportPage)
	mux.HandleFunc("GET /activity", srv.ActivityPage)
	mux.HandleFunc("GET /users", srv.UsersList)
	mux.HandleFunc("GET /assets", srv.AssetsList)
	mux.HandleFunc("GET /costs", srv.CostsList)
	mux.HandleFunc("GET /catalog/papers", srv.CatalogPapersPage)
	mux.HandleFunc("GET /sheet-cut-calculator", srv.SheetCutCalculatorPage)
	mux.HandleFunc("GET /pos", srv.POSPage)
	mux.HandleFunc("GET /work-orders", srv.TrackingList)
	mux.HandleFunc("GET /work-orders/new", srv.WorkOrderNew)
	mux.HandleFunc("GET /follow-ups", srv.FollowUpsPage)
	mux.HandleFunc("GET /purchase-orders", srv.PurchaseOrdersList)
	mux.HandleFunc("GET /storefront-requests", srv.StorefrontInbox)
	mux.HandleFunc("GET /obligations", srv.ObligationsPage)
	mux.HandleFunc("GET /installation-calendar", srv.InstallationCalendarPage)
	mux.HandleFunc("GET /scan", srv.ScanPage)
	mux.HandleFunc("POST /preferences", srv.PreferencesUpdate)
	mux.HandleFunc("GET /search", srv.GlobalSearch)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

var shellPages = []string{
	"/", "/customers", "/suppliers", "/expenses", "/treasury",
	"/employees", "/counters", "/quotations", "/reports",
	"/reports/vat", "/activity", "/users", "/assets", "/costs",
	"/catalog/papers", "/sheet-cut-calculator", "/pos",
	"/work-orders", "/work-orders/new", "/follow-ups",
	"/purchase-orders", "/storefront-requests", "/obligations",
	"/installation-calendar", "/scan",
}

func TestShellOnEveryAuthenticatedPage(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newShellServer(t, sqldb)
	cookie := loginSession(t, ts)
	for _, path := range shellPages {
		status, body, _ := getCustomers(t, ts, path, cookie)
		if status != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", path, status)
			continue
		}
		for _, want := range []string{
			`class="app-shell theme-`, `class="shell-side"`,
			`class="shell-topbar"`, `aria-label="أقسام النظام"`,
			`href="/customers"`, `href="/pos"`, `href="/treasury"`,
			"تسجيل الخروج", "أهلاً Admin",
			// Group headings.
			"مبيعات", "إنتاج", "مخزون", "مالية", "إدارة",
			// Top-bar prefs toggles + customer search.
			`name="simple_mode"`, `name="hide_amounts"`,
			`action="/search"`, `name="q"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s shell missing %q", path, want)
			}
		}
		if path == "/" {
			if strings.Contains(body, `class="shell-back"`) {
				t.Errorf("dashboard must not carry a back link")
			}
		} else if !strings.Contains(body, `class="shell-back"`) {
			t.Errorf("GET %s missing back/breadcrumb bar", path)
		}
		// Exactly one shell, never doubled.
		if n := strings.Count(body, `class="app-shell theme-`); n != 1 {
			t.Errorf("GET %s has %d shells, want 1", path, n)
		}
	}
}

func TestShellActiveStateAndBackParent(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newShellServer(t, sqldb)
	cookie := loginSession(t, ts)

	_, body, _ := getCustomers(t, ts, "/customers", cookie)
	if !strings.Contains(body, `href="/customers" aria-current="page"`) {
		t.Errorf("customers nav item not marked active")
	}
	if !strings.Contains(body, `class="shell-back" href="/"`) {
		t.Errorf("section page back link must point at the dashboard")
	}

	// Inner page: back goes to the parent section, history-free.
	_, body, _ = getCustomers(t, ts, "/reports/vat", cookie)
	if !strings.Contains(body, `class="shell-back" href="/reports"`) {
		t.Errorf("VAT report back link must point at /reports")
	}
	if !strings.Contains(body, `href="/reports/vat" aria-current="page"`) {
		t.Errorf("VAT nav item not marked active")
	}
}

func TestShellPermissionFilteredForEmployee(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "emp00000000000000000001", "emp", "employee")
	ts := newShellServer(t, sqldb)
	cookie := loginAs(t, ts, "emp")

	status, body, _ := getCustomers(t, ts, "/customers", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /customers as employee = %d", status)
	}
	// Employee holds no treasury/users/reports/activity/assets/
	// inventory/purchase-orders/followups view keys: those menu
	// items must be absent (the routes 403, so links would be dead).
	for _, dead := range []string{
		`class="shell-nav-link" href="/treasury"`,
		`class="shell-nav-link" href="/users"`,
		`class="shell-nav-link" href="/reports"`,
		`class="shell-nav-link" href="/activity"`,
		`class="shell-nav-link" href="/assets"`,
		`class="shell-nav-link" href="/catalog/papers"`,
		`class="shell-nav-link" href="/purchase-orders"`,
		`class="shell-nav-link" href="/follow-ups"`,
		`class="shell-nav-link" href="/employees"`,
	} {
		if strings.Contains(body, dead) {
			t.Errorf("employee shell shows forbidden item %s", dead)
		}
	}
	for _, want := range []string{
		`href="/customers" aria-current="page"`, // active on this page
		`class="shell-nav-link" href="/pos"`,
		`class="shell-nav-link" href="/quotations"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("employee shell missing allowed item %s", want)
		}
	}
}

func TestShellSuperAdminPlatformMenuOnly(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)

	for _, path := range []string{"/", "/admin/tenants"} {
		status, body, _ := getCustomers(t, env.ts, path, cookie)
		if status != http.StatusOK {
			t.Fatalf("GET %s as super-admin = %d", path, status)
		}
		if !strings.Contains(body, `class="app-shell theme-`) ||
			!strings.Contains(body, `href="/admin/tenants"`) {
			t.Errorf("GET %s super-admin shell missing platform menu", path)
		}
		for _, dead := range []string{
			`class="shell-nav-link" href="/customers"`,
			`class="shell-nav-link" href="/pos"`,
			`class="shell-nav-link" href="/treasury"`,
			`class="shell-nav-link" href="/work-orders"`,
			`name="simple_mode"`, `name="hide_amounts"`,
		} {
			if strings.Contains(body, dead) {
				t.Errorf("GET %s super-admin shell shows tenant item %s", path, dead)
			}
		}
		if path == "/admin/tenants" {
			// The shell provides the top bar + back bar; the page
			// template must not carry its old copies (exactly one
			// logout form and one top bar).
			if n := strings.Count(body, `action="/logout"`); n != 1 {
				t.Errorf("GET %s has %d logout forms, want 1", path, n)
			}
			if n := strings.Count(body, `class="shell-topbar"`); n != 1 {
				t.Errorf("GET %s has %d shell top bars, want 1", path, n)
			}
			for _, dead := range []string{`class="topbar"`, `class="back-row"`} {
				if strings.Contains(body, dead) {
					t.Errorf("GET %s still carries legacy %s", path, dead)
				}
			}
		}
	}
	// Tenant name in the top bar for a tenant session. The
	// provisioned owner starts must_change=1; clear it so Home
	// renders instead of redirecting to /change-password.
	tdb, err := env.reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tdb.Exec("UPDATE users SET must_change = 0"); err != nil {
		t.Fatal(err)
	}
	tenantCookie := loginSessionSlug(t, env.ts, "aa", "admin-a", "pass-a")
	_, body, _ := getCustomers(t, env.ts, "/", tenantCookie)
	if !strings.Contains(body, "Tenant A") {
		t.Errorf("tenant top bar missing org name Tenant A")
	}
}

func TestShellAbsentOnPublicAndPrintSurfaces(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newShellServer(t, sqldb)
	// Login page (anonymous): no shell.
	_, body, _ := getCustomers(t, ts, "/login", nil)
	if strings.Contains(body, `class="app-shell theme-`) {
		t.Errorf("login page carries the app shell")
	}
	// Change-password (authenticated): no shell — nav links would
	// all bounce back here for a must-change user.
	cookie := loginSession(t, ts)
	_, body, _ = getCustomers(t, ts, "/change-password", cookie)
	if strings.Contains(body, `class="app-shell theme-`) {
		t.Errorf("change-password page carries the app shell")
	}
}

func TestShellPreferencesReturnToCurrentPage(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newShellServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body, _ := getCustomers(t, ts, "/customers", cookie)
	csrf := extractCSRFToken(t, body)
	status, _, loc := postCustomerForm(t, ts, "/preferences", url.Values{
		"csrf_token": {csrf}, "simple_mode": {"1"}, "next": {"/customers"},
	}, cookie)
	if status != http.StatusSeeOther || loc != "/customers" {
		t.Fatalf("POST /preferences next=/customers = %d -> %q, want 303 /customers", status, loc)
	}
	// Simple mode now hides advanced shell items too.
	_, body, _ = getCustomers(t, ts, "/customers", cookie)
	if strings.Contains(body, `class="shell-nav-link" href="/treasury"`) {
		t.Errorf("simple mode still shows treasury in shell nav")
	}
	// An off-site next is refused (open-redirect guard). Browsers
	// strip tabs/newlines from URLs, so "/\t/evil.com" would
	// collapse to the protocol-relative "//evil.com" — any
	// tab/control/space in next is refused, not just "//".
	for _, evil := range []string{
		"https://evil.example/",
		"//evil.com",
		"/\t/evil.com",
		"/ /evil.com",
		"/\x01/evil.com",
		"/\\evil.com",
	} {
		_, body, _ = getCustomers(t, ts, "/customers", cookie)
		csrf = extractCSRFToken(t, body)
		status, _, loc = postCustomerForm(t, ts, "/preferences", url.Values{
			"csrf_token": {csrf}, "next": {evil},
		}, cookie)
		if status != http.StatusSeeOther || loc != "/" {
			t.Fatalf("POST /preferences evil next %q = %d -> %q, want 303 /", evil, status, loc)
		}
	}
}

func TestShellV2LauncherSearchTheme(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newShellServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body, _ := getCustomers(t, ts, "/customers", cookie)
	for _, want := range []string{"مشغل التطبيقات", "shell-apps-grid", "shell-subbar", "الإشعارات", "shell-user-menu", `name="theme"`} {
		if !strings.Contains(body, want) {
			t.Errorf("shell v2 missing %q", want)
		}
	}
	csrf := extractCSRFToken(t, body)
	postCustomerForm(t, ts, "/preferences", url.Values{"csrf_token": {csrf}, "theme": {"dark"}, "next": {"/customers"}}, cookie)
	_, body, _ = getCustomers(t, ts, "/customers", cookie)
	if !strings.Contains(body, "theme-dark") {
		t.Errorf("dark theme not persisted")
	}
	_, body, _ = getCustomers(t, ts, "/search?q="+url.QueryEscape("العملاء"), cookie)
	if !strings.Contains(body, "الشاشات") {
		t.Errorf("global search missing screens: %s", body)
	}
}
