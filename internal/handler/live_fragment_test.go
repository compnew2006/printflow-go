// Tests for Task L2 (Stage 6, ADR-8): a successful stage transition
// publishes to the live hub (a failed one publishes nothing), the
// status-fragment endpoint re-reads current stage state (auth,
// tenant+branch scoped, escaped, no prices), and the tracking page
// carries live rows plus the external live.js client (zero inline
// script, CSP default-src 'self').
//
// TDD: written before the implementation (RED first).
package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/live"
	"printflow-go/internal/middleware"
	"printflow-go/internal/tenant"
	"printflow-go/static"
)

// newLiveServer wires the L2 routes the way cmd/server/main.go does:
// SecurityHeaders outermost, router-wide RequireCSRF inside it.
func newLiveServer(t *testing.T, sqldb *sql.DB) (*handler.Server, *httptest.Server) {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders", srv.TrackingList)
	mux.HandleFunc("POST /work-orders/{publicID}/stage", srv.WorkOrderStageTransition)
	mux.HandleFunc("GET /events", srv.Events)
	mux.HandleFunc("GET /orders/{publicID}/status-fragment", srv.OrderStatusFragment)
	mux.HandleFunc("GET /static/live.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write([]byte(static.LiveJS))
	})
	ts := httptest.NewServer(middleware.SecurityHeaders(srv.RequireCSRF(mux)))
	t.Cleanup(ts.Close)
	return srv, ts
}

func postLiveStage(t *testing.T, ts *httptest.Server, session *http.Cookie, csrf, publicID, stage string) int {
	t.Helper()
	status, _, _ := postCustomerForm(t, ts, "/work-orders/"+publicID+"/stage",
		url.Values{"csrf_token": {csrf}, "stage": {stage}}, session)
	return status
}

// recvLiveEvent returns the next hub event, failing instead of hanging.
func recvLiveEvent(t *testing.T, ch chan live.Event) live.Event {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for published live event")
		return live.Event{}
	}
}

// assertNoLiveEvent proves nothing was published: hub delivery is a
// synchronous non-blocking send into the buffered channel, so by the
// time the POST response returned, any event would already be queued.
func assertNoLiveEvent(t *testing.T, ch chan live.Event, what string) {
	t.Helper()
	select {
	case ev := <-ch:
		t.Fatalf("%s received unexpected event %+v, want none", what, ev)
	default:
	}
}

// TestTransitionPublishesToOrderSubscriberOnly: POST stage (workshop,
// تصميم → طباعة) publishes exactly one event to that order's
// subscriber, carrying the new stage, an RFC3339 timestamp and the
// acting user; another order's subscriber receives nothing.
func TestTransitionPublishesToOrderSubscriberOnly(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	srv, ts := newLiveServer(t, sqldb)

	lateCh, unsubLate := srv.Hub.Subscribe("", trackingOrderLate)
	defer unsubLate()
	futureCh, unsubFuture := srv.Hub.Subscribe("", trackingOrderFuture)
	defer unsubFuture()

	workshop := loginAs(t, ts, "workshop")
	csrf := getLogoutCSRF(t, ts, workshop)
	if status := postLiveStage(t, ts, workshop, csrf, trackingOrderLate, "طباعة"); status != http.StatusSeeOther {
		t.Fatalf("workshop تصميم→طباعة = %d, want 303", status)
	}

	ev := recvLiveEvent(t, lateCh)
	if ev.OrderPublicID != trackingOrderLate || ev.Stage != "طباعة" {
		t.Fatalf("published event = %+v, want order %s stage طباعة", ev, trackingOrderLate)
	}
	if _, err := time.Parse(time.RFC3339, ev.At); err != nil {
		t.Fatalf("published event At = %q, want RFC3339: %v", ev.At, err)
	}
	var workshopID int64
	if err := sqldb.QueryRow("SELECT id FROM users WHERE login = 'workshop'").Scan(&workshopID); err != nil {
		t.Fatal(err)
	}
	if ev.ByUser != workshopID {
		t.Fatalf("published event ByUser = %d, want workshop user %d", ev.ByUser, workshopID)
	}
	assertNoLiveEvent(t, futureCh, "other order subscriber")
	assertNoLiveEvent(t, lateCh, "order subscriber (second event)")
}

