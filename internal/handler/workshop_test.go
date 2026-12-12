// Tests for the stage-transition endpoint (MT8):
// POST /work-orders/{publicID}/stage.
//
// TDD: written before the implementation (RED first). The boundaries
// under test: auth (no session → login), CSRF (per-session token, like
// logout), role gate (only a holder of a transition key gets through),
// and the state machine (ValidTransition decides the move, 403
// otherwise). The fake store is the stand-in for the real orders table
// Task 26 wires in.
package handler_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/handler"
)

// stageFakeStore is a minimal in-memory OrderStageStore.
type stageFakeStore struct {
	stages   map[string]string
	setCalls int
}

func (f *stageFakeStore) GetOrderStage(ctx context.Context, publicID string) (string, error) {
	stage, ok := f.stages[publicID]
	if !ok {
		return "", sql.ErrNoRows
	}
	return stage, nil
}

func (f *stageFakeStore) SetStage(ctx context.Context, publicID, stage string, byUser int64) error {
	if _, ok := f.stages[publicID]; !ok {
		return sql.ErrNoRows
	}
	f.stages[publicID] = stage
	f.setCalls++
	return nil
}

const stageOrderID = "ord-00000000000000000001"

// seedRoleUser inserts a user with the given role (no CHECK constraint
// on users.role, so workshop/management/designer seed like any role).
func seedRoleUser(t *testing.T, sqldb *sql.DB, publicID, login, role string) {
	t.Helper()
	hash, err := auth.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		"INSERT INTO users (public_id, login, password_hash, name, role, must_change) VALUES (?, ?, ?, ?, ?, 0)",
		publicID, login, hash, login, role,
	); err != nil {
		t.Fatal(err)
	}
}

// loginAs logs in as login and returns the pf_session cookie.
func loginAs(t *testing.T, ts *httptest.Server, login string) *http.Cookie {
	t.Helper()
	resp := postLogin(t, ts, login, testPassword)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /login as %q status = %d, want 302; body: %s", login, resp.StatusCode, body)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			return c
		}
	}
	t.Fatalf("POST /login as %q set no pf_session cookie", login)
	return nil
}

// newStageTestServer wires the transition endpoint the way the real
// server will: behind handler.Server.RequireAuth, so the user the
// handler reads via handler.UserFromContext is the one RequireAuth
// stored (ONE accessor — see the dual-key ruling in the ledger;
// middleware.RequireAuth stores under a different key and must NOT
// wrap this handler).
func newStageTestServer(t *testing.T, sqldb *sql.DB, store *stageFakeStore) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("/work-orders/{publicID}/stage", srv.RequireAuth(srv.TransitionHandler(store)))
	return httptest.NewServer(mux)
}

func postStage(t *testing.T, ts *httptest.Server, publicID, stage, csrf string, session *http.Cookie) *http.Response {
	t.Helper()
	form := url.Values{"stage": {stage}, "csrf_token": {csrf}}
	cookies := []*http.Cookie{}
	if session != nil {
		cookies = []*http.Cookie{session}
	}
	return postForm(t, ts.URL+"/work-orders/"+publicID+"/stage", form, cookies)
}

func TestStageTransitionRequiresWorkshopRole(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234501", "workshop", "workshop")
	seedRoleUser(t, sqldb, "0123456789abcdef01234502", "designer", "designer")
	seedRoleUser(t, sqldb, "0123456789abcdef01234503", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234504", "staff", "employee")
	store := &stageFakeStore{stages: map[string]string{stageOrderID: "تصميم"}}
	ts := newStageTestServer(t, sqldb, store)
	defer ts.Close()

	// A user without any transition key gets 403 and the store is untouched.
	staffSession := loginAs(t, ts, "staff")
	staffCSRF := getLogoutCSRF(t, ts, staffSession)
	resp := postStage(t, ts, stageOrderID, "طباعة", staffCSRF, staffSession)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("staff POST stage status = %d, want 403; body: %s", resp.StatusCode, body)
	}
	if store.stages[stageOrderID] != "تصميم" {
		t.Fatalf("staff move changed the stage to %q, want it untouched", store.stages[stageOrderID])
	}
	if store.setCalls != 0 {
		t.Fatalf("staff move recorded %d SetStage calls, want 0", store.setCalls)
	}

	// No session at all: RequireAuth redirects to /login.
	resp = postStage(t, ts, stageOrderID, "طباعة", "x", nil)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("no-session POST stage status = %d, want 302; body: %s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/login" {
		t.Fatalf("no-session POST stage Location = %q, want /login", loc)
	}

	// Workshop with a bad CSRF token gets 403 before any state change.
	workshopSession := loginAs(t, ts, "workshop")
	workshopCSRF := getLogoutCSRF(t, ts, workshopSession)
	resp = postStage(t, ts, stageOrderID, "طباعة", "bad-token", workshopSession)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad-CSRF POST stage status = %d, want 403; body: %s", resp.StatusCode, body)
	}
	if store.stages[stageOrderID] != "تصميم" {
		t.Fatalf("bad-CSRF move changed the stage to %q, want it untouched", store.stages[stageOrderID])
	}

	// Workshop with the role + valid CSRF: 303 PRG back to the tracking
	// list (Task 26), and the store recorded the new stage.
	resp = postStage(t, ts, stageOrderID, "طباعة", workshopCSRF, workshopSession)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("workshop POST stage status = %d, want 303; body: %s", resp.StatusCode, body)
	}
	if store.stages[stageOrderID] != "طباعة" {
		t.Fatalf("stage after workshop move = %q, want طباعة", store.stages[stageOrderID])
	}
	if store.setCalls != 1 {
		t.Fatalf("SetStage calls = %d, want 1", store.setCalls)
	}
}

