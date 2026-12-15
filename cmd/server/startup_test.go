package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListenWithFallbackSkipsBusyPort(t *testing.T) {
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	port := first.Addr().(*net.TCPAddr).Port
	ln, got, err := listenWithFallback("127.0.0.1", fmt.Sprint(port))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if got != port+1 {
		t.Fatalf("got %d want %d", got, port+1)
	}
}

func TestBrowserCommand(t *testing.T) {
	cases := map[string]string{"windows": "rundll32", "darwin": "open", "linux": "xdg-open"}
	for goos, want := range cases {
		name, args, ok := browserCommand(goos, "http://localhost:8080")
		if !ok || name != want || !strings.Contains(strings.Join(args, " "), "http://localhost:8080") {
			t.Fatalf("%s: %s %v %v", goos, name, args, ok)
		}
	}
	if _, _, ok := browserCommand("plan9", "http://x"); ok {
		t.Fatal("unknown OS should not open")
	}
}

func TestFirstLoginFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "first-login.txt")
	pw, err := generateFirstPassword()
	if err != nil || len(pw) < 12 {
		t.Fatalf("%q %v", pw, err)
	}
	if err := writeFirstLogin(path, pw); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), pw) || !strings.Contains(string(b), "admin") {
		t.Fatalf("%s", b)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("perm %o", info.Mode().Perm())
	}
}

func TestFirstLoginPasswordPrintedOnlyInteractive(t *testing.T) {
	var buf strings.Builder
	printFirstLogin(&buf, false, "Gen-Pass-123", "/data/first-login.txt")
	if strings.Contains(buf.String(), "Gen-Pass-123") {
		t.Fatalf("password printed to non-TTY output:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "first-login.txt") {
		t.Fatalf("non-TTY output should point at file:\n%s", buf.String())
	}
	buf.Reset()
	printFirstLogin(&buf, true, "Gen-Pass-123", "/data/first-login.txt")
	if !strings.Contains(buf.String(), "Gen-Pass-123") {
		t.Fatalf("interactive output should show password:\n%s", buf.String())
	}
}

func TestWriteFirstLoginTightensExistingPerms(t *testing.T) {
	path := filepath.Join(t.TempDir(), "first-login.txt")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeFirstLogin(path, "pw"); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("perm %o want 600", info.Mode().Perm())
	}
}

func TestIsInteractiveFileRequiresRealTTY(t *testing.T) {
	// /dev/null (NUL on Windows) is a character device but NOT a
	// terminal: the old ModeCharDevice check wrongly called it
	// interactive, so a password could print into redirected output.
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	if isInteractiveFile(devNull) {
		t.Fatal("character device that is not a TTY must not be interactive")
	}
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isInteractiveFile(f) {
		t.Fatal("regular file must not be interactive")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if isInteractiveFile(w) {
		t.Fatal("pipe must not be interactive")
	}
}

func TestMaybeOpenBrowserDoesNotRequireTTY(t *testing.T) {
	// Linux file-manager double-click has no terminal: browser
	// auto-open must not be gated on TTY (only the initial
	// password print is). Test stdout here is not a TTY.
	if isInteractive() {
		t.Skip("stdout is a TTY; this test proves the no-TTY path")
	}
	var opened []string
	orig := startBrowserProcess
	startBrowserProcess = func(name string, args []string) error {
		opened = append([]string{name}, args...)
		return nil
	}
	defer func() { startBrowserProcess = orig }()
	maybeOpenBrowser(false, "http://localhost:8080")
	if len(opened) == 0 {
		t.Fatal("browser not opened without TTY; double-click from file manager would show nothing")
	}
	opened = nil
	maybeOpenBrowser(true, "http://localhost:8080")
	if len(opened) != 0 {
		t.Fatalf("PRINTFLOW_NO_BROWSER must suppress open, got %v", opened)
	}
}
