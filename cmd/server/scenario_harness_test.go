package main

// User-scenario suite (batch 1): real user flows against the REAL
// server binary (startRealServer), driven the way a browser drives
// them — cookie jar per user, CSRF token taken from the rendered
// forms, form POSTs, redirects NOT followed unless a scenario says
// so. Scenarios assert user-visible outcomes only (status, Arabic
// messages, figures on the page), never internals.
//
// Every scenario gets a fresh DATA_DIR and bootstraps through the
// real UI: PRINTFLOW_ADMIN_PASSWORD creates the first super-admin,
// the super-admin changes the forced password and creates the tenant
// on /admin/tenants, and the tenant owner logs in and changes the
// forced password. No DB seeding shortcut is used anywhere in batch 1.
//
// The checklist mapping scenario names to planned areas lives in
// docs/user-scenarios-checklist.md.

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Dummy test-only passwords. They exist only inside a throwaway
// DATA_DIR created by the test; never reuse them anywhere real.
const (
	scenarioBootPassword       = "dummy-boot-pass-1"
	scenarioSuperPassword      = "dummy-super-pass-2"
	scenarioTenantInitPassword = "dummy-tenant-init-3"
	scenarioOwnerPassword      = "dummy-owner-pass-4"
)

// scenarioResp is one HTTP response as the user would see it.
type scenarioResp struct {
	status   int
	body     string
	location string
}

func (r scenarioResp) requireStatus(t *testing.T, want int, what string) scenarioResp {
	t.Helper()
	if r.status != want {
		t.Fatalf("%s: status = %d, want %d; location=%q body:\n%s", what, r.status, want, r.location, r.body)
	}
	return r
}

func (r scenarioResp) requireLocation(t *testing.T, want, what string) scenarioResp {
	t.Helper()
	if r.location != want {
		t.Fatalf("%s: Location = %q, want %q (status %d); body:\n%s", what, r.location, want, r.status, r.body)
	}
	return r
}

func (r scenarioResp) requireContains(t *testing.T, want, what string) scenarioResp {
	t.Helper()
	if !strings.Contains(r.body, want) {
		t.Fatalf("%s: body does not contain %q; body:\n%s", what, want, r.body)
	}
	return r
}

func (r scenarioResp) requireNotContains(t *testing.T, unwanted, what string) scenarioResp {
	t.Helper()
	if strings.Contains(r.body, unwanted) {
		t.Fatalf("%s: body must not contain %q; body:\n%s", what, unwanted, r.body)
	}
	return r
}

var scenarioCSRFRe = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

// scenarioClient is one browser: its own cookie jar, redirects off by
// default so scenarios can assert the redirect itself, and the last
// CSRF token seen in a rendered form (the login double-submit token
// before login, the per-session token after).
type scenarioClient struct {
	t      *testing.T
	base   string
	noRed  *http.Client
	follow *http.Client
	jar    http.CookieJar
	csrf   string
}

func newScenarioClient(t *testing.T, base string) *scenarioClient {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &scenarioClient{
		t:    t,
		base: base,
		jar:  jar,
		// Per-request timeout so a hung handler fails the scenario
		// instead of hanging the suite. The portal SSE scenario does
		// not use this client (own bounded-context stream), so the
		// long-lived stream is unaffected.
		noRed: &http.Client{Jar: jar, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		follow: &http.Client{Jar: jar, Timeout: 30 * time.Second},
	}
}

func (c *scenarioClient) do(follow bool, method, path string, form url.Values) scenarioResp {
	c.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		c.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	client := c.noRed
	if follow {
		client = c.follow
	}
	resp, err := client.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatalf("read %s %s body: %v", method, path, err)
	}
	out := scenarioResp{status: resp.StatusCode, body: string(raw), location: resp.Header.Get("Location")}
	if m := scenarioCSRFRe.FindStringSubmatch(out.body); m != nil {
		c.csrf = m[1]
	}
	return out
}

// get fetches path without following redirects.
func (c *scenarioClient) get(path string) scenarioResp {
	c.t.Helper()
	return c.do(false, http.MethodGet, path, nil)
}

// getFollow fetches path following redirects, like a browser landing
// on the final page.
func (c *scenarioClient) getFollow(path string) scenarioResp {
	c.t.Helper()
	return c.do(true, http.MethodGet, path, nil)
}

// post submits a form with the CSRF token from the last rendered
// form, exactly like a browser submitting that form.
func (c *scenarioClient) post(path string, form url.Values) scenarioResp {
	c.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	if c.csrf == "" {
		c.t.Fatalf("POST %s: no CSRF token seen yet — GET a form page first", path)
	}
	form.Set("csrf_token", c.csrf)
	return c.do(false, http.MethodPost, path, form)
}

