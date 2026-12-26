package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/config"
	"printflow-go/internal/db"
	"printflow-go/internal/tenant"
)

func TestConfigDefaults(t *testing.T) {
	t.Setenv("PORT", "")
	t.Setenv("DATA_DIR", "")
	// SESSION_SECRET is required by config.Load; the brief's test does not
	// set it, so set a dummy value here to exercise the defaults under test.
	t.Setenv("SESSION_SECRET", "test-secret")
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != "8080" || filepath.Base(cfg.DataDir) != "data" {
		t.Fatalf("defaults: %+v", cfg)
	}
}

// TestRealServerCommandServesLogin runs the REAL server binary as a
// subprocess and proves it actually serves HTTP: GET /login returns the
// login form and GET / serves an anonymous visitor the landing page, while
// the process stays alive (it must not exit on its own after printing
// that it is listening).
func TestRealServerCommandServesLogin(t *testing.T) {
	base, exited := startRealServer(t, filepath.Join(t.TempDir(), "data"))

	// GET /login -> 200 with the login form.
	resp, err := http.Get(base + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read /login body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login: status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), `<form method="post" action="/login">`) {
		t.Fatalf("GET /login: body does not contain the login form:\n%s", body)
	}

	// GET / with no session -> 200 public landing page with pricing,
	// and no cookie (never rotates a login CSRF token).
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err = noRedirect.Get(base + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read / body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /: status = %d, want 200 landing", resp.StatusCode)
	}
	if !strings.Contains(string(body), "landing-page") || !strings.Contains(string(body), "999 جنيه") {
		t.Fatalf("GET /: body is not the landing page with pricing:\n%s", body)
	}
	if len(resp.Cookies()) != 0 {
		t.Fatalf("GET /: set cookies %v, want none", resp.Cookies())
	}

	// GET /favicon.ico -> 204, no Set-Cookie (FIX-2: the browser's
	// automatic favicon fetch must not rotate the login CSRF token).
	resp, err = http.Get(base + "/favicon.ico")
	if err != nil {
		t.Fatalf("GET /favicon.ico: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("GET /favicon.ico: status = %d, want 204", resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_csrf" {
			t.Fatalf("GET /favicon.ico: set a pf_csrf cookie, want none")
		}
	}

	// GET /no-such-path -> 404, not the login page.
	resp, err = noRedirect.Get(base + "/no-such-path")
	if err != nil {
		t.Fatalf("GET /no-such-path: %v", err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read /no-such-path body: %v", err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /no-such-path: status = %d, want 404", resp.StatusCode)
	}
	if strings.Contains(string(body), `<form method="post" action="/login">`) {
		t.Fatalf("GET /no-such-path: body contains the login form, want a plain 404")
	}

	// Task 38: the generic 404 is the Arabic error page (no stack,
	// path, or version), and /robots.txt denies crawling by default.
	if !strings.Contains(string(body), "الصفحة مش موجودة") {
		t.Fatalf("GET /no-such-path: body is not the generic Arabic error page:\n%s", body)
	}
	for _, leak := range []string{"panic", "/home/", "go1."} {
		if strings.Contains(string(body), leak) {
			t.Fatalf("GET /no-such-path leaks %q:\n%s", leak, body)
		}
	}
	resp, err = http.Get(base + "/robots.txt")
	if err != nil {
		t.Fatalf("GET /robots.txt: %v", err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read /robots.txt body: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "User-agent: *") ||
		!strings.Contains(string(body), "Disallow: /") {
		t.Fatalf("GET /robots.txt = %d %q, want 200 deny-all", resp.StatusCode, body)
	}

	// Task L2 wiring: the live client is served as a same-origin
	// static file (CSP default-src 'self', no inline script), and the
	// status-fragment route is registered behind auth (anon -> 302
	// /login, not 404).
	resp, err = http.Get(base + "/static/live.js")
	if err != nil {
		t.Fatalf("GET /static/live.js: %v", err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read /static/live.js body: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "EventSource") {
		t.Fatalf("GET /static/live.js: status = %d, want 200 with the live client; body: %s",
			resp.StatusCode, body)
	}
	// The Arabic validation client is wired the same way: pages
	// reference /static/validate.js, so the real server must serve
	// it (200 with the embedded client), not 404.
	resp, err = http.Get(base + "/static/validate.js")
	if err != nil {
		t.Fatalf("GET /static/validate.js: %v", err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read /static/validate.js body: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "__printflowValidate") {
		t.Fatalf("GET /static/validate.js: status = %d, want 200 with the validation client; body: %s",
			resp.StatusCode, body)
	}
	resp, err = noRedirect.Get(base + "/orders/aaaaaaaaaaaaaaaaaaaaaaaa/status-fragment")
	if err != nil {
		t.Fatalf("GET status-fragment: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Fatalf("anon GET status-fragment: status = %d -> %q, want 302 /login (route wired, auth required)",
			resp.StatusCode, resp.Header.Get("Location"))
	}

	// The server must still be running: it must not have exited on its own.
	select {
	case err := <-exited:
		t.Fatalf("server exited on its own (err=%v); it must keep serving", err)
	default:
	}
}

// TestRealServerAdminTenantsWired proves the tenant-admin routes are
// registered in cmd/server (FIX-WIRE, Instinct Stage 1A blocker 1):
// a super-admin logged in over HTTP against the real server binary
// gets the tenants page, the limits and suspend POSTs are reachable,
// and an anonymous visitor is redirected to /login with no tenant
// data in the response.
func TestRealServerAdminTenantsWired(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed the system DB the way the handler tests do: one provisioned
	// tenant plus a super-admin (must_change off), then close it so the
	// server subprocess owns the data dir.
	sysdb, err := db.OpenSystem(filepath.Join(dataDir, "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dataDir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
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
	if err := sysdb.Close(); err != nil {
		t.Fatal(err)
	}

	base, _ := startRealServer(t, dataDir)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	// Anonymous GET /admin/tenants -> 302 to /login, no tenant data.
	resp, err := noRedirect.Get(base + "/admin/tenants")
	if err != nil {
		t.Fatalf("anonymous GET /admin/tenants: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read anonymous /admin/tenants body: %v", err)
	}
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("anonymous GET /admin/tenants: status = 200, want a redirect to /login")
	}
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Errorf("anonymous GET /admin/tenants: status = %d Location = %q, want 302 /login",
			resp.StatusCode, resp.Header.Get("Location"))
	}
	if strings.Contains(string(body), "Tenant A") || strings.Contains(string(body), "إدارة المطابع") {
		t.Errorf("anonymous GET /admin/tenants leaked tenant data:\n%s", body)
	}

	// Log in as the super-admin like a browser: fetch the login form's
	// double-submit CSRF cookie + token, then post the reserved slug
	// "system" (the super-admin login path).
	resp, err = http.Get(base + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read /login body: %v", err)
	}
	var csrfCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pf_csrf" {
			csrfCookie = c
		}
	}
	if csrfCookie == nil {
		t.Fatal("GET /login set no pf_csrf cookie")
	}
	token := extractFormCSRFToken(t, string(body))

	form := url.Values{
		"slug": {"system"}, "login": {"superadmin"},
		"password": {"super-secret"}, "csrf_token": {token},
	}
	req, err := http.NewRequest(http.MethodPost, base+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(csrfCookie)
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatalf("POST /login: %v", err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read POST /login body: %v", err)
	}
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /login as super-admin: status = %d, want 302; body: %s", resp.StatusCode, body)
	}
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("POST /login as super-admin set no pf_session cookie")
	}

	// Super-admin GET /admin/tenants -> 200 with the tenants page
	// (404 before FIX-WIRE wired the route).
	req, err = http.NewRequest(http.MethodGet, base+"/admin/tenants", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(sessionCookie)
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatalf("super-admin GET /admin/tenants: %v", err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read super-admin /admin/tenants body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("super-admin GET /admin/tenants: status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "إدارة المطابع") || !strings.Contains(string(body), "Tenant A") {
		t.Fatalf("super-admin GET /admin/tenants: body lacks the tenants page / seeded tenant:\n%s", body)
	}

	// The limits and suspend POSTs are wired too (inside the Task 8
	// RequireCSRF wrap, so they carry the page's per-session token).
	sessionToken := extractFormCSRFToken(t, string(body))
	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{"/admin/tenants/aa/limits", url.Values{"max_users": {"7"}, "csrf_token": {sessionToken}}},
		{"/admin/tenants/aa/suspend", url.Values{"csrf_token": {sessionToken}}},
	} {
		req, err := http.NewRequest(http.MethodPost, base+tc.path, strings.NewReader(tc.form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(sessionCookie)
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatalf("super-admin POST %s: %v", tc.path, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatalf("read POST %s body: %v", tc.path, err)
		}
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/admin/tenants" {
			t.Fatalf("super-admin POST %s: status = %d Location = %q, want 302 /admin/tenants; body: %s",
				tc.path, resp.StatusCode, resp.Header.Get("Location"), body)
		}
	}
}

// TestRealServerBootstrapSuperAdmin proves the first super-admin
// bootstrap (FIX-BOOT, Instinct Stage 1A blocker 3): on a fresh data
// dir with PRINTFLOW_ADMIN_PASSWORD set, the real server creates login
// "admin", and logging in over HTTP (reserved slug "system") reaches
// the forced password-change page.
func TestRealServerBootstrapSuperAdmin(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	base, _ := startRealServer(t, dataDir, "PRINTFLOW_ADMIN_PASSWORD=first-boot-pass-1")
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	// Fetch the login form's double-submit CSRF cookie + token.
	resp, err := http.Get(base + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read /login body: %v", err)
	}
	var csrfCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pf_csrf" {
			csrfCookie = c
		}
	}
	if csrfCookie == nil {
		t.Fatal("GET /login set no pf_csrf cookie")
	}
	token := extractFormCSRFToken(t, string(body))

	form := url.Values{
		"slug": {"system"}, "login": {"admin"},
		"password": {"first-boot-pass-1"}, "csrf_token": {token},
	}
	req, err := http.NewRequest(http.MethodPost, base+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(csrfCookie)
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatalf("POST /login: %v", err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read POST /login body: %v", err)
	}
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /login as bootstrapped admin: status = %d, want 302; body: %s", resp.StatusCode, body)
	}
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("POST /login as bootstrapped admin set no pf_session cookie")
	}

	// must_change=1: GET / is blocked with a redirect to
	// /change-password, and that page renders the change form.
	req, err = http.NewRequest(http.MethodGet, base+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(sessionCookie)
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatalf("GET / as bootstrapped admin: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/change-password" {
		t.Fatalf("GET / as bootstrapped admin: status = %d Location = %q, want 302 /change-password",
			resp.StatusCode, resp.Header.Get("Location"))
	}

	req, err = http.NewRequest(http.MethodGet, base+"/change-password", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(sessionCookie)
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatalf("GET /change-password: %v", err)
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read /change-password body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /change-password: status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	for _, field := range []string{`name="current_password"`, `name="new_password"`, `name="confirm_password"`} {
		if !strings.Contains(string(body), field) {
			t.Fatalf("GET /change-password body lacks %s; body: %s", field, body)
		}
	}
}

// extractFormCSRFToken returns the hidden csrf_token value rendered
// into a form page.
func extractFormCSRFToken(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no csrf_token hidden field in form:\n%s", body)
	}
	return m[1]
}

// The scenario binary is built once per test run (sync.Once) and
// shared by every startRealServer call: rebuilding + relinking it
// per scenario, plus bcrypt cost 12 inside each subprocess, pushed
// this package to 582.9s locally — at go test's 10-minute timeout
// edge (Instinct finding هـ, 2026-12-14). The binary is built with
// -tags printflow_testcost (bcrypt MinCost in the subprocess only;
// production builds never set the tag). Data dirs stay per-test.
// scenarioBuildTimeout bounds the once-only scenario binary build.
// 300s, not 120s: on a fully cold Go build cache (fresh CI runner,
// no actions/cache for GOCACHE/GOMODCACHE) the first compile of
// modernc.org/sqlite alone can take minutes (Instinct note on
// #174, 2026-12-14). Warm-cache builds finish in seconds, so the
// larger bound only ever bites a genuinely hung build. If CI is
// added later, cache GOCACHE/GOMODCACHE (e.g. actions/setup-go
// with cache: true) and this bound becomes generous headroom.
const scenarioBuildTimeout = 300 * time.Second

var (
	scenarioBinOnce sync.Once
	scenarioBin     string
	scenarioBinErr  error
	scenarioBinDir  string
)

func buildScenarioBinary(t *testing.T) string {
	t.Helper()
	scenarioBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "printflow-scenario-bin")
		if err != nil {
			scenarioBinErr = err
			return
		}
		scenarioBinDir = dir
		bin := filepath.Join(dir, "printflow-server")
		ctx, cancel := context.WithTimeout(context.Background(), scenarioBuildTimeout)
		defer cancel()
		root, err := repoRootErr()
		if err != nil {
			scenarioBinErr = err
			return
		}
		build := exec.CommandContext(ctx, "go", "build", "-tags", "printflow_testcost", "-o", bin, "./cmd/server")
		build.Dir = root
		if out, err := build.CombinedOutput(); err != nil {
			// Keep the compiler output in the stored error: later
			// tests only see scenarioBinErr, not this first test's log.
			scenarioBinErr = fmt.Errorf("go build ./cmd/server: %w\n%s", err, out)
			return
		}
		scenarioBin = bin
	})
	if scenarioBinErr != nil {
		t.Fatalf("build scenario binary: %v", scenarioBinErr)
	}
	return scenarioBin
}

