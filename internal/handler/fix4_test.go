// FIX-4 tests (Instinct finding 4 [P1]): honest logout, Secure cookies
// over HTTPS only, and a bounded + pruned failed-login counter.
//
// These tests are in package handler (not handler_test) because the
// lockout test touches s.failed directly, as the brief allows.
package handler

import (
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
)

// fix4TestPassword is the seeded admin password for FIX-4 tests (same
// value as the handler_test helpers use; this file is in package
// handler so it cannot reuse their const).
const fix4TestPassword = "admin-secret-123"

// openFix4DB opens a fresh tenant DB in a temp dir and seeds one admin
// user (same seed as the handler_test helpers; this file is in package
// handler so it cannot reuse them).
func openFix4DB(t *testing.T) *sql.DB {
	t.Helper()
	sqldb, err := db.Open(t.TempDir() + "/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqldb.Close() })
	hash, err := auth.HashPassword(fix4TestPassword)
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

// fix4Mux wires the auth routes the way cmd/server/main.go wires them.
func fix4Mux(srv *Server) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("GET /favicon.ico", Favicon)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("/change-password", srv.ChangePassword)
	return mux
}

// fix4NoRedirectClient returns a client that does not follow redirects,
// so tests can assert on 302 responses directly.
func fix4NoRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// fix4ExtractCSRFToken returns the hidden csrf_token value rendered
// into a form page (login or home).
func fix4ExtractCSRFToken(t *testing.T, body string) string {
	t.Helper()
	re := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no csrf_token hidden field in form")
	}
	return m[1]
}

// fix4GetLoginCSRF fetches GET /login with client and returns the
// pf_csrf double-submit cookie and the hidden-field token.
func fix4GetLoginCSRF(t *testing.T, client *http.Client, baseURL string) (*http.Cookie, string) {
	t.Helper()
	resp, err := client.Get(baseURL + "/login")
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
	return cookie, fix4ExtractCSRFToken(t, string(body))
}