// postRaw submits a form exactly as given (no automatic CSRF token),
// for forged-request scenarios.
func (c *scenarioClient) postRaw(path string, form url.Values) scenarioResp {
	c.t.Helper()
	return c.do(false, http.MethodPost, path, form)
}

// login drives the real login form: GET /login for the double-submit
// token, then POST slug+login+password. The client must be logged
// out (a logged-in GET /login redirects to /).
func (c *scenarioClient) login(slug, login, password string) scenarioResp {
	c.t.Helper()
	c.get("/login").requireStatus(c.t, http.StatusOK, "GET /login")
	return c.post("/login", url.Values{
		"slug": {slug}, "login": {login}, "password": {password},
	})
}

func (c *scenarioClient) mustLogin(slug, login, password string) {
	c.t.Helper()
	c.login(slug, login, password).
		requireStatus(c.t, http.StatusFound, "POST /login as "+login).
		requireLocation(c.t, "/", "POST /login as "+login)
}

// changePassword drives the real change-password form.
func (c *scenarioClient) changePassword(current, newPassword, confirm string) scenarioResp {
	c.t.Helper()
	c.get("/change-password").requireStatus(c.t, http.StatusOK, "GET /change-password")
	return c.post("/change-password", url.Values{
		"current_password": {current},
		"new_password":     {newPassword},
		"confirm_password": {confirm},
	})
}

func (c *scenarioClient) mustChangePassword(current, newPassword string) {
	c.t.Helper()
	c.changePassword(current, newPassword, newPassword).
		requireStatus(c.t, http.StatusFound, "POST /change-password").
		requireLocation(c.t, "/", "POST /change-password")
}

// logout submits the logout form (the change-password page always
// carries one for a logged-in user, so it doubles as the token
// refresh page).
func (c *scenarioClient) logout() scenarioResp {
	c.t.Helper()
	c.get("/change-password").requireStatus(c.t, http.StatusOK, "GET /change-password before logout")
	return c.post("/logout", url.Values{})
}

// scenarioServer starts the real binary on a fresh DATA_DIR with the
// dummy bootstrap password, so login "admin" / slug "system" exists
// with a forced password change.
func scenarioServer(t *testing.T) string {
	t.Helper()
	base, _ := scenarioServerWithDir(t)
	return base
}

// scenarioServerWithDir is scenarioServer plus the DATA_DIR, for the
// batch 2 scenarios whose documented seed shortcut writes catalog /
// branch rows the UI cannot create yet (see scenario_batch2_test.go).
func scenarioServerWithDir(t *testing.T) (string, string) {
	t.Helper()
	// Deliberately NOT t.Parallel: concurrent server subprocesses
	// flaked under CPU contention (listening-line timeouts) when
	// each scenario also rebuilt the binary. The binary is built
	// once now (buildScenarioBinary); serial stays for reliability.
	dataDir := filepath.Join(t.TempDir(), "data")
	// Empty PRINTFLOW_WHATSAPP_* values override anything inherited
	// from the developer/CI environment, so batches 1-3 can never
	// reach a real gateway. Batch 4 does not use this helper: it
	// wires its local fake (or empty values) explicitly through
	// scenarioShopWithEnv, so its values are the ones that apply.
	base, _ := startRealServer(t, dataDir,
		"PRINTFLOW_WHATSAPP_GATEWAY_URL=",
		"PRINTFLOW_WHATSAPP_USERNAME=",
		"PRINTFLOW_WHATSAPP_PASSWORD=",
		"PRINTFLOW_WHATSAPP_DEVICE_ID=",
		"PRINTFLOW_ADMIN_PASSWORD="+scenarioBootPassword)
	return base, dataDir
}

// scenarioSuperAdmin logs the bootstrapped super-admin in and
// completes the forced password change through the UI.
func scenarioSuperAdmin(t *testing.T, base string) *scenarioClient {
	t.Helper()
	super := newScenarioClient(t, base)
	super.mustLogin("system", "admin", scenarioBootPassword)
	super.mustChangePassword(scenarioBootPassword, scenarioSuperPassword)
	return super
}

// scenarioCreateTenant creates a tenant through the super-admin UI,
// picking the first plan the form offers (like a user would).
func scenarioCreateTenant(t *testing.T, super *scenarioClient, name, slug, adminLogin, adminPassword string) {
	t.Helper()
	page := super.get("/admin/tenants").
		requireStatus(t, http.StatusOK, "GET /admin/tenants").
		requireContains(t, "إدارة المطابع", "GET /admin/tenants")
	plan := regexp.MustCompile(`<select name="plan">\s*<option value="([^"]+)"`).
		FindStringSubmatch(page.body)
	if plan == nil {
		t.Fatalf("GET /admin/tenants: no plan option in the create form:\n%s", page.body)
	}
	super.post("/admin/tenants", url.Values{
		"name":                   {name},
		"slug":                   {slug},
		"plan":                   {plan[1]},
		"admin_login":            {adminLogin},
		"admin_password":         {adminPassword},
		"admin_password_confirm": {adminPassword},
	}).requireStatus(t, http.StatusFound, "POST /admin/tenants").
		requireLocation(t, "/admin/tenants", "POST /admin/tenants")
}