func TestStageTransitionRoles(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234501", "workshop", "workshop")
	seedRoleUser(t, sqldb, "0123456789abcdef01234502", "designer", "designer")
	seedRoleUser(t, sqldb, "0123456789abcdef01234503", "management", "management")
	store := &stageFakeStore{stages: map[string]string{stageOrderID: "تصميم"}}
	ts := newStageTestServer(t, sqldb, store)
	defer ts.Close()

	// Designer: تصميم → طباعة is their one move (ADR-8).
	designerSession := loginAs(t, ts, "designer")
	designerCSRF := getLogoutCSRF(t, ts, designerSession)
	resp := postStage(t, ts, stageOrderID, "طباعة", designerCSRF, designerSession)
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("designer تصميم→طباعة status = %d, want 303", resp.StatusCode)
	}
	if store.stages[stageOrderID] != "طباعة" {
		t.Fatalf("stage after designer move = %q, want طباعة", store.stages[stageOrderID])
	}

	// Designer attempting any other move: 403 (here طباعة → تشطيب,
	// a workshop move).
	resp = postStage(t, ts, stageOrderID, "تشطيب", designerCSRF, designerSession)
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("designer طباعة→تشطيب status = %d, want 403", resp.StatusCode)
	}

	// Workshop: backward is 403, skip-ahead is 403.
	workshopSession := loginAs(t, ts, "workshop")
	workshopCSRF := getLogoutCSRF(t, ts, workshopSession)
	resp = postStage(t, ts, stageOrderID, "تصميم", workshopCSRF, workshopSession)
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("workshop backward status = %d, want 403", resp.StatusCode)
	}
	resp = postStage(t, ts, stageOrderID, "جاهز للتسليم", workshopCSRF, workshopSession)
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("workshop skip-ahead status = %d, want 403", resp.StatusCode)
	}

	// Management: backward to any earlier stage is allowed (here
	// طباعة → تصميم), forward is 403.
	managementSession := loginAs(t, ts, "management")
	managementCSRF := getLogoutCSRF(t, ts, managementSession)
	resp = postStage(t, ts, stageOrderID, "تصميم", managementCSRF, managementSession)
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("management backward status = %d, want 303", resp.StatusCode)
	}
	if store.stages[stageOrderID] != "تصميم" {
		t.Fatalf("stage after management move = %q, want تصميم", store.stages[stageOrderID])
	}
	resp = postStage(t, ts, stageOrderID, "طباعة", managementCSRF, managementSession)
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("management forward status = %d, want 403", resp.StatusCode)
	}

	// Admin (holds every permission, Task 7): forward works.
	adminSession := loginAs(t, ts, "admin")
	adminCSRF := getLogoutCSRF(t, ts, adminSession)
	resp = postStage(t, ts, stageOrderID, "طباعة", adminCSRF, adminSession)
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("admin forward status = %d, want 303", resp.StatusCode)
	}
}

func TestStageTransitionValidation(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234501", "workshop", "workshop")
	store := &stageFakeStore{stages: map[string]string{stageOrderID: "تصميم"}}
	ts := newStageTestServer(t, sqldb, store)
	defer ts.Close()

	session := loginAs(t, ts, "workshop")
	csrf := getLogoutCSRF(t, ts, session)

	// GET is not a transition.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/work-orders/"+stageOrderID+"/stage", nil)
	req.AddCookie(session)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET stage status = %d, want 405", resp.StatusCode)
	}

	// Missing stage field: 400.
	form := url.Values{"csrf_token": {csrf}}
	resp = postForm(t, ts.URL+"/work-orders/"+stageOrderID+"/stage", form, []*http.Cookie{session})
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing-stage POST status = %d, want 400", resp.StatusCode)
	}

	// Unknown stage name: no valid transition, 403.
	resp = postStage(t, ts, stageOrderID, "مجهولة", csrf, session)
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unknown-stage POST status = %d, want 403", resp.StatusCode)
	}

	// Unknown order: the store has no such row, 404.
	resp = postStage(t, ts, "ord-00000000000000000099", "طباعة", csrf, session)
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown-order POST status = %d, want 404", resp.StatusCode)
	}

	// The real order is untouched by all the rejected attempts.
	if store.stages[stageOrderID] != "تصميم" {
		t.Fatalf("stage after rejected attempts = %q, want تصميم", store.stages[stageOrderID])
	}
	if store.setCalls != 0 {
		t.Fatalf("SetStage calls = %d, want 0", store.setCalls)
	}
}
