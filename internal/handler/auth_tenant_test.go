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
	srv   *handler.Server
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
	mux.HandleFunc("/change-password", srv.ChangePassword)
	mux.HandleFunc("/__test/whoami", whoamiHandler(reg))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return &tenantEnv{sysdb: sysdb, dir: dir, reg: reg, ts: ts, srv: srv}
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
			"SELECT login FROM users WHERE role = 'owner' ORDER BY id LIMIT 1",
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

// TestPreMigrationSessionLandsOnPublicPage (MT3 fix round 1, finding
// 1): a pre-migration session (empty tenant_slug) on the home page
// resolves to no user and gets the public landing page instead of
// returning 500 or leaking a dashboard.
func TestPreMigrationSessionLandsOnPublicPage(t *testing.T) {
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
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / with pre-migration session status = %d, want 200 landing", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "landing-page") || strings.Contains(string(body), "لوحة التحكم") {
		t.Fatalf("GET / with pre-migration session is not the landing page:\n%s", body)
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

// getHome calls GET / with the session cookie without following
// redirects and returns its status and Location header.
func getHome(t *testing.T, ts *httptest.Server, sessionCookie *http.Cookie) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	if sessionCookie != nil {
		req.AddCookie(sessionCookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location")
}

// getHomeBody is getHome plus the body, for assertions that must
// prove a revoked session sees the public landing page and not the
// dashboard (both are 200 at / now).
func getHomeBody(t *testing.T, ts *httptest.Server, sessionCookie *http.Cookie) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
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

// getChangePassword calls GET /change-password with the session cookie
// without following redirects and returns its status and body.
func getChangePassword(t *testing.T, ts *httptest.Server, sessionCookie *http.Cookie) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/change-password", nil)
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

// getChangePasswordCSRF fetches GET /change-password and returns the
// per-session CSRF token rendered into the form.
func getChangePasswordCSRF(t *testing.T, ts *httptest.Server, sessionCookie *http.Cookie) string {
	t.Helper()
	status, body := getChangePassword(t, ts, sessionCookie)
	if status != http.StatusOK {
		t.Fatalf("GET /change-password status = %d, want 200; body: %s", status, body)
	}
	return extractCSRFToken(t, body)
}

// postChangePassword posts the change-password form without following
// redirects.
func postChangePassword(t *testing.T, ts *httptest.Server, sessionCookie *http.Cookie, current, newPw, confirm, csrfToken string) *http.Response {
	t.Helper()
	form := url.Values{
		"current_password": {current},
		"new_password":     {newPw},
		"confirm_password": {confirm},
		"csrf_token":       {csrfToken},
	}
	return postForm(t, ts.URL+"/change-password", form, []*http.Cookie{sessionCookie})
}

// rotatedSessionCookie returns the pf_session cookie a successful
// password change rotates to (browser behaviour), or fallback.
func rotatedSessionCookie(resp *http.Response, fallback *http.Cookie) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" && c.Value != "" {
			return c
		}
	}
	return fallback
}

// mustChangeFlag reads users.must_change (tenant DB) or
// super_admins.must_change (system DB) for a login.
func mustChangeFlag(t *testing.T, sqldb *sql.DB, table, login string) int {
	t.Helper()
	var flag int
	if err := sqldb.QueryRow(
		"SELECT must_change FROM "+table+" WHERE login = ?", login,
	).Scan(&flag); err != nil {
		t.Fatal(err)
	}
	return flag
}

