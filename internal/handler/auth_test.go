package handler_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
// server will wire them.
func newTestServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	return httptest.NewServer(mux)
}

// postLogin posts credentials to /login without following redirects.
func postLogin(t *testing.T, ts *httptest.Server, login, password string) *http.Response {
	t.Helper()
	form := url.Values{"login": {login}, "password": {password}}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.PostForm(ts.URL+"/login", form)
	if err != nil {
		t.Fatal(err)
	}
	return resp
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

	// Logout revokes the session and clears the cookie.
	logoutReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	logoutResp, err := client.Do(logoutReq)
	if err != nil {
		t.Fatal(err)
	}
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
	staleResp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer staleResp.Body.Close()
	if staleResp.StatusCode != http.StatusFound {
		t.Fatalf("GET / with revoked cookie status = %d, want 302", staleResp.StatusCode)
	}
	if loc := staleResp.Header.Get("Location"); loc != "/login" {
		t.Fatalf("GET / with revoked cookie Location = %q, want %q", loc, "/login")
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

// TestUserFromRequest checks the session lookup helper directly: a valid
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