// fix4LoginSession logs in with client and returns the pf_session cookie.
func fix4LoginSession(t *testing.T, client *http.Client, baseURL string) *http.Cookie {
	t.Helper()
	cookie, token := fix4GetLoginCSRF(t, client, baseURL)
	form := url.Values{"login": {"admin"}, "password": {fix4TestPassword}, "csrf_token": {token}}
	req, err := http.NewRequest(http.MethodPost, baseURL+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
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

// fix4GetLogoutCSRF fetches GET / with the session cookie and returns
// the per-session CSRF token rendered into the logout form.
func fix4GetLogoutCSRF(t *testing.T, client *http.Client, baseURL string, sessionCookie *http.Cookie) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/", nil)
	req.AddCookie(sessionCookie)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	return fix4ExtractCSRFToken(t, string(body))
}

// fix4PostLogout posts the logout form with the per-session token.
func fix4PostLogout(t *testing.T, client *http.Client, baseURL string, sessionCookie *http.Cookie, token string) *http.Response {
	t.Helper()
	form := url.Values{"csrf_token": {token}}
	req, err := http.NewRequest(http.MethodPost, baseURL+"/logout", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(sessionCookie)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// fix4SessionCount returns the number of rows in sessions.
func fix4SessionCount(t *testing.T, sqldb *sql.DB) int {
	t.Helper()
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// fix4CookieCleared reports whether resp clears the named cookie
// (Set-Cookie with a negative MaxAge).
func fix4CookieCleared(resp *http.Response, name string) bool {
	for _, c := range resp.Cookies() {
		if c.Name == name && c.MaxAge < 0 {
			return true
		}
	}
	return false
}

// TestLogoutReportsFailureWhenSessionDeleteFails checks that logout is
// honest: when the session row cannot be deleted, logout answers 500
// and does NOT clear the pf_session cookie (and does not redirect to
// /login as if it had succeeded). A healthy database still logs out
// with 302 to /login and a cleared cookie.
func TestLogoutReportsFailureWhenSessionDeleteFails(t *testing.T) {
	sqldb := openFix4DB(t)
	// Make ONLY the delete fail: a BEFORE DELETE trigger aborts the
	// DELETE in auth.DeleteSession, while the SELECTs the CSRF check
	// needs still succeed. A closed DB would fail earlier (the CSRF
	// token lookup errors first), so it cannot exercise the delete
	// path — see the closed-DB sub-case below.
	if _, err := sqldb.Exec(
		`CREATE TRIGGER fail_session_delete BEFORE DELETE ON sessions
		 BEGIN SELECT RAISE(ABORT, 'session delete blocked'); END;`,
	); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(fix4Mux(New(sqldb)))
	defer ts.Close()
	client := fix4NoRedirectClient()

	sessionCookie := fix4LoginSession(t, client, ts.URL)
	if n := fix4SessionCount(t, sqldb); n != 1 {
		t.Fatalf("sessions after login = %d, want 1", n)
	}
	token := fix4GetLogoutCSRF(t, client, ts.URL, sessionCookie)

	// The delete fails: 500, cookie NOT cleared, session survives.
	resp := fix4PostLogout(t, client, ts.URL, sessionCookie, token)
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("POST /logout with failing delete status = %d, want 500", resp.StatusCode)
	}
	if fix4CookieCleared(resp, "pf_session") {
		t.Error("POST /logout with failing delete cleared the pf_session cookie, want it kept")
	}
	if loc := resp.Header.Get("Location"); loc == "/login" {
		t.Error("POST /logout with failing delete redirected to /login, want no success redirect")
	}
	if n := fix4SessionCount(t, sqldb); n != 1 {
		t.Fatalf("sessions after failed logout = %d, want 1 (must survive)", n)
	}

	// The session still grants access after the failed logout.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(sessionCookie)
	homeResp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	homeResp.Body.Close()
	if homeResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / after failed logout status = %d, want 200", homeResp.StatusCode)
	}

	// With the trigger dropped (healthy DB) the same logout succeeds:
	// 302 to /login, cookie cleared, session deleted.
	if _, err := sqldb.Exec(`DROP TRIGGER fail_session_delete`); err != nil {
		t.Fatal(err)
	}
	token = fix4GetLogoutCSRF(t, client, ts.URL, sessionCookie)
	resp = fix4PostLogout(t, client, ts.URL, sessionCookie, token)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /logout with healthy DB status = %d, want 302", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/login" {
		t.Fatalf("POST /logout with healthy DB Location = %q, want %q", loc, "/login")
	}
	if !fix4CookieCleared(resp, "pf_session") {
		t.Error("POST /logout with healthy DB did not clear the pf_session cookie")
	}
	if n := fix4SessionCount(t, sqldb); n != 0 {
		t.Fatalf("sessions after successful logout = %d, want 0", n)
	}
}

// TestLogoutClosedDBReportsFailure checks the closed-DB case from the
// brief: a server whose tenant DB is closed answers POST /logout with
// 500 and does not clear the pf_session cookie. (The failure surfaces
// at the CSRF token lookup, before DeleteSession is reached, so this
// case passes with or without the FIX-4 change; the trigger case in
// TestLogoutReportsFailureWhenSessionDeleteFails is the one that pins
// the new behaviour.)
func TestLogoutClosedDBReportsFailure(t *testing.T) {
	sqldb := openFix4DB(t)
	ts := httptest.NewServer(fix4Mux(New(sqldb)))
	defer ts.Close()
	client := fix4NoRedirectClient()
	sqldb.Close()

	dummy := &http.Cookie{Name: "pf_session", Value: strings.Repeat("a", 64)}
	form := url.Values{"csrf_token": {"whatever"}}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/logout", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(dummy)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("POST /logout with closed DB status = %d, want 500", resp.StatusCode)
	}
	if fix4CookieCleared(resp, "pf_session") {
		t.Error("POST /logout with closed DB cleared the pf_session cookie, want it kept")
	}
}

// TestSecureCookieOnlyOverHTTPS checks that the pf_session cookie (set
// on login, cleared on logout) and the pf_csrf cookie carry the Secure
// flag exactly when the request is over HTTPS: present on a TLS server,
// absent on a plain-HTTP server.
func TestSecureCookieOnlyOverHTTPS(t *testing.T) {
	// Plain HTTP: no Secure anywhere.
	sqldb := openFix4DB(t)
	plain := httptest.NewServer(fix4Mux(New(sqldb)))
	defer plain.Close()
	plainClient := fix4NoRedirectClient()

	csrfCookie, _ := fix4GetLoginCSRF(t, plainClient, plain.URL)
	if csrfCookie.Secure {
		t.Error("GET /login over plain HTTP set pf_csrf with Secure, want no Secure flag")
	}
	sessionCookie := fix4LoginSession(t, plainClient, plain.URL)
	if sessionCookie.Secure {
		t.Error("POST /login over plain HTTP set pf_session with Secure, want no Secure flag")
	}
	token := fix4GetLogoutCSRF(t, plainClient, plain.URL, sessionCookie)
	logoutResp := fix4PostLogout(t, plainClient, plain.URL, sessionCookie, token)
	defer logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusFound {
		t.Fatalf("POST /logout over plain HTTP status = %d, want 302", logoutResp.StatusCode)
	}
	for _, c := range logoutResp.Cookies() {
		if c.Name == "pf_session" && c.Secure {
			t.Error("POST /logout over plain HTTP cleared pf_session with Secure, want no Secure flag")
		}
	}

	// HTTPS: Secure on every cookie.
	sqldbTLS := openFix4DB(t)
	tls := httptest.NewTLSServer(fix4Mux(New(sqldbTLS)))
	defer tls.Close()
	tlsClient := tls.Client()
	tlsClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	csrfCookie, _ = fix4GetLoginCSRF(t, tlsClient, tls.URL)
	if !csrfCookie.Secure {
		t.Error("GET /login over HTTPS set pf_csrf without Secure, want the Secure flag")
	}
	sessionCookie = fix4LoginSession(t, tlsClient, tls.URL)
	if !sessionCookie.Secure {
		t.Error("POST /login over HTTPS set pf_session without Secure, want the Secure flag")
	}
	token = fix4GetLogoutCSRF(t, tlsClient, tls.URL, sessionCookie)
	logoutResp = fix4PostLogout(t, tlsClient, tls.URL, sessionCookie, token)
	defer logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusFound {
		t.Fatalf("POST /logout over HTTPS status = %d, want 302", logoutResp.StatusCode)
	}
	clearedSecure := false
	for _, c := range logoutResp.Cookies() {
		if c.Name == "pf_session" && c.MaxAge < 0 {
			clearedSecure = c.Secure
		}
	}
	if !clearedSecure {
		t.Error("POST /logout over HTTPS cleared pf_session without Secure, want the Secure flag (or the browser will not clear it)")
	}
}

// TestFailedLoginCounterBoundedAndPruned checks the lockout map stays
// bounded (at most 1000 keys) and stale keys are pruned: a key whose
// failures are all older than the 15-minute lockout window must be
// gone from the map after a recordFailure/isLocked call for another
// key, while a key with a recent failure survives.
func TestFailedLoginCounterBoundedAndPruned(t *testing.T) {
	sqldb := openFix4DB(t)
	srv := New(sqldb)

	// More than 1000 distinct keys: the map must stay capped at 1000.
	for i := 0; i < 1100; i++ {
		srv.recordFailure(fmt.Sprintf("key-%d", i))
	}
	srv.mu.Lock()
	n := len(srv.failed)
	srv.mu.Unlock()
	if n > 1000 {
		t.Fatalf("len(failed) after 1100 distinct keys = %d, want <= 1000", n)
	}

	// A stale key (all failures older than 15 min) is pruned by a
	// recordFailure call for another key.
	srv.mu.Lock()
	srv.failed["stale"] = []time.Time{time.Now().Add(-16 * time.Minute)}
	srv.mu.Unlock()
	srv.recordFailure("some-other-key")
	srv.mu.Lock()
	_, stalePresent := srv.failed["stale"]
	srv.mu.Unlock()
	if stalePresent {
		t.Error("stale key (failures all older than 15 min) still in failed map after recordFailure for another key")
	}

	// The same pruning happens on an isLocked call, and a key with a
	// recent failure survives the prune.
	srv.mu.Lock()
	srv.failed["stale-2"] = []time.Time{time.Now().Add(-20 * time.Minute)}
	srv.failed["fresh"] = []time.Time{time.Now().Add(-time.Minute)}
	srv.mu.Unlock()
	if srv.isLocked("yet-another-key") {
		t.Error("isLocked(unseen key) = true, want false")
	}
	srv.mu.Lock()
	_, stale2Present := srv.failed["stale-2"]
	_, freshPresent := srv.failed["fresh"]
	srv.mu.Unlock()
	if stale2Present {
		t.Error("stale key still in failed map after isLocked for another key")
	}
	if !freshPresent {
		t.Error("fresh key (failure 1 min ago) was pruned from the failed map, want it kept")
	}
}