// TestMustChangeBlocksHomeUntilChanged is the FIX-3 brief's acceptance
// test: a seeded tenant admin (must_change=1) cannot reach the home
// page until the password is changed. The flow is: log in, GET /
// redirects to /change-password, the form renders, a mismatched
// confirmation (and a wrong current password) fail with an error and
// leave the user blocked, logout stays possible while blocked, a valid
// change redirects to / and unblocks the home page, and the flag is
// cleared in the tenant DB.
func TestMustChangeBlocksHomeUntilChanged(t *testing.T) {
	env := newTenantEnv(t)

	// Provision seeds the tenant admin with must_change=1.
	tdb, err := env.reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	if flag := mustChangeFlag(t, tdb, "users", "admin-a"); flag != 1 {
		t.Fatalf("seeded admin-a must_change = %d, want 1", flag)
	}

	cookie := loginSessionSlug(t, env.ts, "aa", "admin-a", "pass-a")

	// Blocked from the home page: 302 to /change-password.
	if status, loc := getHome(t, env.ts, cookie); status != http.StatusFound || loc != "/change-password" {
		t.Fatalf("GET / as must-change admin status = %d Location = %q, want 302 to /change-password", status, loc)
	}

	// The change-password form renders with all three fields.
	status, body := getChangePassword(t, env.ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /change-password status = %d, want 200; body: %s", status, body)
	}
	for _, field := range []string{`name="current_password"`, `name="new_password"`, `name="confirm_password"`, `name="csrf_token"`} {
		if !strings.Contains(body, field) {
			t.Fatalf("GET /change-password body lacks %s; body: %s", field, body)
		}
	}
	csrfToken := extractCSRFToken(t, body)

	// Mismatched confirmation: error, still blocked, flag still set.
	resp := postChangePassword(t, env.ts, cookie, "pass-a", "new-admin-pass-1", "different-confirm", csrfToken)
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /change-password (mismatched confirmation) status = %d, want 200; body: %s", resp.StatusCode, respBody)
	}
	if !strings.Contains(string(respBody), "مش متطابقين") {
		t.Fatalf("POST /change-password (mismatched confirmation) body lacks the mismatch error: %s", respBody)
	}
	if status, loc := getHome(t, env.ts, cookie); status != http.StatusFound || loc != "/change-password" {
		t.Fatalf("GET / after failed change status = %d Location = %q, want 302 to /change-password", status, loc)
	}
	if flag := mustChangeFlag(t, tdb, "users", "admin-a"); flag != 1 {
		t.Fatalf("must_change after failed change = %d, want 1", flag)
	}

	// Wrong current password: error, still blocked, flag still set.
	resp = postChangePassword(t, env.ts, cookie, "wrong-current", "new-admin-pass-1", "new-admin-pass-1", csrfToken)
	respBody, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /change-password (wrong current password) status = %d, want 200; body: %s", resp.StatusCode, respBody)
	}
	if !strings.Contains(string(respBody), "كلمة المرور الحالية غير صحيحة") {
		t.Fatalf("POST /change-password (wrong current password) body lacks the error: %s", respBody)
	}
	if status, loc := getHome(t, env.ts, cookie); status != http.StatusFound || loc != "/change-password" {
		t.Fatalf("GET / after wrong-current change status = %d Location = %q, want 302 to /change-password", status, loc)
	}

	// Logout stays possible while blocked, using the per-session token
	// rendered on the change-password page (the home page, which
	// renders the logout form, is unreachable while blocked).
	logoutForm := url.Values{"csrf_token": {csrfToken}}
	logoutResp := postForm(t, env.ts.URL+"/logout", logoutForm, []*http.Cookie{cookie})
	logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusFound {
		t.Fatalf("POST /logout while must-change status = %d, want 302", logoutResp.StatusCode)
	}
	if loc := logoutResp.Header.Get("Location"); loc != "/login" {
		t.Fatalf("POST /logout while must-change Location = %q, want /login", loc)
	}
	if status, body := getHomeBody(t, env.ts, cookie); status != http.StatusOK ||
		!strings.Contains(body, "landing-page") || strings.Contains(body, "لوحة التحكم") {
		t.Fatalf("GET / after logout status = %d, want 200 landing without dashboard", status)
	}

	// Log back in (still must_change=1, password unchanged) and change
	// the password for real.
	cookie = loginSessionSlug(t, env.ts, "aa", "admin-a", "pass-a")
	csrfToken = getChangePasswordCSRF(t, env.ts, cookie)
	resp = postChangePassword(t, env.ts, cookie, "pass-a", "new-admin-pass-1", "new-admin-pass-1", csrfToken)
	cookie = rotatedSessionCookie(resp, cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /change-password (valid) status = %d, want 302", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Fatalf("POST /change-password (valid) Location = %q, want /", loc)
	}
	if status, _ := getHome(t, env.ts, cookie); status != http.StatusOK {
		t.Fatalf("GET / after valid change status = %d, want 200", status)
	}
	if flag := mustChangeFlag(t, tdb, "users", "admin-a"); flag != 0 {
		t.Fatalf("must_change after valid change = %d, want 0", flag)
	}

	// The old password no longer logs in; the new one does.
	resp = postLoginSlug(t, env.ts, "aa", "admin-a", "pass-a")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login with old password status = %d, want 401", resp.StatusCode)
	}
	cookie = loginSessionSlug(t, env.ts, "aa", "admin-a", "new-admin-pass-1")
	if status, _ := getHome(t, env.ts, cookie); status != http.StatusOK {
		t.Fatalf("GET / with new password status = %d, want 200", status)
	}
}

