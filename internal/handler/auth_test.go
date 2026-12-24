package handler_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/handler"
)

const testPassword = "admin-secret-123"

// openTestDB opens a fresh tenant DB in a temp dir and seeds one admin user.
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	sqldb, err := db.Open(t.TempDir() + "/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqldb.Close() })
	hash, err := auth.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		"INSERT INTO users (public_id, login, password_hash, name, role, must_change) VALUES (?, ?, ?, ?, 'admin', 0)",
		"0123456789abcdef01234567", "admin", hash, "Admin",
	); err != nil {
		t.Fatal(err)
	}
	return sqldb
}

// newTestServer builds a mux with the auth routes wired as the real
// server wires them in cmd/server/main.go (exact-match home, explicit
// favicon 204, unknown paths 404).
func newTestServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("GET /favicon.ico", handler.Favicon)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("/change-password", srv.ChangePassword)
	return httptest.NewServer(mux)
}

// noRedirectClient returns a client that does not follow redirects,
// so tests can assert on 302 responses directly.
func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// extractCSRFToken returns the hidden csrf_token value rendered into a
// form page (login or home).
func extractCSRFToken(t *testing.T, body string) string {
	t.Helper()
	re := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no csrf_token hidden field in form")
	}
	return m[1]
}

// getLoginCSRF fetches GET /login and returns the pf_csrf double-submit
// cookie and the hidden-field token rendered into the form.
func getLoginCSRF(t *testing.T, ts *httptest.Server) (*http.Cookie, string) {
	t.Helper()
	resp, err := http.DefaultClient.Get(ts.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pf_csrf" {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("GET /login set no pf_csrf cookie")
	}
	if cookie.Value == "" {
		t.Fatal("pf_csrf cookie is empty")
	}
	return cookie, extractCSRFToken(t, string(body))
}

// getLogoutCSRF fetches GET / (protected home) with the session cookie
// and returns the per-session CSRF token rendered into the logout form.
func getLogoutCSRF(t *testing.T, ts *httptest.Server, sessionCookie *http.Cookie) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(sessionCookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	return extractCSRFToken(t, string(body))
}

// postForm posts url-encoded form with the given cookies, without
// following redirects.
func postForm(t *testing.T, url string, form url.Values, cookies []*http.Cookie) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// postLogin posts credentials to /login without following redirects,
// fetching the double-submit CSRF cookie and token from GET /login
// first, like a real browser would.
func postLogin(t *testing.T, ts *httptest.Server, login, password string) *http.Response {
	t.Helper()
	cookie, token := getLoginCSRF(t, ts)
	form := url.Values{"login": {login}, "password": {password}, "csrf_token": {token}}
	return postForm(t, ts.URL+"/login", form, []*http.Cookie{cookie})
}

// loginSession logs in and returns the pf_session cookie.
func loginSession(t *testing.T, ts *httptest.Server) *http.Cookie {
	t.Helper()
	resp := postLogin(t, ts, "admin", testPassword)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /login status = %d, want 302; body: %s", resp.StatusCode, body)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			return c
		}
	}
	t.Fatal("POST /login set no pf_session cookie")
	return nil
}

