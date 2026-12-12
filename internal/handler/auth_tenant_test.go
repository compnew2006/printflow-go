package handler_test

import (
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/tenant"
)

// tenantEnv is a registry-mode test server: system DB + two provisioned
// tenants ("a" with admin "admin-a", "b" with admin "admin-b") + one
// super-admin, served with the test-only /__test/whoami handler.
type tenantEnv struct {
	sysdb *sql.DB
	dir   string
	reg   *tenant.Registry
	ts    *httptest.Server
}

func newTenantEnv(t *testing.T) *tenantEnv {
	t.Helper()
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dir, "Tenant B", "bb", "default", "admin-b", "pass-b"); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("super-secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sysdb.Exec(
		"INSERT INTO super_admins (public_id, login, password_hash, must_change) VALUES (?, ?, ?, 0)",
		"0123456789abcdef01234567", "superadmin", hash,
	); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	srv := handler.NewWithRegistry(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("/admin/tenants", srv.AdminTenants)
	mux.HandleFunc("/admin/tenants/{slug}/limits", srv.AdminTenantLimits)
	mux.HandleFunc("/admin/tenants/{slug}/suspend", srv.AdminTenantSuspend)
	mux.HandleFunc("/__test/whoami", whoamiHandler(reg))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return &tenantEnv{sysdb: sysdb, dir: dir, reg: reg, ts: ts}
}

// whoamiHandler is a TEST-ONLY handler (the real customers pages belong
// to Task 23): it resolves the tenant DB from the session only via
// TenantDBFromRequest and returns the admin login stored in that DB, so
// the cross-tenant isolation MT3 owns can be proven over HTTP without
// building Task 23's pages.
func whoamiHandler(reg *tenant.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sqldb, err := tenant.TenantDBFromRequest(r, reg)
		if err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var login string
		if err := sqldb.QueryRow(
			"SELECT login FROM users WHERE role = 'admin' ORDER BY id LIMIT 1",
		).Scan(&login); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, login)
	}
}

// postLoginSlug posts credentials with a tenant slug to /login without
// following redirects, fetching the double-submit CSRF cookie and token
// from GET /login first, like a real browser would.
func postLoginSlug(t *testing.T, ts *httptest.Server, slug, login, password string) *http.Response {
	t.Helper()
	cookie, token := getLoginCSRF(t, ts)
	form := url.Values{"slug": {slug}, "login": {login}, "password": {password}, "csrf_token": {token}}
	return postForm(t, ts.URL+"/login", form, []*http.Cookie{cookie})
}

// loginSessionSlug logs in with a tenant slug and returns the
// pf_session cookie.
func loginSessionSlug(t *testing.T, ts *httptest.Server, slug, login, password string) *http.Cookie {
	t.Helper()
	resp := postLoginSlug(t, ts, slug, login, password)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /login slug=%q login=%q status = %d, want 302; body: %s", slug, login, resp.StatusCode, body)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			return c
		}
	}
	t.Fatal("POST /login set no pf_session cookie")
	return nil
}

// getWhoami calls the test-only handler with the session cookie and
// returns its status and body.
func getWhoami(t *testing.T, ts *httptest.Server, sessionCookie *http.Cookie) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/__test/whoami", nil)
	if sessionCookie != nil {
		req.AddCookie(sessionCookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// TestLoginRejectsUnknownSlug is the brief's acceptance test: an
// unknown tenant slug is a 401 with the same generic message as a wrong
// password, and creates no session anywhere.
func TestLoginRejectsUnknownSlug(t *testing.T) {
	env := newTenantEnv(t)

	resp := postLoginSlug(t, env.ts, "no-such-tenant", "admin-a", "pass-a")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login (unknown slug) status = %d, want 401; body: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "اسم المستخدم أو كلمة المرور غير صحيحة") {
		t.Fatalf("POST /login (unknown slug) body %q lacks the generic failure message", body)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" && c.Value != "" {
			t.Fatal("POST /login (unknown slug) set a session cookie on failure")
		}
	}
	// No session row was created in the system DB or either tenant DB.
	var n int
	if err := env.sysdb.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("system sessions after rejected login = %d, want 0", n)
	}
	for _, slug := range []string{"aa", "bb"} {
		tdb, err := env.reg.DB(slug)
		if err != nil {
			t.Fatal(err)
		}
		if err := tdb.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("tenant %q sessions after rejected login = %d, want 0", slug, n)
		}
	}
}