// TestMustChangeEnforcedForSuperAdmin is the FIX-3 brief's acceptance
// test for the super-admin: the same must-change flow against the
// system DB (slug "system"), with the flag cleared in super_admins.
func TestMustChangeEnforcedForSuperAdmin(t *testing.T) {
	env := newTenantEnv(t)

	// The env seeds the super-admin with must_change=0; flip it on for
	// this test so the first-login flow is exercised.
	if _, err := env.sysdb.Exec("UPDATE super_admins SET must_change = 1 WHERE login = 'superadmin'"); err != nil {
		t.Fatal(err)
	}
	if flag := mustChangeFlag(t, env.sysdb, "super_admins", "superadmin"); flag != 1 {
		t.Fatalf("superadmin must_change = %d, want 1", flag)
	}

	cookie := loginSessionSlug(t, env.ts, "system", "superadmin", "super-secret")

	// Blocked from the home page: 302 to /change-password.
	if status, loc := getHome(t, env.ts, cookie); status != http.StatusFound || loc != "/change-password" {
		t.Fatalf("GET / as must-change super-admin status = %d Location = %q, want 302 to /change-password", status, loc)
	}

	// The change-password form renders.
	csrfToken := getChangePasswordCSRF(t, env.ts, cookie)

	// Mismatched confirmation: error, still blocked, flag still set.
	resp := postChangePassword(t, env.ts, cookie, "super-secret", "new-super-pass-1", "different-confirm", csrfToken)
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /change-password (mismatched confirmation) status = %d, want 200; body: %s", resp.StatusCode, respBody)
	}
	if !strings.Contains(string(respBody), "مش متطابقين") {
		t.Fatalf("POST /change-password (mismatched confirmation) body lacks the mismatch error: %s", respBody)
	}
	if status, loc := getHome(t, env.ts, cookie); status != http.StatusFound || loc != "/change-password" {
		t.Fatalf("GET / after failed change status = %d Location = %q, want 302 to /change-password", status, loc)
	}
	if flag := mustChangeFlag(t, env.sysdb, "super_admins", "superadmin"); flag != 1 {
		t.Fatalf("must_change after failed change = %d, want 1", flag)
	}

	// Valid change: 302 to /, home reachable, flag cleared in the
	// system DB (and no tenant DB was touched).
	resp = postChangePassword(t, env.ts, cookie, "super-secret", "new-super-pass-1", "new-super-pass-1", csrfToken)
	cookie = rotatedSessionCookie(resp, cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /change-password (valid) status = %d, want 302", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Fatalf("POST /change-password (valid) Location = %q, want /", loc)
	}
	if status, _ := getHome(t, env.ts, cookie); status != http.StatusOK {
		t.Fatalf("GET / after valid change status = %d, want 200", status)
	}
	if flag := mustChangeFlag(t, env.sysdb, "super_admins", "superadmin"); flag != 0 {
		t.Fatalf("must_change after valid change = %d, want 0", flag)
	}
	for _, slug := range []string{"aa", "bb"} {
		tdb, err := env.reg.DB(slug)
		if err != nil {
			t.Fatal(err)
		}
		if flag := mustChangeFlag(t, tdb, "users", "admin-"+slug[:1]); flag != 1 {
			// Tenant admins are untouched by the super-admin's change.
			t.Fatalf("tenant %q admin must_change = %d, want 1 (untouched)", slug, flag)
		}
	}

	// The old super-admin password no longer logs in; the new one does.
	resp = postLoginSlug(t, env.ts, "system", "superadmin", "super-secret")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login with old super-admin password status = %d, want 401", resp.StatusCode)
	}
	cookie = loginSessionSlug(t, env.ts, "system", "superadmin", "new-super-pass-1")
	if status, _ := getHome(t, env.ts, cookie); status != http.StatusOK {
		t.Fatalf("GET / with new super-admin password status = %d, want 200", status)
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