// sessionCount returns the number of rows in sessions.
func sessionCount(t *testing.T, sqldb *sql.DB) int {
	t.Helper()
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestLoginSetsCookieAndLogoutRevokes is the brief's acceptance test:
// login sets the pf_session cookie, the protected home page accepts it,
// logout revokes it, and the old cookie no longer grants access.
func TestLoginSetsCookieAndLogoutRevokes(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	resp := postLogin(t, ts, "admin", testPassword)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /login status = %d, want 302; body: %s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Fatalf("POST /login Location = %q, want %q", loc, "/")
	}
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("POST /login set no pf_session cookie")
	}
	if sessionCookie.Value == "" {
		t.Fatal("pf_session cookie is empty")
	}
	if !sessionCookie.HttpOnly {
		t.Error("pf_session cookie is not HttpOnly")
	}
	if sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("pf_session SameSite = %v, want Lax", sessionCookie.SameSite)
	}
	if sessionCookie.Path != "/" {
		t.Errorf("pf_session Path = %q, want %q", sessionCookie.Path, "/")
	}
	if sessionCookie.MaxAge != 12*60*60 {
		t.Errorf("pf_session MaxAge = %d, want %d (12h)", sessionCookie.MaxAge, 12*60*60)
	}

	// The stored session must hold a hash of the token, never the raw token.
	var storedHash string
	if err := sqldb.QueryRow("SELECT token_hash FROM sessions").Scan(&storedHash); err != nil {
		t.Fatalf("read stored session: %v", err)
	}
	if storedHash == sessionCookie.Value {
		t.Fatal("sessions.token_hash stores the raw token, want a hash")
	}
	wantHash := sha256.Sum256([]byte(sessionCookie.Value))
	if storedHash != hex.EncodeToString(wantHash[:]) {
		t.Fatal("sessions.token_hash is not the SHA-256 hex of the cookie token")
	}

	// Protected home accepts the cookie.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(sessionCookie)
	homeResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	homeResp.Body.Close()
	if homeResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / with cookie status = %d, want 200", homeResp.StatusCode)
	}

	// Logout revokes the session and clears the cookie. The logout form
	// carries the per-session CSRF token rendered by GET /.
	logoutToken := getLogoutCSRF(t, ts, sessionCookie)
	logoutForm := url.Values{"csrf_token": {logoutToken}}
	logoutResp := postForm(t, ts.URL+"/logout", logoutForm, []*http.Cookie{sessionCookie})
	defer logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusFound {
		t.Fatalf("POST /logout status = %d, want 302", logoutResp.StatusCode)
	}
	if loc := logoutResp.Header.Get("Location"); loc != "/login" {
		t.Fatalf("POST /logout Location = %q, want %q", loc, "/login")
	}
	cleared := false
	for _, c := range logoutResp.Cookies() {
		if c.Name == "pf_session" && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("POST /logout did not clear the pf_session cookie")
	}
	var remaining int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("sessions remaining after logout = %d, want 0", remaining)
	}

	// The old cookie no longer grants access.
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(sessionCookie)
	staleResp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer staleResp.Body.Close()
	// A revoked cookie is just an anonymous visitor now: the public
	// landing page, never the dashboard.
	if staleResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / with revoked cookie status = %d, want 200 landing", staleResp.StatusCode)
	}
	staleBody, _ := io.ReadAll(staleResp.Body)
	if !strings.Contains(string(staleBody), "landing-page") {
		t.Fatalf("GET / with revoked cookie is not the landing page:\n%s", staleBody)
	}
}

// TestLoginWrongPasswordReturnsGeneric401 checks the failure path: a
// wrong password is a 401 carrying the generic message, with no hint
// about whether the login exists.
func TestLoginWrongPasswordReturnsGeneric401(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	for _, tc := range []struct{ login, password string }{
		{"admin", "wrong-password"},
		{"nobody", "whatever"},
		{"admin", ""},                      // empty password: same generic failure
		{"admin", strings.Repeat("x", 73)}, // over bcrypt's 72-byte limit
	} {
		resp := postLogin(t, ts, tc.login, tc.password)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("POST /login (%q) status = %d, want 401", tc.login, resp.StatusCode)
		}
		if !strings.Contains(string(body), "اسم المستخدم أو كلمة المرور غير صحيحة") {
			t.Errorf("POST /login (%q) body %q lacks the generic failure message", tc.login, body)
		}
		for _, c := range resp.Cookies() {
			if c.Name == "pf_session" && c.Value != "" {
				t.Errorf("POST /login (%q) set a session cookie on failure", tc.login)
			}
		}
	}
}

// TestLoginLockoutAfterFiveFailures checks the lockout: 5 failed logins
// for one login+IP within 15 minutes lock the account out with 429,
// even with the correct password, until the window passes.
func TestLoginLockoutAfterFiveFailures(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	for i := 0; i < 5; i++ {
		resp := postLogin(t, ts, "admin", "wrong-password")
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("failure %d: status = %d, want 401", i+1, resp.StatusCode)
		}
	}
	// 6th attempt, correct password this time, must still be locked out.
	resp := postLogin(t, ts, "admin", testPassword)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("6th attempt status = %d, want 429; body: %s", resp.StatusCode, body)
	}
	// A different login from the same IP is not locked out.
	resp = postLogin(t, ts, "nobody", "whatever")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("other login status = %d, want 401 (not locked out)", resp.StatusCode)
	}
}

// TestFaviconDoesNotRotateLoginCSRF is the FIX-2 regression test for
// Instinct finding 2 [P0]: a browser's automatic /favicon.ico request
// after loading /login must not rotate the login CSRF token. The
// favicon request gets a bare 204 (no Set-Cookie), so a POST /login
// carrying the ORIGINAL token still authenticates (401 for bad
// credentials, not 403 for a stale token).
func TestFaviconDoesNotRotateLoginCSRF(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	cookie, token := getLoginCSRF(t, ts)

	// The browser's automatic favicon fetch, like a real browser would
	// make after loading /login (it sends the cookies for the origin).
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/favicon.ico", nil)
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("GET /favicon.ico status = %d, want 204", resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_csrf" {
			t.Fatalf("GET /favicon.ico set a pf_csrf cookie (%q), want none", c.Value)
		}
	}

	// The ORIGINAL token must still be valid: bad credentials are a 401
	// (generic failure), not a 403 (stale CSRF token).
	form := url.Values{"login": {"admin"}, "password": {"wrong-password"}, "csrf_token": {token}}
	resp = postForm(t, ts.URL+"/login", form, []*http.Cookie{cookie})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login with original token status = %d, want 401; body: %s", resp.StatusCode, body)
	}
}