// scenarioShop is a ready-to-use shop: fresh server, tenant created
// via the super-admin UI, owner logged in with the forced password
// change completed. Setup is entirely real UI flows.
type scenarioShop struct {
	base          string
	dataDir       string
	super         *scenarioClient
	owner         *scenarioClient
	slug          string
	ownerLogin    string
	ownerPassword string
}

func newScenarioShop(t *testing.T) scenarioShop {
	t.Helper()
	base, dataDir := scenarioServerWithDir(t)
	super := scenarioSuperAdmin(t, base)
	shop := scenarioShop{
		base:          base,
		dataDir:       dataDir,
		super:         super,
		slug:          "scenario-shop",
		ownerLogin:    "owner",
		ownerPassword: scenarioOwnerPassword,
	}
	scenarioCreateTenant(t, super, "مطبعة السيناريو", shop.slug, shop.ownerLogin, scenarioTenantInitPassword)
	owner := newScenarioClient(t, base)
	owner.mustLogin(shop.slug, shop.ownerLogin, scenarioTenantInitPassword)
	owner.mustChangePassword(scenarioTenantInitPassword, shop.ownerPassword)
	shop.owner = owner
	return shop
}

// --- Batch 1 scenarios -------------------------------------------------

// Bootstrap: the env-created super-admin must change the password
// before reaching anything; wrong current and too-short new
// passwords are refused with Arabic messages; after a successful
// change the old password no longer logs in and the new one does.
func TestScenario_Auth_BootstrapForcedChange(t *testing.T) {
	base := scenarioServer(t)
	admin := newScenarioClient(t, base)

	admin.mustLogin("system", "admin", scenarioBootPassword)
	// Forced change: every protected page bounces to the form.
	admin.get("/").requireStatus(t, http.StatusFound, "GET / before forced change").
		requireLocation(t, "/change-password", "GET / before forced change")
	// NOTE: /admin/tenants before the forced change is covered by
	// TestScenario_Auth_SuperAdminMustChangeBlocksAdminTenants, the
	// D1 regression test (fixed in PR #101: requireSuperAdmin now
	// enforces must_change).

	// Wrong current password: form re-rendered with the Arabic error.
	admin.changePassword("not-the-password", scenarioSuperPassword, scenarioSuperPassword).
		requireStatus(t, http.StatusOK, "change with wrong current password").
		requireContains(t, "كلمة المرور الحالية غير صحيحة", "change with wrong current password")

	// Too-short new password (correct current): refused, still forced.
	admin.changePassword(scenarioBootPassword, "short", "short").
		requireStatus(t, http.StatusOK, "change to short password").
		requireContains(t, "كلمة المرور الجديدة لازم تكون 8 حروف على الأقل", "change to short password")
	admin.get("/").requireLocation(t, "/change-password", "still forced after refused changes")

	// Success: redirect home, tenants page now reachable.
	admin.mustChangePassword(scenarioBootPassword, scenarioSuperPassword)
	admin.get("/admin/tenants").requireStatus(t, http.StatusOK, "GET /admin/tenants after change").
		requireContains(t, "إدارة المطابع", "GET /admin/tenants after change")

	// Old password is dead, new password logs in.
	admin.logout().requireStatus(t, http.StatusFound, "POST /logout").
		requireLocation(t, "/login", "POST /logout")
	fresh := newScenarioClient(t, base)
	fresh.login("system", "admin", scenarioBootPassword).
		requireStatus(t, http.StatusUnauthorized, "login with old bootstrap password").
		requireContains(t, "اسم المستخدم أو كلمة المرور غير صحيحة", "login with old bootstrap password")
	fresh.mustLogin("system", "admin", scenarioSuperPassword)
}

