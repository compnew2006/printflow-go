package tenant

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
)

// slugPattern is the allowed shape of a tenant slug: 2-32 lowercase
// letters, digits or dashes. Uppercase is rejected, so the reserved slug
// 'system' can never be smuggled in with different casing.
var slugPattern = regexp.MustCompile(`^[a-z0-9-]{2,32}$`)

// Typed slug refusals: callers (the super-admin handler) classify
// with errors.Is instead of substring-matching the English message,
// so rewording a message cannot silently change the Arabic reply.
var (
	ErrInvalidTenantSlug = errors.New("invalid tenant slug")
	ErrTenantSlugExists  = errors.New("tenant slug already exists")
)

// slugError carries the exact message shown/logged today while
// reporting its sentinel via Is — the sentinel text never leaks
// into Error().
type slugError struct {
	sentinel error
	msg      string
}

func (e *slugError) Error() string { return e.msg }

func (e *slugError) Is(target error) bool { return target == e.sentinel }

func slugErrorf(sentinel error, format string, args ...any) error {
	return &slugError{sentinel: sentinel, msg: fmt.Sprintf(format, args...)}
}

// Provision validates slug, creates dataDir/tenants/<slug>/ + uploads/,
// opens the tenant DB with db.Open (full tenant migrations), seeds the
// tenant creator as role "owner" (bcrypt cost 12, must_change=1 — the
// creator owns the tenant, so an owner always exists; see
// seed.SeedTenantAdmin), and inserts the
// tenant row into the system registry.
//
// The registry insert runs inside a transaction: any failure creating the
// tenant files or seeding the admin rolls the row back, and the created
// tenant directory is removed, so a failed provision leaves no partial
// state. The password is only ever hashed, never logged or written to
// any file.
func Provision(systemDB *sql.DB, dataDir, name, slug, plan, adminLogin, adminPassword string) (Tenant, error) {
	if slug == "system" || !slugPattern.MatchString(slug) {
		return Tenant{}, slugErrorf(ErrInvalidTenantSlug, "invalid tenant slug %q: must match ^[a-z0-9-]{2,32}$ and not be 'system'", slug)
	}
	hash, err := auth.HashPassword(adminPassword)
	if err != nil {
		return Tenant{}, fmt.Errorf("hash admin password: %w", err)
	}

	tx, err := systemDB.Begin()
	if err != nil {
		return Tenant{}, fmt.Errorf("begin tenant transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()

	var existing int
	if err := tx.QueryRow("SELECT COUNT(*) FROM tenants WHERE slug = ?", slug).Scan(&existing); err != nil {
		return Tenant{}, fmt.Errorf("check duplicate slug: %w", err)
	}
	if existing > 0 {
		return Tenant{}, slugErrorf(ErrTenantSlugExists, "tenant slug %q already exists", slug)
	}

	res, err := tx.Exec(
		"INSERT INTO tenants (slug, name, plan, status) VALUES (?, ?, ?, 'active')",
		slug, name, plan,
	)
	if err != nil {
		return Tenant{}, fmt.Errorf("insert tenant row: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Tenant{}, fmt.Errorf("tenant row id: %w", err)
	}

	tenantDir := filepath.Join(dataDir, "tenants", slug)
	// Record whether the directory pre-existed this call: cleanup below
	// only removes what this call created, never pre-existing tenant data
	// (e.g. a stale directory from a crashed provision or a lost registry
	// row). Any stat error other than "does not exist" is treated as
	// pre-existing, so an unreadable directory is never deleted blindly.
	_, statErr := os.Stat(tenantDir)
	created := os.IsNotExist(statErr)
	cleanup := func() {
		if created {
			os.RemoveAll(tenantDir)
		}
	}
	if err := os.MkdirAll(filepath.Join(tenantDir, "uploads"), 0o755); err != nil {
		cleanup()
		return Tenant{}, fmt.Errorf("create tenant directory: %w", err)
	}
	tdb, err := db.Open(filepath.Join(tenantDir, "app.db"))
	if err != nil {
		cleanup()
		return Tenant{}, fmt.Errorf("open tenant database: %w", err)
	}
	defer tdb.Close()
	publicID, err := newPublicID()
	if err != nil {
		cleanup()
		return Tenant{}, fmt.Errorf("generate owner public id: %w", err)
	}
	if _, err := tdb.Exec(
		"INSERT INTO users (public_id, login, password_hash, name, role, must_change) VALUES (?, ?, ?, ?, 'owner', 1)",
		publicID, adminLogin, hash, adminLogin,
	); err != nil {
		cleanup()
		return Tenant{}, fmt.Errorf("seed tenant owner: %w", err)
	}

	if err := tx.Commit(); err != nil {
		cleanup()
		return Tenant{}, fmt.Errorf("commit tenant transaction: %w", err)
	}
	committed = true
	return Tenant{ID: id, Slug: slug, Name: name, Plan: plan, Status: "active"}, nil
}

// newPublicID returns 12 random bytes, hex-encoded to 24 chars, for a
// users.public_id — the system-wide public-ID convention.
func newPublicID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
