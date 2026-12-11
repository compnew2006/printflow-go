package tenant_test

import (
	"database/sql"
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
	if err := tdb.QueryRow("SELECT must_change FROM users WHERE login='admin'").Scan(&mustChange); err != nil {
		t.Fatal(err)
	}
	if mustChange != 1 {
		t.Fatal("tenant admin must_change != 1")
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
}
