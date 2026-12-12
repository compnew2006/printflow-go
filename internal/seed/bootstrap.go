// Package seed creates first-run accounts: the first super-admin
// (bootstrap.go) and, from Task 9, the per-tenant admin seed (seed.go).
package seed

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"

	"printflow-go/internal/auth"
)

// BootstrapSuperAdmin creates the first super-admin (login "admin",
// must_change=1 so the password is changed at first login) when the
// system DB has no super-admin yet and password is non-empty. The
// password comes from PRINTFLOW_ADMIN_PASSWORD at first start
// (HANDOFF §7); it is only ever hashed (bcrypt cost 12 via
// auth.HashPassword), never logged or written anywhere.
//
// If super_admins already has ANY row, created is false and password
// is ignored — a restart with a different env value never resets or
// overwrites the existing admin. If password is empty, created is
// false with no error: the caller logs a warning and still serves
// (fail-closed login, not a dead server).
func BootstrapSuperAdmin(systemDB *sql.DB, password string) (created bool, err error) {
	var existing int
	if err := systemDB.QueryRow("SELECT COUNT(*) FROM super_admins").Scan(&existing); err != nil {
		return false, fmt.Errorf("check existing super-admins: %w", err)
	}
	if existing > 0 || password == "" {
		return false, nil
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return false, fmt.Errorf("hash bootstrap password: %w", err)
	}
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return false, fmt.Errorf("generate super-admin public id: %w", err)
	}
	if _, err := systemDB.Exec(
		"INSERT INTO super_admins (public_id, login, password_hash, must_change) VALUES (?, 'admin', ?, 1)",
		hex.EncodeToString(raw[:]), hash,
	); err != nil {
		return false, fmt.Errorf("insert bootstrap super-admin: %w", err)
	}
	return true, nil
}
