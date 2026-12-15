package main

import (
	"crypto/rand"
	"database/sql"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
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

// maybeOpenBrowser opens url in the default browser for interactive
// double-click runs only: disabled by PRINTFLOW_NO_BROWSER=1 and
// when stdout is not a terminal (tests, services, pipes).
func maybeOpenBrowser(noBrowser bool, url string) {
	if noBrowser {
		return
	}
	if info, err := os.Stdout.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return
	}
	name, args, ok := browserCommand(runtime.GOOS, url)
	if !ok {
		return
	}
	_ = exec.Command(name, args...).Start()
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
	return os.WriteFile(path, []byte(content), 0o600)
}

// cleanupFirstLogin removes first-login.txt once the super-admin
// password has been changed (must_change cleared).
func cleanupFirstLogin(systemDB *sql.DB, path string) {
	var mustChange int
	err := systemDB.QueryRow("SELECT must_change FROM super_admins WHERE login='admin'").Scan(&mustChange)
	if err == nil && mustChange == 0 {
		_ = os.Remove(path)
	}
}
