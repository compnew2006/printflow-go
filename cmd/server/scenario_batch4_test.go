package main

// User-scenario suite, batch 4: notifications + follow-ups chase
// (the last planned rows). Same rules as batches 1–3
// (scenario_harness_test.go): real server binary, browser-like
// flows, user-visible assertions only.
//
// The WhatsApp gateway is ALWAYS a local fake: an httptest server
// on 127.0.0.1 that records what the binary POSTs to
// /send/message, wired in through the real PRINTFLOW_WHATSAPP_*
// environment (internal/notify.FromEnv). No real gateway, number,
// or credential is ever touched — dummy values only. The disabled
// scenarios pass empty PRINTFLOW_WHATSAPP_* values explicitly, so
// an inherited environment can never enable a real gateway either.
//
// DOCUMENTED SEED SHORTCUTS (same honesty standard as batches 2–3,
// each marked at the call site):
//   - linking a draft invoice to a customer (the work-order page
//     has no customer picker — batch 2 gap); linked BEFORE finalise
//     so the invoice-issued notification has a real recipient;
//   - backdating the invoice.finalise activity row / a quotation's
//     created_at + activity rows by 10 days (eligibility is
//     "finalised/quiet 7+ days ago"; waiting a week is not an
//     option, exactly like batch 3's portal-token expiry).
// Everything asserted is still what a user sees over HTTP, plus
// what the fake gateway received.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Dummy gateway credentials: they exist only between the test
// binary and the local fake gateway.
const (
	scenarioGatewayUser   = "dummy-gateway-user"
	scenarioGatewayPass   = "dummy-gateway-pass"
	scenarioGatewayDevice = "dummy-device-1"
)

// scenarioShopWithEnv is newScenarioShop with extra environment for
// the server binary (the PRINTFLOW_WHATSAPP_* wiring).
func scenarioShopWithEnv(t *testing.T, extraEnv ...string) scenarioShop {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data")
	env := append([]string{"PRINTFLOW_ADMIN_PASSWORD=" + scenarioBootPassword}, extraEnv...)
	base, _ := startRealServer(t, dataDir, env...)
	super := scenarioSuperAdmin(t, base)
	shop := scenarioShop{
		base:          base,
		dataDir:       dataDir,
		super:         super,
		slug:          "scenario-shop",
		ownerLogin:    "owner",
		ownerPassword: scenarioOwnerPassword,
	}
	scenarioCreateTenant(t, super, "مطبعة السيناريو", shop.slug, shop.ownerLogin, scenarioTenantInitPassword)
	owner := newScenarioClient(t, base)
	owner.mustLogin(shop.slug, shop.ownerLogin, scenarioTenantInitPassword)
	owner.mustChangePassword(scenarioTenantInitPassword, shop.ownerPassword)
	shop.owner = owner
	return shop
}

// scenarioShopGatewayDisabled: notifications explicitly off (empty
// env values override anything inherited).
func scenarioShopGatewayDisabled(t *testing.T) scenarioShop {
	t.Helper()
	return scenarioShopWithEnv(t,
		"PRINTFLOW_WHATSAPP_GATEWAY_URL=",
		"PRINTFLOW_WHATSAPP_USERNAME=",
		"PRINTFLOW_WHATSAPP_PASSWORD=",
		"PRINTFLOW_WHATSAPP_DEVICE_ID=",
	)
}

// scenarioShopFakeGateway: notifications wired to the local fake.
func scenarioShopFakeGateway(t *testing.T, fake *scenarioFakeGateway) scenarioShop {
	t.Helper()
	return scenarioShopWithEnv(t,
		"PRINTFLOW_WHATSAPP_GATEWAY_URL="+fake.srv.URL,
		"PRINTFLOW_WHATSAPP_USERNAME="+scenarioGatewayUser,
		"PRINTFLOW_WHATSAPP_PASSWORD="+scenarioGatewayPass,
		"PRINTFLOW_WHATSAPP_DEVICE_ID="+scenarioGatewayDevice,
	)
}

