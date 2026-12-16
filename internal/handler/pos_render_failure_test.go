// Template-render failure injection for the POS surface (Instinct
// #247 caveat): the POS page, shift detail and reports render into
// a buffer first, so a template execution failure must surface as
// the styled Arabic 500 card — never a half-written POS page under
// a 200, and never the raw template error. The failing template
// writes recognisable partial POS markup BEFORE it fails, so a
// regression to direct-to-ResponseWriter rendering (or writing the
// buffer despite the error) leaks the marker and fails this test.
package handler_test

import (
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// failingPOSTemplate parses fine but fails at Execute time, after
// emitting partial cart/shift/checkout markup into the buffer.
func failingPOSTemplate(name string) *template.Template {
	return template.Must(template.New(name).Parse(
		`<section class="pos-cart-table pos-checkout-form pos-shift-chips">` +
			`PARTIAL-POS-MARKER-247 سلة الوردية وإتمام البيع</section>{{.NoSuchField247}}`))
}

func posGetFull(t *testing.T, ts *httptest.Server, path string, cookie *http.Cookie) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body)
}

func TestPOSTemplateRenderFailureIsStyled500NoPartialHTML(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234581", "employee", "employee")
	ts := newPOSServer(t, sqldb)

	emp := loginAs(t, ts, "employee")
	_, body := getPage(t, ts, "/pos", emp)
	csrf := extractCSRFToken(t, body)
	status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"100"},
	}, emp)
	if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
		t.Fatalf("open shift = %d loc %q, want 303 with shift", status, loc)
	}
	shiftID := strings.Split(strings.Split(loc, "shift=")[1], "&")[0]

	cases := []struct {
		name string
		path string
		swap func(*template.Template) func()
	}{
		{"pos page", "/pos?shift=" + shiftID, handler.SwapPOSTemplateForTest},
		{"shift detail", "/pos/shifts/" + shiftID, handler.SwapPOSShiftTemplateForTest},
		{"reports", "/pos/reports", handler.SwapPOSReportsTemplateForTest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Baseline: route + data are fine, so the 500 below
			// is the injected template failure and nothing else.
			if status, _, body := posGetFull(t, ts, tc.path, emp); status != http.StatusOK {
				t.Fatalf("baseline GET %s = %d; body: %s", tc.path, status, body)
			}

			restore := tc.swap(failingPOSTemplate(tc.name))
			t.Cleanup(restore)

			status, header, body := posGetFull(t, ts, tc.path, emp)
			if status != http.StatusInternalServerError {
				t.Fatalf("GET %s with failing template = %d, want 500; body: %s", tc.path, status, body)
			}
			if ct := header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
				t.Fatalf("Content-Type = %q, want text/html; charset=utf-8", ct)
			}
			// The styled Arabic error card, not a bare error.
			for _, want := range []string{
				`class="error-card"`, "حصلت مشكلة",
				"جرّب تاني بعد شوية", "ارجع للوحة التحكم",
			} {
				if !strings.Contains(body, want) {
					t.Fatalf("500 body missing %q; body: %s", want, body)
				}
			}
			// No partial POS HTML: neither the markup the failing
			// template wrote into the buffer before failing, nor
			// real cart/shift/checkout/report markup, nor the
			// shift id, nor any template error detail.
			for _, banned := range []string{
				"PARTIAL-POS-MARKER-247", "سلة الوردية",
				"pos-cart", "pos-checkout", "pos-shift", "pos-panel",
				"pos-money-table", "pos-page", shiftID,
				"NoSuchField247", "can't evaluate field", "template:",
			} {
				if strings.Contains(body, banned) {
					t.Fatalf("500 body leaks %q (partial POS HTML or template detail); body: %s", banned, body)
				}
			}

			// Restore puts the real template back: page renders.
			restore()
			if status, _, body := posGetFull(t, ts, tc.path, emp); status != http.StatusOK {
				t.Fatalf("GET %s after restore = %d, want 200; body: %s", tc.path, status, body)
			}
		})
	}
}

// 422 re-render path (Instinct #250/#251): a validation refusal
// re-renders the POS page at 422 through the same buffered
// template; if THAT render fails it must become the styled 500,
// never partial HTML under a 422 (headers already decided).
func TestPOSTemplateRenderFailureOn422Rerender(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234585", "employee", "employee")
	ts := newPOSServer(t, sqldb)
	emp := loginAs(t, ts, "employee")
	_, body := getPage(t, ts, "/pos", emp)
	csrf := extractCSRFToken(t, body)
	status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"0"},
	}, emp)
	if status != http.StatusSeeOther {
		t.Fatalf("open shift = %d loc %q", status, loc)
	}
	shiftID := strings.Split(strings.Split(loc, "shift=")[1], "&")[0]
	_, body = getPage(t, ts, "/pos?shift="+shiftID, emp)
	csrf = extractCSRFToken(t, body)

	// Baseline: empty-cart checkout is a 422 re-render.
	status, _, body = posPostBody(t, ts, "/pos/shifts/"+shiftID+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"}, "tendered": {""},
	}, emp)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("baseline empty checkout = %d, want 422; body: %s", status, body)
	}

	restore := handler.SwapPOSTemplateForTest(failingPOSTemplate("pos 422"))
	t.Cleanup(restore)
	status, _, body = posPostBody(t, ts, "/pos/shifts/"+shiftID+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"}, "tendered": {""},
	}, emp)
	if status != http.StatusInternalServerError {
		t.Fatalf("422 re-render with failing template = %d, want 500; body: %s", status, body)
	}
	for _, want := range []string{`class="error-card"`, "حصلت مشكلة"} {
		if !strings.Contains(body, want) {
			t.Fatalf("500 body missing %q; body: %s", want, body)
		}
	}
	for _, banned := range []string{
		"PARTIAL-POS-MARKER-247", "pos-cart", "pos-checkout", "pos-panel", shiftID,
		"NoSuchField247", "can't evaluate field", "template:",
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("500 body leaks %q; body: %s", banned, body)
		}
	}
	restore()
	status, _, _ = posPostBody(t, ts, "/pos/shifts/"+shiftID+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"}, "tendered": {""},
	}, emp)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("after restore empty checkout = %d, want 422 again", status)
	}
}