// The super-admin creates a tenant in the UI; the tenant owner logs
// in with the initial password, is forced to change it, lands on the
// dashboard, and can log in again with the new password.
func TestScenario_Auth_SuperAdminCreatesTenantOwnerForcedChange(t *testing.T) {
	base := scenarioServer(t)
	super := scenarioSuperAdmin(t, base)
	scenarioCreateTenant(t, super, "مطبعة النور", "noor-print", "boss", scenarioTenantInitPassword)

	// The new tenant is listed for the super-admin, active.
	super.get("/admin/tenants").requireStatus(t, http.StatusOK, "tenant list after create").
		requireContains(t, "مطبعة النور", "tenant list after create").
		requireContains(t, "noor-print", "tenant list after create").
		requireContains(t, `الحالة: <span class="badge">شغالة</span>`, "tenant list after create")

	owner := newScenarioClient(t, base)
	owner.mustLogin("noor-print", "boss", scenarioTenantInitPassword)
	owner.get("/customers").requireStatus(t, http.StatusFound, "owner GET /customers before forced change").
		requireLocation(t, "/change-password", "owner GET /customers before forced change")
	owner.mustChangePassword(scenarioTenantInitPassword, scenarioOwnerPassword)
	owner.get("/").requireStatus(t, http.StatusOK, "owner dashboard after change").
		requireContains(t, "لوحة التحكم", "owner dashboard after change")

	owner.logout().requireStatus(t, http.StatusFound, "owner logout")
	again := newScenarioClient(t, base)
	again.login("noor-print", "boss", scenarioTenantInitPassword).
		requireStatus(t, http.StatusUnauthorized, "owner login with initial password after change")
	again.mustLogin("noor-print", "boss", scenarioOwnerPassword)
	again.get("/").requireStatus(t, http.StatusOK, "owner dashboard on second login")
}

// Anonymous visitors are redirected to /login from protected pages
// (with no shop data in the response), and after logout the old
// session cookie no longer opens anything.
func TestScenario_Auth_UnauthenticatedRedirectAndLogout(t *testing.T) {
	shop := newScenarioShop(t)

	anon := newScenarioClient(t, shop.base)
	// The root is the public landing page now: 200, pricing, and
	// still no shop data.
	anon.get("/").requireStatus(t, http.StatusOK, "anon GET / landing").
		requireContains(t, "999 جنيه", "anon GET / landing").
		requireNotContains(t, "مطبعة السيناريو", "anon GET / landing")
	for _, path := range []string{"/customers", "/treasury", "/reports", "/admin/tenants"} {
		anon.get(path).requireStatus(t, http.StatusFound, "anon GET "+path).
			requireLocation(t, "/login", "anon GET "+path).
			requireNotContains(t, "مطبعة السيناريو", "anon GET "+path)
	}

	// Capture the live session cookie, log out, then replay it.
	u, err := url.Parse(shop.base)
	if err != nil {
		t.Fatal(err)
	}
	var session *http.Cookie
	for _, c := range shop.owner.jar.Cookies(u) {
		if c.Name == "pf_session" {
			session = c
		}
	}
	if session == nil {
		t.Fatal("owner jar holds no pf_session cookie before logout")
	}
	shop.owner.logout().requireStatus(t, http.StatusFound, "owner logout").
		requireLocation(t, "/login", "owner logout")
	shop.owner.get("/customers").requireStatus(t, http.StatusFound, "GET /customers after logout").
		requireLocation(t, "/login", "GET /customers after logout")

	replay := newScenarioClient(t, shop.base)
	replay.jar.SetCookies(u, []*http.Cookie{session})
	replay.get("/customers").requireStatus(t, http.StatusFound, "replayed session cookie after logout").
		requireLocation(t, "/login", "replayed session cookie after logout")
}

// Forged POSTs (bogus or missing CSRF token) are refused with 403
// and change nothing; a forged login POST is refused before any
// password check.
func TestScenario_Security_CSRFForgedPostRefused(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	owner.get("/customers").requireStatus(t, http.StatusOK, "GET /customers")

	// Bogus token and missing token: both 403, no customer created.
	owner.postRaw("/customers", url.Values{
		"name": {"عميل مزوّر"}, "csrf_token": {"bogus-token-value"},
	}).requireStatus(t, http.StatusForbidden, "POST /customers with bogus CSRF token")
	owner.postRaw("/customers", url.Values{
		"name": {"عميل مزوّر"},
	}).requireStatus(t, http.StatusForbidden, "POST /customers with no CSRF token")
	owner.get("/customers?q="+url.QueryEscape("مزوّر")).
		requireStatus(t, http.StatusOK, "search for forged customer").
		requireContains(t, "مفيش عملاء مطابقين للبحث ده", "forged customer must not exist")

	// Forged login POST (no form fetch, bogus token): 403 Arabic
	// expiry page, and the correct password does not get in.
	attacker := newScenarioClient(t, shop.base)
	attacker.postRaw("/login", url.Values{
		"slug": {shop.slug}, "login": {shop.ownerLogin},
		"password": {shop.ownerPassword}, "csrf_token": {"bogus-token-value"},
	}).requireStatus(t, http.StatusForbidden, "forged POST /login").
		requireContains(t, "انتهت صلاحية النموذج", "forged POST /login")
	attacker.get("/").requireStatus(t, http.StatusOK, "attacker GET / after forged login").
		requireContains(t, "landing-page", "attacker GET / after forged login").
		requireNotContains(t, "مطبعة السيناريو", "attacker GET / after forged login")
}