// startRealServer runs the real server binary (built once, see
// buildScenarioBinary) as a subprocess against dataDir on an
// ephemeral port, returning its base URL and a channel that
// receives the process's exit error. The process is killed at test
// cleanup so a failure path never leaves a stray server behind.
func startRealServer(t *testing.T, dataDir string, extraEnv ...string) (string, <-chan error) {
	t.Helper()
	// Build first: the 60s server-lifetime clock must not tick
	// during the once-only build (allowed scenarioBuildTimeout on a cold cache),
	// or the first scenario's server starts with an expired context.
	bin := buildScenarioBinary(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)

	cmd := exec.CommandContext(ctx, bin)
	// Drop any inherited PRINTFLOW_ADMIN_PASSWORD so only a test that
	// passes it explicitly (FIX-BOOT) bootstraps a super-admin.
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PRINTFLOW_ADMIN_PASSWORD=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env,
		"PORT=0",
		"PRINTFLOW_NO_BROWSER=1",
		"DATA_DIR="+dataDir,
		"SESSION_SECRET=test-secret",
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatalf("StdoutPipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start server binary: %v", err)
	}
	// Reap the process in the background so ProcessState is populated
	// and a self-exit is observable without blocking the test.
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
		cancel()
	})

	port := waitForListeningLine(t, stdout)
	return "http://127.0.0.1:" + strconv.Itoa(port), exited
}

// repoRoot returns the repository root (the directory containing go.mod)
// by walking up from the test's working directory.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := repoRootErr()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func repoRootErr() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("Getwd: %w", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

// waitForListeningLine reads the server's stdout until the
// "PrintFlow Go listening on <addr>" line appears and returns the real
// port from the bound address. It fails the test if the process exits
// before printing it or if no such line arrives in time.
func waitForListeningLine(t *testing.T, stdout io.Reader) int {
	t.Helper()
	lines := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("server stdout closed before the listening line (process exited without serving)")
			}
			t.Logf("server: %s", line)
			const prefix = "PrintFlow Go listening on "
			if !strings.HasPrefix(line, prefix) {
				continue
			}
			addr := strings.TrimPrefix(line, prefix)
			// addr is host:port (e.g. "[::]:12345"); the port is after
			// the last colon.
			i := strings.LastIndex(addr, ":")
			if i < 0 {
				t.Fatalf("listening line has no port: %q", line)
			}
			port, err := strconv.Atoi(addr[i+1:])
			if err != nil || port <= 0 {
				t.Fatalf("listening line has no valid port: %q", line)
			}
			return port
		case <-deadline:
			t.Fatal("timed out waiting for the listening line")
		}
	}
}
