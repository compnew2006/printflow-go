// Package handler serves the PrintFlow Go HTTP routes.
package handler

import (
	"html/template"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"database/sql"

	"printflow-go/internal/auth"
	"printflow-go/internal/live"
	"printflow-go/internal/middleware"
	"printflow-go/internal/notify"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
	"printflow-go/internal/tenant"
)

// loginTemplate is the embedded login page (RTL, Egyptian Arabic).
var loginTemplate = template.Must(template.New("login").Parse(templates.LoginHTML))

// changePasswordTemplate is the embedded change-password page (RTL,
// Egyptian Arabic), rendered the same way as the login page.
var changePasswordTemplate = template.Must(template.New("change-password").Parse(templates.ChangePasswordHTML))

// sessionTTL is how long a login session lasts: 12 hours.
const sessionTTL = 12 * time.Hour

// Lockout: failed logins are counted per login+IP; maxFailedLogins
// failures inside lockoutWindow lock further attempts out with 429.
// The counter map is capped at maxFailedKeys keys and stale keys are
// pruned on every recordFailure/isLocked call, so an attacker varying
// login/IP cannot grow it without limit.
const (
	maxFailedLogins = 5
	lockoutWindow   = 15 * time.Minute
	maxFailedKeys   = 1000
)

// genericFailure is the only message a failed login ever shows: it never
// distinguishes an unknown login, a wrong password, an inactive account,
// or a password that fails the length guard.
const genericFailure = "اسم المستخدم أو كلمة المرور غير صحيحة"

// lockoutMessage is shown when the login+IP is locked out after too many
// failed attempts.
const lockoutMessage = "محاولات كتير غلط — استنى شوية وحاول تاني"

// defaultEventsHeartbeat is how often GET /events sends a heartbeat
// comment on an idle stream: often enough to keep proxies and the
// browser from treating the connection as dead, rare enough to be
// free.
const defaultEventsHeartbeat = 30 * time.Second

