package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"printflow-go/internal/middleware"
)

// TestRequirePermissionDenialShowsArabic403Page: the permission
// middleware's 403 is the shared Arabic RTL page with links home and
// to /login — never the bare English "forbidden".
func TestRequirePermissionDenialShowsArabic403Page(t *testing.T) {
	sqldb := openTestDB(t)
	staffID := seedUser(t, sqldb, "staff", "staff")
	ran := false
	req := httptest.NewRequest(http.MethodGet, "/customers", nil)
	req.AddCookie(sessionCookie(t, sqldb, staffID))
	rec := httptest.NewRecorder()
	middleware.RequirePermission(middleware.SingleDBResolver(sqldb), "customers", "view")(nextOK(&ran)).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body: %s", rec.Code, rec.Body)
	}
	if ran {
		t.Fatal("next handler ran for a user without the permission")
	}
	body := rec.Body.String()
	if strings.TrimSpace(body) == "forbidden" {
		t.Errorf("body is the bare \"forbidden\" text")
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want \"text/html; charset=utf-8\"", ct)
	}
	if !strings.Contains(body, `lang="ar" dir="rtl"`) {
		t.Errorf("body is not an Arabic RTL page: %q", body)
	}
	if !strings.Contains(body, "مش مسموح") {
		t.Errorf("body has no Arabic refusal message: %q", body)
	}
	if !strings.Contains(body, `href="/"`) || !strings.Contains(body, `href="/login"`) {
		t.Errorf("body lacks home/login links: %q", body)
	}
}

// TestErrorPagesReplaceBareForbiddenOnly: defence in depth — if a
// future handler ever writes the bare "forbidden" again, ErrorPages
// swaps it for the shared Arabic 403 page, while a handler's specific
// Arabic 403 message passes through untouched.
func TestErrorPagesReplaceBareForbiddenOnly(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /bare", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	})
	mux.HandleFunc("GET /specific", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "الفاتورة دي مش بتاعتك", http.StatusForbidden)
	})
	h := middleware.ErrorPages(mux)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/bare", nil))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "مش مسموح") {
		t.Fatalf("bare forbidden not replaced: %d %q", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/specific", nil))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "الفاتورة دي مش بتاعتك") {
		t.Fatalf("specific Arabic 403 changed: %d %q", rec.Code, rec.Body)
	}
}
