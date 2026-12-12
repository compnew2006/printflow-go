// Tests for Stage 10 Task F3 wiring: WhatsApp notification on
// جاهز للتسليم and on invoice issue (fake notifier only — no real
// message is ever sent), failure never blocks the transition, and
// the management follow-ups page (permission + branch scope + chase).
package handler_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"printflow-go/internal/handler"
	"printflow-go/internal/notify"
)

// newNotifyServer also returns the handler Server so tests can
// WaitNotifications: automatic notifications dispatch async, and
// assertions on messages/records must wait for them deterministically.
func newNotifyServer(t *testing.T, sqldb *sql.DB, n notify.Notifier) (*handler.Server, *httptest.Server) {
	t.Helper()
	srv := handler.New(sqldb)
	srv.Notifier = n
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders", srv.TrackingList)
	mux.HandleFunc("POST /work-orders/{publicID}/stage", srv.WorkOrderStageTransition)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("POST /invoices/{publicID}/finalise", srv.InvoiceFinalise)
	mux.HandleFunc("GET /follow-ups", srv.FollowUpsPage)
	mux.HandleFunc("POST /follow-ups/chase", srv.FollowUpChase)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return srv, ts
}

func seedNotifyData(t *testing.T, sqldb *sql.DB) {
	t.Helper()
	seedRoleUser(t, sqldb, "0123456789abcdef01234511", "workshop", "workshop")
	seedRoleUser(t, sqldb, "0123456789abcdef01234512", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234513", "employee", "employee")
	for _, stmt := range []string{
		`INSERT INTO branches (public_id, name) VALUES ('branch000000000000000002', 'الفرع الثاني')`,
		`INSERT INTO customers (public_id, name, phone) VALUES ('custnotify00000000000001', 'عميل الإشعار', '01001234567')`,
		// Finalised invoice + order in تشطيب, ready to move to جاهز للتسليم.
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
		 VALUES ('invnotify000000000000001', '5', 1, 'finalised', 2, 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (1, 'كروت', 1, 100000, 100000, 1)`,
		`INSERT INTO orders (public_id, invoice_id, stage_id, branch_id)
		 SELECT 'ordernotify0000000000001', 1, id, 1 FROM stages WHERE name = 'تشطيب'`,
		// Draft invoice for the issue notification.
		`INSERT INTO invoices (public_id, customer_id, status, created_by, branch_id)
		 VALUES ('invdraftnotify0000000001', 1, 'draft', 2, 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (2, 'فلاير', 1, 50000, 50000, 1)`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

func TestNotifyOnReadyAndInvoiceIssue(t *testing.T) {
	sqldb := openTestDB(t)
	seedNotifyData(t, sqldb)
	fake := &notify.LogNotifier{}
	srv, ts := newNotifyServer(t, sqldb, fake)

	// Workshop moves تشطيب → جاهز للتسليم: exactly one ready message.
	workshop := loginAs(t, ts, "workshop")
	csrf := getLogoutCSRF(t, ts, workshop)
	status, _, location := postCustomerForm(t, ts, "/work-orders/ordernotify0000000000001/stage",
		url.Values{"stage": {"جاهز للتسليم"}, "csrf_token": {csrf}}, workshop)
	if status != http.StatusSeeOther || location != "/work-orders" {
		t.Fatalf("stage POST = %d → %q, want 303 /work-orders", status, location)
	}
	srv.WaitNotifications()
	msgs := fake.Snapshot()
	if len(msgs) != 1 || msgs[0].Template != notify.TemplateOrderReady {
		t.Fatalf("messages = %+v, want one order_ready", msgs)
	}
	if msgs[0].To != "201001234567" {
		t.Fatalf("recipient = %q, want normalised 201001234567", msgs[0].To)
	}
	if !strings.Contains(msgs[0].Text, "جاهز للتسليم") || !strings.Contains(msgs[0].Text, "عميل الإشعار") {
		t.Fatalf("ready text = %q", msgs[0].Text)
	}

	// Management finalises the draft: invoice-issued message with the
	// assigned number and grand total (500.00 + 14% = 570.00).
	management := loginAs(t, ts, "management")
	csrf = getLogoutCSRF(t, ts, management)
	status, _, _ = postCustomerForm(t, ts, "/invoices/invdraftnotify0000000001/finalise",
		url.Values{"csrf_token": {csrf}}, management)
	if status != http.StatusSeeOther {
		t.Fatalf("finalise POST = %d, want 303", status)
	}
	srv.WaitNotifications()
	msgs = fake.Snapshot()
	if len(msgs) != 2 || msgs[1].Template != notify.TemplateInvoiceIssued {
		t.Fatalf("messages = %+v, want invoice_issued second", msgs)
	}
	if !strings.Contains(msgs[1].Text, "رقم 6") || !strings.Contains(msgs[1].Text, "570.00") {
		t.Fatalf("invoice text = %q, want number 6 and total 570.00", msgs[1].Text)
	}

	// Both sends are recorded as sent notifications.
	var sent int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM notifications WHERE status = 'sent'`).Scan(&sent); err != nil {
		t.Fatal(err)
	}
	if sent != 2 {
		t.Fatalf("sent notification rows = %d, want 2", sent)
	}
}

func TestNotifyFailureDoesNotBlockTransition(t *testing.T) {
	sqldb := openTestDB(t)
	seedNotifyData(t, sqldb)
	fake := &notify.LogNotifier{Err: errors.New("gateway down")}
	srv, ts := newNotifyServer(t, sqldb, fake)

	workshop := loginAs(t, ts, "workshop")
	csrf := getLogoutCSRF(t, ts, workshop)
	status, _, _ := postCustomerForm(t, ts, "/work-orders/ordernotify0000000000001/stage",
		url.Values{"stage": {"جاهز للتسليم"}, "csrf_token": {csrf}}, workshop)
	if status != http.StatusSeeOther {
		t.Fatalf("stage POST with failing notifier = %d, want 303 (not blocked)", status)
	}
	if got := orderStageName(t, sqldb, "ordernotify0000000000001"); got != "جاهز للتسليم" {
		t.Fatalf("stage = %q, want جاهز للتسليم despite notify failure", got)
	}
	srv.WaitNotifications()
	var failed int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM notifications WHERE status = 'failed' AND template = 'order_ready'`).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if failed != 1 {
		t.Fatalf("failed notification rows = %d, want 1 (failure logged)", failed)
	}
}

func seedFollowUpPageData(t *testing.T, sqldb *sql.DB) {
	t.Helper()
	seedNotifyData(t, sqldb)
	for _, stmt := range []string{
		// Quiet open quote (10 days, valid), value 9000.00.
		`INSERT INTO quotations (public_id, number, customer_id, customer_name, total, valid_until, status, branch_id, created_by, created_at)
		 VALUES ('quotepage000000000000001', '21', 1, 'عميل عرض هادي', 900000, date('now', '+30 days'), 'saved', 1, 2,
		         strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-10 days'))`,
		// Overdue unchased invoice (9 days), grand 5700.00.
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id, created_at)
		 VALUES ('invpage00000000000000001', '31', 1, 'finalised', 2, 1,
		         strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-9 days'))`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 SELECT id, 'شغل', 1, 500000, 500000, 1 FROM invoices WHERE public_id = 'invpage00000000000000001'`,
		// Branch-2 quiet quote: invisible to branch-1 management.
		`INSERT INTO quotations (public_id, number, customer_id, customer_name, total, valid_until, status, branch_id, created_by, created_at)
		 VALUES ('quotepagebranch200000001', '22', 1, 'عميل فرع تاني', 999999, date('now', '+30 days'), 'saved', 2, 2,
		         strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-10 days'))`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

func TestFollowUpsPagePermissionBranchAndChase(t *testing.T) {
	sqldb := openTestDB(t)
	seedFollowUpPageData(t, sqldb)
	fake := &notify.LogNotifier{}
	_, ts := newNotifyServer(t, sqldb, fake)

	management := loginAs(t, ts, "management")
	status, body, _ := getCustomers(t, ts, "/follow-ups", management)
	if status != http.StatusOK {
		t.Fatalf("management GET /follow-ups = %d, want 200; body: %s", status, body)
	}
	quoteAt := strings.Index(body, "عميل عرض هادي")
	invoiceAt := strings.Index(body, "<td>31</td>") // cell, not the aging "31–60" header (F4)
	if quoteAt < 0 || invoiceAt < 0 || quoteAt > invoiceAt {
		t.Fatalf("follow-ups not value-ranked (quote 9000 before invoice 5700); body: %s", body)
	}
	if strings.Contains(body, "عميل فرع تاني") {
		t.Fatalf("branch-2 follow-up leaked to branch-1 management; body: %s", body)
	}

	for _, login := range []string{"workshop", "employee"} {
		session := loginAs(t, ts, login)
		status, _, _ := getCustomers(t, ts, "/follow-ups", session)
		if status != http.StatusForbidden {
			t.Fatalf("%s GET /follow-ups = %d, want 403", login, status)
		}
	}

	// Chase the invoice: one reminder via the fake, then it leaves
	// the list; a second chase sends nothing more.
	csrf := extractCSRFToken(t, body)
	status, _, location := postCustomerForm(t, ts, "/follow-ups/chase", url.Values{
		"kind": {"invoice"}, "public_id": {"invpage00000000000000001"}, "csrf_token": {csrf},
	}, management)
	if status != http.StatusSeeOther || location != "/follow-ups" {
		t.Fatalf("chase POST = %d → %q, want 303 /follow-ups", status, location)
	}
	msgs := fake.Snapshot()
	if len(msgs) != 1 || msgs[0].Template != notify.TemplateInvoiceReminder {
		t.Fatalf("messages = %+v, want one invoice_reminder", msgs)
	}
	status, body, _ = getCustomers(t, ts, "/follow-ups", management)
	if status != http.StatusOK || strings.Contains(body, "invpage00000000000000001") {
		t.Fatalf("chased invoice still listed; body: %s", body)
	}
	csrf = extractCSRFToken(t, body)
	status, _, _ = postCustomerForm(t, ts, "/follow-ups/chase", url.Values{
		"kind": {"invoice"}, "public_id": {"invpage00000000000000001"}, "csrf_token": {csrf},
	}, management)
	if status == http.StatusSeeOther {
		t.Fatal("second chase of an already-chased invoice succeeded")
	}
	if got := len(fake.Snapshot()); got != 1 {
		t.Fatalf("messages after second chase = %d, want still 1", got)
	}
}

func TestFollowUpsChaseDisabledNotifier(t *testing.T) {
	sqldb := openTestDB(t)
	seedFollowUpPageData(t, sqldb)
	_, ts := newNotifyServer(t, sqldb, notify.DisabledNotifier{})

	management := loginAs(t, ts, "management")
	status, body, _ := getCustomers(t, ts, "/follow-ups", management)
	if status != http.StatusOK {
		t.Fatalf("GET /follow-ups = %d, want 200", status)
	}
	if !strings.Contains(body, "مش مفعّلة") {
		t.Fatalf("page does not say notifications are disabled; body: %s", body)
	}
	csrf := extractCSRFToken(t, body)
	status, _, _ = postCustomerForm(t, ts, "/follow-ups/chase", url.Values{
		"kind": {"invoice"}, "public_id": {"invpage00000000000000001"}, "csrf_token": {csrf},
	}, management)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("chase with disabled notifier = %d, want 422 (not marked chased)", status)
	}
	var sent int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM notifications WHERE status = 'sent'`).Scan(&sent); err != nil {
		t.Fatal(err)
	}
	if sent != 0 {
		t.Fatalf("sent rows = %d, want 0 while disabled", sent)
	}
}

// blockingNotifier blocks inside Send until released, ignoring the
// send context like a hung gateway: it proves whether the triggering
// response waits for the send. entered closes on the first Send.
type blockingNotifier struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingNotifier() *blockingNotifier {
	return &blockingNotifier{entered: make(chan struct{}), release: make(chan struct{})}
}

func (b *blockingNotifier) Send(_ context.Context, _, _ string, _ map[string]string) error {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return nil
}

type postResult struct {
	status   int
	location string
	err      error
}

// postFormAsync posts a form from a goroutine (no t.Fatal off the
// test goroutine) and delivers the outcome on the returned channel.
func postFormAsync(ts *httptest.Server, path string, form url.Values, cookie *http.Cookie) chan postResult {
	done := make(chan postResult, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(form.Encode()))
		if err != nil {
			done <- postResult{err: err}
			return
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := noRedirectClient().Do(req)
		if err != nil {
			done <- postResult{err: err}
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		done <- postResult{status: resp.StatusCode, location: resp.Header.Get("Location")}
	}()
	return done
}

// An automatic notification must not delay the triggering response:
// with the gateway send blocked, the stage transition still answers,
// and once the send is released the attempt is recorded as sent.
func TestNotifyAutoDoesNotDelayTransitionResponse(t *testing.T) {
	sqldb := openTestDB(t)
	seedNotifyData(t, sqldb)
	fake := newBlockingNotifier()
	srv, ts := newNotifyServer(t, sqldb, fake)

	workshop := loginAs(t, ts, "workshop")
	csrf := getLogoutCSRF(t, ts, workshop)
	done := postFormAsync(ts, "/work-orders/ordernotify0000000000001/stage",
		url.Values{"stage": {"جاهز للتسليم"}, "csrf_token": {csrf}}, workshop)

	select {
	case <-fake.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("notifier Send never entered")
	}
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.status != http.StatusSeeOther || res.location != "/work-orders" {
			t.Fatalf("stage POST = %d → %q, want 303 /work-orders", res.status, res.location)
		}
	case <-time.After(5 * time.Second):
		close(fake.release)
		<-done
		t.Fatal("stage response waited for the blocked notification send")
	}

	// The send is still blocked, so nothing can be recorded yet.
	var sent int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM notifications WHERE status = 'sent'`).Scan(&sent); err != nil {
		t.Fatal(err)
	}
	if sent != 0 {
		t.Fatalf("sent rows while send blocked = %d, want 0", sent)
	}

	close(fake.release)
	srv.WaitNotifications()
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM notifications WHERE status = 'sent' AND template = 'order_ready'`).Scan(&sent); err != nil {
		t.Fatal(err)
	}
	if sent != 1 {
		t.Fatalf("sent order_ready rows after release = %d, want 1 (attempt recorded)", sent)
	}
}

// The manual chase stays synchronous: with the gateway send blocked
// the chase response must NOT arrive, because the user has to know
// whether the reminder was sent before the row is marked chased.
func TestFollowUpChaseStaysSynchronous(t *testing.T) {
	sqldb := openTestDB(t)
	seedFollowUpPageData(t, sqldb)
	fake := newBlockingNotifier()
	_, ts := newNotifyServer(t, sqldb, fake)

	management := loginAs(t, ts, "management")
	status, body, _ := getCustomers(t, ts, "/follow-ups", management)
	if status != http.StatusOK {
		t.Fatalf("GET /follow-ups = %d, want 200", status)
	}
	csrf := extractCSRFToken(t, body)
	done := postFormAsync(ts, "/follow-ups/chase", url.Values{
		"kind": {"invoice"}, "public_id": {"invpage00000000000000001"}, "csrf_token": {csrf},
	}, management)

	select {
	case <-fake.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("notifier Send never entered")
	}
	select {
	case res := <-done:
		close(fake.release)
		t.Fatalf("chase answered (%d) while the send was still blocked; it must stay synchronous", res.status)
	case <-time.After(500 * time.Millisecond):
	}
	close(fake.release)
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatal(res.err)
		}
		if res.status != http.StatusSeeOther || res.location != "/follow-ups" {
			t.Fatalf("chase POST = %d → %q, want 303 /follow-ups", res.status, res.location)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("chase never answered after the send was released")
	}
}