// Server holds the dependencies for the HTTP handlers: the database
// (legacy single-DB mode, DB set and Reg nil) or the tenant registry
// (multi-tenant mode, Reg set and DB nil), the live-events hub behind
// GET /events (Task L1), plus the in-memory failed-login counters
// used for lockout.
type Server struct {
	DB  *sql.DB
	Reg *tenant.Registry

	// Hub is the SSE hub GET /events subscribes to and stage
	// transitions publish to (Task L2). The constructors create it;
	// a nil Hub (struct-literal Server) is replaced lazily by
	// liveHub, so existing tests never nil-panic.
	Hub *live.Hub
	// EventsHeartbeat is the GET /events heartbeat interval;
	// zero or negative means defaultEventsHeartbeat. Tests shrink
	// it instead of sleeping.
	EventsHeartbeat time.Duration

	// UploadsDir is the uploads directory for legacy single-DB mode
	// (Task 35). Registry mode ignores it and resolves
	// data/tenants/<slug>/uploads/ per session; legacy mode has no
	// tenant slug, so the directory must be configured explicitly —
	// empty means uploads answer 500 rather than guessing a path.
	UploadsDir string

	// Notifier sends customer WhatsApp notifications (Task F3:
	// order ready, invoice issued, follow-up reminders) through the
	// owner's existing Gowa gateway. main wires it from the
	// environment (notify.FromEnv); nil means disabled — sends are
	// no-ops and the shop runs exactly as before.
	Notifier notify.Notifier

	// FirstLoginPath is DATA_DIR/first-login.txt (generated initial
	// super-admin password). Deleted immediately on successful
	// super-admin password change; empty disables.
	FirstLoginPath string

	// notifyWG tracks in-flight automatic notifications, which are
	// dispatched in a goroutine so they never delay the triggering
	// response (see dispatchAutoNotify). WaitNotifications drains it
	// for shutdown and tests. The zero value is ready, so a
	// struct-literal Server works unchanged.
	notifyWG sync.WaitGroup

	mu     sync.Mutex
	failed map[string][]time.Time

	// backupMu serialises backup and restore (Task F6) against each
	// other: a restore never swaps files under a backup that is
	// snapshotting them, and two restores never interleave.
	backupMu sync.Mutex

	// portalStreams counts the live portal SSE streams currently
	// held per portal token, keyed by token HASH (never the raw
	// token), so one portal link cannot hold unlimited streams
	// server-side (Task F10 fix round; see acquirePortalStream in
	// portal.go). Entries are deleted when their count reaches
	// zero; the map is created lazily so a struct-literal Server
	// works too.
	portalStreamsMu sync.Mutex
	portalStreams   map[string]int

	// uploadMu serialises the storage-quota check + file store +
	// link-row insert (Task 35) so two concurrent uploads cannot
	// both pass CheckStorage against the same free bytes; upload
	// delete takes it too, so a vanishing file cannot error an
	// in-flight DirSize walk.
	uploadMu sync.Mutex

	// StorefrontRateLimit caps public storefront submissions per
	// IP+tenant per hour (EgyPrint item 2); zero or negative means
	// defaultStorefrontRateLimit. Tests shrink it instead of
	// submitting ten requests.
	StorefrontRateLimit int

	// StorefrontTenantRateLimit caps public storefront submissions
	// per tenant per hour across all IPs/phones (distributed spam
	// still bounds); zero or negative means the default.
	StorefrontTenantRateLimit int

	// StorefrontPhoneRateLimit caps public storefront submissions
	// per normalised phone per tenant per hour (one victim's number
	// cannot be flooded); zero or negative means the default.
	StorefrontPhoneRateLimit int

	// storefrontHits is the sliding-window submit log behind the
	// storefront rate limits, keyed ip|tenant|IP, tenant|tenant and
	// phone|tenant|phone. Expired keys are pruned (own keys every
	// call, full sweep past a size threshold); created lazily so a
	// struct-literal Server works.
	storefrontMu   sync.Mutex
	storefrontHits map[string][]time.Time
}

// New returns a Server backed by db (legacy single-DB mode: the login
// slug field is ignored and every handler uses db).
func New(db *sql.DB) *Server {
	return &Server{
		DB: db, Hub: live.NewHub(), EventsHeartbeat: defaultEventsHeartbeat,
		failed: make(map[string][]time.Time),
	}
}

// NewWithRegistry returns a Server that resolves the database per
// request from the session's tenant slug (MT3): login resolves the
// slug against the registry (super-admin uses the reserved slug
// "system" and the system DB only), and later handlers resolve their
// DB from the session row only.
func NewWithRegistry(reg *tenant.Registry) *Server {
	return &Server{
		Reg: reg, Hub: live.NewHub(), EventsHeartbeat: defaultEventsHeartbeat,
		failed: make(map[string][]time.Time),
	}
}

// liveHub returns the server's SSE hub, creating it on first use when
// the Server was built as a struct literal with a nil Hub.
func (s *Server) liveHub() *live.Hub {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Hub == nil {
		s.Hub = live.NewHub()
	}
	return s.Hub
}

