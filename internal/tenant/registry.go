package tenant

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
)

// Registry resolves tenant slugs to lazily-opened, cached *sql.DB
// handles. A slug is only ever resolved through the tenants table in
// the system DB: an unregistered, inactive, malformed, or path-like
// slug is an error, and no path is ever built from unvalidated user
// input. The reserved slug "system" never resolves to a tenant
// database — it is the super-admin's slug, and super-admin sessions
// live in the system DB.
type Registry struct {
	mu       sync.Mutex
	dbs      map[string]*sql.DB
	dataDir  string
	systemDB *sql.DB
}

// NewRegistry returns a Registry backed by systemDB, with tenant
// databases under dataDir/tenants/<slug>/app.db.
func NewRegistry(systemDB *sql.DB, dataDir string) *Registry {
	return &Registry{dbs: make(map[string]*sql.DB), dataDir: dataDir, systemDB: systemDB}
}

// SystemDB returns the system database handle.
func (r *Registry) SystemDB() *sql.DB {
	return r.systemDB
}

// DataDir returns the directory tenant databases live under
// (dataDir/tenants/<slug>/app.db). Admin handlers need it to provision
// new tenants (MT6); the registry remains the single source of truth
// for the layout.
func (r *Registry) DataDir() string {
	return r.dataDir
}

// UploadsDir returns the tenant's uploads directory,
// dataDir/tenants/<slug>/uploads/ — beside the tenant DB, outside any
// web root (Task 35). The slug is re-validated against slugPattern
// before it becomes a path component (reviewer M2): a session row
// carrying a malformed or path-like slug is an error, never a path.
func (r *Registry) UploadsDir(slug string) (string, error) {
	if slug == "system" || !slugPattern.MatchString(slug) {
		return "", slugErrorf(ErrInvalidTenantSlug, "invalid tenant slug %q", slug)
	}
	return filepath.Join(r.dataDir, "tenants", slug, "uploads"), nil
}

// DB returns the cached database handle for slug, lazily opening
// dataDir/tenants/<slug>/app.db via db.Open. The slug must be a
// registered, active tenant: unknown, inactive, malformed, or
// path-like slugs are errors, and no file is created for them. A
// registry row whose database file is missing is also an error — a
// fresh empty database is never silently created in its place.
//
// The tenants-table lookup runs on every call, including cache hits:
// a tenant deactivated after its handle was cached must be refused,
// so a fresh login can never succeed through a stale cached handle.
func (r *Registry) DB(slug string) (*sql.DB, error) {
	if slug == "system" || !slugPattern.MatchString(slug) {
		return nil, slugErrorf(ErrInvalidTenantSlug, "invalid tenant slug %q", slug)
	}
	var n int
	if err := r.systemDB.QueryRow(
		"SELECT COUNT(*) FROM tenants WHERE slug = ? AND status = 'active'", slug,
	).Scan(&n); err != nil {
		return nil, fmt.Errorf("look up tenant %q: %w", slug, err)
	}
	if n == 0 {
		return nil, fmt.Errorf("unknown tenant %q", slug)
	}
	r.mu.Lock()
	if sqldb, ok := r.dbs[slug]; ok {
		r.mu.Unlock()
		return sqldb, nil
	}
	r.mu.Unlock()

	path := filepath.Join(r.dataDir, "tenants", slug, "app.db")
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("tenant database for %q is missing: %w", slug, err)
	}
	opened, err := db.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open tenant database %q: %w", slug, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.dbs[slug]; ok {
		opened.Close()
		return existing, nil
	}
	r.dbs[slug] = opened
	return opened, nil
}

// tenantSlugs returns the slugs of all active tenants, in slug order.
func (r *Registry) tenantSlugs() ([]string, error) {
	rows, err := r.systemDB.Query("SELECT slug FROM tenants WHERE status = 'active' ORDER BY slug")
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	defer rows.Close()
	var slugs []string
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			return nil, fmt.Errorf("list tenants: %w", err)
		}
		slugs = append(slugs, slug)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	return slugs, nil
}

