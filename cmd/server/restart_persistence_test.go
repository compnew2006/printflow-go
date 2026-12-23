package main

// Data-dir restart persistence (Instinct v0.6.1 queued item 4): the
// double-click promise is that closing the program and opening it
// again reopens the SAME shop — same tenants, same passwords, same
// money. This scenario drives the real binary through a full first
// run (generated first-login password, forced changes, tenant,
// customer, wallet, finalised invoice, part payment into the
// treasury), stops the process, restarts it on the SAME DATA_DIR
// from a different working directory, and asserts every record
// reopens identically: no first-login.txt regenerated, the
// session-secret untouched, changed passwords still the ones that
// log in. A third start on a different empty DATA_DIR must see none
// of it (isolation sanity).
//
// Scope of the stop (Instinct #246 caveat): this proves
// abrupt-stop persistence — closing the console window / killing
// the process — NOT graceful shutdown. The product installs no
// signal handler and never calls http.Server.Shutdown, so there
// is no graceful path to prove: on Unix the interrupt's default
// action terminates the process, and on Windows Signal(os.Interrupt)
// is unsupported so stop() falls back to Kill (TerminateProcess).
// Either way the process ends without cleanup code running, which
// is exactly the double-click user's close-the-window case; the
// records must already be durable on disk before the stop.