// TestFailedTransitionPublishesNothing: a rejected move (workshop
// backward, 403) must not publish — no transition, no event.
func TestFailedTransitionPublishesNothing(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	srv, ts := newLiveServer(t, sqldb)

	ch, unsub := srv.Hub.Subscribe("", trackingOrderLate)
	defer unsub()
	feedCh, unsubFeed := srv.Hub.Subscribe("", "")
	defer unsubFeed()

	workshop := loginAs(t, ts, "workshop")
	csrf := getLogoutCSRF(t, ts, workshop)
	if status := postLiveStage(t, ts, workshop, csrf, trackingOrderLate, "جديد"); status != http.StatusForbidden {
		t.Fatalf("workshop backward = %d, want 403", status)
	}
	assertNoLiveEvent(t, ch, "order subscriber after failed transition")
	assertNoLiveEvent(t, feedCh, "tenant feed after failed transition")
	if got := orderStageName(t, sqldb, trackingOrderLate); got != "تصميم" {
		t.Fatalf("stage after failed transition = %q, want تصميم", got)
	}
}

// TestTransitionEndToEndSSEFrame: subscribe /events?order=X, POST the
// transition, the stage frame arrives on the stream.
func TestTransitionEndToEndSSEFrame(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	_, ts := newLiveServer(t, sqldb)
	session := loginAs(t, ts, "workshop")
	csrf := getLogoutCSRF(t, ts, session)

	c := openEvents(t, ts, "/events?order="+trackingOrderLate, session)
	if c.resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /events?order=... = %d, want 200", c.resp.StatusCode)
	}
	if first := c.frame(t); !strings.HasPrefix(first, ":") {
		t.Fatalf("first frame = %q, want the initial comment", first)
	}

	if status := postLiveStage(t, ts, session, csrf, trackingOrderLate, "طباعة"); status != http.StatusSeeOther {
		t.Fatalf("workshop تصميم→طباعة = %d, want 303", status)
	}
	payload := c.stageFrame(t)
	if payload["order_public_id"] != trackingOrderLate || payload["stage"] != "طباعة" {
		t.Fatalf("SSE payload = %v, want order %s stage طباعة", payload, trackingOrderLate)
	}
}

// TestStatusFragment: auth required (anon 302 /login); a branch-scoped
// session gets the current stage only — no price/total/customer
// strings ever; unknown and other-branch orders are the same generic
// 404 with no data.
func TestStatusFragment(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	_, ts := newLiveServer(t, sqldb)

	status, _, location := getCustomers(t, ts, "/orders/"+trackingOrderLate+"/status-fragment", nil)
	if status != http.StatusFound || location != "/login" {
		t.Fatalf("anon fragment = %d -> %q, want 302 /login", status, location)
	}

	for _, login := range []string{"workshop", "designer", "management"} {
		session := loginAs(t, ts, login)
		status, body, _ := getCustomers(t, ts, "/orders/"+trackingOrderLate+"/status-fragment", session)
		if status != http.StatusOK {
			t.Fatalf("%s fragment = %d, want 200; body: %s", login, status, body)
		}
		if !strings.Contains(body, "تصميم") {
			t.Fatalf("%s fragment missing current stage تصميم; body: %s", login, body)
		}
		for _, leak := range []string{"1140.00", "1000.00", "الإجمالي", "جنيه", "عميل التتبع", trackingOrderLate} {
			if strings.Contains(body, leak) {
				t.Fatalf("%s fragment leaks %q — stage only; body: %s", login, leak, body)
			}
		}
	}

	session := loginAs(t, ts, "workshop")
	for _, id := range []string{"does-not-exist", trackingOrderBranch} {
		status, body, _ := getCustomers(t, ts, "/orders/"+id+"/status-fragment", session)
		if status != http.StatusNotFound {
			t.Fatalf("fragment for %s = %d, want generic 404; body: %s", id, status, body)
		}
		if strings.Contains(body, id) || strings.Contains(body, "طباعة") {
			t.Fatalf("fragment 404 for %s leaks data: %q", id, body)
		}
	}
}

// TestStatusFragmentReflectsTransition: the fragment re-reads state —
// after a transition it shows the new stage (the client never applies
// the event payload blindly, it re-reads this fragment).
func TestStatusFragmentReflectsTransition(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	_, ts := newLiveServer(t, sqldb)
	session := loginAs(t, ts, "workshop")
	csrf := getLogoutCSRF(t, ts, session)

	if status := postLiveStage(t, ts, session, csrf, trackingOrderLate, "طباعة"); status != http.StatusSeeOther {
		t.Fatalf("workshop تصميم→طباعة = %d, want 303", status)
	}
	status, body, _ := getCustomers(t, ts, "/orders/"+trackingOrderLate+"/status-fragment", session)
	if status != http.StatusOK || !strings.Contains(body, "طباعة") {
		t.Fatalf("fragment after transition = %d %q, want 200 containing طباعة", status, body)
	}
}

