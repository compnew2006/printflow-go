// Package handler serves the PrintFlow Go HTTP routes.
package handler

import (
	"context"
	"fmt"
	"html"
	"html/template"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"database/sql"

	"printflow-go/internal/auth"
	"printflow-go/internal/templates"
)

// loginTemplate is the embedded login page (RTL, Egyptian Arabic).
var loginTemplate = template.Must(template.New("login").Parse(templates.LoginHTML))

// sessionTTL is how long a login session lasts: 12 hours.
const sessionTTL = 12 * time.Hour

// Lockout: failed logins are counted per login+IP; maxFailedLogins
// failures inside lockoutWindow lock further attempts out with 429.
const (
	maxFailedLogins = 5
	lockoutWindow   = 15 * time.Minute
)

// genericFailure is the only message a failed login ever shows: it never
// distinguishes an unknown login, a wrong password, an inactive account,
// or a password that fails the length guard.
const genericFailure = "اسم المستخدم أو كلمة المرور غير صحيحة"

// lockoutMessage is shown when the login+IP is locked out after too many
// failed attempts.
const lockoutMessage = "محاولات كتير غلط — استنى شوية وحاول تاني"

// Server holds the dependencies for the HTTP handlers: the tenant DB and
// the in-memory failed-login counters used for lockout.
type Server struct {
	DB *sql.DB

	mu     sync.Mutex
	failed map[string][]time.Time
}

// New returns a Server backed by db.
func New(db *sql.DB) *Server {
	return &Server{DB: db, failed: make(map[string][]time.Time)}
}

type userCtxKey struct{}

// UserFromContext returns the authenticated user stored by RequireAuth,
// or nil when there is none.
func UserFromContext(r *http.Request) *auth.User {
	u, _ := r.Context().Value(userCtxKey{}).(*auth.User)
	return u
}

// RequireAuth redirects to /login when the request carries no valid
// session, and otherwise calls next with the user in the request context.
func (s *Server) RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, err := auth.UserFromRequest(r, s.DB)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if user == nil {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userCtxKey{}, user)))
	}
}

// Home is the protected landing page (GET /). It is a minimal placeholder
// until the dashboard lands in a later task.
func (s *Server) Home(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="ar" dir="rtl">
<head><meta charset="utf-8"><title>PrintFlow</title></head>
<body><main><h1>أهلاً %s</h1>
<form method="post" action="/logout"><button type="submit">تسجيل الخروج</button></form>
</main></body>
</html>
`, html.EscapeString(user.Name))
	})(w, r)
}

// Login serves GET /login (the login form) and POST /login (authenticate).
// A successful login sets the pf_session cookie and redirects to /.
// A failed login renders the form again with status 401 and the generic
// failure message. No tenant slug field yet: MT3 adds it.
func (s *Server) Login(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if user, err := auth.UserFromRequest(r, s.DB); err == nil && user != nil {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		renderLogin(w, "", http.StatusOK)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		renderLogin(w, genericFailure, http.StatusBadRequest)
		return
	}
	login := strings.TrimSpace(r.FormValue("login"))
	password := r.FormValue("password")
	key := lockoutKey(login, clientIP(r))
	if s.isLocked(key) {
		renderLogin(w, lockoutMessage, http.StatusTooManyRequests)
		return
	}
	fail := func() {
		s.recordFailure(key)
		renderLogin(w, genericFailure, http.StatusUnauthorized)
	}
	// Password guard: bcrypt silently truncates past 72 bytes, so an
	// empty or over-long password can never be a real password. Reject
	// with the same generic failure as a wrong password.
	if len(password) == 0 || len(password) > 72 {
		fail()
		return
	}
	var userID int64
	var hash string
	var active int
	err := s.DB.QueryRow(
		"SELECT id, password_hash, active FROM users WHERE login = ?", login,
	).Scan(&userID, &hash, &active)
	// err covers sql.ErrNoRows (unknown login): same generic failure, no
	// hint about whether the login exists. Any DB error also fails
	// closed with the generic message.
	if err != nil || active != 1 || !auth.CheckPassword(hash, password) {
		fail()
		return
	}
	token, err := auth.CreateSession(s.DB, userID, sessionTTL)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.clearFailures(key)
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(sessionTTL.Seconds()),
		Expires:  time.Now().Add(sessionTTL),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

// Logout revokes the current session (POST /logout) and clears the
// cookie, then redirects to /login. The cookie is cleared even when
// there is no session row to delete.
func (s *Server) Logout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		// Best effort: the cookie is cleared regardless of the outcome.
		_ = auth.DeleteSession(s.DB, c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/login", http.StatusFound)
}

// renderLogin renders the login template with msg (empty for a plain
// form) at the given status.
func renderLogin(w http.ResponseWriter, msg string, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = loginTemplate.Execute(w, struct{ Error string }{Error: msg})
}

// lockoutKey is the lockout counter key: one counter per login+IP.
func lockoutKey(login, ip string) string {
	return login + "\x00" + ip
}

// isLocked reports whether key has reached maxFailedLogins failures
// inside the lockout window.
func (s *Server) isLocked(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.recentFailuresLocked(key)) >= maxFailedLogins
}

// recordFailure counts a failed login for key, dropping attempts older
// than the lockout window.
func (s *Server) recordFailure(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed[key] = append(s.recentFailuresLocked(key), time.Now())
}

// clearFailures drops the failure counter for key (on successful login).
func (s *Server) clearFailures(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failed, key)
}

// recentFailuresLocked returns key's failures inside the lockout window.
// Callers must hold s.mu.
func (s *Server) recentFailuresLocked(key string) []time.Time {
	now := time.Now()
	kept := make([]time.Time, 0, len(s.failed[key]))
	for _, t := range s.failed[key] {
		if now.Sub(t) < lockoutWindow {
			kept = append(kept, t)
		}
	}
	return kept
}

// clientIP returns the remote IP of the request (no proxy headers: the
// server sits behind no trusted proxy yet).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
