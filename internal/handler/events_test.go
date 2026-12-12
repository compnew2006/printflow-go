// Tests for GET /events (Stage 6, Task L1): session auth, tenant
// from the session only, unknown / cross-tenant / other-branch order
// is a generic 404, subscribed clients receive stage frames (stage
// only, never prices), the tenant feed is branch-filtered, and the
// heartbeat keeps the stream alive.
//
// TDD: written before the implementation (RED first).
package handler_test

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/live"
	"printflow-go/internal/middleware"
	"printflow-go/internal/tenant"
)

// newEventsServer wires GET /events the way cmd/server/main.go does:
// SecurityHeaders outermost, router-wide RequireCSRF inside it (GET
// must pass through untouched), plus the login routes the fixtures
// need.
func newEventsServer(t *testing.T, sqldb *sql.DB) (*handler.Server, *httptest.Server) {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /events", srv.Events)
	ts := httptest.NewServer(middleware.SecurityHeaders(srv.RequireCSRF(mux)))
	t.Cleanup(ts.Close)
	return srv, ts
}

// sseClient is one open /events stream, read frame by frame. Frames
// are separated by a blank line; lines arrive on a channel so reads
// are timeout-guarded instead of sleep-based.
type sseClient struct {
	resp  *http.Response
	lines chan string
}

func openEvents(t *testing.T, ts *httptest.Server, path string, session *http.Cookie) *sseClient {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if session != nil {
		req.AddCookie(session)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	c := &sseClient{resp: resp, lines: make(chan string, 64)}
	go func() {
		defer close(c.lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
	}()
	return c
}

// frame returns the next SSE frame (lines up to the blank separator),
// failing after a timeout instead of hanging the suite.
func (c *sseClient) frame(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	deadline := time.After(5 * time.Second)
	for {
		select {
		case line, ok := <-c.lines:
			if !ok {
				t.Fatalf("stream closed mid-frame; got so far: %q", b.String())
			}
			if line == "" {
				return b.String()
			}
			b.WriteString(line)
			b.WriteString("\n")
		case <-deadline:
			t.Fatalf("timed out waiting for SSE frame; got so far: %q", b.String())
		}
	}
}

// stageFrame reads frames until a stage event frame arrives (skipping
// comment/heartbeat frames) and returns its decoded JSON payload.
func (c *sseClient) stageFrame(t *testing.T) map[string]any {
	t.Helper()
	for {
		frame := c.frame(t)
		if strings.HasPrefix(frame, ":") {
			continue // connected / heartbeat comment
		}
		if !strings.HasPrefix(frame, "event: stage\n") {
			t.Fatalf("unexpected SSE frame %q, want event: stage", frame)
		}
		data := strings.TrimPrefix(strings.SplitN(frame, "\n", 2)[1], "data: ")
		var payload map[string]any
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			t.Fatalf("stage frame data %q is not JSON: %v", data, err)
		}
		return payload
	}
}

// getEventsStatus does a plain GET /events (no streaming read) and
// returns status, body and headers — for the redirect/404 cases.
func getEventsStatus(t *testing.T, ts *httptest.Server, path string, session *http.Cookie) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if session != nil {
		req.AddCookie(session)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

// TestEventsAnonRedirectsToLogin: no session, no stream — the
// RequireAuth pattern (302 /login), even with an order param.
func TestEventsAnonRedirectsToLogin(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	_, ts := newEventsServer(t, sqldb)

	for _, path := range []string{"/events", "/events?order=" + trackingOrderLate} {
		status, _, header := getEventsStatus(t, ts, path, nil)
		if status != http.StatusFound || header.Get("Location") != "/login" {
			t.Fatalf("anon GET %s = %d -> %q, want 302 /login", path, status, header.Get("Location"))
		}
	}
}

// TestEventsUnknownAndOtherBranchOrder404: an unknown order and
// another branch's order are the same generic 404 with no data —
// exactly like the stage-transition endpoint.
func TestEventsUnknownAndOtherBranchOrder404(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	_, ts := newEventsServer(t, sqldb)
	session := loginAs(t, ts, "workshop")

	for _, order := range []string{"does-not-exist", trackingOrderBranch} {
		status, body, header := getEventsStatus(t, ts, "/events?order="+order, session)
		if status != http.StatusNotFound {
			t.Fatalf("GET /events?order=%s = %d, want 404; body: %s", order, status, body)
		}
		if strings.Contains(body, order) || strings.Contains(header.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("404 for order %s leaks data: body %q, content-type %q",
				order, body, header.Get("Content-Type"))
		}
	}
}

// TestEventsOrderSubscriberReceivesStageFrame: a subscribed client
// gets the SSE headers, the initial comment, then the published stage
// frame for ITS order only — JSON carrying stage, never prices. An
// event for another order published first must not arrive (the first
// stage frame is the subscribed order's, deterministically, because
// hub delivery is synchronous into the buffered channel).
func TestEventsOrderSubscriberReceivesStageFrame(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	srv, ts := newEventsServer(t, sqldb)
	session := loginAs(t, ts, "workshop")

	c := openEvents(t, ts, "/events?order="+trackingOrderLate, session)
	if c.resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /events?order=... = %d, want 200", c.resp.StatusCode)
	}
	if ct := c.resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	if cc := c.resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", cc)
	}
	// CSP default-src 'self' already covers same-origin EventSource
	// (connect-src falls back to default-src): no header change.
	if csp := c.resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("Content-Security-Policy = %q, want default-src 'self'", csp)
	}
	if first := c.frame(t); !strings.HasPrefix(first, ":") {
		t.Fatalf("first frame = %q, want the initial comment", first)
	}

	// Legacy single-DB mode has no tenant slug: the session tenant
	// key is "" (registry mode uses the real slug, tested below).
	srv.Hub.Publish("", live.Event{OrderPublicID: trackingOrderFuture, Stage: "تصميم", At: "2026-12-12T00:00:00Z", ByUser: 3})
	srv.Hub.Publish("", live.Event{OrderPublicID: trackingOrderLate, Stage: "طباعة", At: "2026-12-12T00:00:01Z", ByUser: 3})

	payload := c.stageFrame(t)
	if payload["order_public_id"] != trackingOrderLate || payload["stage"] != "طباعة" {
		t.Fatalf("stage payload = %v, want order %s stage طباعة", payload, trackingOrderLate)
	}
	if payload["at"] != "2026-12-12T00:00:01Z" || payload["by_user"] != float64(3) {
		t.Fatalf("stage payload = %v, want at/by_user carried through", payload)
	}
	for key := range payload {
		switch key {
		case "order_public_id", "stage", "at", "by_user":
		default:
			t.Fatalf("stage payload carries unexpected key %q (stage only, no prices): %v", key, payload)
		}
	}
}

