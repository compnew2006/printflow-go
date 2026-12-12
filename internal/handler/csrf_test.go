package handler_test

import (
	"bytes"
	"database/sql"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// newCSRFTestServer builds a mux wired exactly like cmd/server/main.go
// wires it — all routes wrapped in srv.RequireCSRF — plus a /probe stub
// that always answers 200, so the middleware can be observed without
// any handler's own inline CSRF check in the way. The stub is what
// proves the middleware itself rejects: a 403 from /probe can only
// have come from RequireCSRF.
func newCSRFTestServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("GET /favicon.ico", handler.Favicon)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("/change-password", srv.ChangePassword)
	mux.HandleFunc("/probe", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	return httptest.NewServer(srv.RequireCSRF(mux))
}

// postProbe posts form to /probe with the given cookies, without
// following redirects, and returns the status code.
func postProbe(t *testing.T, ts *httptest.Server, form url.Values, cookies []*http.Cookie) int {
	t.Helper()
	resp := postForm(t, ts.URL+"/probe", form, cookies)
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	return resp.StatusCode
}

// TestRequireCSRFPreLogin exercises the middleware on a pre-login
// (no session) request, where the expected token is the pf_csrf
// double-submit cookie value.
func TestRequireCSRFPreLogin(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newCSRFTestServer(t, sqldb)
	defer ts.Close()

	cookie, token := getLoginCSRF(t, ts)

	// Wrong token -> 403.
	if got := postProbe(t, ts, url.Values{"csrf_token": {"attacker-token"}}, []*http.Cookie{cookie}); got != http.StatusForbidden {
		t.Fatalf("POST /probe wrong token status = %d, want 403", got)
	}
	// No token at all -> 403.
	if got := postProbe(t, ts, url.Values{}, []*http.Cookie{cookie}); got != http.StatusForbidden {
		t.Fatalf("POST /probe no token status = %d, want 403", got)
	}
	// No cookie and no token -> 403 (fails closed on an empty
	// expected token, never passes through).
	if got := postProbe(t, ts, url.Values{}, nil); got != http.StatusForbidden {
		t.Fatalf("POST /probe no cookie no token status = %d, want 403", got)
	}
	// Valid double-submit token -> passes through to the handler (200).
	if got := postProbe(t, ts, url.Values{"csrf_token": {token}}, []*http.Cookie{cookie}); got != http.StatusOK {
		t.Fatalf("POST /probe valid token status = %d, want 200", got)
	}
	// GET passes through untouched.
	resp, err := http.DefaultClient.Get(ts.URL + "/probe")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /probe status = %d, want 200", resp.StatusCode)
	}
}

// TestRequireCSRFAuthenticated exercises the middleware on an
// authenticated request, where the expected token is the per-session
// token from the sessions row — not the pre-login double-submit token.
func TestRequireCSRFAuthenticated(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newCSRFTestServer(t, sqldb)
	defer ts.Close()

	sessionCookie := loginSession(t, ts)
	sessionToken := getLogoutCSRF(t, ts, sessionCookie)

	// Wrong token -> 403.
	if got := postProbe(t, ts, url.Values{"csrf_token": {"attacker-token"}}, []*http.Cookie{sessionCookie}); got != http.StatusForbidden {
		t.Fatalf("POST /probe wrong token status = %d, want 403", got)
	}
	// No token -> 403.
	if got := postProbe(t, ts, url.Values{}, []*http.Cookie{sessionCookie}); got != http.StatusForbidden {
		t.Fatalf("POST /probe no token status = %d, want 403", got)
	}
	// The pre-login double-submit token does NOT satisfy an
	// authenticated request: the session token is the expected one.
	_, loginToken := getLoginCSRF(t, ts)
	if got := postProbe(t, ts, url.Values{"csrf_token": {loginToken}}, []*http.Cookie{sessionCookie}); got != http.StatusForbidden {
		t.Fatalf("POST /probe pre-login token with session status = %d, want 403", got)
	}
	// Valid per-session token -> passes through (200).
	if got := postProbe(t, ts, url.Values{"csrf_token": {sessionToken}}, []*http.Cookie{sessionCookie}); got != http.StatusOK {
		t.Fatalf("POST /probe valid token status = %d, want 200", got)
	}
	// GET passes through untouched.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/probe", nil)
	req.AddCookie(sessionCookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /probe status = %d, want 200", resp.StatusCode)
	}
}

