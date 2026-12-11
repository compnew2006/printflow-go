package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/config"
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
	if cfg.Port != "8080" || cfg.DataDir != "./data" {
		t.Fatalf("defaults: %+v", cfg)
	}
}

// TestRealServerCommandServesLogin runs the REAL server binary as a
// subprocess and proves it actually serves HTTP: GET /login returns the
// login form and GET / redirects an anonymous visitor to /login, while
// the process stays alive (it must not exit on its own after printing
// that it is listening).
func TestRealServerCommandServesLogin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	tmp := t.TempDir()
	bin := filepath.Join(tmp, "printflow-server")
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/server")
	build.Dir = repoRoot(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/server: %v\n%s", err, out)
	}

	dataDir := filepath.Join(tmp, "data")
	cmd := exec.CommandContext(ctx, bin)
	cmd.Env = append(os.Environ(),
		"PORT=0",
		"DATA_DIR="+dataDir,
		"SESSION_SECRET=test-secret",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server binary: %v", err)
	}
	// Reap the process in the background so ProcessState is populated
	// and a self-exit is observable without blocking the test.
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	// The process must still be running at the end of the test; kill it
	// here so a failure path never leaves a stray server behind.
	defer func() {
		_ = cmd.Process.Kill()
		<-exited
	}()

	port := waitForListeningLine(t, stdout)
	base := "http://127.0.0.1:" + strconv.Itoa(port)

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

	// GET / with no session -> 302 to /login.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err = noRedirect.Get(base + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("GET /: status = %d, want 302", resp.StatusCode)
	}
	loc, err := resp.Location()
	if err != nil {
		t.Fatalf("GET /: no Location header: %v", err)
	}
	if loc.Path != "/login" {
		t.Fatalf("GET /: Location = %q, want /login", loc.Path)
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

	// The server must still be running: it must not have exited on its own.
	select {
	case err := <-exited:
		t.Fatalf("server exited on its own (err=%v); it must keep serving", err)
	default:
	}
}

// repoRoot returns the repository root (the directory containing go.mod)
// by walking up from the test's working directory.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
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
