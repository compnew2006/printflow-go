// Package auth provides password hashing and session-token generation
// for tenant users. Passwords are hashed with bcrypt (cost 12); session
// tokens are 32 random bytes, hex-encoded. Only token hashes are stored;
// the raw token is never persisted.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// SessionCookieName is the name of the session cookie.
const SessionCookieName = "pf_session"

// bcryptCost is the bcrypt work factor for password hashing.
// Production is always 12; only tests lower it (see
// SetBcryptCostForTests) because hundreds of seeded logins at cost
// 12 pushed `go test ./...` past the 10-minute package timeout
// (Instinct evaluation 2026-12-14, finding هـ: handler package
// FAIL at 600.134s).
var bcryptCost = 12

// SetBcryptCostForTests lowers the bcrypt work factor for test
// binaries. It exists for TestMain in packages that seed/log in
// many users; production code must never call it — nothing in the
// server binary does, and the auth package tests pin the default
// hash prefix at cost 12. Out-of-range values are ignored.
func SetBcryptCostForTests(cost int) {
	if cost >= bcrypt.MinCost && cost <= 12 {
		bcryptCost = cost
	}
}

// HashPassword hashes pw with bcrypt at bcryptCost (12 in production).
func HashPassword(pw string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcryptCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// CheckPassword reports whether pw matches the bcrypt hash.
func CheckPassword(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

// NewSessionToken returns a fresh session token: 32 random bytes,
// hex-encoded (64 characters).
func NewSessionToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// HashSessionToken returns the SHA-256 hex digest of a session token.
// Only this hash is stored in sessions.token_hash; the raw token lives
// only in the cookie, so a database leak does not yield usable sessions.
// Lookup hashes the presented token and compares against token_hash.
func HashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// User is a tenant user resolved from a session.
type User struct {
	ID         int64
	PublicID   string
	Login      string
	Name       string
	Role       string
	MustChange bool
	// BranchID is the branch the user belongs to (users.branch_id,
	// migration 026). A NULL stored value (legacy users) resolves to
	// the default branch 1 at session resolution, so BranchID is
	// always >= 1 for a tenant user; branches.cross — never a missing
	// branch — is what opens every branch. Super-admins carry 0 (no
	// tenant, no branch).
	BranchID int64
}

// userCtxKey is THE canonical request-context key for the
// authenticated user (Task 32 dual-key resolution). handler and
// middleware both store and read through WithUser/UserFromContext, so
// a handler wrapped by either package's RequireAuth reads the same
// user through either accessor — there is no second key to drift.
type userCtxKey struct{}

// WithUser returns ctx carrying user as the authenticated user.
func WithUser(ctx context.Context, user *User) context.Context {
	return context.WithValue(ctx, userCtxKey{}, user)
}

// UserFromContext returns the authenticated user stored by WithUser,
// or nil when there is none.
func UserFromContext(r *http.Request) *User {
	u, _ := r.Context().Value(userCtxKey{}).(*User)
	return u
}

// CreateSession creates a session row for userID lasting ttl and returns
// the raw token (for the cookie). Only the SHA-256 hash of the token is
// stored. A per-session CSRF token is generated at the same time and
// stored in the row (sessions.csrf_token, migration 004); the logout
// form renders it, and POST /logout validates the submitted value
// against it. tenantSlug is the slug the user logged in with ("system"
// for a super-admin session) and is stored on the row
// (sessions.tenant_slug, tenant migration 005 / system migration 002),
// so later handlers resolve the tenant database from the session only.
func CreateSession(sqldb *sql.DB, userID int64, tenantSlug string, ttl time.Duration) (string, error) {
	token, err := NewSessionToken()
	if err != nil {
		return "", err
	}
	csrfToken, err := NewCSRFToken()
	if err != nil {
		return "", err
	}
	expiresAt := time.Now().UTC().Add(ttl).Format(time.RFC3339Nano)
	if _, err := sqldb.Exec(
		"INSERT INTO sessions (user_id, token_hash, csrf_token, tenant_slug, expires_at) VALUES (?, ?, ?, ?, ?)",
		userID, HashSessionToken(token), csrfToken, tenantSlug, expiresAt,
	); err != nil {
		return "", err
	}
	return token, nil
}

// SessionCSRFToken returns the per-session CSRF token stored for the
// session identified by the raw token, or "" when there is no such
// session. The empty result never validates (see ValidateCSRF), so a
// missing or pre-migration session simply fails CSRF checks.
func SessionCSRFToken(sqldb *sql.DB, token string) (string, error) {
	var csrfToken string
	err := sqldb.QueryRow(
		"SELECT csrf_token FROM sessions WHERE token_hash = ?",
		HashSessionToken(token),
	).Scan(&csrfToken)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return csrfToken, nil
}

// DeleteSession deletes the session row for token, if any.
func DeleteSession(sqldb *sql.DB, token string) error {
	_, err := sqldb.Exec("DELETE FROM sessions WHERE token_hash = ?", HashSessionToken(token))
	return err
}

// UserFromRequest resolves the user for the session cookie on r, or
// returns (nil, nil) when there is no cookie, no such session, or the
// session expired. Sessions of deactivated users (active = 0) resolve to
// nothing, so deactivation revokes access without touching the sessions
// table.
//
// sessions.user_id has no ON DELETE CASCADE (migration 002_auth.sql).
// That is deliberate: user deletion is not supported yet, so no cascade
// is needed. Sessions are revoked explicitly on logout (DeleteSession)
// and by deactivation (active = 0, checked here). If user deletion is
// ever added, revisit the FK then — do not silently add a cascade.
func UserFromRequest(r *http.Request, sqldb *sql.DB) (*User, error) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	var u User
	var expiresAt string
	var mustChange int
	err = sqldb.QueryRow(
		`SELECT u.id, u.public_id, u.login, u.name, u.role, u.must_change,
		        COALESCE(u.branch_id, 1), s.expires_at
		   FROM sessions s JOIN users u ON u.id = s.user_id
		  WHERE s.token_hash = ? AND u.active = 1`,
		HashSessionToken(c.Value),
	).Scan(&u.ID, &u.PublicID, &u.Login, &u.Name, &u.Role, &mustChange, &u.BranchID, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u.MustChange = mustChange != 0
	exp, err := time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		return nil, err
	}
	if !time.Now().UTC().Before(exp) {
		return nil, nil
	}
	return &u, nil
}

// SuperAdminFromRequest resolves the super-admin for the session cookie
// on r against the system DB, or (nil, nil) when there is no cookie, no
// such session, or the session expired. The returned User carries Role
// "super_admin" and Name = login (super_admins has neither column).
// Super-admin sessions live in the system DB (system migration 002),
// never in a tenant database.
func SuperAdminFromRequest(r *http.Request, systemDB *sql.DB) (*User, error) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	var u User
	var expiresAt string
	var mustChange int
	err = systemDB.QueryRow(
		`SELECT sa.id, sa.public_id, sa.login, sa.must_change, s.expires_at
		   FROM sessions s JOIN super_admins sa ON sa.id = s.user_id
		  WHERE s.token_hash = ?`,
		HashSessionToken(c.Value),
	).Scan(&u.ID, &u.PublicID, &u.Login, &mustChange, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u.MustChange = mustChange != 0
	exp, err := time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		return nil, err
	}
	if !time.Now().UTC().Before(exp) {
		return nil, nil
	}
	u.Name = u.Login
	u.Role = "super_admin"
	return &u, nil
}
