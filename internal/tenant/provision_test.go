package tenant_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"printflow-go/internal/db"
	"printflow-go/internal/tenant"
)

func openTestSystemDB(t *testing.T) *sql.DB {
	t.Helper()
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	return sysdb
}

func TestProvisionCreatesTenantDBAndAdmin(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	tn, err := tenant.Provision(sysdb, dir, "مطبعة الفجر", "fajr", "default", "admin", "S3cret-pass")
	if err != nil {
		t.Fatal(err)
	}
	if tn.Slug != "fajr" {
		t.Fatalf("slug=%q", tn.Slug)
	}
	tdb, err := db.Open(dir + "/tenants/fajr/app.db")
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close()
	var mustChange int
	var role string
	if err := tdb.QueryRow("SELECT must_change, role FROM users WHERE login='admin'").Scan(&mustChange, &role); err != nil {
		t.Fatal(err)
	}
	if mustChange != 1 {
		t.Fatal("tenant admin must_change != 1")
	}
	if role != "owner" {
		t.Fatalf("tenant creator role = %q, want \"owner\" (creator owns the tenant)", role)
	}
	var publicID string
	if err := tdb.QueryRow("SELECT public_id FROM users WHERE login='admin'").Scan(&publicID); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{24}$`).MatchString(publicID) {
		t.Fatalf("admin public_id %q is not a 24-char lowercase hex string", publicID)
	}
}

func TestProvisionRejectsBadSlugs(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	for _, slug := range []string{"system", "System", "A", "a", "has space", "UPPER", "under_score", "toolongslug-012345678901234567890"} {
		if _, err := tenant.Provision(sysdb, dir, "x", slug, "default", "admin", "S3cret-pass"); err == nil {
			t.Fatalf("slug %q accepted", slug)
		}
	}
}

func TestProvisionRejectsDuplicateSlug(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "مطبعة الفجر", "fajr", "default", "admin", "S3cret-pass"); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dir, "مطبعة أخرى", "fajr", "default", "admin", "S3cret-pass"); err == nil {
		t.Fatal("duplicate slug accepted")
	}
	// The duplicate attempt must not delete the existing tenant's directory.
	if _, err := os.Stat(filepath.Join(dir, "tenants", "fajr", "app.db")); err != nil {
		t.Fatalf("duplicate provision removed existing tenant data: %v", err)
	}
}

// TestProvisionMkdirFailureLeavesNoOrphan: when the tenant directory
// cannot be created (here dataDir is a file, so MkdirAll fails), the
// failed provision must not leave a tenants/<slug>/ directory behind.
func TestProvisionMkdirFailureLeavesNoOrphan(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	dataFile := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(dataFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dataFile, "مطبعة الفجر", "fajr", "default", "admin", "S3cret-pass"); err == nil {
		t.Fatal("provision into a file dataDir succeeded")
	}
	if _, err := os.Stat(filepath.Join(dataFile, "tenants", "fajr")); err == nil {
		t.Fatal("failed provision left an orphan tenant directory")
	}
	var n int
	if err := sysdb.QueryRow("SELECT COUNT(*) FROM tenants WHERE slug='fajr'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("failed provision left a registry row")
	}
}

// TestProvisionFailureKeepsPreExistingDirectory: a tenant directory that
// pre-existed the call (here with a corrupt app.db, so provisioning fails
// opening the tenant database) must survive the failed re-provision —
// only artifacts created by this call may be removed.
func TestProvisionFailureKeepsPreExistingDirectory(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	tenantDir := filepath.Join(dir, "tenants", "fajr")
	if err := os.MkdirAll(filepath.Join(tenantDir, "uploads"), 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(tenantDir, "uploads", "keep.txt")
	if err := os.WriteFile(keep, []byte("live data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tenantDir, "app.db"), []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dir, "مطبعة الفجر", "fajr", "default", "admin", "S3cret-pass"); err == nil {
		t.Fatal("provision over a corrupt tenant database succeeded")
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "live data" {
		t.Fatalf("failed re-provision deleted pre-existing tenant data: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tenantDir, "app.db")); err != nil {
		t.Fatalf("failed re-provision deleted pre-existing app.db: %v", err)
	}
	var n int
	if err := sysdb.QueryRow("SELECT COUNT(*) FROM tenants WHERE slug='fajr'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("failed provision left a registry row")
	}
}