// TestStatusFragmentEscapesRenamedStage: stage names are
// tenant-renamable, so a renamed stage carrying HTML must come back
// escaped, never as live markup.
func TestStatusFragmentEscapesRenamedStage(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	if _, err := sqldb.Exec(
		"UPDATE stages SET name = '<script>alert(1)</script>' WHERE name = 'تصميم'",
	); err != nil {
		t.Fatal(err)
	}
	_, ts := newLiveServer(t, sqldb)
	session := loginAs(t, ts, "workshop")

	status, body, _ := getCustomers(t, ts, "/orders/"+trackingOrderLate+"/status-fragment", session)
	if status != http.StatusOK {
		t.Fatalf("fragment = %d, want 200; body: %s", status, body)
	}
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatalf("fragment carries unescaped renamed stage: %s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("fragment missing escaped renamed stage; body: %s", body)
	}
}

// TestStatusFragmentCarriesCanonicalDataStage (FIX-SELECT-LIVE): the
// fragment carries the machine-readable current stage in data-stage
// so live.js can sync the row's «نقل لمرحلة» select without a reload.
// The value is the CANONICAL workshop.Stages name (the select's
// option value), never the tenant-renamed display name — a rename
// must not break the sync. It tracks transitions too.
func TestStatusFragmentCarriesCanonicalDataStage(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	if _, err := sqldb.Exec(
		"UPDATE stages SET name = 'قسم التصميم' WHERE name = 'تصميم'",
	); err != nil {
		t.Fatal(err)
	}
	_, ts := newLiveServer(t, sqldb)
	session := loginAs(t, ts, "workshop")
	csrf := getLogoutCSRF(t, ts, session)

	status, body, _ := getCustomers(t, ts, "/orders/"+trackingOrderLate+"/status-fragment", session)
	if status != http.StatusOK {
		t.Fatalf("fragment = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, `data-stage="تصميم"`) {
		t.Fatalf("fragment missing canonical data-stage=\"تصميم\" (display renamed); body: %s", body)
	}
	if !strings.Contains(body, "قسم التصميم") {
		t.Fatalf("fragment missing renamed display name; body: %s", body)
	}

	if status := postLiveStage(t, ts, session, csrf, trackingOrderLate, "طباعة"); status != http.StatusSeeOther {
		t.Fatalf("workshop تصميم→طباعة = %d, want 303", status)
	}
	status, body, _ = getCustomers(t, ts, "/orders/"+trackingOrderLate+"/status-fragment", session)
	if status != http.StatusOK || !strings.Contains(body, `data-stage="طباعة"`) {
		t.Fatalf("fragment after transition = %d %q, want 200 with data-stage=\"طباعة\"", status, body)
	}
}

// TestStatusFragmentCrossTenant404: registry mode — tenant A's
// session asking for tenant B's order fragment gets the generic 404;
// its own order's fragment works.
func TestStatusFragmentCrossTenant404(t *testing.T) {
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dir, "Tenant B", "bb", "default", "admin-b", "pass-b"); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)

	const orderA = "aaaaaaaaaaaaaaaaaaaaaaaa"
	const orderB = "bbbbbbbbbbbbbbbbbbbbbbbb"
	for slug, order := range map[string]string{"aa": orderA, "bb": orderB} {
		tdb, err := reg.DB(slug)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tdb.Exec(`UPDATE users SET must_change = 0`); err != nil {
			t.Fatal(err)
		}
		if _, err := tdb.Exec(
			`INSERT INTO orders (public_id, stage_id, branch_id)
			 SELECT ?, id, 1 FROM stages WHERE name = 'جديد'`, order,
		); err != nil {
			t.Fatalf("seed order in tenant %s: %v", slug, err)
		}
	}

	srv := handler.NewWithRegistry(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("GET /orders/{publicID}/status-fragment", srv.OrderStatusFragment)
	ts := httptest.NewServer(middleware.SecurityHeaders(srv.RequireCSRF(mux)))
	t.Cleanup(ts.Close)

	sessionA := loginSessionSlug(t, ts, "aa", "admin-a", "pass-a")
	status, body, _ := getCustomers(t, ts, "/orders/"+orderB+"/status-fragment", sessionA)
	if status != http.StatusNotFound {
		t.Fatalf("tenant A fragment for tenant B order = %d, want 404; body: %s", status, body)
	}
	if strings.Contains(body, orderB) || strings.Contains(body, "جديد") {
		t.Fatalf("cross-tenant fragment 404 leaks data: %q", body)
	}
	status, body, _ = getCustomers(t, ts, "/orders/"+orderA+"/status-fragment", sessionA)
	if status != http.StatusOK || !strings.Contains(body, "جديد") {
		t.Fatalf("tenant A fragment for own order = %d %q, want 200 containing جديد", status, body)
	}
}

