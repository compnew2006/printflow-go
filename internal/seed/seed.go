package seed

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"printflow-go/internal/auth"
)

// SeedTenantAdmin creates the first user of one tenant in its
// tenant DB (the `-seed` command, Task 9): role "owner" — exactly
// the role tenant.Provision seeds, because the tenant creator owns
// the tenant (review-32 lockout fix: an owner always exists, is
// deny-immune, and is the only role that may create another owner;
// seeding "admin" made owner unreachable). bcrypt cost 12 via
// auth.HashPassword, must_change=1 so the password is changed at
// first login, and a random 24-hex public_id. The display name
// defaults to the login, as in Provision. The password is only ever
// hashed, never logged or written anywhere.
//
// This is the FIRST admin, so no per-tenant user-limit check
// applies (the limit guards later user creation, not the seed that
// makes the tenant usable at all).
//
// If a user with login already exists, SeedTenantAdmin returns a
// clear error and changes nothing: no overwrite, no password reset.
// A nil tenantDB (missing tenant) and an empty login or password
// are likewise clear errors, never panics.
func SeedTenantAdmin(tenantDB *sql.DB, login, password string) error {
	if tenantDB == nil {
		return errors.New("seed tenant admin: tenant database is missing (unknown tenant?)")
	}
	login = strings.TrimSpace(login)
	if login == "" {
		return errors.New("seed tenant admin: login is required")
	}
	if password == "" {
		return errors.New("seed tenant admin: password is required")
	}
	var existing int
	if err := tenantDB.QueryRow(
		"SELECT COUNT(*) FROM users WHERE login = ?", login,
	).Scan(&existing); err != nil {
		return fmt.Errorf("seed tenant admin: check existing login %q: %w", login, err)
	}
	if existing > 0 {
		return fmt.Errorf("seed tenant admin: user %q already exists; refusing to overwrite or reset its password", login)
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return fmt.Errorf("seed tenant admin: hash password: %w", err)
	}
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Errorf("seed tenant admin: generate public id: %w", err)
	}
	if _, err := tenantDB.Exec(
		"INSERT INTO users (public_id, login, password_hash, name, role, must_change) VALUES (?, ?, ?, ?, 'owner', 1)",
		hex.EncodeToString(raw[:]), login, hash, login,
	); err != nil {
		// The UNIQUE(login) constraint is the backstop for a race
		// with the existence check above; either way the existing
		// row is untouched.
		return fmt.Errorf("seed tenant admin: insert owner %q: %w", login, err)
	}
	return nil
}
