package seed_test

import (
	"database/sql"
	"path/filepath"
	"regexp"
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/seed"
)

func openSystem(t *testing.T) *sql.DB {
	t.Helper()
	sysdb, err := db.OpenSystem(filepath.Join(t.TempDir(), "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	return sysdb
}

func superAdminRow(t *testing.T, sysdb *sql.DB, login string) (publicID, hash string, mustChange int) {
	t.Helper()
	err := sysdb.QueryRow(
		"SELECT public_id, password_hash, must_change FROM super_admins WHERE login = ?", login,
	).Scan(&publicID, &hash, &mustChange)
	if err != nil {
		t.Fatalf("query super_admins login %q: %v", login, err)
	}
	return publicID, hash, mustChange
}

func superAdminCount(t *testing.T, sysdb *sql.DB) int {
	t.Helper()
	var n int
	if err := sysdb.QueryRow("SELECT COUNT(*) FROM super_admins").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestBootstrapSuperAdminCreatesAdminOnEmptyDB(t *testing.T) {
	sysdb := openSystem(t)

	created, err := seed.BootstrapSuperAdmin(sysdb, "first-boot-pass-1")
	if err != nil {
		t.Fatalf("BootstrapSuperAdmin: %v", err)
	}
	if !created {
		t.Fatal("created = false, want true on empty DB with password")
	}
	publicID, hash, mustChange := superAdminRow(t, sysdb, "admin")
	if mustChange != 1 {
		t.Errorf("must_change = %d, want 1 (forced change at first login)", mustChange)
	}
	if !regexp.MustCompile(`^[0-9a-f]{24}$`).MatchString(publicID) {
		t.Errorf("public_id = %q, want 24 lowercase hex chars", publicID)
	}
	if !auth.CheckPassword(hash, "first-boot-pass-1") {
		t.Error("stored hash does not verify against the bootstrap password")
	}
	if auth.CheckPassword(hash, "wrong-pass") {
		t.Error("stored hash verifies against a wrong password")
	}
}

func TestBootstrapSuperAdminSecondRunIgnoresDifferentPassword(t *testing.T) {
	sysdb := openSystem(t)

	if created, err := seed.BootstrapSuperAdmin(sysdb, "original-pass-1"); err != nil || !created {
		t.Fatalf("first bootstrap: created=%v err=%v", created, err)
	}
	// Restart with a DIFFERENT env password: must never reset.
	created, err := seed.BootstrapSuperAdmin(sysdb, "different-pass-2")
	if err != nil {
		t.Fatalf("second BootstrapSuperAdmin: %v", err)
	}
	if created {
		t.Fatal("created = true on second bootstrap, want false")
	}
	if n := superAdminCount(t, sysdb); n != 1 {
		t.Fatalf("super_admins rows = %d, want 1", n)
	}
	_, hash, _ := superAdminRow(t, sysdb, "admin")
	if !auth.CheckPassword(hash, "original-pass-1") {
		t.Error("original password no longer verifies after second bootstrap")
	}
	if auth.CheckPassword(hash, "different-pass-2") {
		t.Error("second bootstrap password verifies: env password reset the admin")
	}
}

func TestBootstrapSuperAdminEmptyPasswordCreatesNothing(t *testing.T) {
	sysdb := openSystem(t)

	created, err := seed.BootstrapSuperAdmin(sysdb, "")
	if err != nil {
		t.Fatalf("BootstrapSuperAdmin with empty password: %v (want no error)", err)
	}
	if created {
		t.Fatal("created = true with empty password, want false")
	}
	if n := superAdminCount(t, sysdb); n != 0 {
		t.Fatalf("super_admins rows = %d, want 0", n)
	}
}

func TestBootstrapSuperAdminExistingDifferentLoginUntouched(t *testing.T) {
	sysdb := openSystem(t)
	hash, err := auth.HashPassword("existing-pass-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sysdb.Exec(
		"INSERT INTO super_admins (public_id, login, password_hash, must_change) VALUES (?, ?, ?, 0)",
		"0123456789abcdef01234567", "superadmin", hash,
	); err != nil {
		t.Fatal(err)
	}

	created, err := seed.BootstrapSuperAdmin(sysdb, "env-pass-1")
	if err != nil {
		t.Fatalf("BootstrapSuperAdmin: %v", err)
	}
	if created {
		t.Fatal("created = true with an existing super-admin, want false")
	}
	if n := superAdminCount(t, sysdb); n != 1 {
		t.Fatalf("super_admins rows = %d, want 1 (no admin row added)", n)
	}
	_, storedHash, mustChange := superAdminRow(t, sysdb, "superadmin")
	if storedHash != hash || mustChange != 0 {
		t.Error("existing super-admin row was modified")
	}
	if !auth.CheckPassword(storedHash, "existing-pass-1") {
		t.Error("existing super-admin password no longer verifies")
	}
}