// TestTrackingLiveRowsAndExternalScript: every role's tracking page
// carries data-order-id rows with an identifiable stage cell and the
// external live.js client — and zero inline script (CSP).
func TestTrackingLiveRowsAndExternalScript(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	_, ts := newLiveServer(t, sqldb)

	for _, login := range []string{"workshop", "designer", "management"} {
		session := loginAs(t, ts, login)
		status, body, _ := getCustomers(t, ts, "/work-orders", session)
		if status != http.StatusOK {
			t.Fatalf("%s GET /work-orders = %d, want 200; body: %s", login, status, body)
		}
		if !strings.Contains(body, `data-order-id="`+trackingOrderLate+`"`) {
			t.Fatalf("%s tracking page missing data-order-id row; body: %s", login, body)
		}
		if !strings.Contains(body, "data-stage-cell") {
			t.Fatalf("%s tracking page missing identifiable stage cell; body: %s", login, body)
		}
		// The server-rendered badge carries the same canonical
		// data-stage the live fragment swaps in (FIX-SELECT-LIVE).
		if !strings.Contains(body, `data-stage="تصميم"`) {
			t.Fatalf("%s tracking page badge missing canonical data-stage; body: %s", login, body)
		}
		if !strings.Contains(body, `<script src="/static/live.js" defer></script>`) {
			t.Fatalf("%s tracking page missing external live.js; body: %s", login, body)
		}
		// Zero inline script: the two script tags are the shell's
		// external live.js + validate.js clients, and there are no
		// inline event handlers.
		if !strings.Contains(body, `<script src="/static/validate.js" defer></script>`) {
			t.Fatalf("%s tracking page missing external validate.js; body: %s", login, body)
		}
		if n := strings.Count(body, "<script"); n != 2 {
			t.Fatalf("%s tracking page has %d script tags, want exactly 2 (external live.js + validate.js)", login, n)
		}
		for _, inline := range []string{"<script>", "onclick=", "onload="} {
			if strings.Contains(body, inline) {
				t.Fatalf("%s tracking page carries inline script %q; body: %s", login, inline, body)
			}
		}
	}
}

// TestLiveJSClient: the embedded client opens the tenant EventSource
// feed, re-reads the status fragment on a stage event (never applies
// the event's stage blindly), refreshes all rows on (re)connect,
// falls back to 15s polling when EventSource is unavailable/errors,
// and guards the fragment swap with resp.redirected: an expired
// session 302s the fragment fetch to /login, fetch follows it with
// resp.ok true, and the login page must never be swapped into a
// stage cell — live updates stop instead (source closed).
func TestLiveJSClient(t *testing.T) {
	js := static.LiveJS
	for _, want := range []string{
		"new EventSource('/events')",
		"addEventListener('stage'",
		"/status-fragment",
		"data-order-id",
		"data-stage-cell",
		"onopen",
		"onerror",
		"15000",
		"setInterval",
		// Expired-session guard: redirected fragment reads (302 to
		// /login, followed by fetch) are never swapped in, and the
		// stream is closed rather than left polling a dead session.
		"resp.redirected",
		"source.close()",
		// FIX-SELECT-LIVE: after the fragment swap the row's
		// «نقل لمرحلة» select is synced from the fragment's
		// data-stage (server state only, no stage names in JS),
		// only when a matching option exists, and never while the
		// user is interacting with that select (focused).
		"getAttribute('data-stage')",
		`select[name="stage"]`,
		"document.activeElement",
		"select.options",
		"select.value = stage",
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("live.js missing %q:\n%s", want, js)
		}
	}
	// Never blindly apply the event payload's stage: the client only
	// takes the order id from the event and re-reads server state.
	for _, banned := range []string{".stage", "['stage']", `["stage"]`} {
		if strings.Contains(js, banned) {
			t.Fatalf("live.js reads the event stage (%q) instead of re-reading the fragment:\n%s", banned, js)
		}
	}

	// Served like style.css: same-origin static file.
	sqldb := openTestDB(t)
	_, ts := newLiveServer(t, sqldb)
	status, body, _ := getCustomers(t, ts, "/static/live.js", nil)
	if status != http.StatusOK || body != js {
		t.Fatalf("GET /static/live.js = %d, want 200 with the embedded client", status)
	}
}
