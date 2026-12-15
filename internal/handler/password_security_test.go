package handler_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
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
	if status, loc := getHome(t, env.ts, other); status != http.StatusFound || loc != "/login" {
		t.Fatalf("other session still valid: %d %q", status, loc)
	}
	if status, loc := getHome(t, env.ts, current); status != http.StatusFound || loc != "/login" {
		t.Fatalf("old current token still valid: %d %q", status, loc)
	}
	if status, _ := getHome(t, env.ts, rotated); status != http.StatusOK {
		t.Fatalf("rotated session home status %d", status)
	}
}