// TestTenantACannotSeeTenantBCustomer is the brief's acceptance test,
// adapted per the controller's scope note: the customers pages do not
// exist until Task 23, so the cross-tenant check runs against the
// minimal test-only /__test/whoami handler, which reads one row (the
// tenant admin login) through TenantDBFromRequest — the layer MT3 owns.
// The exact GET /customers/<B-public-id> test is deferred to Task 23,
// where it must be added against the real page.
func TestTenantACannotSeeTenantBCustomer(t *testing.T) {
	env := newTenantEnv(t)

	// Logged in as A's admin, the handler reads through A's DB only.
	cookieA := loginSessionSlug(t, env.ts, "aa", "admin-a", "pass-a")
	status, body := getWhoami(t, env.ts, cookieA)
	if status != http.StatusOK {
		t.Fatalf("GET /__test/whoami as A status = %d, want 200; body: %s", status, body)
	}
	if body != "admin-a" {
		t.Fatalf("GET /__test/whoami as A body = %q, want %q", body, "admin-a")
	}
	if strings.Contains(body, "admin-b") {
		t.Fatalf("tenant A session read tenant B data: body %q", body)
	}

	// Logged in as B's admin, the same handler reads B's DB.
	cookieB := loginSessionSlug(t, env.ts, "bb", "admin-b", "pass-b")
	status, body = getWhoami(t, env.ts, cookieB)
	if status != http.StatusOK {
		t.Fatalf("GET /__test/whoami as B status = %d, want 200; body: %s", status, body)
	}
	if body != "admin-b" {
		t.Fatalf("GET /__test/whoami as B body = %q, want %q", body, "admin-b")
	}
}

// TestLoginRejectsWrongTenantCredentials: a login that belongs to
// another tenant, or the right login with another tenant's password,
// fails with the generic 401 — credentials are only ever checked in
// the resolved tenant's database.
func TestLoginRejectsWrongTenantCredentials(t *testing.T) {
	env := newTenantEnv(t)

	for _, tc := range []struct{ slug, login, password string }{
		{"aa", "admin-b", "pass-b"},          // B's admin does not exist in A
		{"aa", "admin-a", "pass-b"},          // A's admin, B's password
		{"bb", "admin-a", "pass-a"},          // A's admin does not exist in B
		{"aa", "superadmin", "super-secret"}, // super-admin is not a tenant user
		{"system", "admin-a", "pass-a"},      // tenant admin is not a super-admin
	} {
		resp := postLoginSlug(t, env.ts, tc.slug, tc.login, tc.password)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("POST /login slug=%q login=%q status = %d, want 401; body: %s", tc.slug, tc.login, resp.StatusCode, body)
		}
		if !strings.Contains(string(body), "اسم المستخدم أو كلمة المرور غير صحيحة") {
			t.Errorf("POST /login slug=%q login=%q body lacks the generic failure message", tc.slug, tc.login)
		}
	}
}