// TestLoginGETReusesCSRFToken checks that GET /login reuses the
// existing pf_csrf cookie value instead of minting a fresh token on
// every GET, so a form rendered in a first tab stays valid after a
// second tab (or a redirect) loads /login again.
func TestLoginGETReusesCSRFToken(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	cookie, token := getLoginCSRF(t, ts)

	// A second GET /login carrying the cookie from the first must render
	// the SAME token, and must re-set the SAME cookie value.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/login", nil)
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second GET /login status = %d, want 200", resp.StatusCode)
	}
	if got := extractCSRFToken(t, string(body)); got != token {
		t.Fatalf("second GET /login rendered token %q, want the first token %q", got, token)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_csrf" && c.Value != token {
			t.Fatalf("second GET /login set pf_csrf cookie %q, want %q", c.Value, token)
		}
	}
}

// TestUnknownPathIs404WithoutCSRF checks that an unknown path gets the
// mux default 404: not the login page, not a redirect, and no pf_csrf
// cookie.
func TestUnknownPathIs404WithoutCSRF(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	resp, err := noRedirectClient().Get(ts.URL + "/no-such-path")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /no-such-path status = %d, want 404", resp.StatusCode)
	}
	if strings.Contains(string(body), `<form method="post" action="/login">`) {
		t.Fatal("GET /no-such-path body contains the login form, want a plain 404")
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_csrf" {
			t.Fatalf("GET /no-such-path set a pf_csrf cookie (%q), want none", c.Value)
		}
	}
}

// cookie resolves to the user, an unknown token resolves to nothing, and
// an expired session resolves to nothing.
func TestUserFromRequest(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	resp := postLogin(t, ts, "admin", testPassword)
	defer resp.Body.Close()
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("no session cookie from login")
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(sessionCookie)
	user, err := auth.UserFromRequest(req, sqldb)
	if err != nil {
		t.Fatalf("UserFromRequest(valid cookie): %v", err)
	}
	if user == nil || user.Login != "admin" || user.Role != "admin" {
		t.Fatalf("UserFromRequest(valid cookie) = %+v, want admin/admin", user)
	}

	// Unknown token.
	badReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	badReq.AddCookie(&http.Cookie{Name: "pf_session", Value: strings.Repeat("a", 64)})
	user, err = auth.UserFromRequest(badReq, sqldb)
	if err != nil {
		t.Fatalf("UserFromRequest(unknown token): %v", err)
	}
	if user != nil {
		t.Fatalf("UserFromRequest(unknown token) = %+v, want nil", user)
	}

	// Expired session.
	if _, err := sqldb.Exec(
		"UPDATE sessions SET expires_at = '2000-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	user, err = auth.UserFromRequest(req, sqldb)
	if err != nil {
		t.Fatalf("UserFromRequest(expired session): %v", err)
	}
	if user != nil {
		t.Fatalf("UserFromRequest(expired session) = %+v, want nil", user)
	}
}

// TestLoginCSRFProtection checks the double-submit CSRF guard on
// POST /login: no token, a wrong token, or a token without its cookie
// all get 403 before any authentication (and create no session, and do
// not count toward lockout); a valid token proceeds to authentication.
func TestLoginCSRFProtection(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	creds := url.Values{"login": {"admin"}, "password": {testPassword}}

	// No token at all.
	resp := postForm(t, ts.URL+"/login", creds, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /login without CSRF token status = %d, want 403", resp.StatusCode)
	}
	if n := sessionCount(t, sqldb); n != 0 {
		t.Fatalf("sessions after CSRF-less login = %d, want 0", n)
	}

	// Valid cookie, wrong form token.
	cookie, token := getLoginCSRF(t, ts)
	wrong := url.Values{"login": {"admin"}, "password": {testPassword}, "csrf_token": {"attacker-token"}}
	resp = postForm(t, ts.URL+"/login", wrong, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /login with wrong CSRF token status = %d, want 403", resp.StatusCode)
	}
	if n := sessionCount(t, sqldb); n != 0 {
		t.Fatalf("sessions after forged login = %d, want 0", n)
	}

	// Valid form token, no cookie.
	validNoCookie := url.Values{"login": {"admin"}, "password": {testPassword}, "csrf_token": {token}}
	resp = postForm(t, ts.URL+"/login", validNoCookie, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /login with token but no cookie status = %d, want 403", resp.StatusCode)
	}

	// Valid token proceeds past CSRF: a wrong password is a 401, not a 403.
	badCreds := url.Values{"login": {"admin"}, "password": {"wrong-password"}, "csrf_token": {token}}
	resp = postForm(t, ts.URL+"/login", badCreds, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login with valid token, wrong password status = %d, want 401", resp.StatusCode)
	}

	// And the correct password still logs in afterwards: the 403s above
	// did not count toward lockout.
	resp = postLogin(t, ts, "admin", testPassword)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /login with valid token status = %d, want 302", resp.StatusCode)
	}
	if n := sessionCount(t, sqldb); n != 1 {
		t.Fatalf("sessions after valid login = %d, want 1", n)
	}
}

