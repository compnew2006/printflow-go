package handler_test

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
)

// getAdminTenants GETs /admin/tenants with the session cookie and
// returns its status and body, without following redirects.
func getAdminTenants(t *testing.T, ts *httptest.Server, sessionCookie *http.Cookie) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/admin/tenants", nil)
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

// adminCSRFToken fetches GET /admin/tenants as the super-admin and
// returns the per-session CSRF token rendered into the page's forms.
func adminCSRFToken(t *testing.T, ts *httptest.Server, sessionCookie *http.Cookie) string {
	t.Helper()
	status, body := getAdminTenants(t, ts, sessionCookie)
	if status != http.StatusOK {
		t.Fatalf("GET /admin/tenants status = %d, want 200; body: %s", status, body)
	}
	return extractCSRFToken(t, body)
}

// loginSuperAdmin logs in as the super-admin and returns the
// pf_session cookie.
func loginSuperAdmin(t *testing.T, ts *httptest.Server) *http.Cookie {
	t.Helper()
	return loginSessionSlug(t, ts, "system", "superadmin", "super-secret")
}

// tenantID returns the registry id for slug.
func tenantID(t *testing.T, env *tenantEnv, slug string) int64 {
	t.Helper()
	var id int64
	if err := env.sysdb.QueryRow("SELECT id FROM tenants WHERE slug = ?", slug).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// createUserChecked inserts a user into tdb only if limits.CheckUsers
// allows it, inside one transaction — the call-site pattern the
// user-creation handler in a later task must follow.
func createUserChecked(t *testing.T, tdb *sql.DB, lim limits.Limits, publicID, login string) error {
	t.Helper()
	tx, err := tdb.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := limits.CheckUsers(tx, lim); err != nil {
		return err
	}
	hash, err := auth.HashPassword("user-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(
		"INSERT INTO users (public_id, login, password_hash, name, role, must_change) VALUES (?, ?, ?, ?, 'cashier', 0)",
		publicID, login, hash, login,
	); err != nil {
		t.Fatal(err)
	}
	return tx.Commit()
}

// TestSuperAdminCreatesTenant is the brief's acceptance test: POST
// /admin/tenants as super-admin creates the tenant (row + database
// file + seeded admin), redirects to the list, and never echoes the
// admin password back in any response.
func TestSuperAdminCreatesTenant(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)

	// The list page shows the two tenants the env provisioned.
	status, body := getAdminTenants(t, env.ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /admin/tenants as super-admin status = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, "aa") || !strings.Contains(body, "bb") {
		t.Fatalf("GET /admin/tenants body lacks the provisioned tenants; body: %s", body)
	}

	form := url.Values{
		"name":                   {"Tenant C"},
		"slug":                   {"cc"},
		"plan":                   {"default"},
		"admin_login":            {"admin-c"},
		"admin_password":         {"pass-c-123"},
		"admin_password_confirm": {"pass-c-123"},
		"csrf_token":             {adminCSRFToken(t, env.ts, cookie)},
	}
	resp := postForm(t, env.ts.URL+"/admin/tenants", form, []*http.Cookie{cookie})
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /admin/tenants status = %d, want 302; body: %s", resp.StatusCode, respBody)
	}
	if loc := resp.Header.Get("Location"); loc != "/admin/tenants" {
		t.Fatalf("POST /admin/tenants Location = %q, want /admin/tenants", loc)
	}
	if strings.Contains(string(respBody), "pass-c-123") {
		t.Fatal("POST /admin/tenants response echoes the admin password")
	}

	// The tenant row exists: slug, plan, active status.
	var name, plan, statusRow string
	if err := env.sysdb.QueryRow(
		"SELECT name, plan, status FROM tenants WHERE slug = 'cc'",
	).Scan(&name, &plan, &statusRow); err != nil {
		t.Fatalf("created tenant row missing: %v", err)
	}
	if name != "Tenant C" || plan != "default" || statusRow != "active" {
		t.Fatalf("tenant row = %q/%q/%q, want Tenant C/default/active", name, plan, statusRow)
	}
	// The tenant database file exists.
	if _, err := os.Stat(env.dir + "/tenants/cc/app.db"); err != nil {
		t.Fatalf("tenant database file missing: %v", err)
	}
	// The seeded admin can log in with the chosen credentials.
	loginSessionSlug(t, env.ts, "cc", "admin-c", "pass-c-123")
	// The list page now shows the new tenant — and never the password.
	_, body = getAdminTenants(t, env.ts, cookie)
	if !strings.Contains(body, "cc") {
		t.Fatalf("GET /admin/tenants after create lacks the new tenant; body: %s", body)
	}
	if strings.Contains(body, "pass-c-123") {
		t.Fatal("GET /admin/tenants echoes the tenant admin password")
	}
}