// TestEventsTenantFeedBranchFiltered: the tenant feed (no order
// param) receives the tenant's stage events, but an event for
// another branch's order is filtered out for a branch-scoped session
// — the feed must not bypass the tracking list's branch scope.
func TestEventsTenantFeedBranchFiltered(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	srv, ts := newEventsServer(t, sqldb)
	session := loginAs(t, ts, "workshop") // branch 1, no branches.cross

	c := openEvents(t, ts, "/events", session)
	if c.resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /events = %d, want 200", c.resp.StatusCode)
	}
	if first := c.frame(t); !strings.HasPrefix(first, ":") {
		t.Fatalf("first frame = %q, want the initial comment", first)
	}

	// Branch-2 order first, then a branch-1 order: the first stage
	// frame must be the branch-1 one.
	srv.Hub.Publish("", live.Event{OrderPublicID: trackingOrderBranch, Stage: "تشطيب", At: "2026-12-12T00:00:00Z", ByUser: 3})
	srv.Hub.Publish("", live.Event{OrderPublicID: trackingOrderLate, Stage: "طباعة", At: "2026-12-12T00:00:01Z", ByUser: 3})

	payload := c.stageFrame(t)
	if payload["order_public_id"] != trackingOrderLate {
		t.Fatalf("feed first stage payload = %v, want branch-1 order %s (branch-2 event filtered)",
			payload, trackingOrderLate)
	}
}

// TestEventsHeartbeat: with the interval shrunk, heartbeat comments
// arrive on the stream (event-driven read, no fixed sleep).
func TestEventsHeartbeat(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	srv, ts := newEventsServer(t, sqldb)
	srv.EventsHeartbeat = 10 * time.Millisecond
	session := loginAs(t, ts, "workshop")

	c := openEvents(t, ts, "/events", session)
	if c.resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /events = %d, want 200", c.resp.StatusCode)
	}
	// First frame is the initial comment; a heartbeat comment must
	// follow without any event being published.
	for i := 0; i < 2; i++ {
		if frame := c.frame(t); !strings.HasPrefix(frame, ":") {
			t.Fatalf("frame %d = %q, want a comment (connected/heartbeat)", i, frame)
		}
	}
}

// TestEventsCrossTenantOrder404AndFeedIsolation: registry mode —
// tenant A's session asking for tenant B's order gets the generic
// 404 (a ?tenant=bb query trick changes nothing: the tenant comes
// from the session only), and A's feed never receives B's events.
func TestEventsCrossTenantOrder404AndFeedIsolation(t *testing.T) {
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
		// Provisioned admins must change password at first login;
		// clear it so RequireAuth lets the session reach /events.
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
	mux.HandleFunc("GET /events", srv.Events)
	ts := httptest.NewServer(middleware.SecurityHeaders(srv.RequireCSRF(mux)))
	t.Cleanup(ts.Close)

	sessionA := loginSessionSlug(t, ts, "aa", "admin-a", "pass-a")

	for _, path := range []string{
		"/events?order=" + orderB,
		"/events?tenant=bb&order=" + orderB, // query tenant must be ignored
	} {
		status, body, _ := getEventsStatus(t, ts, path, sessionA)
		if status != http.StatusNotFound {
			t.Fatalf("tenant A GET %s = %d, want 404; body: %s", path, status, body)
		}
		if strings.Contains(body, orderB) {
			t.Fatalf("cross-tenant 404 leaks the order id: %q", body)
		}
	}

	// A's feed: publish B's event first, then A's — the first stage
	// frame must be A's.
	c := openEvents(t, ts, "/events", sessionA)
	if c.resp.StatusCode != http.StatusOK {
		t.Fatalf("tenant A GET /events = %d, want 200", c.resp.StatusCode)
	}
	if first := c.frame(t); !strings.HasPrefix(first, ":") {
		t.Fatalf("first frame = %q, want the initial comment", first)
	}
	srv.Hub.Publish("bb", live.Event{OrderPublicID: orderB, Stage: "طباعة", At: "2026-12-12T00:00:00Z", ByUser: 1})
	srv.Hub.Publish("aa", live.Event{OrderPublicID: orderA, Stage: "تصميم", At: "2026-12-12T00:00:01Z", ByUser: 1})

	payload := c.stageFrame(t)
	if payload["order_public_id"] != orderA || payload["stage"] != "تصميم" {
		t.Fatalf("tenant A feed payload = %v, want only tenant A's order %s", payload, orderA)
	}
}