// SessionDB returns the database holding the session identified by the
// raw token, and the tenant slug stored on that session row: the system
// DB with slug "system" for a super-admin session, the tenant DB for a
// tenant session. It returns (nil, "", nil) when no live session
// matches the token.
//
// The lookup checks the system DB first, then each registered tenant
// DB in turn: sessions live in the database their user authenticated
// against, and there is no cross-database session index yet, so the
// scan is the price of that placement. With a handful of tenants this
// is one cheap indexed lookup per database. A tenant whose database
// cannot be opened is skipped — a missing file cannot hold the
// session — and only an error from the system DB itself fails the
// lookup. Expiry is checked before the stored slug: a pre-migration
// session (empty tenant_slug from before migration 005) is simply not a
// live session, whether live or expired, never an error.
func (r *Registry) SessionDB(token string) (*sql.DB, string, error) {
	hash := auth.HashSessionToken(token)
	var slug, expiresAt string
	err := r.systemDB.QueryRow(
		"SELECT tenant_slug, expires_at FROM sessions WHERE token_hash = ?", hash,
	).Scan(&slug, &expiresAt)
	switch {
	case err == nil:
		if expired(expiresAt) {
			return nil, "", nil
		}
		if slug != "system" {
			return nil, "", nil
		}
		return r.systemDB, "system", nil
	case errors.Is(err, sql.ErrNoRows):
		// Not a super-admin session; scan the tenant databases below.
	default:
		return nil, "", fmt.Errorf("look up session in system DB: %w", err)
	}
	slugs, err := r.tenantSlugs()
	if err != nil {
		return nil, "", err
	}
	for _, s := range slugs {
		tdb, err := r.DB(s)
		if err != nil {
			// This tenant's database cannot be opened, so it cannot
			// hold the session; keep scanning the other tenants.
			continue
		}
		var rowSlug, rowExpires string
		err = tdb.QueryRow(
			"SELECT tenant_slug, expires_at FROM sessions WHERE token_hash = ?", hash,
		).Scan(&rowSlug, &rowExpires)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, "", fmt.Errorf("look up session in tenant %q: %w", s, err)
		}
		if expired(rowExpires) {
			return nil, "", nil
		}
		if rowSlug != s {
			return nil, "", nil
		}
		return tdb, s, nil
	}
	return nil, "", nil
}

// TenantDBFromRequest resolves the tenant database for the session
// cookie on r, reading the slug from the session row only — never from
// the request path, query, or form. A session whose slug is "system"
// (super-admin) can never obtain a tenant DB handle: it is an error,
// as are a missing cookie, an unknown token, and an expired session.
func TenantDBFromRequest(r *http.Request, reg *Registry) (*sql.DB, error) {
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, errors.New("no session cookie")
	}
	sqldb, slug, err := reg.SessionDB(c.Value)
	if err != nil {
		return nil, err
	}
	if sqldb == nil {
		return nil, errors.New("no live session for the session cookie")
	}
	if slug == "system" {
		return nil, errors.New("system session cannot obtain a tenant DB handle")
	}
	return sqldb, nil
}

// PortalTokenDB returns the tenant database holding the portal token
// with the given SHA-256 hash (Task F1), and its slug, or (nil, "",
// nil) when no tenant holds it. A portal link carries no slug — the
// token is 32 random bytes and nothing else — so, exactly like
// SessionDB, resolution scans each active tenant DB in slug order
// with one indexed lookup. The row's state (live/expired/revoked) is
// NOT judged here: the handler verifies it and renders one generic
// 404 for every dead token, so this scan must return the holding
// tenant even for a dead token rather than leaking state through a
// different code path. A tenant whose database cannot be opened or
// queried is skipped — it cannot hold a usable token, and one broken
// tenant must not take every other tenant's portal down with it.
func (r *Registry) PortalTokenDB(tokenHash string) (*sql.DB, string, error) {
	slugs, err := r.tenantSlugs()
	if err != nil {
		return nil, "", err
	}
	for _, s := range slugs {
		tdb, err := r.DB(s)
		if err != nil {
			continue
		}
		var n int
		err = tdb.QueryRow(
			"SELECT COUNT(*) FROM portal_tokens WHERE token_hash = ?", tokenHash,
		).Scan(&n)
		if err != nil {
			continue
		}
		if n > 0 {
			return tdb, s, nil
		}
	}
	return nil, "", nil
}

// expired reports whether the RFC3339Nano timestamp is in the past or
// unparseable. Unparseable timestamps fail closed: they never count as
// a live session.
func expired(expiresAt string) bool {
	exp, err := time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		return true
	}
	return !time.Now().UTC().Before(exp)
}