// Five wrong passwords lock the login: the sixth attempt is refused
// with 429 and the Arabic lockout message even with the CORRECT
// password, and no session is issued.
func TestScenario_Auth_WrongPasswordLockoutAfterFive(t *testing.T) {
	shop := newScenarioShop(t)
	attacker := newScenarioClient(t, shop.base)
	for i := 1; i <= 5; i++ {
		attacker.login(shop.slug, shop.ownerLogin, "wrong-password").
			requireStatus(t, http.StatusUnauthorized, "wrong-password login attempt").
			requireContains(t, "اسم المستخدم أو كلمة المرور غير صحيحة", "wrong-password login attempt")
	}
	attacker.login(shop.slug, shop.ownerLogin, shop.ownerPassword).
		requireStatus(t, http.StatusTooManyRequests, "correct password while locked out").
		requireContains(t, "محاولات كتير غلط — استنى شوية وحاول تاني", "correct password while locked out")
	attacker.get("/").requireStatus(t, http.StatusOK, "locked-out GET /").
		requireContains(t, "landing-page", "locked-out GET /").
		requireNotContains(t, "مطبعة السيناريو", "locked-out GET /")
}

// Customers: create two كافيه customers, Arabic substring search
// narrows the list, a no-match search says so, and the profile page
// shows the customer with a zero balance and no invoices yet.
func TestScenario_Customers_CreateSearchFilterProfile(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner

	owner.get("/customers").requireStatus(t, http.StatusOK, "GET /customers").
		requireContains(t, "مفيش عملاء مطابقين للبحث ده", "empty customer list")
	for _, c := range []struct{ name, phone string }{
		{"كافيه النيل", "01000000001"},
		{"كافيه الشمس", "01000000002"},
		{"مطعم البحر", "01000000003"},
	} {
		owner.post("/customers", url.Values{"name": {c.name}, "phone": {c.phone}}).
			requireStatus(t, http.StatusSeeOther, "POST /customers "+c.name)
		owner.get("/customers").requireStatus(t, http.StatusOK, "list after create "+c.name)
	}

	// Substring كافيه matches both cafés, not the restaurant.
	both := owner.get("/customers?q="+url.QueryEscape("كافيه")).
		requireStatus(t, http.StatusOK, "search كافيه")
	both.requireContains(t, "كافيه النيل", "search كافيه").
		requireContains(t, "كافيه الشمس", "search كافيه").
		requireNotContains(t, "مطعم البحر", "search كافيه").
		requireContains(t, "العدد: 2", "search كافيه")

	// Narrower substring النيل matches exactly one; phone search too.
	one := owner.get("/customers?q="+url.QueryEscape("النيل")).
		requireStatus(t, http.StatusOK, "search النيل")
	one.requireContains(t, "كافيه النيل", "search النيل").
		requireNotContains(t, "كافيه الشمس", "search النيل").
		requireContains(t, "العدد: 1", "search النيل")
	owner.get("/customers?q=01000000003").requireStatus(t, http.StatusOK, "search by phone").
		requireContains(t, "مطعم البحر", "search by phone")

	// No match: the empty message, count zero.
	owner.get("/customers?q="+url.QueryEscape("مش موجود خالص")).
		requireStatus(t, http.StatusOK, "search with no match").
		requireContains(t, "مفيش عملاء مطابقين للبحث ده", "search with no match").
		requireContains(t, "العدد: 0", "search with no match")

	// Profile via the link rendered in the list.
	href := regexp.MustCompile(`href="(/customers/[0-9a-f]+)">كافيه النيل<`).
		FindStringSubmatch(one.body)
	if href == nil {
		t.Fatalf("search النيل: no profile link for كافيه النيل:\n%s", one.body)
	}
	owner.get(href[1]).requireStatus(t, http.StatusOK, "GET customer profile").
		requireContains(t, "كافيه النيل", "customer profile").
		requireContains(t, "01000000001", "customer profile").
		requireContains(t, "الرصيد: <strong>0.00 جنيه</strong>", "customer profile").
		requireContains(t, "مفيش فواتير للعميل ده لحد دلوقتي", "customer profile")
}