// TestTenantAdminCannotOpenSuperAdminPage is the brief's acceptance
// test: any tenant session gets 403 on the super-admin page (GET and
// POST), and no session at all redirects to /login.
func TestTenantAdminCannotOpenSuperAdminPage(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSessionSlug(t, env.ts, "aa", "admin-a", "pass-a")

	status, body := getAdminTenants(t, env.ts, cookie)
	if status != http.StatusForbidden {
		t.Fatalf("GET /admin/tenants as tenant admin status = %d, want 403; body: %s", status, body)
	}
	if strings.Contains(body, "admin-b") {
		t.Fatalf("tenant admin page leaks another tenant: body %q", body)
	}

	// A tenant admin cannot create tenants either — and the attempt
	// creates nothing.
	form := url.Values{
		"name": {"Tenant X"}, "slug": {"xx"}, "plan": {"default"},
		"admin_login": {"admin-x"}, "admin_password": {"pass-x-123"},
		"admin_password_confirm": {"pass-x-123"},
	}
	resp := postForm(t, env.ts.URL+"/admin/tenants", form, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /admin/tenants as tenant admin status = %d, want 403", resp.StatusCode)
	}
	var n int
	if err := env.sysdb.QueryRow("SELECT COUNT(*) FROM tenants WHERE slug = 'xx'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("tenant admin POST created a tenant row")
	}

	// No session at all redirects to the login page.
	status, _ = getAdminTenants(t, env.ts, nil)
	if status != http.StatusFound {
		t.Fatalf("GET /admin/tenants without a session status = %d, want 302", status)
	}
}

// TestLimitOverrideApplies is the brief's acceptance test: the
// super-admin sets max_users=2 for tenant "aa", and creating the 3rd
// user in "aa" then fails with "(2)" in the error.
func TestLimitOverrideApplies(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)

	form := url.Values{"max_users": {"2"}, "csrf_token": {adminCSRFToken(t, env.ts, cookie)}}
	resp := postForm(t, env.ts.URL+"/admin/tenants/aa/limits", form, []*http.Cookie{cookie})
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /admin/tenants/aa/limits status = %d, want 302; body: %s", resp.StatusCode, respBody)
	}

	// The override row is stored, and limits.For honours it.
	aaID := tenantID(t, env, "aa")
	var stored int64
	if err := env.sysdb.QueryRow(
		`SELECT value FROM tenant_limits WHERE tenant_id = ? AND "key" = 'max_users'`, aaID,
	).Scan(&stored); err != nil {
		t.Fatalf("override row missing: %v", err)
	}
	if stored != 2 {
		t.Fatalf("stored max_users override = %d, want 2", stored)
	}
	lim, err := limits.For(env.sysdb, aaID)
	if err != nil {
		t.Fatal(err)
	}
	if lim.MaxUsers != 2 {
		t.Fatalf("limits.For MaxUsers = %d, want 2", lim.MaxUsers)
	}

	// Tenant "aa" already has 1 user (its seeded admin). A 2nd user is
	// allowed; the 3rd fails with "(2)".
	tdb, err := env.reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	if err := createUserChecked(t, tdb, lim, "111111111111111111111111", "user-2"); err != nil {
		t.Fatalf("creating the 2nd user in aa: %v", err)
	}
	err = createUserChecked(t, tdb, lim, "222222222222222222222222", "user-3")
	if err == nil {
		t.Fatal("creating the 3rd user in aa succeeded, want a limit error")
	}
	if !strings.Contains(err.Error(), "(2)") {
		t.Fatalf("3rd-user error %q lacks \"(2)\"", err.Error())
	}
	var count int
	if err := tdb.QueryRow("SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("users in aa = %d, want 2 (the refused 3rd user must not be inserted)", count)
	}
}

