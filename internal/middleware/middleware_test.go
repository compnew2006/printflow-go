// Tests for the security-headers, auth and permission middleware.
//
// TDD: these tests were written before the implementation (RED first);
// the middleware package did not exist when they were written.
package middleware_test

import (
	"crypto/tls"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/middleware"
)

// TestSecurityHeadersPresent is the brief's verbatim test: the headers
// middleware must set X-Frame-Options and a Content-Security-Policy.
func TestSecurityHeadersPresent(t *testing.T) {
	rec := httptest.NewRecorder()
	middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatal("missing X-Frame-Options")
	}
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("missing CSP")
	}
}

func TestSecurityHeadersValues(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	middleware.SecurityHeaders(next).ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'self'; frame-ancestors 'none'; object-src 'none'" {
		t.Fatalf("Content-Security-Policy = %q, want default-src 'self'; frame-ancestors 'none'; object-src 'none'", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	// Plain HTTP: no HSTS. HSTS is only meaningful (and only sent)
	// when the request arrived over TLS.
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("Strict-Transport-Security = %q on plain HTTP, want none", got)
	}
	if rec.Body.String() != "ok" {
		t.Fatalf("next handler body = %q, want ok", rec.Body.String())
	}
}

func TestSecurityHeadersHSTSOnTLS(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	middleware.SecurityHeaders(next).ServeHTTP(rec, req)
	if got := rec.Header().Get("Strict-Transport-Security"); got != "max-age=31536000; includeSubDomains" {
		t.Fatalf("Strict-Transport-Security = %q, want max-age=31536000; includeSubDomains", got)
	}
}

// openTestDB opens a fresh tenant DB in a temp dir (tenant migrations
// create the users/sessions tables). Same pattern as handler tests.
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	sqldb, err := db.Open(t.TempDir() + "/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqldb.Close() })
	return sqldb
}

// seedUser inserts a user with the given role and returns its id.
func seedUser(t *testing.T, sqldb *sql.DB, login, role string) int64 {
	t.Helper()
	hash, err := auth.HashPassword("test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	res, err := sqldb.Exec(
		"INSERT INTO users (public_id, login, password_hash, name, role, must_change) VALUES (?, ?, ?, ?, ?, 0)",
		"0123456789abcdef01234567", login, hash, login, role,
	)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// sessionCookie creates a live session for userID and returns the
// cookie the browser would carry.
func sessionCookie(t *testing.T, sqldb *sql.DB, userID int64) *http.Cookie {
	t.Helper()
	token, err := auth.CreateSession(sqldb, userID, "test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: auth.SessionCookieName, Value: token}
}

// nextOK is a handler that records it ran and reports the resolved
// user (if any) in the body.
func nextOK(ran *bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*ran = true
		if u := middleware.UserFromContext(r); u != nil {
			_, _ = w.Write([]byte("user=" + u.Login))
			return
		}
		_, _ = w.Write([]byte("no-user"))
	})
}

func TestRequireAuthRedirectsUnauthenticated(t *testing.T) {
	sqldb := openTestDB(t)
	ran := false
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	middleware.RequireAuth(middleware.SingleDBResolver(sqldb))(nextOK(&ran)).ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/login" {
		t.Fatalf("Location = %q, want /login", got)
	}
	if ran {
		t.Fatal("next handler ran for an unauthenticated request")
	}
}

func TestRequireAuthLetsAuthenticatedThrough(t *testing.T) {
	sqldb := openTestDB(t)
	adminID := seedUser(t, sqldb, "admin", "admin")
	ran := false
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(sessionCookie(t, sqldb, adminID))
	rec := httptest.NewRecorder()
	middleware.RequireAuth(middleware.SingleDBResolver(sqldb))(nextOK(&ran)).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !ran {
		t.Fatal("next handler did not run for an authenticated request")
	}
	if got := rec.Body.String(); got != "user=admin" {
		t.Fatalf("body = %q, want user=admin (user must be in context)", got)
	}
}

func TestRequirePermissionRedirectsUnauthenticated(t *testing.T) {
	sqldb := openTestDB(t)
	ran := false
	req := httptest.NewRequest(http.MethodGet, "/customers", nil)
	rec := httptest.NewRecorder()
	middleware.RequirePermission(middleware.SingleDBResolver(sqldb), "customers", "view")(nextOK(&ran)).ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/login" {
		t.Fatalf("Location = %q, want /login", got)
	}
	if ran {
		t.Fatal("next handler ran for an unauthenticated request")
	}
}

func TestRequirePermissionDeniesWithoutPermission(t *testing.T) {
	sqldb := openTestDB(t)
	staffID := seedUser(t, sqldb, "staff", "staff")
	ran := false
	req := httptest.NewRequest(http.MethodGet, "/customers", nil)
	req.AddCookie(sessionCookie(t, sqldb, staffID))
	rec := httptest.NewRecorder()
	middleware.RequirePermission(middleware.SingleDBResolver(sqldb), "customers", "view")(nextOK(&ran)).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if ran {
		t.Fatal("next handler ran for a user without the permission")
	}
}

func TestRequirePermissionAllowsAdmin(t *testing.T) {
	sqldb := openTestDB(t)
	adminID := seedUser(t, sqldb, "admin", "admin")
	ran := false
	req := httptest.NewRequest(http.MethodGet, "/customers", nil)
	req.AddCookie(sessionCookie(t, sqldb, adminID))
	rec := httptest.NewRecorder()
	middleware.RequirePermission(middleware.SingleDBResolver(sqldb), "customers", "view")(nextOK(&ran)).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !ran {
		t.Fatal("next handler did not run for an admin")
	}
}

// failingResolver is a stub Resolver that always returns a non-nil
// error, simulating a session-resolution failure (e.g. the database
// is unreachable). No DB is needed.
func failingResolver(t *testing.T) middleware.Resolver {
	t.Helper()
	return func(r *http.Request) (*auth.User, *sql.DB, error) {
		return nil, nil, errors.New("resolver failure")
	}
}

// TestRequireAuthResolverError500: a resolver error must fail closed
// with 500 and never call next — it must not become a 302 or a
// pass-through.
func TestRequireAuthResolverError500(t *testing.T) {
	ran := false
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	middleware.RequireAuth(failingResolver(t))(nextOK(&ran)).ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if ran {
		t.Fatal("next handler ran after a resolver error")
	}
}

// TestRequirePermissionResolverError500: same fail-closed guarantee
// for the permission middleware.
func TestRequirePermissionResolverError500(t *testing.T) {
	ran := false
	req := httptest.NewRequest(http.MethodGet, "/customers", nil)
	rec := httptest.NewRecorder()
	middleware.RequirePermission(failingResolver(t), "customers", "view")(nextOK(&ran)).ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if ran {
		t.Fatal("next handler ran after a resolver error")
	}
}