import (
	"bytes"
	"context"
	"net/http"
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

// restartServer is one run of the real binary against a DATA_DIR,
// stoppable mid-test (startRealServer only kills at cleanup and
// pins SESSION_SECRET, which would bypass the session-secret file
// lifecycle this scenario exists to prove).
type restartServer struct {
	base    string
	cmd     *exec.Cmd
	exited  chan error
	stopped bool
}

func startRestartServer(t *testing.T, dataDir, cwd string) *restartServer {
	t.Helper()
	bin := buildScenarioBinary(t)
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = cwd
	env := []string{}
	for _, kv := range os.Environ() {
		// No inherited secrets/bootstrap: the first run must behave
		// like a double-click (generated password + session-secret
		// file), and WhatsApp must never reach a real gateway.
		if strings.HasPrefix(kv, "SESSION_SECRET=") ||
			strings.HasPrefix(kv, "PRINTFLOW_ADMIN_PASSWORD=") ||
			strings.HasPrefix(kv, "PRINTFLOW_WHATSAPP_") ||
			strings.HasPrefix(kv, "DATA_DIR=") ||
			strings.HasPrefix(kv, "HOST=") ||
			strings.HasPrefix(kv, "PORT=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env,
		"PORT=0", // ephemeral: the harness reads the real port back
		"DATA_DIR="+dataDir,
		"PRINTFLOW_NO_BROWSER=1",
		"PRINTFLOW_WHATSAPP_GATEWAY_URL=",
		"PRINTFLOW_WHATSAPP_USERNAME=",
		"PRINTFLOW_WHATSAPP_PASSWORD=",
		"PRINTFLOW_WHATSAPP_DEVICE_ID=",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	s := &restartServer{cmd: cmd, exited: make(chan error, 1)}
	go func() { s.exited <- cmd.Wait() }()
	t.Cleanup(func() {
		if !s.stopped {
			_ = cmd.Process.Kill()
			<-s.exited
		}
		cancel()
	})
	s.base = "http://127.0.0.1:" + strconv.Itoa(waitForListeningLine(t, stdout))
	return s
}

// stop ends the process abruptly, the way closing the console
// window does, and waits for it to actually exit, so the restart
// below reopens files no live process still holds. Unix: interrupt
// signal, whose default action terminates the process (the
// product installs no signal handler, so no cleanup runs).
// Windows: Signal(os.Interrupt) is unsupported (only Kill is), so
// fall back to Kill. Neither path is a graceful shutdown — this
// scenario proves abrupt-stop (window close / kill) persistence
// only, on every platform.
func (s *restartServer) stop(t *testing.T) {
	t.Helper()
	if err := s.cmd.Process.Signal(os.Interrupt); err != nil {
		if err := s.cmd.Process.Kill(); err != nil {
			t.Fatalf("stop server (interrupt unsupported, kill failed): %v", err)
		}
	}
	select {
	case <-s.exited:
		s.stopped = true
	case <-time.After(15 * time.Second):
		t.Fatal("server did not exit within 15s of stop")
	}
}

func readFirstLoginPassword(t *testing.T, dataDir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dataDir, "first-login.txt"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`Password / كلمة المرور: (\S+)`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("no password in first-login.txt:\n%s", b)
	}
	return string(m[1])
}

func TestDataDirRestartPersistence(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	const (
		tenantName  = "مطبعة إعادة التشغيل"
		tenantSlug  = "restart-shop"
		customer    = "عميل إعادة التشغيل"
		customerTel = "01000000042"
		walletName  = "خزنة إعادة التشغيل"
		moveLabel   = "دفعة قبل إعادة التشغيل"
	)

	// --- First run: build the shop through real UI paths. ---
	first := startRestartServer(t, dataDir, t.TempDir())
	generated := readFirstLoginPassword(t, dataDir)
	secretBefore, err := os.ReadFile(filepath.Join(dataDir, "session-secret"))
	if err != nil {
		t.Fatal(err)
	}

	super := newScenarioClient(t, first.base)
	super.mustLogin("system", "admin", generated)
	super.mustChangePassword(generated, scenarioSuperPassword)
	if _, err := os.Stat(filepath.Join(dataDir, "first-login.txt")); !os.IsNotExist(err) {
		t.Fatalf("first-login.txt still present after password change (err=%v)", err)
	}
	scenarioCreateTenant(t, super, tenantName, tenantSlug, "owner", scenarioTenantInitPassword)

	owner := newScenarioClient(t, first.base)
	owner.mustLogin(tenantSlug, "owner", scenarioTenantInitPassword)
	owner.mustChangePassword(scenarioTenantInitPassword, scenarioOwnerPassword)

	profile, _ := scenarioCreateCustomer(t, owner, customer, customerTel)

	owner.get("/treasury").requireStatus(t, http.StatusOK, "GET /treasury")
	owner.post("/treasury/wallets", url.Values{
		"name": {walletName}, "kind": {"cash"}, "opening_balance": {"1000"},
	}).requireStatus(t, http.StatusSeeOther, "POST /treasury/wallets")
	page := owner.get("/treasury").requireStatus(t, http.StatusOK, "treasury after wallet")
	wallet := regexp.MustCompile(`<option value="([0-9a-f]+)"[^>]*>` + walletName).
		FindStringSubmatch(page.body)
	if wallet == nil {
		t.Fatalf("treasury: wallet not offered in the movement select:\n%s", page.body)
	}
	owner.post("/treasury/movements", url.Values{
		"wallet": {wallet[1]}, "kind": {"in"},
		"amount": {"250.50"}, "label": {moveLabel},
	}).requireStatus(t, http.StatusSeeOther, "POST movement in")

	// Finalised invoice for the customer: 2 x 50.00 + 14% VAT = 114.00,
	// part-paid 50.00 cash into the wallet (treasury 1250.50 + 50).
	scenarioMustAddLine(t, owner, scenarioServicesLine("بند إعادة التشغيل", "2", "50.00"))
	invoiceID := scenarioDraftInvoiceID(t, owner)
	draft := owner.get("/invoices/"+invoiceID).
		requireStatus(t, http.StatusOK, "draft invoice")
	customerID := regexp.MustCompile(`<option value="([0-9]+)"[^>]*>` + customer + `</option>`).
		FindStringSubmatch(draft.body)
	if customerID == nil {
		t.Fatalf("draft invoice: customer not offered in the picker:\n%s", draft.body)
	}
	owner.post("/invoices/"+invoiceID+"/customer", url.Values{
		"customer_id": {customerID[1]},
	}).requireStatus(t, http.StatusSeeOther, "link invoice customer")
	scenarioFinalise(t, owner, invoiceID)
	owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "finalised invoice").
		requireContains(t, "رقم الفاتورة: <bdi>1</bdi>", "finalised invoice").
		requireContains(t, `الإجمالي: <span class="money">114.00</span> جنيه`, "finalised invoice")
	owner.post("/invoices/"+invoiceID+"/payments", url.Values{
		"amount": {"50.00"}, "method": {"cash"}, "wallet": {wallet[1]},
	}).requireStatus(t, http.StatusSeeOther, "part payment into wallet")
	owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "invoice after payment").
		requireContains(t, "المدفوع: 50.00 جنيه", "invoice after payment").
		requireContains(t, "المتبقي: <strong>64.00 جنيه</strong>", "invoice after payment")
	owner.get("/treasury").requireStatus(t, http.StatusOK, "treasury before restart").
		requireContains(t, `إجمالي أرصدة المحافظ: <strong><span class="money">1300.50</span> جنيه</strong>`, "treasury before restart").
		requireContains(t, moveLabel, "treasury before restart")

	for _, f := range []string{"system.db", filepath.Join("tenants", tenantSlug, "app.db")} {
		if _, err := os.Stat(filepath.Join(dataDir, f)); err != nil {
			t.Fatalf("expected %s in DATA_DIR: %v", f, err)
		}
	}
	first.stop(t)

	// --- Restart: same DATA_DIR, different cwd (and ephemeral port). ---
	second := startRestartServer(t, dataDir, t.TempDir())
	if _, err := os.Stat(filepath.Join(dataDir, "first-login.txt")); !os.IsNotExist(err) {
		t.Fatalf("first-login.txt regenerated on restart (err=%v)", err)
	}
	secretAfter, err := os.ReadFile(filepath.Join(dataDir, "session-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(secretBefore, secretAfter) {
		t.Fatal("session-secret changed across restart")
	}

	super2 := newScenarioClient(t, second.base)
	super2.login("system", "admin", generated).
		requireStatus(t, http.StatusUnauthorized, "generated password dead after restart")
	super2.mustLogin("system", "admin", scenarioSuperPassword)
	super2.get("/admin/tenants").requireStatus(t, http.StatusOK, "tenant list after restart").
		requireContains(t, tenantName, "tenant list after restart").
		requireContains(t, tenantSlug, "tenant list after restart")

	owner2 := newScenarioClient(t, second.base)
	owner2.login(tenantSlug, "owner", scenarioTenantInitPassword).
		requireStatus(t, http.StatusUnauthorized, "tenant initial password dead after restart")
	owner2.mustLogin(tenantSlug, "owner", scenarioOwnerPassword)
	owner2.get(profile).requireStatus(t, http.StatusOK, "customer profile after restart").
		requireContains(t, customer, "customer profile after restart").
		requireContains(t, customerTel, "customer profile after restart").
		requireContains(t, "الرصيد: <strong>64.00 جنيه</strong>", "customer balance after restart")
	owner2.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "invoice after restart").
		requireContains(t, "رقم الفاتورة: <bdi>1</bdi>", "invoice after restart").
		requireContains(t, "الحالة: مقفولة", "invoice after restart").
		requireContains(t, `الإجمالي: <span class="money">114.00</span> جنيه`, "invoice after restart").
		requireContains(t, "المدفوع: 50.00 جنيه", "invoice after restart").
		requireContains(t, "المتبقي: <strong>64.00 جنيه</strong>", "invoice after restart")
	owner2.get("/treasury").requireStatus(t, http.StatusOK, "treasury after restart").
		requireContains(t, walletName, "treasury after restart").
		requireContains(t, `إجمالي أرصدة المحافظ: <strong><span class="money">1300.50</span> جنيه</strong>`, "treasury after restart").
		requireContains(t, moveLabel, "treasury movement after restart")
	second.stop(t)

	// --- Isolation: a different empty DATA_DIR sees none of it. ---
	otherDir := filepath.Join(t.TempDir(), "data")
	third := startRestartServer(t, otherDir, t.TempDir())
	_ = readFirstLoginPassword(t, otherDir) // fresh first run regenerates it
	stranger := newScenarioClient(t, third.base)
	stranger.login(tenantSlug, "owner", scenarioOwnerPassword).
		requireStatus(t, http.StatusUnauthorized, "tenant must not exist in a fresh DATA_DIR")
	third.stop(t)
}