// TestSuperAdminSuspendsTenant: POST /admin/tenants/{slug}/suspend
// sets status 'suspended', the tenant disappears from the login
// (generic 401, no "suspended" leak), and the list shows the status.
func TestSuperAdminSuspendsTenant(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)

	// The tenant logs in fine before suspension.
	loginSessionSlug(t, env.ts, "aa", "admin-a", "pass-a")

	form := url.Values{"csrf_token": {adminCSRFToken(t, env.ts, cookie)}}
	resp := postForm(t, env.ts.URL+"/admin/tenants/aa/suspend", form, []*http.Cookie{cookie})
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /admin/tenants/aa/suspend status = %d, want 302; body: %s", resp.StatusCode, respBody)
	}
	var statusRow string
	if err := env.sysdb.QueryRow("SELECT status FROM tenants WHERE slug = 'aa'").Scan(&statusRow); err != nil {
		t.Fatal(err)
	}
	if statusRow != "suspended" {
		t.Fatalf("tenant status = %q, want suspended", statusRow)
	}

	// Login for the suspended tenant now fails with the generic
	// message — nothing about suspension leaks.
	resp = postLoginSlug(t, env.ts, "aa", "admin-a", "pass-a")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login (suspended tenant) status = %d, want 401; body: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "اسم المستخدم أو كلمة المرور غير صحيحة") {
		t.Fatalf("POST /login (suspended tenant) body lacks the generic failure message: %s", body)
	}
	if strings.Contains(string(body), "suspend") || strings.Contains(string(body), "موقوف") {
		t.Fatalf("POST /login (suspended tenant) leaks the suspension: %s", body)
	}

	// The list page shows the suspended status.
	_, listBody := getAdminTenants(t, env.ts, cookie)
	if !strings.Contains(listBody, "موقوفة") || strings.Contains(listBody, ">suspended<") {
		t.Fatalf("GET /admin/tenants after suspend lacks the suspended status; body: %s", listBody)
	}
}

// TestAdminTenantsCSRFProtection: all three POSTs reject a missing or
// wrong per-session CSRF token with 403 and change nothing.
func TestAdminTenantsCSRFProtection(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)

	// Create without any token: 403, no tenant.
	resp := postForm(t, env.ts.URL+"/admin/tenants", url.Values{
		"name": {"Tenant X"}, "slug": {"xx"}, "plan": {"default"},
		"admin_login": {"admin-x"}, "admin_password": {"pass-x-123"},
		"admin_password_confirm": {"pass-x-123"},
	}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /admin/tenants without CSRF token status = %d, want 403", resp.StatusCode)
	}

	// Limits with a wrong token: 403, no override row.
	resp = postForm(t, env.ts.URL+"/admin/tenants/aa/limits", url.Values{
		"max_users": {"2"}, "csrf_token": {"attacker-token"},
	}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /admin/tenants/aa/limits with wrong CSRF token status = %d, want 403", resp.StatusCode)
	}
	var n int
	if err := env.sysdb.QueryRow("SELECT COUNT(*) FROM tenant_limits").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("tenant_limits rows after forged limits POST = %d, want 0", n)
	}

	// Suspend without any token: 403, status stays active.
	resp = postForm(t, env.ts.URL+"/admin/tenants/aa/suspend", url.Values{}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /admin/tenants/aa/suspend without CSRF token status = %d, want 403", resp.StatusCode)
	}
	var statusRow string
	if err := env.sysdb.QueryRow("SELECT status FROM tenants WHERE slug = 'aa'").Scan(&statusRow); err != nil {
		t.Fatal(err)
	}
	if statusRow != "active" {
		t.Fatalf("tenant status after forged suspend = %q, want active", statusRow)
	}
}

// TestAdminTenantLimitsRejectsUnknownKey: an unknown override key is a
// 400 and nothing is written — the valid keys in the same form are not
// partially applied either.
func TestAdminTenantLimitsRejectsUnknownKey(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)

	for _, tc := range []struct {
		name string
		form url.Values
	}{
		{"unknown key", url.Values{"max_users": {"2"}, "max_nope": {"9"}}},
		{"non-numeric value", url.Values{"max_users": {"two"}}},
		{"negative value", url.Values{"max_users": {"-1"}}},
	} {
		tc.form["csrf_token"] = []string{adminCSRFToken(t, env.ts, cookie)}
		resp := postForm(t, env.ts.URL+"/admin/tenants/aa/limits", tc.form, []*http.Cookie{cookie})
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("POST limits (%s) status = %d, want 400; body: %s", tc.name, resp.StatusCode, body)
		}
	}
	var n int
	if err := env.sysdb.QueryRow("SELECT COUNT(*) FROM tenant_limits").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("tenant_limits rows after rejected limits POSTs = %d, want 0", n)
	}
}