// TestRequireCSRFRealRoutesStillWork proves the middleware does not
// break the real login/logout flows it wraps: a valid login still
// authenticates (302) and a valid logout still logs out (302).
func TestRequireCSRFRealRoutesStillWork(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newCSRFTestServer(t, sqldb)
	defer ts.Close()

	resp := postLogin(t, ts, "admin", testPassword)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /login status = %d, want 302; body: %s", resp.StatusCode, body)
	}
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("POST /login set no pf_session cookie")
	}

	token := getLogoutCSRF(t, ts, sessionCookie)
	logoutResp := postForm(t, ts.URL+"/logout", url.Values{"csrf_token": {token}}, []*http.Cookie{sessionCookie})
	defer logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusFound {
		t.Fatalf("POST /logout status = %d, want 302", logoutResp.StatusCode)
	}
}

// TestRequireCSRFLoginRejectionShowsArabicPage proves FIX-2b survives
// the router-wide middleware: a forged/stale POST /login rejected by
// RequireCSRF itself (through the middleware-wrapped server, as wired
// in cmd/server/main.go) still gets the Arabic 403 page with a link
// back to /login, not the bare "forbidden" text. The older
// TestLoginCSRF403ShowsArabicPageWithLoginLink runs against the raw
// mux with no middleware wrap, so it cannot catch a middleware-level
// regression of this page.
func TestRequireCSRFLoginRejectionShowsArabicPage(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newCSRFTestServer(t, sqldb)
	defer ts.Close()

	creds := url.Values{"login": {"admin"}, "password": {testPassword}}

	// Case 1: no pf_csrf cookie at all.
	resp := postForm(t, ts.URL+"/login", creds, nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	checkLoginCSRF403Page(t, resp, string(body), "middleware, no CSRF cookie")

	// Case 2: valid cookie, wrong form token.
	cookie, _ := getLoginCSRF(t, ts)
	wrong := url.Values{"login": {"admin"}, "password": {testPassword}, "csrf_token": {"attacker-token"}}
	resp = postForm(t, ts.URL+"/login", wrong, []*http.Cookie{cookie})
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	checkLoginCSRF403Page(t, resp, string(body), "middleware, wrong CSRF token")

	// Case 3: malformed form body (ParseForm failure in the
	// middleware) — same Arabic page, still fail-closed 403.
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/login", strings.NewReader("csrf_token=%zz"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	checkLoginCSRF403Page(t, resp, string(body), "middleware, malformed form")
}

// TestRequireCSRFMultipartSpillsToDiskAndCleansUp (Task 35 fix round):
// RequireCSRF wraps the whole mux and parses multipart bodies before
// auth, so its ParseMultipartForm maxMemory must be small (1 MB) —
// a large part spills to a temp file instead of being buffered whole
// in RAM by an unauthenticated client. The probe handler deliberately
// does NOT RemoveAll itself: cleanup is the middleware's job, after
// the handler returns on the success path and before the 403 on the
// reject path, so no temp file may survive either response.
func TestRequireCSRFMultipartSpillsToDiskAndCleansUp(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)
	countTemp := func() int {
		matches, err := filepath.Glob(filepath.Join(tmpDir, "multipart-*"))
		if err != nil {
			t.Fatal(err)
		}
		return len(matches)
	}

	sqldb := openTestDB(t)
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/probe", func(w http.ResponseWriter, r *http.Request) {
		// Report how many spilled temp files exist while the handler
		// runs: >0 proves the body was not held whole in RAM, and
		// that cleanup did not run before the handler could read it.
		w.Header().Set("X-Temp-Files", strconv.Itoa(countTemp()))
		w.WriteHeader(http.StatusOK)
	})
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	defer ts.Close()

	cookie, token := getLoginCSRF(t, ts)
	big := bytes.Repeat([]byte("x"), 2<<20) // > 1 MB maxMemory
	postMultipart := func(csrf string) (int, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		if err := mw.WriteField("csrf_token", csrf); err != nil {
			t.Fatal(err)
		}
		fw, err := mw.CreateFormFile("file", "big.bin")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(big); err != nil {
			t.Fatal(err)
		}
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/probe", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.AddCookie(cookie)
		resp, err := noRedirectClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("X-Temp-Files")
	}

	status, during := postMultipart(token)
	if status != http.StatusOK {
		t.Fatalf("valid multipart POST /probe = %d, want 200", status)
	}
	if n, err := strconv.Atoi(during); err != nil || n < 1 {
		t.Fatalf("temp files during handler = %q, want >= 1 (body spilled to disk, not RAM)", during)
	}
	if n := countTemp(); n != 0 {
		t.Fatalf("temp files after success = %d, want 0 (middleware cleanup)", n)
	}

	status, _ = postMultipart("attacker-token")
	if status != http.StatusForbidden {
		t.Fatalf("wrong-token multipart POST /probe = %d, want 403", status)
	}
	if n := countTemp(); n != 0 {
		t.Fatalf("temp files after CSRF rejection = %d, want 0", n)
	}
}
