package main

import (
	"crypto/rand"
	"database/sql"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"github.com/mattn/go-isatty"
)

// listenWithFallback binds host:port, trying the next ports (up to
// +10) when the requested one is busy — the double-click case where
// another copy is already running. Port 0 keeps ephemeral behaviour
// for tests. Only address-in-use errors fall through.
func listenWithFallback(host, port string) (net.Listener, int, error) {
	p, err := strconv.Atoi(port)
	if err != nil || p < 0 || p > 65535 {
		return nil, 0, fmt.Errorf("invalid PORT %q", port)
	}
	attempts := 1
	if p != 0 {
		attempts = 11
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(p+i)))
		if err == nil {
			return ln, ln.Addr().(*net.TCPAddr).Port, nil
		}
		lastErr = err
		if !strings.Contains(err.Error(), "address already in use") &&
			!strings.Contains(err.Error(), "Only one usage of each socket address") {
			return nil, 0, err
		}
	}
	return nil, 0, fmt.Errorf("ports %d-%d all busy: %w", p, p+10, lastErr)
}

func browserCommand(goos, url string) (string, []string, bool) {
	switch goos {
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", url}, true
	case "darwin":
		return "open", []string{url}, true
	case "linux":
		return "xdg-open", []string{url}, true
	}
	return "", nil, false
}

// startBrowserProcess is a seam for tests.
var startBrowserProcess = func(name string, args []string) error {
	return exec.Command(name, args...).Start()
}

// maybeOpenBrowser opens url in the default browser on startup.
// It is NOT gated on a TTY: double-clicking from a Linux file
// manager (or macOS Finder) has no terminal, and the browser
// opening is the whole point there. The only opt-out is
// PRINTFLOW_NO_BROWSER=1, which tests and headless servers set.
// (The initial-password print stays TTY-only — separate gate.)
func maybeOpenBrowser(noBrowser bool, url string) {
	if noBrowser {
		return
	}
	name, args, ok := browserCommand(runtime.GOOS, url)
	if !ok {
		return
	}
	_ = startBrowserProcess(name, args)
}

const passwordAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"

func generateFirstPassword() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	var b strings.Builder
	for i, c := range raw {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(passwordAlphabet[int(c)%len(passwordAlphabet)])
	}
	return b.String(), nil
}

func writeFirstLogin(path, password string) error {
	content := "PrintFlow Go - first login / أول دخول\n" +
		"Tenant slug / معرف المطبعة: system\n" +
		"Username / اسم المستخدم: admin\n" +
		"Password / كلمة المرور: " + password + "\n" +
		"You will be asked to change it at first login. Delete this file after changing it.\n" +
		"هيطلب منك تغييرها عند أول دخول. امسح الملف ده بعد ما تغيرها.\n"
	// Remove any leftover first so the secret is never written
	// into a pre-existing loose-permission file, then create
	// exclusively at 0600.
	_ = os.Remove(path)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// isInteractive reports whether stdout is a real terminal
// (double-click console). Explicit TTY check via go-isatty
// (already an indirect dependency): a character device such as
// /dev/null or a redirected log file is NOT interactive, so the
// initial password never prints into ordinary redirected output.
func isInteractive() bool { return isInteractiveFile(os.Stdout) }

func isInteractiveFile(f *os.File) bool {
	return isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd())
}

// printFirstLogin shows the generated initial password ONLY on an
// interactive console; ordinary redirected output does not contain it —
// first-login.txt (0600) is the source there.
func printFirstLogin(w io.Writer, interactive bool, password, path string) {
	fmt.Fprintln(w, "==================================================")
	fmt.Fprintln(w, "First login / أول دخول:")
	fmt.Fprintln(w, "  Tenant slug / معرف المطبعة: system")
	fmt.Fprintln(w, "  Username / اسم المستخدم: admin")
	if interactive {
		fmt.Fprintf(w, "  Password / كلمة المرور: %s\n", password)
	}
	fmt.Fprintf(w, "Saved in %s - change it at first login; the file is deleted automatically after the change.\n", path)
	fmt.Fprintln(w, "==================================================")
}

// cleanupFirstLogin removes first-login.txt once the super-admin
// password has been changed (must_change cleared).
func cleanupFirstLogin(systemDB *sql.DB, path string) {
	var mustChange int
	err := systemDB.QueryRow("SELECT must_change FROM super_admins WHERE login='admin'").Scan(&mustChange)
	if err == nil && mustChange == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.Printf("WARNING: could not delete first-login file %s: %v - delete it manually", path, err)
		}
	}
}