// resolveUser resolves the authenticated user for r. In registry mode
// the session's database is found first (the system DB for a
// super-admin session, the tenant DB otherwise) and the user is loaded
// from that database. In legacy single-DB mode the user is loaded from
// s.DB.
func (s *Server) resolveUser(r *http.Request) (*auth.User, error) {
	if s.Reg == nil {
		return auth.UserFromRequest(r, s.DB)
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	sqldb, slug, err := s.Reg.SessionDB(c.Value)
	if err != nil {
		return nil, err
	}
	if sqldb == nil {
		return nil, nil
	}
	if slug == "system" {
		return auth.SuperAdminFromRequest(r, sqldb)
	}
	return auth.UserFromRequest(r, sqldb)
}

// sessionDB returns the database holding the session cookie on r: the
// system DB for a super-admin session, the tenant DB for a tenant
// session, or nil when there is no session. Legacy single-DB servers
// always return s.DB.
func (s *Server) sessionDB(r *http.Request) (*sql.DB, error) {
	if s.Reg == nil {
		return s.DB, nil
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	sqldb, _, err := s.Reg.SessionDB(c.Value)
	return sqldb, err
}

// UserFromContext returns the authenticated user stored by RequireAuth,
// or nil when there is none. It reads the ONE canonical context key
// (auth.WithUser, Task 32 dual-key resolution), so it also reads a
// user stored by middleware.RequireAuth/RequirePermission — and
// middleware.UserFromContext reads one stored here.
func UserFromContext(r *http.Request) *auth.User {
	return auth.UserFromContext(r)
}

// RequireAuth redirects to /login when the request carries no valid
// session, and otherwise calls next with the user in the request context.
// A user whose password must change (MustChange) is redirected to
// /change-password for every protected page instead — the change page
// itself and /logout are exempt, so the user can always change the
// password or log out instead.
func (s *Server) RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(next, false)
}

// requireAuth is RequireAuth with an allowMustChange switch: handlers
// that a must-change user must be able to reach (the change-password
// page itself) pass true; every other protected handler passes false.
func (s *Server) requireAuth(next http.HandlerFunc, allowMustChange bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, err := s.resolveUser(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if user == nil {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if user.MustChange && !allowMustChange && r.URL.Path != "/change-password" && r.URL.Path != "/logout" {
			http.Redirect(w, r, "/change-password", http.StatusFound)
			return
		}
		// App shell (2026-12-14): wrap full HTML pages in the
		// shared side menu/top bar/back bar (shell.go).
		s.serveWithShell(w, r.WithContext(auth.WithUser(r.Context(), user)), user, next)
	}
}

// Home serves GET /: an anonymous visitor gets the public landing
// page (features + published pricing, no tenant data, no cookie —
// so it can never rotate a login CSRF token), while a signed-in
// user gets the dashboard shell (Task 9) exactly as before, through
// RequireAuth (must-change redirect, shell, dashboard.view gate).
func (s *Server) Home(w http.ResponseWriter, r *http.Request) {
	// Same URL serves public and private content depending on the
	// session cookie: never let a cache replay one for the other.
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Add("Vary", "Cookie")
	user, err := s.resolveUser(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if user == nil {
		renderLanding(w)
		return
	}
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		// dashboard.view screen switch (Task 32): enforced server-side
		// like every other screen. A super-admin session holds every
		// key; a tenant user whose dashboard.view was revoked gets 403
		// here (they can still reach /change-password and /logout).
		sqldb, err := s.sessionDB(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !requirePermission(w, r, sqldb, "dashboard", "view", "مش مسموح لك تفتح لوحة التحكم") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		csrfToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		renderDashboard(w, sqldb, user, csrfToken, sc)
	})(w, r)
}

// Favicon answers the browser's automatic /favicon.ico request with
// 204 No Content: no auth check, no redirect, no Set-Cookie of any
// kind. Without an explicit route the mux catch-all would send it to
// Home, which redirects an anonymous visitor to /login — and that
// redirected /login GET rotated the login CSRF token, so a login form
// already open in the browser then failed with 403 (Instinct
// finding 2 [P0]).
func Favicon(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

// Login serves GET /login (the login form) and POST /login (authenticate).
// A successful login sets the pf_session cookie and redirects to /.
// A failed login renders the form again with status 401 and the generic
// failure message. The form carries a tenant slug field (MT3): the slug
// is matched against the registry first, the password is then checked
// in the resolved database only, and the session stores the slug, so
// later handlers resolve their database from the session only. The
// super-admin logs in with the reserved slug "system" and gets the
// system DB only, never a tenant file. An unknown slug fails with the
// same generic message as a wrong password. In legacy single-DB mode
// the slug field is ignored and the single database is used.
//
// CSRF: the pre-login form has no session yet, so it uses a double-submit
// cookie. GET /login REUSES the existing pf_csrf cookie value when one
// is present (re-setting the same value and rendering it into the
// form), and only mints a fresh token when the cookie is absent or
// empty — minting a fresh token on every GET invalidated a form
// rendered earlier (another tab, or a redirected /login GET after a
// favicon request), so its POST failed with 403. POST /login rejects a
// missing or mismatched token with 403 BEFORE any authentication or
// lockout accounting, so a forged login cannot log the victim into the
// attacker's account and cannot burn the lockout budget.
func (s *Server) Login(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if user, err := s.resolveUser(r); err == nil && user != nil {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		// Reuse the existing double-submit token when the browser
		// already has one: a fresh token on every GET would invalidate
		// a login form rendered earlier, so its POST would fail with
		// 403. Only mint a fresh token when there is no usable cookie.
		token := ""
		if c, err := r.Cookie(auth.CSRFCookieName); err == nil && c.Value != "" {
			token = c.Value
		} else {
			var err error
			token, err = auth.NewCSRFToken()
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
		}
		setCSRFCookie(w, r, token)
		s.renderLogin(w, r, "", http.StatusOK, token)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderLogin(w, r, genericFailure, http.StatusBadRequest, "")
		return
	}
	// CSRF first: a missing cookie, a missing field, or a mismatch is
	// 403 before the lockout check, the password guard, or any DB query.
	csrfCookie, err := r.Cookie(auth.CSRFCookieName)
	if err != nil || !auth.ValidateCSRF(csrfCookie.Value, r.FormValue(auth.CSRFFormField)) {
		renderLoginCSRF403(w)
		return
	}
	csrfToken := csrfCookie.Value
	slug := strings.TrimSpace(r.FormValue("slug"))
	login := strings.TrimSpace(r.FormValue("login"))
	password := r.FormValue("password")
	key := lockoutKey(slug, login, clientIP(r))
	if s.isLocked(key) {
		s.renderLogin(w, r, lockoutMessage, http.StatusTooManyRequests, csrfToken)
		return
	}
	fail := func() {
		s.recordFailure(key)
		s.renderLogin(w, r, genericFailure, http.StatusUnauthorized, csrfToken)
	}
	// Password guard: bcrypt silently truncates past 72 bytes, so an
	// empty or over-long password can never be a real password. Reject
	// with the same generic failure as a wrong password.
	if len(password) == 0 || len(password) > 72 {
		fail()
		return
	}
	// Resolve the database for the slug first: an unknown slug fails
	// with the generic message, and the password is only ever checked
	// in the resolved database. The super-admin slug "system" resolves
	// to the system DB only, never to a tenant file.
	var authDB *sql.DB
	superAdmin := false
	if s.Reg != nil {
		if slug == "system" {
			authDB = s.Reg.SystemDB()
			superAdmin = true
		} else {
			resolved, err := s.Reg.DB(slug)
			if err != nil {
				fail()
				return
			}
			authDB = resolved
		}
	} else {
		authDB = s.DB
	}
	var userID int64
	var hash string
	var active int
	var userPublicID string
	userBranchID := int64(1)
	if superAdmin {
		err = authDB.QueryRow(
			"SELECT id, password_hash FROM super_admins WHERE login = ?", login,
		).Scan(&userID, &hash)
		active = 1
	} else {
		err = authDB.QueryRow(
			"SELECT id, password_hash, active, public_id, COALESCE(branch_id, 1) FROM users WHERE login = ?", login,
		).Scan(&userID, &hash, &active, &userPublicID, &userBranchID)
	}
	// err covers sql.ErrNoRows (unknown login): same generic failure, no
	// hint about whether the login exists. Any DB error also fails
	// closed with the generic message.
	if err != nil || active != 1 || !auth.CheckPassword(hash, password) {
		fail()
		return
	}
	token, err := auth.CreateSession(authDB, userID, slug, sessionTTL)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.clearFailures(key)
	// Audit the successful login (Task 31) — tenant DBs only, action
	// code + public id, never the password or session token. A log
	// failure is server-logged and does not block the login: the
	// session already exists.
	if !superAdmin {
		if err := store.LogActivityDB(r.Context(), authDB, userID,
			"auth.login", "user", userPublicID, userBranchID); err != nil {
			log.Printf("activity log auth.login user %d: %v", userID, err)
		}
	}
	// Secure only over HTTPS: the deployment is local-only HTTP
	// today, so an unconditional Secure flag would stop the browser
	// sending the cookie at all. r.TLS is non-nil exactly when the
	// request arrived over HTTPS.
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(sessionTTL.Seconds()),
		Expires:  time.Now().Add(sessionTTL),
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

// Logout revokes the current session (POST /logout) and clears the
// cookie, then redirects to /login.
//
// The logout is honest: when the session row cannot be deleted (the
// database holding it errors, or DeleteSession errors), logout answers
// 500 and does NOT clear the cookie and does NOT redirect to /login
// as if it had succeeded — the session survives, so the user can retry.
// A missing session row (DeleteSession succeeds deleting 0 rows) is
// still a successful logout: the cookie is cleared and the user is
// redirected to /login. The same holds when there is no session cookie
// at all, or when the session resolves to no database.
//
// CSRF: the submitted token is validated against the per-session token
// stored in the sessions row BEFORE any session deletion, so a forged
// logout cannot log the victim out. A missing session (or a session
// created before the CSRF column existed) has no stored token, which
// never validates, so such a POST is a 403 and the session survives.
func (s *Server) Logout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		renderForbidden403(w)
		return
	}
	storedToken, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
		renderForbidden403(w)
		return
	}
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		// Delete the session row from the database holding it (the
		// system DB for a super-admin session, the tenant DB
		// otherwise). Any failure here is a 500 with the cookie
		// kept: reporting success while the row survives would leave
		// the user logged in after believing they logged out.
		sqldb, err := s.sessionDB(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if sqldb != nil {
			// Resolve who is logging out BEFORE the session row goes
			// (Task 31 audit); a resolve failure just skips the log
			// row — logout honesty is unchanged.
			logoutUser, _ := s.resolveUser(r)
			if err := auth.DeleteSession(sqldb, c.Value); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if logoutUser != nil && logoutUser.Role != "super_admin" {
				if err := store.LogActivityDB(r.Context(), sqldb, logoutUser.ID,
					"auth.logout", "user", logoutUser.PublicID, sessionBranchID(logoutUser)); err != nil {
					log.Printf("activity log auth.logout user %d: %v", logoutUser.ID, err)
				}
			}
		}
	}
	// The clear carries the same Secure value as the set path for this
	// request scheme, or the browser will not clear the cookie.
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/login", http.StatusFound)
}

// renderForbidden403 renders the shared Arabic 403 page for every
// bare refusal in this package — CSRF failures (logout,
// change-password, admin, customers, invoices, work orders, uploads,
// workshop), permission refusals, and wrong-tenant/branch refusals.
// The page is fully static and identical for every reason, so it
// leaks nothing about which check fired or whether anything exists;
// handlers with a specific Arabic 403 message keep theirs. The login
// POST keeps its dedicated expiry page below (FIX-2b).
func renderForbidden403(w http.ResponseWriter) {
	middleware.WriteForbiddenPage(w)
}

// renderLoginCSRF403 renders the login CSRF-failure page (FIX-2b): a
// proper Arabic RTL HTML page with status 403 and a link back to the
// login form, so a stale form never strands the user on a bare white
// page saying "forbidden". The page is fully static — no user input,
// login, password, or token value is ever rendered here. Login POST
// CSRF failure ONLY; every other bare refusal uses
// renderForbidden403.
func renderLoginCSRF403(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`<!DOCTYPE html>
<html lang="ar" dir="rtl">
<head><meta charset="utf-8"><title>انتهت صلاحية النموذج</title></head>
<body><main><h1>انتهت صلاحية النموذج — ارجع لصفحة الدخول وحاول تاني</h1>
<p><a href="/login">رجوع لصفحة الدخول</a></p>
</main></body>
</html>
`))
}

