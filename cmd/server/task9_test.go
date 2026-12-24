package main

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"printflow-go/internal/db"
	"printflow-go/internal/tenant"
)

// TestRealServerSecurityHeadersAndStaticCSS proves Task 9's wiring
// in the normal run command (Instinct Stage 1A blocker 2): every
// response — login page, anonymous redirect, 404, and the embedded
// stylesheet — carries CSP / X-Frame-Options / nosniff, and
// GET /static/style.css serves the embedded CSS as text/css.
func TestRealServerSecurityHeadersAndStaticCSS(t *testing.T) {
	base, _ := startRealServer(t, filepath.Join(t.TempDir(), "data"))
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	for _, tc := range []struct {
		path       string
		wantStatus int
	}{
		{"/login", http.StatusOK},
		{"/", http.StatusOK}, // anonymous -> public landing page
		{"/no-such-path", http.StatusNotFound},
		{"/static/style.css", http.StatusOK},
	} {
		resp, err := noRedirect.Get(base + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.wantStatus {
			t.Errorf("GET %s: status = %d, want %d; body: %s", tc.path, resp.StatusCode, tc.wantStatus, body)
		}
		if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
			t.Errorf("GET %s: Content-Security-Policy = %q, want default-src 'self'", tc.path, csp)
		}
		if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("GET %s: X-Frame-Options = %q, want DENY", tc.path, got)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET %s: X-Content-Type-Options = %q, want nosniff", tc.path, got)
		}
		if tc.path == "/static/style.css" {
			if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
				t.Errorf("GET /static/style.css: Content-Type = %q, want text/css", ct)
			}
			if !strings.Contains(string(body), ".kpi-card") || !strings.Contains(string(body), ".tile") {
				t.Errorf("GET /static/style.css: body lacks dashboard styles:\n%s", body)
			}
		}
		if tc.path == "/login" && !strings.Contains(string(body), `<link rel="stylesheet" href="/static/style.css">`) {
			t.Errorf("GET /login: body does not link the external stylesheet (inline <style> would be blocked by CSP):\n%s", body)
		}
	}
}

// runSeedCommand builds the real server binary once per call site
// (via buildServerBinary) and runs it with -seed against dataDir.
func buildServerBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "printflow-server")
	build := exec.Command("go", "build", "-o", bin, "./cmd/server")
	build.Dir = repoRoot(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/server: %v\n%s", err, out)
	}
	return bin
}

func runSeedCommand(t *testing.T, bin, dataDir string, env ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(bin, "-seed")
	// Strip inherited PF_* / SESSION_SECRET so each case controls
	// exactly what the seed sees; -seed must not need SESSION_SECRET.
	base := []string{}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "PF_") || strings.HasPrefix(kv, "SESSION_SECRET=") || strings.HasPrefix(kv, "DATA_DIR=") {
			continue
		}
		base = append(base, kv)
	}
	cmd.Env = append(base, "DATA_DIR="+dataDir)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestSeedCommandSeedsTenantAdminAndExits proves `server -seed`
// end to end: missing env fails, an unknown tenant fails, a valid
// seed creates the per-tenant admin and exits (without serving),
// and a duplicate login fails without resetting the password. The
// password never appears in the output.
func TestSeedCommandSeedsTenantAdminAndExits(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sysdb, err := db.OpenSystem(filepath.Join(dataDir, "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dataDir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	if err := sysdb.Close(); err != nil {
		t.Fatal(err)
	}
	bin := buildServerBinary(t)
	const seedPassword = "seed-pass-123"

	// Missing env -> exit 1 naming the missing vars.
	out, err := runSeedCommand(t, bin, dataDir)
	if err == nil {
		t.Fatalf("-seed with no env succeeded, want exit 1; output: %s", out)
	}
	for _, name := range []string{"PF_TENANT_SLUG", "PF_ADMIN_LOGIN", "PF_ADMIN_PASSWORD"} {
		if !strings.Contains(out, name) {
			t.Errorf("-seed missing-env output lacks %s: %s", name, out)
		}
	}

	// Unknown tenant -> exit 1, no tenant file created.
	out, err = runSeedCommand(t, bin, dataDir,
		"PF_TENANT_SLUG=nope", "PF_ADMIN_LOGIN=boss", "PF_ADMIN_PASSWORD="+seedPassword)
	if err == nil {
		t.Fatalf("-seed unknown tenant succeeded, want exit 1; output: %s", out)
	}
	if !strings.Contains(out, "nope") {
		t.Errorf("-seed unknown-tenant output does not name the slug: %s", out)
	}
	if strings.Contains(out, seedPassword) {
		t.Errorf("-seed unknown-tenant output leaks the password: %s", out)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "tenants", "nope")); !os.IsNotExist(err) {
		t.Errorf("-seed unknown tenant created a tenant directory (stat err = %v)", err)
	}

	// Valid seed -> exit 0, prints slug + login, never the password,
	// and does not start serving (the command returns).
	out, err = runSeedCommand(t, bin, dataDir,
		"PF_TENANT_SLUG=aa", "PF_ADMIN_LOGIN=boss", "PF_ADMIN_PASSWORD="+seedPassword)
	if err != nil {
		t.Fatalf("-seed valid: %v; output: %s", err, out)
	}
	if !strings.Contains(out, "seeded admin boss for tenant aa") {
		t.Errorf("-seed output = %q, want it to name login and tenant", out)
	}
	if strings.Contains(out, seedPassword) {
		t.Errorf("-seed output leaks the password: %s", out)
	}

	// The admin row exists in the tenant DB with must_change=1.
	tdb, err := db.Open(filepath.Join(dataDir, "tenants", "aa", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close()
	var role string
	var mustChange int
	if err := tdb.QueryRow(
		"SELECT role, must_change FROM users WHERE login = ?", "boss",
	).Scan(&role, &mustChange); err != nil {
		t.Fatalf("query seeded admin: %v", err)
	}
	if role != "owner" || mustChange != 1 {
		t.Errorf("seeded admin role/must_change = %q/%d, want owner/1 (tenant creator owns the tenant)", role, mustChange)
	}

	// Duplicate login -> exit 1, clear error, no password reset.
	out, err = runSeedCommand(t, bin, dataDir,
		"PF_TENANT_SLUG=aa", "PF_ADMIN_LOGIN=boss", "PF_ADMIN_PASSWORD=different-pass-2")
	if err == nil {
		t.Fatalf("-seed duplicate login succeeded, want exit 1; output: %s", out)
	}
	if !strings.Contains(out, "boss") || strings.Contains(out, "different-pass-2") {
		t.Errorf("-seed duplicate output unclear or leaks password: %s", out)
	}
}
