package seed_test

import (
	"database/sql"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/seed"
)

func openTenant(t *testing.T) *sql.DB {
	t.Helper()
	tdb, err := db.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tdb.Close() })
	return tdb
}

// TestSeedTenantAdminCreatesFirstAdmin: seeding a fresh tenant DB
// creates the tenant creator with role "owner" (the exact role
// tenant.Provision seeds — the creator owns the tenant, so an owner
// always exists and deny rows can never lock user admin out), must_change=1, a random 24-hex public_id, and a bcrypt hash
// that verifies against the seed password (never stored in plain).
func TestSeedTenantAdminCreatesFirstAdmin(t *testing.T) {
	tdb := openTenant(t)

	if err := seed.SeedTenantAdmin(tdb, "boss", "seed-pass-123"); err != nil {
		t.Fatalf("SeedTenantAdmin: %v", err)
	}
	var publicID, hash, name, role string
	var mustChange, active int
	err := tdb.QueryRow(
		"SELECT public_id, password_hash, name, role, must_change, active FROM users WHERE login = ?",
		"boss",
	).Scan(&publicID, &hash, &name, &role, &mustChange, &active)
	if err != nil {
		t.Fatalf("query seeded admin: %v", err)
	}
	if role != "owner" {
		t.Errorf("role = %q, want \"owner\" (same as tenant.Provision)", role)
	}
	if mustChange != 1 {
		t.Errorf("must_change = %d, want 1 (forced change at first login)", mustChange)
	}
	if active != 1 {
		t.Errorf("active = %d, want 1", active)
	}
	if !regexp.MustCompile(`^[0-9a-f]{24}$`).MatchString(publicID) {
		t.Errorf("public_id = %q, want 24 lowercase hex chars", publicID)
	}
	if name == "" {
		t.Error("name is empty, want a display name for the seeded admin")
	}
	if strings.Contains(hash, "seed-pass-123") {
		t.Error("stored password_hash contains the plain password")
	}
	if !auth.CheckPassword(hash, "seed-pass-123") {
		t.Error("stored hash does not verify against the seed password")
	}
	if auth.CheckPassword(hash, "wrong-pass") {
		t.Error("stored hash verifies against a wrong password")
	}
}

// TestSeedTenantAdminDuplicateLoginFails: a second seed with the same
// login fails clearly and never overwrites or resets the existing
// admin's password.
func TestSeedTenantAdminDuplicateLoginFails(t *testing.T) {
	tdb := openTenant(t)

	if err := seed.SeedTenantAdmin(tdb, "boss", "original-pass-1"); err != nil {
		t.Fatalf("first SeedTenantAdmin: %v", err)
	}
	err := seed.SeedTenantAdmin(tdb, "boss", "different-pass-2")
	if err == nil {
		t.Fatal("second SeedTenantAdmin with same login succeeded, want a clear error")
	}
	if !strings.Contains(err.Error(), "boss") {
		t.Errorf("duplicate error %q does not name the login", err)
	}
	if strings.Contains(err.Error(), "different-pass-2") {
		t.Errorf("duplicate error leaks the password: %q", err)
	}
	var n int
	if err := tdb.QueryRow("SELECT COUNT(*) FROM users WHERE login = ?", "boss").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("users rows for boss = %d, want 1", n)
	}
	var hash string
	if err := tdb.QueryRow("SELECT password_hash FROM users WHERE login = ?", "boss").Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if !auth.CheckPassword(hash, "original-pass-1") {
		t.Error("original password no longer verifies after duplicate seed")
	}
	if auth.CheckPassword(hash, "different-pass-2") {
		t.Error("duplicate seed reset the admin password")
	}
}

// TestSeedTenantAdminMissingTenantFails: seeding without a tenant DB
// (the missing-tenant case) fails clearly instead of panicking or
// silently succeeding.
func TestSeedTenantAdminMissingTenantFails(t *testing.T) {
	err := seed.SeedTenantAdmin(nil, "boss", "seed-pass-123")
	if err == nil {
		t.Fatal("SeedTenantAdmin(nil, ...) succeeded, want a clear error")
	}
	if strings.Contains(err.Error(), "seed-pass-123") {
		t.Errorf("missing-tenant error leaks the password: %q", err)
	}
}

// TestSeedTenantAdminRejectsEmptyLoginOrPassword: empty credentials
// are a clear error and create no row.
func TestSeedTenantAdminRejectsEmptyLoginOrPassword(t *testing.T) {
	tdb := openTenant(t)
	for _, tc := range []struct{ login, password string }{
		{"", "seed-pass-123"},
		{"boss", ""},
	} {
		if err := seed.SeedTenantAdmin(tdb, tc.login, tc.password); err == nil {
			t.Errorf("SeedTenantAdmin(%q, %q) succeeded, want error", tc.login, tc.password)
		}
	}
	var n int
	if err := tdb.QueryRow("SELECT COUNT(*) FROM users").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("users rows = %d, want 0 after rejected seeds", n)
	}
}
