package handler_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// checkArabic403Page asserts the shared 403 contract: status 403, an
// Arabic RTL HTML page (never the bare English "forbidden"), with a
// link back home and a link to the login page.
func checkArabic403Page(t *testing.T, resp *http.Response, body, label string) {
	t.Helper()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("%s status = %d, want 403; body: %s", label, resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("%s Content-Type = %q, want \"text/html; charset=utf-8\"", label, ct)
	}
	if strings.TrimSpace(body) == "forbidden" {
		t.Errorf("%s body is the bare \"forbidden\" text", label)
	}
	if !strings.Contains(body, `lang="ar" dir="rtl"`) {
		t.Errorf("%s body is not an Arabic RTL page: %q", label, body)
	}
	if !strings.Contains(body, "مش مسموح") {
		t.Errorf("%s body has no Arabic refusal message: %q", label, body)
	}
	if !strings.Contains(body, `href="/"`) {
		t.Errorf("%s body has no link back home: %q", label, body)
	}
	if !strings.Contains(body, `href="/login"`) {
		t.Errorf("%s body has no link to /login: %q", label, body)
	}
}

// TestLogoutNoCSRFShowsArabic403Page: POST /logout without a CSRF
// token (the handler's own inline check, raw mux) still gets 403 and
// the session survives, but the body is the shared Arabic 403 page —
// not the bare "forbidden" the README's 403 claim implied was gone
// (Instinct eval, PR #72).
func TestLogoutNoCSRFShowsArabic403Page(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	sessionCookie := loginSession(t, ts)
	resp := postForm(t, ts.URL+"/logout", url.Values{}, []*http.Cookie{sessionCookie})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	checkArabic403Page(t, resp, string(body), "POST /logout no CSRF")
	if n := sessionCount(t, sqldb); n != 1 {
		t.Fatalf("sessions after CSRF-less logout = %d, want 1 (session survives)", n)
	}
}

// TestRouterCSRFRejectionShowsArabic403Page: a POST rejected by the
// router-wide RequireCSRF middleware (not /login, which keeps its
// dedicated expiry page) gets the same shared Arabic 403 page, byte
// for byte identical to the logout handler's own 403 — the shared
// page is fully static, so no refusal reason can leak through it.
func TestRouterCSRFRejectionShowsArabic403Page(t *testing.T) {
	sqldb := openTestDB(t)

	raw := newTestServer(t, sqldb)
	defer raw.Close()
	sessionCookie := loginSession(t, raw)
	resp := postForm(t, raw.URL+"/logout", url.Values{}, []*http.Cookie{sessionCookie})
	logoutBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	checkArabic403Page(t, resp, string(logoutBody), "POST /logout no CSRF (raw mux)")

	ts := newCSRFTestServer(t, sqldb)
	defer ts.Close()
	resp = postForm(t, ts.URL+"/probe", url.Values{}, nil)
	probeBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	checkArabic403Page(t, resp, string(probeBody), "POST /probe rejected by RequireCSRF")
	if string(probeBody) != string(logoutBody) {
		t.Errorf("router CSRF 403 body differs from logout 403 body:\nrouter: %q\nlogout: %q", probeBody, logoutBody)
	}
}
