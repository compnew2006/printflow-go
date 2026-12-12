package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"printflow-go/internal/middleware"
)

var leakNeedles = []string{"panic", "stack", "/home/", "go1.", "goroutine", "printflow-go/internal"}

func assertNoLeak(t *testing.T, body string) {
	t.Helper()
	for _, n := range leakNeedles {
		if strings.Contains(body, n) {
			t.Fatalf("error body leaks %q:\n%s", n, body)
		}
	}
}

// TestErrorPageLeaksNothing is Task 38's acceptance test: the generic
// 404 (unmatched path) and generic 500 pages carry no stack trace, no
// filesystem path, no Go version — only the generic Arabic message.
func TestErrorPageLeaksNothing(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal error", http.StatusInternalServerError)
	})
	mux.HandleFunc("GET /panic", func(w http.ResponseWriter, r *http.Request) {
		panic("secret /home/hatch/data tenant.db go1.27.5")
	})
	h := middleware.SecurityHeaders(middleware.Recover(middleware.ErrorPages(mux)))

	for _, tc := range []struct {
		path string
		want int
	}{
		{"/no-such-page", http.StatusNotFound},
		{"/boom", http.StatusInternalServerError},
		{"/panic", http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
		if rec.Code != tc.want {
			t.Fatalf("GET %s status = %d, want %d; body: %s", tc.path, rec.Code, tc.want, rec.Body)
		}
		assertNoLeak(t, rec.Body.String())
		if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "tenant.db") {
			t.Fatalf("GET %s leaks internals:\n%s", tc.path, rec.Body)
		}
		if !strings.Contains(rec.Body.String(), "حصلت مشكلة") && !strings.Contains(rec.Body.String(), "الصفحة مش موجودة") {
			t.Fatalf("GET %s body is not the generic Arabic error page:\n%s", tc.path, rec.Body)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("GET %s Content-Type = %q, want text/html", tc.path, ct)
		}
		// Security headers (Task 7) ride error pages too.
		if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("GET %s missing security headers: %v", tc.path, rec.Header())
		}
	}
}

// TestErrorPagesPreserveSpecificArabic404: a handler's specific Arabic
// 404 (العميل غير موجود) and the identical generic "not found" 404s
// keep their semantics — the specific message passes through, and two
// generic 404s stay byte-identical to each other.
func TestErrorPagesPreserveSpecificArabic404(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /customer", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "العميل غير موجود", http.StatusNotFound)
	})
	mux.HandleFunc("GET /generic-a", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	})
	mux.HandleFunc("GET /generic-b", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	})
	h := middleware.ErrorPages(mux)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/customer", nil))
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "العميل غير موجود") {
		t.Fatalf("specific Arabic 404 changed: %d %q", rec.Code, rec.Body)
	}
	a, b := httptest.NewRecorder(), httptest.NewRecorder()
	h.ServeHTTP(a, httptest.NewRequest("GET", "/generic-a", nil))
	h.ServeHTTP(b, httptest.NewRequest("GET", "/generic-b", nil))
	if a.Body.String() != b.Body.String() {
		t.Fatalf("generic 404s differ:\n%q\n%q", a.Body, b.Body)
	}
}

// TestErrorPagesPassThroughStreaming: a 200 streaming (SSE-style)
// response is not buffered or rewritten; Flush reaches the client.
func TestErrorPagesPassThroughStreaming(t *testing.T) {
	h := middleware.ErrorPages(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: one\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = w.Write([]byte("data: two\n\n"))
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/events", nil))
	if rec.Code != 200 || rec.Body.String() != "data: one\n\ndata: two\n\n" || !rec.Flushed {
		t.Fatalf("streaming passthrough broken: %d flushed=%v body=%q", rec.Code, rec.Flushed, rec.Body)
	}
}

// TestRobotsDefaultDenyAndAllow: default robots.txt denies all
// crawling; the explicit allow variant (env-configured in main) opens it.
func TestRobotsDefaultDenyAndAllow(t *testing.T) {
	rec := httptest.NewRecorder()
	middleware.Robots(false).ServeHTTP(rec, httptest.NewRequest("GET", "/robots.txt", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "User-agent: *") ||
		!strings.Contains(rec.Body.String(), "Disallow: /") {
		t.Fatalf("default robots = %d %q, want deny-all", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	middleware.Robots(true).ServeHTTP(rec, httptest.NewRequest("GET", "/robots.txt", nil))
	if !strings.Contains(rec.Body.String(), "Allow: /") || strings.Contains(rec.Body.String(), "Disallow: /") {
		t.Fatalf("allow robots = %q, want Allow: / only", rec.Body)
	}
}
