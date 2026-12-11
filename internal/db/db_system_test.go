package db_test

import (
	"testing"

	"printflow-go/internal/db"
)

func TestOpenSystemCreatesTenantsTables(t *testing.T) {
	sqldb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM plans WHERE name='default'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("default plan rows=%d, want 1", n)
	}
	if _, err := sqldb.Exec("INSERT INTO tenants(slug, name, plan, status) VALUES('system','x','default','active')"); err == nil {
		t.Fatal("reserved slug 'system' accepted as tenant")
	}
}