// A customer name carrying a script payload is stored but rendered
// escaped everywhere (list + profile) — never as live markup.
func TestScenario_Security_StoredXSSCustomerNameEscaped(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	payload := `<script>alert(1)</script>`
	owner.get("/customers").requireStatus(t, http.StatusOK, "GET /customers")
	owner.post("/customers", url.Values{"name": {payload}, "phone": {"01000000009"}}).
		requireStatus(t, http.StatusSeeOther, "POST /customers with script name")

	list := owner.get("/customers?q=01000000009").
		requireStatus(t, http.StatusOK, "list with script-named customer")
	list.requireNotContains(t, payload, "customer list must escape the name").
		requireContains(t, "&lt;script&gt;alert(1)&lt;/script&gt;", "customer list shows escaped name")

	href := regexp.MustCompile(`href="(/customers/[0-9a-f]+)">`).FindStringSubmatch(list.body)
	if href == nil {
		t.Fatalf("list: no profile link:\n%s", list.body)
	}
	owner.get(href[1]).requireStatus(t, http.StatusOK, "profile of script-named customer").
		requireNotContains(t, payload, "customer profile must escape the name").
		requireContains(t, "&lt;script&gt;alert(1)&lt;/script&gt;", "customer profile shows escaped name")
}

// SQL-injection-shaped search text is just search text: it matches
// nothing, leaks no other customer, breaks nothing, and normal use
// continues afterwards.
func TestScenario_Security_SQLInjectionSearchHarmless(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	owner.get("/customers").requireStatus(t, http.StatusOK, "GET /customers")
	owner.post("/customers", url.Values{"name": {"عميل حقيقي"}, "phone": {"01000000007"}}).
		requireStatus(t, http.StatusSeeOther, "POST /customers")

	for _, q := range []string{
		`' OR '1'='1`,
		`'; DROP TABLE customers; --`,
		`%`,
		`_`,
	} {
		owner.get("/customers?q="+url.QueryEscape(q)).
			requireStatus(t, http.StatusOK, "injection-shaped search "+q).
			requireContains(t, "مفيش عملاء مطابقين للبحث ده", "injection-shaped search "+q).
			requireNotContains(t, "عميل حقيقي", "injection-shaped search "+q)
	}

	// The table and the customer survive; creating still works.
	owner.get("/customers?q="+url.QueryEscape("حقيقي")).
		requireStatus(t, http.StatusOK, "normal search after injection attempts").
		requireContains(t, "عميل حقيقي", "normal search after injection attempts")
	owner.post("/customers", url.Values{"name": {"عميل تاني"}, "phone": {"01000000008"}}).
		requireStatus(t, http.StatusSeeOther, "POST /customers after injection attempts")
	owner.get("/customers").requireContains(t, "العدد: 2", "customer count after injection attempts")
}

// Quotations: create one for a registered customer (open count and
// total move), convert it (status flips to اتحوّل, open figures drop
// back), and a second convert is refused in Arabic.
func TestScenario_Quotations_CreateConvert(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner

	owner.get("/customers").requireStatus(t, http.StatusOK, "GET /customers")
	owner.post("/customers", url.Values{"name": {"كافيه النيل"}, "phone": {"01000000001"}}).
		requireStatus(t, http.StatusSeeOther, "POST /customers")

	page := owner.get("/quotations").requireStatus(t, http.StatusOK, "GET /quotations").
		requireContains(t, "عروض مفتوحة: 0", "empty quotations")
	customerID := regexp.MustCompile(`<option value="([0-9]+)"[^>]*>كافيه النيل</option>`).
		FindStringSubmatch(page.body)
	if customerID == nil {
		t.Fatalf("GET /quotations: customer not offered in the select:\n%s", page.body)
	}
	validUntil := time.Now().AddDate(0, 0, 30).Format("2006-01-02")
	owner.post("/quotations", url.Values{
		"customer_id": {customerID[1]},
		"total":       {"1250.50"},
		"valid_until": {validUntil},
	}).requireStatus(t, http.StatusSeeOther, "POST /quotations")

	page = owner.get("/quotations").requireStatus(t, http.StatusOK, "quotations after create")
	page.requireContains(t, "عروض مفتوحة: 1", "quotations after create").
		requireContains(t, "إجمالي المفتوح: 1250.50 جنيه", "quotations after create").
		requireContains(t, "كافيه النيل", "quotations after create").
		requireContains(t, "مفتوح", "quotations after create")
	convert := regexp.MustCompile(`action="(/quotations/[0-9a-f]+/convert)"`).
		FindStringSubmatch(page.body)
	if convert == nil {
		t.Fatalf("quotations after create: no convert form:\n%s", page.body)
	}

	owner.post(convert[1], url.Values{}).
		requireStatus(t, http.StatusSeeOther, "POST convert quotation")
	owner.get("/quotations").requireStatus(t, http.StatusOK, "quotations after convert").
		requireContains(t, "عروض مفتوحة: 0", "quotations after convert").
		requireContains(t, "إجمالي المفتوح: 0.00 جنيه", "quotations after convert").
		requireContains(t, "اتحوّل", "quotations after convert")

	// Converting again is refused, with the Arabic reason.
	owner.get("/quotations").requireStatus(t, http.StatusOK, "quotations before double convert")
	owner.post(convert[1], url.Values{}).
		requireStatus(t, http.StatusUnprocessableEntity, "double convert").
		requireContains(t, "عرض السعر ده اتحوّل قبل كده", "double convert")
}

