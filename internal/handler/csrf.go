// Router-wide CSRF protection (Task 8).
//
// RequireCSRF is defence in depth on top of the handlers' own inline
// CSRF checks (login, logout, change-password, admin, workshop): it
// guarantees every state-changing POST that reaches the router carries
// a valid token, so a future POST route cannot silently ship without
// one. It reuses the existing primitives only — auth.NewCSRFToken /
// auth.ValidateCSRF — and resolves the expected token through the same
// path the handlers use (see expectedCSRFToken). The inline checks
// stay: removing them would leave the handlers unprotected if the
// middleware were ever unwired. Because the middleware rejects a
// forged/stale login POST before the login handler's inline check is
// reached, the middleware itself renders the login form's dedicated
// Arabic 403 page (FIX-2b, renderLoginCSRF403) for POST /login
// rejections; every other POST gets the shared Arabic 403 page
// (renderForbidden403).
package handler

import (
	"net/http"
	"strings"

	"printflow-go/internal/auth"
)

// RequireCSRF wraps next so that every POST must carry a valid CSRF
// token. Non-POST requests pass through untouched (GETs are never
// blocked). A POST is rejected with 403 when the token is missing, the
// expected token cannot be resolved, or the two do not match
// (constant-time, via auth.ValidateCSRF); an empty token on either
// side never validates. A request whose form cannot be parsed is also
// 403 — fail closed, since the token cannot be read. A database error
// while resolving the session token is 500, matching the handlers'
// own CSRF checks. A rejected POST renders an Arabic 403 page: POST
// /login (token failure or unparseable form) gets the dedicated
// FIX-2b expiry page with a link back to /login, every other POST
// the shared renderForbidden403 page — the enforcement is identical,
// only the error page differs.
//
// Multipart uploads (Task 27 attendance stub, Stage 8 for real): the
// CSRF token travels inside the multipart body, and ParseForm alone
// does NOT read multipart bodies — it would 403 every upload. So a
// multipart POST is parsed with ParseMultipartForm first (which also
// populates r.Form for the handler), with the body capped at 32 MB
// via MaxBytesReader: Stage 8 uploads cap at 20 MB per file, so they
// fit — but if a later stage raises that cap, this limit must rise
// with it. An unparseable or oversized multipart body is 403, fail
// closed, since the token cannot be read.
//
// maxMemory is deliberately small (1 MB, Task 35 fix round): this
// middleware runs before RequireAuth on every POST route, so a
// maxMemory equal to the 32 MB body cap would let an unauthenticated
// client force ~32 MB of RAM per concurrent request. At 1 MB, large
// file parts spill to temp files on disk instead. Cleanup ownership:
// the middleware parsed the form, so the middleware removes the temp
// files — deferred here, so it runs on the reject paths below and
// after next.ServeHTTP returns on success, never before the handler
// has consumed the file part. Upload/attendance handlers also defer
// RemoveAll (belt-and-braces for an unwired middleware; a second
// RemoveAll is a no-op), and non-upload POST handlers leak nothing
// because this defer covers them too.
func (s *Server) RequireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			bodyCap := int64(32 << 20)
			if strings.HasPrefix(r.URL.Path, "/shop/") {
				// Public storefront submit (EgyPrint item 2): the
				// design file caps at 10 MB (dieCutMaxBytes), so the
				// whole multipart body caps at ~11 MB BEFORE parsing
				// — an unauthenticated client cannot spill 32 MB of
				// temp file per request through the public form.
				bodyCap = 11 << 20
			}
			if r.URL.Path == "/admin/restore" {
				// Task F6 restore: a tenant backup ZIP legitimately
				// exceeds the 32 MB upload cap (storage quota alone
				// defaults to 1 GB). The larger cap is granted only
				// after proving a live tenant owner/admin session —
				// before any body bytes are read — so an
				// unauthenticated client cannot force large temp
				// files, and the cap is bound to that tenant's own
				// storage limit plus the database allowance the
				// handler enforces. CSRF validation below is
				// unchanged.
				capBytes, ok := s.restoreBodyCap(r)
				if !ok {
					rejectCSRF(w, r)
					return
				}
				bodyCap = capBytes
			}
			r.Body = http.MaxBytesReader(w, r.Body, bodyCap)
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				if r.MultipartForm != nil {
					_ = r.MultipartForm.RemoveAll()
				}
				rejectCSRF(w, r)
				return
			}
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		} else if err := r.ParseForm(); err != nil {
			rejectCSRF(w, r)
			return
		}
		expected, err := s.expectedCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(expected, r.FormValue(auth.CSRFFormField)) {
			rejectCSRF(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// rejectCSRF writes the 403 for a POST the middleware refuses. POST
// /login gets the dedicated Arabic FIX-2b page (renderLoginCSRF403)
// so a stale login form is never stranded on a bare "forbidden"
// page; every other POST gets the shared Arabic 403 page
// (renderForbidden403). /login is NOT exempted from enforcement: it
// is rejected here exactly like any other POST, only the error page
// differs.
func rejectCSRF(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/login" {
		renderLoginCSRF403(w)
		return
	}
	renderForbidden403(w)
}

// expectedCSRFToken resolves the token a POST must carry, through the
// same path the handlers use: the per-session token from the sessions
// row when a session exists (logout, change-password, admin and
// workshop forms), otherwise the pf_csrf double-submit cookie value
// (the pre-login form, which has no session yet). When neither exists
// the expected token is "" and ValidateCSRF fails closed on its own,
// so an anonymous POST with no cookie and no token is 403, never
// passed through.
func (s *Server) expectedCSRFToken(r *http.Request) (string, error) {
	if tok, err := s.sessionCSRFToken(r); err != nil {
		return "", err
	} else if tok != "" {
		return tok, nil
	}
	if c, err := r.Cookie(auth.CSRFCookieName); err == nil {
		return c.Value, nil
	}
	return "", nil
}

// restoreBodyCap returns the multipart body cap for POST
// /admin/restore when r carries a live tenant owner/admin session:
// the tenant's storage limit + 512 MB database allowance + 1 MB
// multipart overhead, matching the handler's own ZIP cap. Any
// other caller (anonymous, super-admin, management, employee)
// gets ok=false and the middleware rejects before reading the
// body — the handler would 403 them anyway, but only after the
// body had been spilled to disk.
func (s *Server) restoreBodyCap(r *http.Request) (int64, bool) {
	user, err := s.resolveUser(r)
	if err != nil || user == nil || !auth.CanAdministerUsers(user.Role) {
		return 0, false
	}
	bc, err := s.resolveBackupContext(r)
	if err != nil {
		return 0, false
	}
	return bc.lim.MaxStorageBytes + (512 << 20) + (1 << 20), true
}
