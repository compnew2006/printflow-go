// Package middleware provides HTTP middleware for the PrintFlow Go
// server: security headers, session authentication, and server-side
// permission checks. The permission check reads the user's stored
// permissions from the database holding the session, never from the
// request.
package middleware

import (
	"database/sql"
	"net/http"

	"printflow-go/internal/auth"
)

// SecurityHeaders sets the security headers on every response, then
// calls next. Content-Security-Policy is same-origin only
// (default-src 'self'), which the server-rendered pages (login, admin
// tenants) already satisfy — no external assets are loaded.
//
// HSTS is sent only when the request actually arrived over TLS
// (r.TLS != nil). There is no config.TLS flag — internal/config has
// none — and r.TLS is the same signal: HSTS is meaningless on plain
// HTTP and must never be sent there. This matches the design doc's
// "HSTS (عند HTTPS)".
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; object-src 'none'")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// Resolver resolves the authenticated user for r and the database the
// session lives in, returning (nil, nil, nil) when there is no valid
// session. The database is returned alongside the user because the
// permission check must read from the database holding the session.
//
// Why a resolver instead of the brief's RequireAuth(db *sql.DB): a
// single *sql.DB cannot locate a session in multi-tenant mode — a
// super-admin session lives in the system DB, a tenant session in its
// tenant DB, and only tenant.Registry.SessionDB (which scans the
// system DB, then the tenant DBs) knows which one holds a given token.
// Passing one *sql.DB would silently 302 every user whose session
// lives in another database. The resolver reuses the existing session
// resolution instead of inventing a second lookup: handler.Server can
// supply a resolver built on its registry-aware resolveUser/sessionDB,
// and single-database callers use SingleDBResolver.
type Resolver func(r *http.Request) (*auth.User, *sql.DB, error)

// SingleDBResolver returns a Resolver backed by one database: the
// legacy single-DB mode and tests. It resolves the user with
// auth.UserFromRequest, the same lookup the handler package uses.
func SingleDBResolver(db *sql.DB) Resolver {
	return func(r *http.Request) (*auth.User, *sql.DB, error) {
		u, err := auth.UserFromRequest(r, db)
		return u, db, err
	}
}

// UserFromContext returns the authenticated user stored by RequireAuth
// or RequirePermission, or nil when there is none. It reads the ONE
// canonical context key (auth.WithUser, Task 32 dual-key resolution),
// so it also reads a user stored by handler.RequireAuth — and
// handler.UserFromContext reads one stored here.
func UserFromContext(r *http.Request) *auth.User {
	return auth.UserFromContext(r)
}

func withUser(r *http.Request, u *auth.User) *http.Request {
	return r.WithContext(auth.WithUser(r.Context(), u))
}

// RequireAuth redirects to /login when the request carries no valid
// session, and otherwise calls next with the user in the request
// context (see UserFromContext). A resolver error is a 500.
func RequireAuth(resolve Resolver) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, _, err := resolve(r)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if user == nil {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			next.ServeHTTP(w, withUser(r, user))
		})
	}
}

// RequirePermission redirects to /login when the request carries no
// valid session, and returns 403 when the authenticated user lacks
// the permission for op on screen. The permission is checked against
// the database holding the session (returned by the resolver) via
// auth.HasPermission — never against anything in the request. A
// resolver or permission-check error is a 500 (fail closed: next is
// never called). On success next runs with the user in the request
// context (see UserFromContext).
func RequirePermission(resolve Resolver, screen, op string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, sqldb, err := resolve(r)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if user == nil {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			ok, err := auth.HasPermission(sqldb, user, screen, op)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if !ok {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, withUser(r, user))
		})
	}
}