// change-password validation errors, in simple Egyptian Arabic. The
// wrong-current-password message names the field but hints at nothing
// else: it never distinguishes an unknown account or a missing row.
const (
	errWrongCurrentPassword = "كلمة المرور الحالية غير صحيحة"
	errEmptyNewPassword     = "اكتب كلمة المرور الجديدة"
	errNewPasswordTooLong   = "كلمة المرور الجديدة طويلة جدًا"
	errNewPasswordTooShort  = "كلمة المرور الجديدة لازم تكون 8 حروف على الأقل"
	errNewPasswordMismatch  = "كلمة المرور الجديدة وتأكيدها مش متطابقين"
	errNewPasswordSame      = "كلمة المرور الجديدة لازم تكون مختلفة عن كلمة المرور الحالية"
)

// ChangePassword serves GET /change-password (the form) and POST
// /change-password (change the password and clear must_change).
// Any authenticated user may change their password here; a user with
// MustChange set is sent here from every other protected page by
// RequireAuth and cannot reach anything else until the change succeeds.
//
// CSRF: the form carries the per-session token (same mechanism as the
// logout form). POST validates it first: 403 on mismatch, before any
// password check or database write. The current password is then
// verified with auth.CheckPassword; the new password must be non-empty,
// at most 72 bytes (bcrypt truncates past 72), at least 8 characters,
// match its confirmation, and differ from the current password. On
// success the new bcrypt hash (cost 12) is stored and must_change is
// cleared in the database holding the session (the tenant DB for a
// tenant user, the system DB for a super-admin), and the user is
// redirected to /. On any validation failure the form is re-rendered
// with an Egyptian Arabic error and the flag stays set. No password is
// ever logged.
func (s *Server) ChangePassword(w http.ResponseWriter, r *http.Request) {
	s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		switch r.Method {
		case http.MethodGet:
			csrfToken, err := s.sessionCSRFToken(r)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			renderChangePassword(w, "", http.StatusOK, csrfToken)
			return
		case http.MethodPost:
			// CSRF first, like /logout: a missing or mismatched token
			// is 403 before any password check or database write.
			if err := r.ParseForm(); err != nil {
				renderForbidden403(w)
				return
			}
			storedToken, err := s.sessionCSRFToken(r)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
				renderForbidden403(w)
				return
			}
			fail := func(msg string) {
				renderChangePassword(w, msg, http.StatusOK, storedToken)
			}
			current := r.FormValue("current_password")
			newPw := r.FormValue("new_password")
			confirm := r.FormValue("confirm_password")
			sqldb, err := s.sessionDB(r)
			if err != nil || sqldb == nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			// The password hash lives in the table matching the
			// session: super_admins in the system DB for a super-admin,
			// users in the tenant DB otherwise.
			table := "users"
			if user.Role == "super_admin" {
				table = "super_admins"
			}
			var hash string
			if err := sqldb.QueryRow(
				"SELECT password_hash FROM "+table+" WHERE id = ?", user.ID,
			).Scan(&hash); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if !auth.CheckPassword(hash, current) {
				fail(errWrongCurrentPassword)
				return
			}
			// New-password rules, in order: non-empty, at most 72
			// bytes, at least 8 characters, matches its confirmation,
			// differs from the current password.
			switch {
			case len(newPw) == 0:
				fail(errEmptyNewPassword)
				return
			case len(newPw) > 72:
				fail(errNewPasswordTooLong)
				return
			case utf8.RuneCountInString(newPw) < 8:
				fail(errNewPasswordTooShort)
				return
			case newPw != confirm:
				fail(errNewPasswordMismatch)
				return
			case newPw == current:
				fail(errNewPasswordSame)
				return
			}
			newHash, err := auth.HashPassword(newPw)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			// Password change revokes every other session for this
			// user and rotates the current one (new token + CSRF),
			// atomically with the hash update: a stolen/old session
			// must not survive the change.
			cookie, _ := r.Cookie(auth.SessionCookieName)
			currentToken := ""
			if cookie != nil {
				currentToken = cookie.Value
			}
			newToken, err := auth.NewSessionToken()
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			newCSRF, err := auth.NewCSRFToken()
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			tx, err := sqldb.Begin()
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			defer tx.Rollback()
			if _, err := tx.Exec(
				"UPDATE "+table+" SET password_hash = ?, must_change = 0 WHERE id = ?",
				newHash, user.ID,
			); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if _, err := tx.Exec(
				"DELETE FROM sessions WHERE user_id = ? AND token_hash != ?",
				user.ID, auth.HashSessionToken(currentToken),
			); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			res, err := tx.Exec(
				"UPDATE sessions SET token_hash = ?, csrf_token = ?, expires_at = ? WHERE user_id = ? AND token_hash = ?",
				auth.HashSessionToken(newToken), newCSRF,
				time.Now().UTC().Add(sessionTTL).Format(time.RFC3339Nano),
				user.ID, auth.HashSessionToken(currentToken),
			)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if n, _ := res.RowsAffected(); n != 1 {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if err := tx.Commit(); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			// The generated initial password file dies with the
			// change, not at next startup. Failure is logged
			// visibly; the password is already changed so the
			// file content is stale, but it must not linger.
			if user.Role == "super_admin" && user.Login == "admin" && s.FirstLoginPath != "" {
				if err := os.Remove(s.FirstLoginPath); err != nil && !os.IsNotExist(err) {
					log.Printf("WARNING: could not delete first-login file %s after password change: %v - delete it manually", s.FirstLoginPath, err)
				}
			}
			http.SetCookie(w, &http.Cookie{
				Name:     auth.SessionCookieName,
				Value:    newToken,
				Path:     "/",
				MaxAge:   int(sessionTTL.Seconds()),
				Expires:  time.Now().Add(sessionTTL),
				HttpOnly: true,
				Secure:   r.TLS != nil,
				SameSite: http.SameSiteLaxMode,
			})
			http.Redirect(w, r, "/", http.StatusFound)
			return
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
	}, true)(w, r)
}