// TestCreateTenantValidation: empty fields, a bad slug, a duplicate
// slug and an unknown plan are all 400 and create no tenant.
func TestCreateTenantValidation(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)

	cases := []struct {
		name string
		form url.Values
	}{
		{"empty name", url.Values{"name": {""}, "slug": {"cc"}, "plan": {"default"}, "admin_login": {"admin-c"}, "admin_password": {"pass-c-123"}, "admin_password_confirm": {"pass-c-123"}}},
		{"empty slug", url.Values{"name": {"Tenant C"}, "slug": {""}, "plan": {"default"}, "admin_login": {"admin-c"}, "admin_password": {"pass-c-123"}, "admin_password_confirm": {"pass-c-123"}}},
		{"bad slug", url.Values{"name": {"Tenant C"}, "slug": {"A"}, "plan": {"default"}, "admin_login": {"admin-c"}, "admin_password": {"pass-c-123"}, "admin_password_confirm": {"pass-c-123"}}},
		{"duplicate slug", url.Values{"name": {"Tenant A2"}, "slug": {"aa"}, "plan": {"default"}, "admin_login": {"admin-c"}, "admin_password": {"pass-c-123"}, "admin_password_confirm": {"pass-c-123"}}},
		{"unknown plan", url.Values{"name": {"Tenant C"}, "slug": {"cc"}, "plan": {"no-such-plan"}, "admin_login": {"admin-c"}, "admin_password": {"pass-c-123"}, "admin_password_confirm": {"pass-c-123"}}},
		{"empty admin password", url.Values{"name": {"Tenant C"}, "slug": {"cc"}, "plan": {"default"}, "admin_login": {"admin-c"}, "admin_password": {""}, "admin_password_confirm": {""}}},
	}
	for _, tc := range cases {
		tc.form["csrf_token"] = []string{adminCSRFToken(t, env.ts, cookie)}
		resp := postForm(t, env.ts.URL+"/admin/tenants", tc.form, []*http.Cookie{cookie})
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("POST /admin/tenants (%s) status = %d, want 400; body: %s", tc.name, resp.StatusCode, body)
		}
		if strings.Contains(string(body), "pass-c-123") {
			t.Fatalf("POST /admin/tenants (%s) response echoes the password", tc.name)
		}
	}
	var n int
	if err := env.sysdb.QueryRow("SELECT COUNT(*) FROM tenants WHERE slug = 'cc'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("tenants with slug cc after rejected creates = %d, want 0", n)
	}
}

