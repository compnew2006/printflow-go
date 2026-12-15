package main

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Double-click run: no SESSION_SECRET, no PRINTFLOW_ADMIN_PASSWORD.
// Server must start, create first-login.txt, and that password must
// log in as system/admin (forced change page).
func TestDoubleClickFirstRunLogin(t *testing.T) {
	bin := buildScenarioBinary(t)
	dataDir := filepath.Join(t.TempDir(), "data")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	env := []string{}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "SESSION_SECRET=") || strings.HasPrefix(kv, "PRINTFLOW_ADMIN_PASSWORD=") || strings.HasPrefix(kv, "HOST=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, "PORT=0", "DATA_DIR="+dataDir, "PRINTFLOW_NO_BROWSER=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	port := waitForListeningLine(t, stdout)
	base := "http://127.0.0.1:" + strconv.Itoa(port)

	b, err := os.ReadFile(filepath.Join(dataDir, "first-login.txt"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`Password / كلمة المرور: (\S+)`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("no password in first-login.txt:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "session-secret")); err != nil {
		t.Fatal(err)
	}

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	resp, err := client.Get(base + "/login")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	csrf := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindSubmatch(body)
	if csrf == nil {
		t.Fatalf("no csrf in login page")
	}
	resp, err = client.PostForm(base+"/login", url.Values{
		"csrf_token": {string(csrf[1])},
		"slug":       {"system"},
		"login":      {"admin"},
		"password":   {string(m[1])},
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Request.URL.Path, "change-password") {
		t.Fatalf("login -> %d %s\n%s", resp.StatusCode, resp.Request.URL, body)
	}
}

// TestBinaryFindsDataNextToItselfFromOtherCwd (Instinct v0.6.0):
// launching the binary from a different working directory (shortcut,
// file manager, another folder) with no DATA_DIR must create/use the
// data folder NEXT TO THE BINARY, never a fresh one in the cwd.
func TestBinaryFindsDataNextToItselfFromOtherCwd(t *testing.T) {
	built := buildScenarioBinary(t)
	installDir := t.TempDir()
	bin := filepath.Join(installDir, "printflow")
	raw, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	otherCwd := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = otherCwd
	env := []string{}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "SESSION_SECRET=") || strings.HasPrefix(kv, "DATA_DIR=") ||
			strings.HasPrefix(kv, "PRINTFLOW_ADMIN_PASSWORD=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, "PORT=0", "PRINTFLOW_NO_BROWSER=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	_ = waitForListeningLine(t, stdout)
	if _, err := os.Stat(filepath.Join(installDir, "data", "system.db")); err != nil {
		t.Fatalf("data not created next to binary: %v", err)
	}
	if _, err := os.Stat(filepath.Join(otherCwd, "data")); !os.IsNotExist(err) {
		t.Fatalf("data leaked into cwd %s (err=%v)", otherCwd, err)
	}
}