// firstLoginHint returns the absolute first-login.txt path while
// first login is pending (the file exists), else "". Decision: show
// the resolved path, not a generic hint — the owner asked exactly
// where the credentials are — but only to loopback visitors: with
// HOST=0.0.0.0 a remote visitor must not learn the filesystem path
// or that the generated super-admin password is still live. Anyone
// who can read the file is on the host and can browse loopback, so
// the owner loses nothing. clientIP uses RemoteAddr only (no proxy
// headers), so loopback cannot be spoofed directly. The file
// contents (the password) are never read here. The hint disappears
// by itself once the password change deletes the file.
func (s *Server) firstLoginHint(r *http.Request) string {
	if s.FirstLoginPath == "" || !net.ParseIP(clientIP(r)).IsLoopback() {
		return ""
	}
	if info, err := os.Stat(s.FirstLoginPath); err != nil || info.IsDir() {
		return ""
	}
	if abs, err := filepath.Abs(s.FirstLoginPath); err == nil {
		return abs
	}
	return s.FirstLoginPath
}

// renderLogin renders the login template with msg (empty for a plain
// form) at the given status. csrfToken is the double-submit token to
// render into the form's hidden field ("" when there is none, e.g. a
// malformed POST — the user just reloads the form).
func (s *Server) renderLogin(w http.ResponseWriter, r *http.Request, msg string, status int, csrfToken string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = loginTemplate.Execute(w, struct {
		Error          string
		CSRFToken      string
		FirstLoginHint string
	}{Error: msg, CSRFToken: csrfToken, FirstLoginHint: s.firstLoginHint(r)})
}