// TestSuperAdminMustChangeBlocksAdminTenants is the D1 regression test:
// a bootstrapped super-admin (must_change=1) must not reach any
// super-admin-only route before changing the password — GET and POST
// /admin/tenants (and the limits/suspend POSTs behind the same
// requireSuperAdmin wrapper) redirect to /change-password exactly like
// RequireAuth does for the home page, and nothing is created or changed.
// After a valid password change the same session reaches the page and
// can create a tenant. A tenant user is unchanged: still 403, never a
// /change-password redirect from the super-admin routes.
func TestSuperAdminMustChangeBlocksAdminTenants(t *testing.T) {
	env := newTenantEnv(t)

	// Bootstrap state: the super-admin must change the password first.
	if _, err := env.sysdb.Exec("UPDATE super_admins SET must_change = 1 WHERE login = 'superadmin'"); err != nil {
		t.Fatal(err)
	}
	cookie := loginSuperAdmin(t, env.ts)
	// The per-session CSRF token is reachable via the change-password
	// page, the one page a must-change user may open.
	csrfToken := getChangePasswordCSRF(t, env.ts, cookie)

	// GET /admin/tenants: 302 to /change-password, no tenant data.
	req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/admin/tenants", nil)
	req.AddCookie(cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/change-password" {
		t.Fatalf("GET /admin/tenants as must-change super-admin status = %d Location = %q, want 302 to /change-password; body: %s",
			resp.StatusCode, resp.Header.Get("Location"), body)
	}

	// POST /admin/tenants (create): likewise blocked, nothing created.
	resp = postForm(t, env.ts.URL+"/admin/tenants", url.Values{
		"name": {"Tenant C"}, "slug": {"cc"}, "plan": {"default"},
		"admin_login": {"admin-c"}, "admin_password": {"pass-c-123"},
		"admin_password_confirm": {"pass-c-123"},
		"csrf_token":             {csrfToken},
	}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/change-password" {
		t.Fatalf("POST /admin/tenants as must-change super-admin status = %d Location = %q, want 302 to /change-password",
			resp.StatusCode, resp.Header.Get("Location"))
	}
	var n int
	if err := env.sysdb.QueryRow("SELECT COUNT(*) FROM tenants WHERE slug = 'cc'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("must-change super-admin POST created a tenant row")
	}

	// The other super-admin-only POSTs behind requireSuperAdmin are
	// blocked the same way and change nothing.
	resp = postForm(t, env.ts.URL+"/admin/tenants/aa/limits", url.Values{
		"max_users": {"2"}, "csrf_token": {csrfToken},
	}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/change-password" {
		t.Fatalf("POST /admin/tenants/aa/limits as must-change super-admin status = %d Location = %q, want 302 to /change-password",
			resp.StatusCode, resp.Header.Get("Location"))
	}
	resp = postForm(t, env.ts.URL+"/admin/tenants/aa/suspend", url.Values{
		"csrf_token": {csrfToken},
	}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/change-password" {
		t.Fatalf("POST /admin/tenants/aa/suspend as must-change super-admin status = %d Location = %q, want 302 to /change-password",
			resp.StatusCode, resp.Header.Get("Location"))
	}
	if err := env.sysdb.QueryRow("SELECT COUNT(*) FROM tenant_limits").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("tenant_limits rows after blocked limits POST = %d, want 0", n)
	}
	var statusRow string
	if err := env.sysdb.QueryRow("SELECT status FROM tenants WHERE slug = 'aa'").Scan(&statusRow); err != nil {
		t.Fatal(err)
	}
	if statusRow != "active" {
		t.Fatalf("tenant status after blocked suspend = %q, want active", statusRow)
	}

	// Tenant-user behaviour is unchanged: a tenant admin (itself
	// must_change=1 from provisioning) still gets 403 on the
	// super-admin routes, not a /change-password redirect.
	tenantCookie := loginSessionSlug(t, env.ts, "aa", "admin-a", "pass-a")
	if status, _ := getAdminTenants(t, env.ts, tenantCookie); status != http.StatusForbidden {
		t.Fatalf("GET /admin/tenants as tenant admin status = %d, want 403", status)
	}

	// Change the password for real; the same session then reaches the
	// page and can create a tenant.
	resp = postChangePassword(t, env.ts, cookie, "super-secret", "new-super-pass-1", "new-super-pass-1", csrfToken)
	cookie = rotatedSessionCookie(resp, cookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /change-password (valid) status = %d, want 302", resp.StatusCode)
	}
	if flag := mustChangeFlag(t, env.sysdb, "super_admins", "superadmin"); flag != 0 {
		t.Fatalf("must_change after valid change = %d, want 0", flag)
	}
	if status, body := getAdminTenants(t, env.ts, cookie); status != http.StatusOK {
		t.Fatalf("GET /admin/tenants after password change status = %d, want 200; body: %s", status, body)
	}
	resp = postForm(t, env.ts.URL+"/admin/tenants", url.Values{
		"name": {"Tenant C"}, "slug": {"cc"}, "plan": {"default"},
		"admin_login": {"admin-c"}, "admin_password": {"pass-c-123"},
		"admin_password_confirm": {"pass-c-123"},
		"csrf_token":             {adminCSRFToken(t, env.ts, cookie)},
	}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/admin/tenants" {
		t.Fatalf("POST /admin/tenants after password change status = %d Location = %q, want 302 to /admin/tenants",
			resp.StatusCode, resp.Header.Get("Location"))
	}
	if err := env.sysdb.QueryRow("SELECT COUNT(*) FROM tenants WHERE slug = 'cc'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("tenants with slug cc after post-change create = %d, want 1", n)
	}
}