// Fake gateway modes.
const (
	gatewayOK   int32 = iota // 200, message accepted
	gatewayFail              // 500, gateway error
	gatewayDrop              // connection closed mid-request (unreachable)
	gatewaySlow              // records, then waits for release before answering
)

type scenarioGatewayRequest struct {
	path     string
	phone    string
	message  string
	authUser string
	deviceID string
}

// scenarioFakeGateway is a local stand-in for the owner's Gowa
// gateway: it records every POST /send/message the binary makes
// and answers according to its mode. 127.0.0.1 only.
type scenarioFakeGateway struct {
	srv     *httptest.Server
	mode    atomic.Int32
	mu      sync.Mutex
	reqs    []scenarioGatewayRequest
	release chan struct{}
	once    sync.Once
}

func newScenarioFakeGateway(t *testing.T) *scenarioFakeGateway {
	t.Helper()
	fake := &scenarioFakeGateway{release: make(chan struct{})}
	fake.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var payload struct {
			Phone   string `json:"phone"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &payload)
		user, _, _ := r.BasicAuth()
		fake.mu.Lock()
		fake.reqs = append(fake.reqs, scenarioGatewayRequest{
			path: r.URL.Path, phone: payload.Phone, message: payload.Message,
			authUser: user, deviceID: r.Header.Get("X-Device-Id"),
		})
		fake.mu.Unlock()
		switch fake.mode.Load() {
		case gatewayFail:
			http.Error(w, "fake gateway failure", http.StatusInternalServerError)
		case gatewayDrop:
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			http.Error(w, "fake gateway drop", http.StatusInternalServerError)
		case gatewaySlow:
			select {
			case <-fake.release:
			case <-r.Context().Done():
			case <-time.After(15 * time.Second):
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	// Cleanup order is LIFO: release any slow handler first, then
	// close the server (Close waits for outstanding connections).
	t.Cleanup(fake.srv.Close)
	t.Cleanup(fake.releaseAll)
	return fake
}

func (f *scenarioFakeGateway) releaseAll() {
	f.once.Do(func() { close(f.release) })
}

func (f *scenarioFakeGateway) requests() []scenarioGatewayRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]scenarioGatewayRequest(nil), f.reqs...)
}

// waitGatewayRequests polls until the fake has recorded at least n
// requests (automatic notifications are asynchronous by design) or
// fails the scenario after a generous bound.
func waitGatewayRequests(t *testing.T, fake *scenarioFakeGateway, n int, what string) []scenarioGatewayRequest {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		reqs := fake.requests()
		if len(reqs) >= n {
			return reqs
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: fake gateway recorded %d request(s), want at least %d: %+v",
				what, len(reqs), n, reqs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// scenarioMakeLinkedInvoice creates a customer, prices one services
// line, links the draft to the customer (seed shortcut — no
// customer picker in the UI), finalises, and returns
// (invoiceID, orderID). Linking before finalise means the
// invoice-issued notification addresses this customer.
func scenarioMakeLinkedInvoice(t *testing.T, shop scenarioShop, customerName, phone, label, unitPrice string) (string, string) {
	t.Helper()
	owner := shop.owner
	scenarioCreateCustomer(t, owner, customerName, phone)
	before := scenarioOrderIDs(t, owner)
	scenarioMustAddLine(t, owner, scenarioServicesLine(label, "1", unitPrice))
	invoiceID := scenarioDraftInvoiceID(t, owner)
	scenarioLinkInvoiceCustomer(t, shop, invoiceID, customerName) // seed shortcut: no customer picker
	scenarioFinalise(t, owner, invoiceID)
	for id := range scenarioOrderIDs(t, owner) {
		if !before[id] {
			return invoiceID, id
		}
	}
	t.Fatalf("no new order appeared on tracking after finalising %q", label)
	return "", ""
}

// scenarioBackdateFinalise moves an invoice's finalise activity row
// 10 days into the past (seed shortcut: overdue means finalised
// 7+ days ago; the suite cannot wait a week).
func scenarioBackdateFinalise(t *testing.T, shop scenarioShop, invoiceID string) {
	t.Helper()
	when := time.Now().AddDate(0, 0, -10).UTC().Format("2006-01-02T15:04:05.000Z")
	scenarioSeedSQL(t, shop,
		`UPDATE activity_log SET created_at = ?
		 WHERE entity = 'invoice' AND entity_public_id = ? AND action = 'invoice.finalise'`,
		when, invoiceID)
}

// scenarioMakeQuietQuote creates a quotation for a new customer via
// the UI, then backdates its creation + activity 10 days (seed
// shortcut, same reason as scenarioBackdateFinalise) so it counts
// as quiet. Returns the quotation public ID.
func scenarioMakeQuietQuote(t *testing.T, shop scenarioShop, customerName, phone, total string) string {
	t.Helper()
	owner := shop.owner
	scenarioCreateCustomer(t, owner, customerName, phone)
	page := owner.get("/quotations").requireStatus(t, http.StatusOK, "GET /quotations")
	customerID := regexp.MustCompile(`<option value="([0-9]+)"[^>]*>` + regexp.QuoteMeta(customerName) + `</option>`).
		FindStringSubmatch(page.body)
	if customerID == nil {
		t.Fatalf("GET /quotations: customer %q not offered:\n%s", customerName, page.body)
	}
	owner.post("/quotations", url.Values{
		"customer_id": {customerID[1]},
		"total":       {total},
		"valid_until": {time.Now().AddDate(0, 0, 30).Format("2006-01-02")},
	}).requireStatus(t, http.StatusSeeOther, "POST /quotations "+customerName)
	page = owner.get("/quotations").requireStatus(t, http.StatusOK, "quotations after create")
	convert := regexp.MustCompile(`action="/quotations/([0-9a-f]+)/convert"`).FindStringSubmatch(page.body)
	if convert == nil {
		t.Fatalf("quotations after create: no convert form:\n%s", page.body)
	}
	quoteID := convert[1]
	when := time.Now().AddDate(0, 0, -10).UTC().Format("2006-01-02T15:04:05.000Z")
	scenarioSeedSQL(t, shop, // seed shortcut: quiet means 7+ days, cannot wait
		`UPDATE quotations SET created_at = ? WHERE public_id = ?`, when, quoteID)
	scenarioSeedSQL(t, shop,
		`UPDATE activity_log SET created_at = ?
		 WHERE entity = 'quotation' AND entity_public_id = ?`, when, quoteID)
	return quoteID
}

// scenarioFollowUpRowIDs returns the chase-list row public IDs in
// rendered order (value-ranked, biggest first).
func scenarioFollowUpRowIDs(page scenarioResp) []string {
	var ids []string
	for _, m := range regexp.MustCompile(`data-public-id="([0-9a-f]+)"`).FindAllStringSubmatch(page.body, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

// scenarioChase posts the chase form for one row, refreshing the
// CSRF token from the follow-ups page first, like a browser.
func scenarioChase(t *testing.T, user *scenarioClient, kind, publicID string) scenarioResp {
	t.Helper()
	user.get("/follow-ups").requireStatus(t, http.StatusOK, "GET /follow-ups before chase")
	return user.post("/follow-ups/chase", url.Values{
		"kind": {kind}, "public_id": {publicID},
	})
}

// scenarioWalkToReady moves an order جديد → تصميم → طباعة → تشطيب →
// جاهز للتسليم as the owner (forward one step at a time), returning
// the elapsed time of the final move into جاهز للتسليم.
func scenarioWalkToReady(t *testing.T, owner *scenarioClient, orderID string) time.Duration {
	t.Helper()
	for _, stage := range []string{"تصميم", "طباعة", "تشطيب"} {
		scenarioStageMove(t, owner, orderID, stage).
			requireStatus(t, http.StatusSeeOther, "stage move to "+stage)
	}
	start := time.Now()
	scenarioStageMove(t, owner, orderID, "جاهز للتسليم").
		requireStatus(t, http.StatusSeeOther, "stage move to جاهز للتسليم")
	return time.Since(start)
}

// --- Follow-ups eligibility + disabled honesty + permission gate ---

// With the gateway disabled: the chase list shows the overdue
// unpaid invoice, the partly-paid overdue invoice (ranked by its
// remaining balance) and the quiet quote, value-ranked biggest
// first; the fully-paid, the fresh, and the draft-only customers
// never appear. The page honestly says WhatsApp is not enabled,
// chasing refuses 422 in Arabic (no fake success) and the row
// stays; an unknown chase target is 404; an employee without
// followups.view gets 403 on page and chase, management gets in.
func TestScenarioBatch4_FollowUps_EligibilityRankingDisabledAndGate(t *testing.T) {
	shop := scenarioShopGatewayDisabled(t)
	owner := shop.owner

	// Quiet quote worth 2000.00 — biggest, must rank first.
	quoteID := scenarioMakeQuietQuote(t, shop, "عميل العرض الهادي", "01000000101", "2000.00")

	// Overdue, partly paid: grand 228.00, paid 28.00, remaining
	// 200.00 — ranks second, by the remainder, not the grand.
	partInvoice, _ := scenarioMakeLinkedInvoice(t, shop, "عميل الدفع الجزئي", "01000000102", "شغلانة جزئية", "200.00")
	owner.get("/invoices/"+partInvoice).requireStatus(t, http.StatusOK, "part-paid invoice")
	owner.post("/invoices/"+partInvoice+"/payments", url.Values{
		"amount": {"28.00"}, "method": {"cash"},
	}).requireStatus(t, http.StatusSeeOther, "partial payment 28.00")
	scenarioBackdateFinalise(t, shop, partInvoice) // seed shortcut: cannot wait 7 days

	// Overdue, unpaid: remaining 114.00 — ranks third.
	overdueInvoice, _ := scenarioMakeLinkedInvoice(t, shop, "عميل المتأخر", "01000000103", "شغلانة متأخرة", "100.00")
	scenarioBackdateFinalise(t, shop, overdueInvoice) // seed shortcut

	// Fully paid and old: never chased.
	paidInvoice, _ := scenarioMakeLinkedInvoice(t, shop, "عميل المدفوع", "01000000104", "شغلانة مدفوعة", "50.00")
	owner.get("/invoices/"+paidInvoice).requireStatus(t, http.StatusOK, "paid invoice")
	owner.post("/invoices/"+paidInvoice+"/payments", url.Values{
		"amount": {"57.00"}, "method": {"cash"},
	}).requireStatus(t, http.StatusSeeOther, "full payment 57.00")
	scenarioBackdateFinalise(t, shop, paidInvoice) // seed shortcut

	// Fresh finalised, unpaid, but not yet 7 days: not eligible.
	scenarioMakeLinkedInvoice(t, shop, "عميل الجديد", "01000000105", "شغلانة جديدة", "50.00")

	// Draft only (never finalised): not eligible.
	scenarioCreateCustomer(t, owner, "عميل المسودة", "01000000106")
	scenarioMustAddLine(t, owner, scenarioServicesLine("شغلانة مسودة", "1", "80.00"))
	draftID := scenarioDraftInvoiceID(t, owner)
	scenarioLinkInvoiceCustomer(t, shop, draftID, "عميل المسودة") // seed shortcut: no customer picker

	page := owner.get("/follow-ups").requireStatus(t, http.StatusOK, "GET /follow-ups")
	page.requireContains(t, "المتابعات", "follow-ups title").
		requireContains(t, "إشعارات الواتساب مش مفعّلة", "disabled state shown honestly").
		requireContains(t, "فاتورة مستحقة", "invoice row label").
		requireContains(t, "عرض سعر هادي", "quote row label").
		requireContains(t, "عميل العرض الهادي", "quiet quote listed").
		requireContains(t, "عميل الدفع الجزئي", "part-paid overdue listed").
		requireContains(t, "عميل المتأخر", "overdue unpaid listed").
		requireContains(t, "<td>200.00</td>", "part-paid ranked by remaining 200.00").
		requireContains(t, "<td>114.00</td>", "overdue remaining 114.00").
		requireNotContains(t, "عميل المدفوع", "fully paid never chased").
		requireNotContains(t, "عميل الجديد", "fresh invoice not yet eligible").
		requireNotContains(t, "عميل المسودة", "draft never chased")
	ids := scenarioFollowUpRowIDs(page)
	want := []string{quoteID, partInvoice, overdueInvoice}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("chase list order = %v, want value-ranked %v\n%s", ids, want, page.body)
	}
	// Aging: every finalised remainder (200 + 114 + fresh 57) sits
	// in the ≤30-day bucket; the paid invoice contributes nothing.
	page.requireContains(t, "<td>371.00</td><td>0.00</td><td>0.00</td><td>0.00</td><td><strong>371.00</strong></td>",
		"aging buckets carry all remainders")

	// Chasing while disabled: 422 Arabic, nothing pretended sent,
	// the row stays on the list.
	scenarioChase(t, owner, "invoice", overdueInvoice).
		requireStatus(t, http.StatusUnprocessableEntity, "chase with gateway disabled").
		requireContains(t, "إشعارات الواتساب مش مفعّلة", "disabled chase refusal")
	owner.get("/follow-ups").requireStatus(t, http.StatusOK, "follow-ups after disabled chase").
		requireContains(t, "عميل المتأخر", "row stays after disabled chase")

	// Unknown chase target: 404, sends nothing (no spam endpoint).
	scenarioChase(t, owner, "invoice", "00000000000000000000000000000000").
		requireStatus(t, http.StatusNotFound, "chase unknown target").
		requireContains(t, "المتابعة دي مش موجودة في القايمة", "unknown chase refusal")

	// Permission gate: employee has no followups.view by default.
	employee := scenarioAddUser(t, shop, "موظف عادي", "plain-employee", "employee", "1")
	employee.get("/follow-ups").requireStatus(t, http.StatusForbidden, "employee follow-ups page").
		requireContains(t, "مش مسموح لك تشوف المتابعات", "employee page refusal")
	employee.get("/customers").requireStatus(t, http.StatusOK, "employee CSRF refresh")
	employee.post("/follow-ups/chase", url.Values{
		"kind": {"invoice"}, "public_id": {overdueInvoice},
	}).requireStatus(t, http.StatusForbidden, "employee chase").
		requireContains(t, "مش مسموح لك تبعت متابعات", "employee chase refusal")

	// Management holds followups.view by default and sees the list.
	manager := scenarioAddUser(t, shop, "مدير المتابعات", "followup-manager", "management", "1")
	manager.get("/follow-ups").requireStatus(t, http.StatusOK, "management follow-ups page").
		requireContains(t, "عميل المتأخر", "management sees the chase list")
}

// --- Chase through the fake gateway ---

// With the fake gateway accepting: chasing the overdue invoice
// POSTs one /send/message to the fake with the normalised phone,
// the Arabic reminder naming the customer, invoice number and
// remaining total, basic-auth user and device header; the row
// leaves the list and re-chasing it is 404 with no second send.
// Chasing the quiet quote sends the quote follow-up the same way.
func TestScenarioBatch4_FollowUps_ChaseViaFakeGatewaySendsAndLeavesList(t *testing.T) {
	fake := newScenarioFakeGateway(t)
	shop := scenarioShopFakeGateway(t, fake)
	owner := shop.owner

	invoiceID, _ := scenarioMakeLinkedInvoice(t, shop, "عميل التذكير", "01000000111", "شغلانة التذكير", "100.00")
	// The finalise itself auto-notifies (invoice_issued); wait for
	// that baseline send so chase assertions count from a known set.
	baseline := waitGatewayRequests(t, fake, 1, "invoice-issued auto-notification")
	if !strings.Contains(baseline[0].message, "صدرت فاتورتك") {
		t.Fatalf("baseline send is not the invoice-issued message: %+v", baseline[0])
	}
	scenarioBackdateFinalise(t, shop, invoiceID) // seed shortcut: cannot wait 7 days
	quoteID := scenarioMakeQuietQuote(t, shop, "عميل عرض التذكير", "01000000112", "750.00")

	page := owner.get("/follow-ups").requireStatus(t, http.StatusOK, "GET /follow-ups enabled")
	page.requireNotContains(t, "إشعارات الواتساب مش مفعّلة", "no disabled banner when gateway configured").
		requireContains(t, "عميل التذكير", "overdue invoice listed").
		requireContains(t, "عميل عرض التذكير", "quiet quote listed")

	scenarioChase(t, owner, "invoice", invoiceID).
		requireStatus(t, http.StatusSeeOther, "chase overdue invoice").
		requireLocation(t, "/follow-ups", "chase overdue invoice")
	reqs := waitGatewayRequests(t, fake, 2, "invoice reminder chase")
	reminder := reqs[1]
	if reminder.path != "/send/message" {
		t.Fatalf("chase POST path = %q, want /send/message", reminder.path)
	}
	if reminder.phone != "201000000111" {
		t.Fatalf("chase phone = %q, want normalised 201000000111", reminder.phone)
	}
	for _, want := range []string{"عميل التذكير", "تذكير ودي بفاتورتك", "رقم 1", "114.00"} {
		if !strings.Contains(reminder.message, want) {
			t.Fatalf("reminder message %q does not contain %q", reminder.message, want)
		}
	}
	if reminder.authUser != scenarioGatewayUser || reminder.deviceID != scenarioGatewayDevice {
		t.Fatalf("chase auth/device = %q/%q, want %q/%q",
			reminder.authUser, reminder.deviceID, scenarioGatewayUser, scenarioGatewayDevice)
	}
	owner.get("/follow-ups").requireStatus(t, http.StatusOK, "follow-ups after chase").
		requireNotContains(t, "عميل التذكير", "chased invoice leaves the list").
		requireContains(t, "عميل عرض التذكير", "quote still listed")

	// Re-chasing the same invoice: no longer listed → 404, and the
	// fake receives nothing more.
	scenarioChase(t, owner, "invoice", invoiceID).
		requireStatus(t, http.StatusNotFound, "re-chase already-chased invoice")
	if got := len(fake.requests()); got != 2 {
		t.Fatalf("fake gateway requests after re-chase = %d, want 2 (no second send)", got)
	}

	// Quote chase: quote_followup text with number and total.
	scenarioChase(t, owner, "quotation", quoteID).
		requireStatus(t, http.StatusSeeOther, "chase quiet quote").
		requireLocation(t, "/follow-ups", "chase quiet quote")
	reqs = waitGatewayRequests(t, fake, 3, "quote follow-up chase")
	quoteMsg := reqs[2]
	if quoteMsg.phone != "201000000112" {
		t.Fatalf("quote chase phone = %q, want normalised 201000000112", quoteMsg.phone)
	}
	for _, want := range []string{"عميل عرض التذكير", "بنتابع معاك عرض السعر", "رقم 1", "750.00"} {
		if !strings.Contains(quoteMsg.message, want) {
			t.Fatalf("quote message %q does not contain %q", quoteMsg.message, want)
		}
	}
	owner.get("/follow-ups").requireStatus(t, http.StatusOK, "follow-ups after quote chase").
		requireContains(t, "مفيش متابعات مستحقة دلوقتي", "chase list empty after both chases")
}

// --- Chase failure: unreachable, then gateway error, then success ---

// A chase that cannot be delivered — connection dropped, then a
// gateway 500 — answers 502 with the Arabic error and the invoice
// stays eligible (a failed attempt is not a chase). Once the
// gateway recovers, the same chase succeeds and the row leaves.
func TestScenarioBatch4_FollowUps_ChaseFailure502StaysEligible(t *testing.T) {
	fake := newScenarioFakeGateway(t)
	shop := scenarioShopFakeGateway(t, fake)
	owner := shop.owner

	invoiceID, _ := scenarioMakeLinkedInvoice(t, shop, "عميل البوابة الواقعة", "01000000121", "شغلانة البوابة", "100.00")
	waitGatewayRequests(t, fake, 1, "invoice-issued auto-notification")
	scenarioBackdateFinalise(t, shop, invoiceID) // seed shortcut: cannot wait 7 days

	fake.mode.Store(gatewayDrop)
	scenarioChase(t, owner, "invoice", invoiceID).
		requireStatus(t, http.StatusBadGateway, "chase with dropped connection").
		requireContains(t, "التذكير ما اتبعتش", "dropped-connection chase error")
	owner.get("/follow-ups").requireStatus(t, http.StatusOK, "follow-ups after dropped chase").
		requireContains(t, "عميل البوابة الواقعة", "invoice stays eligible after drop")

	fake.mode.Store(gatewayFail)
	scenarioChase(t, owner, "invoice", invoiceID).
		requireStatus(t, http.StatusBadGateway, "chase with gateway 500").
		requireContains(t, "التذكير ما اتبعتش", "gateway-500 chase error")
	owner.get("/follow-ups").requireStatus(t, http.StatusOK, "follow-ups after failed chase").
		requireContains(t, "عميل البوابة الواقعة", "invoice stays eligible after 500")

	fake.mode.Store(gatewayOK)
	scenarioChase(t, owner, "invoice", invoiceID).
		requireStatus(t, http.StatusSeeOther, "chase after gateway recovery")
	owner.get("/follow-ups").requireStatus(t, http.StatusOK, "follow-ups after recovery chase").
		requireNotContains(t, "عميل البوابة الواقعة", "row leaves after successful chase")
	// issued + drop + 500 + success: every attempt reached the fake.
	if got := len(fake.requests()); got != 4 {
		t.Fatalf("fake gateway requests = %d, want 4 (issued, drop, 500, success)", got)
	}
}

// --- Automatic notifications through the fake gateway ---

// Finalising sends the invoice-issued message and entering
// جاهز للتسليم sends the order-ready message, both to the fake
// gateway with the normalised phone and the customer's name,
// invoice number and (for the invoice) grand total.
func TestScenarioBatch4_Notifications_InvoiceIssuedAndOrderReadyViaFakeGateway(t *testing.T) {
	fake := newScenarioFakeGateway(t)
	shop := scenarioShopFakeGateway(t, fake)
	owner := shop.owner

	invoiceID, orderID := scenarioMakeLinkedInvoice(t, shop, "عميل الإشعارات", "01000000131", "شغلانة الإشعارات", "100.00")
	owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "finalised invoice").
		requireContains(t, "رقم الفاتورة: <bdi>1</bdi>", "invoice number issued")

	reqs := waitGatewayRequests(t, fake, 1, "invoice-issued notification")
	issued := reqs[0]
	if issued.path != "/send/message" || issued.phone != "201000000131" {
		t.Fatalf("invoice-issued request = %+v, want /send/message to 201000000131", issued)
	}
	for _, want := range []string{"عميل الإشعارات", "صدرت فاتورتك", "رقم 1", "114.00"} {
		if !strings.Contains(issued.message, want) {
			t.Fatalf("invoice-issued message %q does not contain %q", issued.message, want)
		}
	}

	scenarioWalkToReady(t, owner, orderID)
	owner.get("/work-orders").requireStatus(t, http.StatusOK, "tracking after ready").
		requireContains(t, "جاهز للتسليم", "order reached ready stage")

	reqs = waitGatewayRequests(t, fake, 2, "order-ready notification")
	ready := reqs[1]
	if ready.phone != "201000000131" {
		t.Fatalf("order-ready phone = %q, want 201000000131", ready.phone)
	}
	for _, want := range []string{"عميل الإشعارات", "جاهز للتسليم", "فاتورة رقم 1"} {
		if !strings.Contains(ready.message, want) {
			t.Fatalf("order-ready message %q does not contain %q", ready.message, want)
		}
	}
}

// --- Slow gateway must not delay the triggering response (PR #96) ---

// With the fake gateway hanging until released, finalise and the
// move into جاهز للتسليم both answer promptly (well under the
// gateway hang) and the work stands; once the gateway is released
// both queued notifications are delivered to the fake.
func TestScenarioBatch4_Notifications_SlowGatewayDoesNotDelayResponse(t *testing.T) {
	fake := newScenarioFakeGateway(t)
	fake.mode.Store(gatewaySlow)
	shop := scenarioShopFakeGateway(t, fake)
	owner := shop.owner

	scenarioCreateCustomer(t, owner, "عميل البوابة البطيئة", "01000000141")
	before := scenarioOrderIDs(t, owner)
	scenarioMustAddLine(t, owner, scenarioServicesLine("شغلانة بطيئة", "1", "100.00"))
	invoiceID := scenarioDraftInvoiceID(t, owner)
	scenarioLinkInvoiceCustomer(t, shop, invoiceID, "عميل البوابة البطيئة") // seed shortcut: no customer picker

	start := time.Now()
	scenarioFinalise(t, owner, invoiceID)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("finalise took %v with a hanging gateway — auto-notification must be async", elapsed)
	}
	var orderID string
	for id := range scenarioOrderIDs(t, owner) {
		if !before[id] {
			orderID = id
		}
	}
	if orderID == "" {
		t.Fatal("no order on tracking after finalise")
	}
	// The invoice-issued send is in flight (recorded by the fake,
	// response still hanging) while the user keeps working.
	waitGatewayRequests(t, fake, 1, "invoice-issued send in flight")

	if elapsed := scenarioWalkToReady(t, owner, orderID); elapsed > 2*time.Second {
		t.Fatalf("ready stage move took %v with a hanging gateway — auto-notification must be async", elapsed)
	}
	owner.get("/work-orders").requireStatus(t, http.StatusOK, "tracking after ready").
		requireContains(t, "جاهز للتسليم", "stage changed despite hanging gateway")
	waitGatewayRequests(t, fake, 2, "order-ready send in flight")

	fake.releaseAll()
	reqs := fake.requests()
	if !strings.Contains(reqs[0].message, "صدرت فاتورتك") ||
		!strings.Contains(reqs[1].message, "جاهز للتسليم") {
		t.Fatalf("queued notifications after release = %+v", reqs)
	}
}

// --- Gateway failure never rolls back the work ---

// With the fake gateway answering 500, finalise and the move into
// جاهز للتسليم still succeed and stand, both sends were attempted,
// and the invoice still becomes chase-eligible when overdue (a
// failed automatic notification is not a chase).
func TestScenarioBatch4_Notifications_GatewayFailureDoesNotRollback(t *testing.T) {
	fake := newScenarioFakeGateway(t)
	fake.mode.Store(gatewayFail)
	shop := scenarioShopFakeGateway(t, fake)
	owner := shop.owner

	invoiceID, orderID := scenarioMakeLinkedInvoice(t, shop, "عميل فشل البوابة", "01000000151", "شغلانة فشل البوابة", "100.00")
	owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "invoice after failed notify").
		requireContains(t, "رقم الفاتورة: <bdi>1</bdi>", "finalise stands despite gateway 500").
		requireContains(t, "الحالة: مقفولة", "invoice finalised despite gateway 500")

	scenarioWalkToReady(t, owner, orderID)
	owner.get("/work-orders").requireStatus(t, http.StatusOK, "tracking after ready").
		requireContains(t, "جاهز للتسليم", "stage stands despite gateway 500")

	reqs := waitGatewayRequests(t, fake, 2, "both failed auto-notifications attempted")
	if !strings.Contains(reqs[0].message, "صدرت فاتورتك") ||
		!strings.Contains(reqs[1].message, "جاهز للتسليم") {
		t.Fatalf("attempted notifications = %+v", reqs)
	}

	scenarioBackdateFinalise(t, shop, invoiceID) // seed shortcut: cannot wait 7 days
	owner.get("/follow-ups").requireStatus(t, http.StatusOK, "follow-ups after failed notifications").
		requireContains(t, "عميل فشل البوابة", "invoice still chase-eligible after failed auto-notify")
}