// Treasury: wallet with an opening balance, money in and out, and
// the documented manual-movement rule: a manual 'out' movement is
// NOT balance-checked (it may record an overdraft or a correction —
// see store.AddMovement), so the balance can go negative by hand.
// The sufficient-balance refusal lives on expenses and is asserted
// in TestScenario_ExpensesSuppliers_BasicFlow.
func TestScenario_Treasury_WalletAndMovements(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner

	owner.get("/treasury").requireStatus(t, http.StatusOK, "GET /treasury").
		requireContains(t, "مفيش محافظ لسه", "empty treasury")
	owner.post("/treasury/wallets", url.Values{
		"name": {"خزنة المحل"}, "kind": {"cash"}, "opening_balance": {"1000"},
	}).requireStatus(t, http.StatusSeeOther, "POST /treasury/wallets")

	page := owner.get("/treasury").requireStatus(t, http.StatusOK, "treasury after wallet create")
	page.requireContains(t, "خزنة المحل", "treasury after wallet create").
		requireContains(t, `إجمالي أرصدة المحافظ: <strong><span class="money">1000.00</span> جنيه</strong>`, "treasury after wallet create")
	wallet := regexp.MustCompile(`<option value="([0-9a-f]+)"[^>]*>خزنة المحل`).
		FindStringSubmatch(page.body)
	if wallet == nil {
		t.Fatalf("treasury: wallet not offered in the movement select:\n%s", page.body)
	}

	owner.post("/treasury/movements", url.Values{
		"wallet": {wallet[1]}, "kind": {"in"},
		"amount": {"250.50"}, "label": {"دفعة عميل"},
	}).requireStatus(t, http.StatusSeeOther, "POST movement in")
	owner.get("/treasury").requireStatus(t, http.StatusOK, "treasury after movement in").
		requireContains(t, `إجمالي أرصدة المحافظ: <strong><span class="money">1250.50</span> جنيه</strong>`, "treasury after movement in").
		requireContains(t, "دفعة عميل", "treasury after movement in")

	owner.post("/treasury/movements", url.Values{
		"wallet": {wallet[1]}, "kind": {"out"},
		"amount": {"250.50"}, "label": {"شراء ورق"},
	}).requireStatus(t, http.StatusSeeOther, "POST movement out")
	owner.get("/treasury").requireStatus(t, http.StatusOK, "treasury after movement out").
		requireContains(t, `إجمالي أرصدة المحافظ: <strong><span class="money">1000.00</span> جنيه</strong>`, "treasury after movement out").
		requireContains(t, "شراء ورق", "treasury after movement out")

	// Manual overdraft is allowed by design (corrections/overdrafts
	// are recorded by hand; expenses are the balance-checked path).
	owner.post("/treasury/movements", url.Values{
		"wallet": {wallet[1]}, "kind": {"out"},
		"amount": {"1400"}, "label": {"تسوية يدوية"},
	}).requireStatus(t, http.StatusSeeOther, "POST manual overdraft movement")
	owner.get("/treasury").requireStatus(t, http.StatusOK, "treasury after manual overdraft").
		requireContains(t, `إجمالي أرصدة المحافظ: <strong><span class="money">-400.00</span> جنيه</strong>`, "manual overdraft recorded")
}