// TestSuperAdminLoginGetsSystemDBOnly: the super-admin logs in with the
// reserved slug "system" against the system DB only, the session row
// carries tenant_slug "system", and that session can never obtain a
// tenant DB handle.
func TestSuperAdminLoginGetsSystemDBOnly(t *testing.T) {
	env := newTenantEnv(t)

	cookie := loginSessionSlug(t, env.ts, "system", "superadmin", "super-secret")

	// The session row lives in the system DB with tenant_slug "system".
	var slug string
	if err := env.sysdb.QueryRow(
		"SELECT tenant_slug FROM sessions WHERE user_id = (SELECT id FROM super_admins WHERE login = 'superadmin')",
	).Scan(&slug); err != nil {
		t.Fatal(err)
	}
	if slug != "system" {
		t.Fatalf("super-admin session tenant_slug = %q, want %q", slug, "system")
	}
	// No session row was created in either tenant DB.
	var n int
	for _, s := range []string{"aa", "bb"} {
		tdb, err := env.reg.DB(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := tdb.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("tenant %q has %d sessions after a super-admin login, want 0", s, n)
		}
	}

	// The super-admin session cannot obtain a tenant DB handle: the
	// test-only handler (TenantDBFromRequest) refuses it.
	status, body := getWhoami(t, env.ts, cookie)
	if status != http.StatusForbidden {
		t.Fatalf("GET /__test/whoami as super-admin status = %d, want 403; body: %s", status, body)
	}
	if strings.Contains(body, "admin-a") || strings.Contains(body, "admin-b") {
		t.Fatalf("super-admin session read tenant data: body %q", body)
	}

	// Direct check: TenantDBFromRequest on the super-admin cookie errors.
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	if _, err := tenant.TenantDBFromRequest(req, env.reg); err == nil {
		t.Fatal("TenantDBFromRequest(super-admin session) succeeded, want error")
	}

	// The super-admin session still grants access to the protected home
	// page (resolved through the system DB).
	homeReq, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/", nil)
	homeReq.AddCookie(cookie)
	homeResp, err := http.DefaultClient.Do(homeReq)
	if err != nil {
		t.Fatal(err)
	}
	homeResp.Body.Close()
	if homeResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / as super-admin status = %d, want 200", homeResp.StatusCode)
	}
}

// TestLoginSessionStoresTenantSlug: a tenant login stores the slug on
// the session row, so later handlers can resolve the DB from the
// session only.
func TestLoginSessionStoresTenantSlug(t *testing.T) {
	env := newTenantEnv(t)

	loginSessionSlug(t, env.ts, "bb", "admin-b", "pass-b")
	tdb, err := env.reg.DB("bb")
	if err != nil {
		t.Fatal(err)
	}
	var slug string
	if err := tdb.QueryRow("SELECT tenant_slug FROM sessions").Scan(&slug); err != nil {
		t.Fatal(err)
	}
	if slug != "bb" {
		t.Fatalf("tenant session tenant_slug = %q, want %q", slug, "bb")
	}
}

// TestPreMigrationSessionRedirectsToLogin (MT3 fix round 1, finding
// 1): a pre-migration session (empty tenant_slug) on the protected home
// page redirects to /login instead of returning 500.
func TestPreMigrationSessionRedirectsToLogin(t *testing.T) {
	env := newTenantEnv(t)

	tdb, err := db.Open(env.dir + "/tenants/aa/app.db")
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close()
	var adminID int64
	if err := tdb.QueryRow("SELECT id FROM users WHERE login = 'admin-a'").Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	token, err := auth.CreateSession(tdb, adminID, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("GET / with pre-migration session status = %d, want 302", resp.StatusCode)
	}
	loc, err := resp.Location()
	if err != nil {
		t.Fatal(err)
	}
	if loc.Path != "/login" {
		t.Fatalf("GET / with pre-migration session redirects to %q, want /login", loc.Path)
	}
}

// TestLoginRefusesDeactivatedTenant (MT3 fix round 1, finding 3): a
// tenant deactivated after its handle was cached (by an earlier
// successful login) can no longer log in fresh — the login fails with
// the generic 401.
func TestLoginRefusesDeactivatedTenant(t *testing.T) {
	env := newTenantEnv(t)

	// First login succeeds and caches the tenant's DB handle.
	loginSessionSlug(t, env.ts, "aa", "admin-a", "pass-a")
	if _, err := env.sysdb.Exec("UPDATE tenants SET status = 'inactive' WHERE slug = 'aa'"); err != nil {
		t.Fatal(err)
	}
	resp := postLoginSlug(t, env.ts, "aa", "admin-a", "pass-a")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login (deactivated tenant) status = %d, want 401; body: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "اسم المستخدم أو كلمة المرور غير صحيحة") {
		t.Fatalf("POST /login (deactivated tenant) body lacks the generic failure message: %s", body)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" && c.Value != "" {
			t.Fatal("POST /login (deactivated tenant) set a session cookie on failure")
		}
	}
}

// TestLoginFormHasSlugField: the login form renders the tenant slug
// field MT3 adds.
func TestLoginFormHasSlugField(t *testing.T) {
	env := newTenantEnv(t)

	resp, err := http.DefaultClient.Get(env.ts.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `name="slug"`) {
		t.Fatalf("login form has no slug field; body: %s", body)
	}
}
