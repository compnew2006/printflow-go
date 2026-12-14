package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"printflow-go/internal/middleware"
)

// Browser-facing plain-text refusals (tenant-only guards, specific
// 404s, form validation) must render as the styled Arabic error page,
// never a bare black/plain screen (owner report 2026-12-14, /pos as
// super-admin). Non-HTML clients keep the plain body.
func TestErrorPagesStyledForBrowsers(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /pos", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "نقطة البيع للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
	})
	mux.HandleFunc("GET /customers/x", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "العميل غير موجود", http.StatusNotFound)
	})
	mux.HandleFunc("POST /thing", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "اختار اعتماد أو رفض", http.StatusUnprocessableEntity)
	})
	h := middleware.ErrorPages(mux)

	for _, tc := range []struct {
		method, path string
		want         int
		contains     []string
	}{
		{"GET", "/pos", 403, []string{"نقطة البيع للمطبعات بس", "/static/style.css", `href="/admin/tenants"`, "إدارة المطابع"}},
		{"GET", "/customers/x", 404, []string{"العميل غير موجود", "/static/style.css", `dir="rtl"`}},
		{"POST", "/thing", 422, []string{"اختار اعتماد أو رفض", "/static/style.css"}},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s %s status=%d want %d body=%s", tc.method, tc.path, rec.Code, tc.want, rec.Body)
		}
		for _, c := range tc.contains {
			if !strings.Contains(rec.Body.String(), c) {
				t.Fatalf("%s %s body missing %q:\n%s", tc.method, tc.path, c, rec.Body)
			}
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("%s %s Content-Type=%q want text/html", tc.method, tc.path, ct)
		}
	}

	// Non-HTML client: plain body preserved byte-for-byte.
	req := httptest.NewRequest("GET", "/pos", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Body.String(); got != "نقطة البيع للمطبعات بس — حساب الإدارة العامة مالوش مطبعة\n" {
		t.Fatalf("non-HTML body changed: %q", got)
	}
}