// TestLogoutCSRFProtection checks the per-session CSRF guard on
// POST /logout: without a valid token the request gets 403 and the
// session SURVIVES; with the token rendered by GET / the session is
// deleted.
func TestLogoutCSRFProtection(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	sessionCookie := loginSession(t, ts)
	if n := sessionCount(t, sqldb); n != 1 {
		t.Fatalf("sessions after login = %d, want 1", n)
	}

	// No token at all: 403, session survives.
	resp := postForm(t, ts.URL+"/logout", url.Values{}, []*http.Cookie{sessionCookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /logout without CSRF token status = %d, want 403", resp.StatusCode)
	}
	if n := sessionCount(t, sqldb); n != 1 {
		t.Fatalf("sessions after CSRF-less logout = %d, want 1 (must survive)", n)
	}

	// Wrong token: 403, session survives.
	wrong := url.Values{"csrf_token": {"attacker-token"}}
	resp = postForm(t, ts.URL+"/logout", wrong, []*http.Cookie{sessionCookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /logout with wrong CSRF token status = %d, want 403", resp.StatusCode)
	}
	if n := sessionCount(t, sqldb); n != 1 {
		t.Fatalf("sessions after forged logout = %d, want 1 (must survive)", n)
	}

	// The session still grants access after both rejected logouts.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(sessionCookie)
	homeResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	homeResp.Body.Close()
	if homeResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / after rejected logouts status = %d, want 200", homeResp.StatusCode)
	}

	// Valid per-session token: 302 and the session is deleted.
	token := getLogoutCSRF(t, ts, sessionCookie)
	valid := url.Values{"csrf_token": {token}}
	resp = postForm(t, ts.URL+"/logout", valid, []*http.Cookie{sessionCookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /logout with valid CSRF token status = %d, want 302", resp.StatusCode)
	}
	if n := sessionCount(t, sqldb); n != 0 {
		t.Fatalf("sessions after valid logout = %d, want 0", n)
	}
}

// TestLoginCSRF403ShowsArabicPageWithLoginLink checks the login CSRF
// failure page (FIX-2b): a POST /login with a wrong CSRF token (or no
// pf_csrf cookie) still gets 403, but the body must be an Arabic RTL
// HTML page with a link back to the login form — not the bare English
// word "forbidden" on a white page (Instinct follow-up: his image 1).
func TestLoginCSRF403ShowsArabicPageWithLoginLink(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	creds := url.Values{"login": {"admin"}, "password": {testPassword}}

	// Case 1: no pf_csrf cookie at all.
	resp := postForm(t, ts.URL+"/login", creds, nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	checkLoginCSRF403Page(t, resp, string(body), "no CSRF cookie")

	// Case 2: valid cookie, wrong form token.
	cookie, _ := getLoginCSRF(t, ts)
	wrong := url.Values{"login": {"admin"}, "password": {testPassword}, "csrf_token": {"attacker-token"}}
	resp = postForm(t, ts.URL+"/login", wrong, []*http.Cookie{cookie})
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	checkLoginCSRF403Page(t, resp, string(body), "wrong CSRF token")
}

// checkLoginCSRF403Page asserts the login CSRF-failure page contract:
// status 403, HTML content type, an Arabic message, a link back to
// /login, and no bare "forbidden" page.
func checkLoginCSRF403Page(t *testing.T, resp *http.Response, body, label string) {
	t.Helper()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /login (%s) status = %d, want 403", label, resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("POST /login (%s) Content-Type = %q, want \"text/html; charset=utf-8\"", label, ct)
	}
	if strings.TrimSpace(body) == "forbidden" {
		t.Errorf("POST /login (%s) body is the bare \"forbidden\" text", label)
	}
	if !strings.Contains(body, "<html") {
		t.Errorf("POST /login (%s) body is not HTML: %q", label, body)
	}
	if !strings.Contains(body, "انتهت صلاحية النموذج") {
		t.Errorf("POST /login (%s) body has no Arabic expiry message: %q", label, body)
	}
	if !strings.Contains(body, `href="/login"`) {
		t.Errorf("POST /login (%s) body has no link back to /login: %q", label, body)
	}
}