// renderChangePassword renders the change-password template with msg
// (empty for a plain form) at the given status. csrfToken is the
// per-session token rendered into the form's hidden field (and into the
// logout form on the same page, so a blocked user can log out).
func renderChangePassword(w http.ResponseWriter, msg string, status int, csrfToken string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = changePasswordTemplate.Execute(w, struct {
		Error     string
		CSRFToken string
	}{Error: msg, CSRFToken: csrfToken})
}

// setCSRFCookie sets the double-submit CSRF cookie for the login form.
// HttpOnly: the token is rendered into the form server-side, so no
// script needs to read it. One hour is ample for filling in a login form.
// Secure only over HTTPS (r.TLS != nil): the deployment is local-only
// HTTP today, so an unconditional Secure flag would stop the browser
// sending the cookie at all.
func setCSRFCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CSRFCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   3600,
		Expires:  time.Now().Add(time.Hour),
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteLaxMode,
	})
}

// sessionCSRFToken returns the per-session CSRF token stored for the
// session cookie on r, or "" when there is no cookie or no such session.
// The token is read from the database holding the session (the system
// DB for a super-admin session, the tenant DB otherwise).
func (s *Server) sessionCSRFToken(r *http.Request) (string, error) {
	sqldb, err := s.sessionDB(r)
	if err != nil || sqldb == nil {
		return "", err
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return "", nil
	}
	return auth.SessionCSRFToken(sqldb, c.Value)
}