// Suppliers + expenses basics: add a supplier, pay an expense from a
// wallet, and see both the expense total and the wallet balance move;
// a non-numeric amount is refused in Arabic.
func TestScenario_ExpensesSuppliers_BasicFlow(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner

	owner.get("/suppliers").requireStatus(t, http.StatusOK, "GET /suppliers").
		requireContains(t, "مفيش موردين لسه", "empty suppliers")
	owner.post("/suppliers", url.Values{"name": {"مورد الورق"}, "phone": {"01000000005"}}).
		requireStatus(t, http.StatusSeeOther, "POST /suppliers")
	owner.get("/suppliers").requireStatus(t, http.StatusOK, "suppliers after create").
		requireContains(t, "مورد الورق", "suppliers after create").
		requireContains(t, "إجمالي اللي علينا للموردين: <strong>0.00 جنيه</strong>", "suppliers after create")

	owner.get("/treasury").requireStatus(t, http.StatusOK, "GET /treasury")
	owner.post("/treasury/wallets", url.Values{
		"name": {"خزنة المحل"}, "kind": {"cash"}, "opening_balance": {"500"},
	}).requireStatus(t, http.StatusSeeOther, "POST /treasury/wallets")

	page := owner.get("/expenses").requireStatus(t, http.StatusOK, "GET /expenses").
		requireContains(t, "مفيش مصروفات لسه", "empty expenses")
	wallet := regexp.MustCompile(`<option value="([0-9a-f]+)"[^>]*>خزنة المحل`).
		FindStringSubmatch(page.body)
	if wallet == nil {
		t.Fatalf("expenses: wallet not offered in the picker:\n%s", page.body)
	}

	// Non-numeric amount: Arabic refusal, nothing recorded.
	owner.post("/expenses", url.Values{
		"label": {"حبر"}, "amount": {"مش رقم"}, "wallet": {wallet[1]},
	}).requireStatus(t, http.StatusUnprocessableEntity, "expense with non-numeric amount").
		requireContains(t, "اكتب مبلغ المصروف بالجنيه صح", "expense with non-numeric amount")

	// Over-balance expense: refused in Arabic, nothing recorded,
	// wallet untouched. (This is where the sufficient-balance rule
	// lives; manual treasury movements may overdraw by design.)
	owner.get("/expenses").requireStatus(t, http.StatusOK, "expenses before over-balance attempt")
	owner.post("/expenses", url.Values{
		"label": {"ماكينة جديدة"}, "amount": {"600"}, "wallet": {wallet[1]},
	}).requireStatus(t, http.StatusUnprocessableEntity, "over-balance expense").
		requireContains(t, "رصيد المحفظة مش كافي للمصروف ده", "over-balance expense")
	owner.get("/expenses").requireStatus(t, http.StatusOK, "expenses after refused over-balance").
		requireNotContains(t, "ماكينة جديدة", "refused expense not recorded")
	owner.get("/treasury").requireStatus(t, http.StatusOK, "treasury after refused expense").
		requireContains(t, `إجمالي أرصدة المحافظ: <strong><span class="money">500.00</span> جنيه</strong>`, "wallet untouched by refused expense")

	owner.get("/expenses").requireStatus(t, http.StatusOK, "expenses before valid create")
	owner.post("/expenses", url.Values{
		"label": {"حبر ماكينة"}, "amount": {"120.25"}, "wallet": {wallet[1]},
	}).requireStatus(t, http.StatusSeeOther, "POST /expenses")
	owner.get("/expenses").requireStatus(t, http.StatusOK, "expenses after create").
		requireContains(t, "حبر ماكينة", "expenses after create").
		requireContains(t, "إجمالي المصروفات: <strong>120.25 جنيه</strong>", "expenses after create")
	owner.get("/treasury").requireStatus(t, http.StatusOK, "treasury after expense").
		requireContains(t, `إجمالي أرصدة المحافظ: <strong><span class="money">379.75</span> جنيه</strong>`, "wallet debited by expense")
}

// Reports: the page loads for the owner and states the equal-length
// comparison period in words, with the previous period being exactly
// the same number of days immediately before the chosen one.
func TestScenario_Reports_EqualPeriodWording(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner

	owner.get("/reports").requireStatus(t, http.StatusOK, "GET /reports default period").
		requireContains(t, "التقارير", "GET /reports default period").
		requireContains(t, "فترة المقارنة نفس عدد الأيام بالظبط", "GET /reports default period")

	// 2026-12-01..2026-12-07 is 7 days; the equal previous period is
	// 2026-11-24..2026-11-30.
	owner.get("/reports?from=2026-12-01&to=2026-12-07").
		requireStatus(t, http.StatusOK, "GET /reports explicit period").
		requireContains(t, "الفترة: <bdi>2026-12-01</bdi> لحد <bdi>2026-12-07</bdi>", "explicit period wording").
		requireContains(t, "فترة المقارنة نفس عدد الأيام بالظبط: 2026-11-24 لحد 2026-11-30", "equal previous period").
		requireContains(t, "الملخص والمقارنة", "reports summary section").
		requireContains(t, "التحصيلات بمكوناتها", "reports collections section")
}

// D1 regression (found by this suite, batch 1; fixed in PR #101):
// the bootstrapped super-admin's forced password change must block
// tenant management too — otherwise whoever holds the bootstrap
// password can create tenants before the change is forced.
// requireSuperAdmin now enforces must_change like RequireAuth, so
// GET /admin/tenants redirects to /change-password. See
// docs/user-scenarios-checklist.md.
func TestScenario_Auth_SuperAdminMustChangeBlocksAdminTenants(t *testing.T) {
	base := scenarioServer(t)
	admin := newScenarioClient(t, base)
	admin.mustLogin("system", "admin", scenarioBootPassword)

	admin.get("/admin/tenants").
		requireStatus(t, http.StatusFound, "GET /admin/tenants before forced change").
		requireLocation(t, "/change-password", "GET /admin/tenants before forced change")
}
