package handler_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Password change must revoke other sessions, rotate the current one,
// and delete first-login.txt immediately for the super-admin.
func TestPasswordChangeRevokesSessionsRotatesAndDeletesFirstLogin(t *testing.T) {
	env := newTenantEnv(t)
	// Bootstrap super-admin login is "admin" (first-login.txt owner).
	if _, err := env.sysdb.Exec("UPDATE super_admins SET must_change = 1, login = 'admin' WHERE login = 'superadmin'"); err != nil {
		t.Fatal(err)
	}
	firstLogin := filepath.Join(t.TempDir(), "first-login.txt")
	if err := os.WriteFile(firstLogin, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	env.srv.FirstLoginPath = firstLogin

	current := loginSessionSlug(t, env.ts, "system", "admin", "super-secret")
	other := loginSessionSlug(t, env.ts, "system", "admin", "super-secret")
	csrf := getChangePasswordCSRF(t, env.ts, current)
	resp := postChangePassword(t, env.ts, current, "super-secret", "new-super-pass-9", "new-super-pass-9", csrf)
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("change status %d", resp.StatusCode)
	}
	if _, err := os.Stat(firstLogin); !os.IsNotExist(err) {
		t.Fatalf("first-login.txt still exists after change: %v", err)
	}
	var rotated *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			rotated = c
		}
	}
	if rotated == nil || rotated.Value == "" || rotated.Value == current.Value {
		t.Fatal("current session not rotated")
	}
	// Revoked sessions see only the public landing page at /.
	for name, c := range map[string]*http.Cookie{"other": other, "old current": current} {
		status, body := getHomeBody(t, env.ts, c)
		if status != http.StatusOK || !strings.Contains(body, "landing-page") ||
			strings.Contains(body, "لوحة التحكم") {
			t.Fatalf("%s session still valid: status %d", name, status)
		}
	}
	if status, _ := getHome(t, env.ts, rotated); status != http.StatusOK {
		t.Fatalf("rotated session home status %d", status)
	}
}

// While first-login is pending, the login page tells the owner where
// first-login.txt lives (never its contents); after the file is gone
// the hint disappears.
func TestLoginPageFirstLoginHint(t *testing.T) {
	env := newTenantEnv(t)
	firstLogin := filepath.Join(t.TempDir(), "first-login.txt")
	if err := os.WriteFile(firstLogin, []byte("password: DoNotShowMe-123"), 0o600); err != nil {
		t.Fatal(err)
	}
	env.srv.FirstLoginPath = firstLogin
	get := func() string {
		resp, err := http.Get(env.ts.URL + "/login")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	body := get()
	if !strings.Contains(body, firstLogin) {
		t.Fatalf("login page missing first-login path hint:\n%s", body)
	}
	if strings.Contains(body, "DoNotShowMe-123") {
		t.Fatal("login page leaked first-login password")
	}
	// A non-loopback visitor (HOST=0.0.0.0) must not learn the path
	// or that first login is pending.
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	req.RemoteAddr = "192.168.1.50:12345"
	rec := httptest.NewRecorder()
	env.srv.Login(rec, req)
	if strings.Contains(rec.Body.String(), "first-login.txt") {
		t.Fatal("hint disclosed to non-loopback visitor")
	}
	if err := os.Remove(firstLogin); err != nil {
		t.Fatal(err)
	}
	if body := get(); strings.Contains(body, "first-login.txt") {
		t.Fatalf("hint still shown after file deletion:\n%s", body)
	}
}