// lockoutKey is the lockout counter key: one counter per slug+login+IP,
// so a lockout in one tenant never locks the same login out of another
// tenant (or the super-admin out of "system").
func lockoutKey(slug, login, ip string) string {
	return slug + "\x00" + login + "\x00" + ip
}

// isLocked reports whether key has reached maxFailedLogins failures
// inside the lockout window. Stale keys are pruned first, so a key
// whose failures are all older than the window never lingers.
func (s *Server) isLocked(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneStaleLocked()
	return len(s.recentFailuresLocked(key)) >= maxFailedLogins
}

// recordFailure counts a failed login for key, dropping attempts older
// than the lockout window. Stale keys are pruned first, and when a new
// key would push the map past maxFailedKeys the key with the oldest
// recorded failure is evicted first, so the map stays bounded.
func (s *Server) recordFailure(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneStaleLocked()
	if _, ok := s.failed[key]; !ok && len(s.failed) >= maxFailedKeys {
		s.evictOldestLocked()
	}
	s.failed[key] = append(s.recentFailuresLocked(key), time.Now())
}

// clearFailures drops the failure counter for key (on successful login).
func (s *Server) clearFailures(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failed, key)
}

// pruneStaleLocked deletes every key whose recorded failures are all
// older than the lockout window, and drops per-key failures older than
// the window. Callers must hold s.mu.
func (s *Server) pruneStaleLocked() {
	for key := range s.failed {
		kept := s.recentFailuresLocked(key)
		if len(kept) == 0 {
			delete(s.failed, key)
		} else {
			s.failed[key] = kept
		}
	}
}

// evictOldestLocked removes the key whose earliest recorded failure is
// the oldest, freeing one slot when a new key would exceed
// maxFailedKeys. The choice is deterministic (ties break by map
// iteration order, which is acceptable: any single eviction keeps the
// cap). Callers must hold s.mu.
func (s *Server) evictOldestLocked() {
	var oldestKey string
	var oldestTime time.Time
	found := false
	for key, failures := range s.failed {
		if len(failures) == 0 {
			continue
		}
		// Failures are appended in chronological order, so [0] is the
		// earliest recorded failure for the key.
		if !found || failures[0].Before(oldestTime) {
			oldestKey, oldestTime, found = key, failures[0], true
		}
	}
	if found {
		delete(s.failed, oldestKey)
	}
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
