package db_test

import (
	"path/filepath"
	"testing"

	"printflow-go/internal/db"
)

// TestMigration079PhoneNormBackfill: existing customers with
// spaced/dashed/Arabic-digit/international numbers get phone_norm
// backfilled with the same rules as NormalizeEgyptianMobile;
// non-mobile values stay empty.
func TestMigration079PhoneNormBackfill(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tenant.db")
	sqldb, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct{ pub, phone, whatsapp string }{
		{"norm00000000000000000001", "0100 123 4567", ""},
		{"norm00000000000000000002", "٠١٠٠١٢٣٤٥٦٧", ""},
		{"norm00000000000000000003", "+20 100-123-4567", ""},
		{"norm00000000000000000004", "00201001234567", ""},
		{"norm00000000000000000005", "0223456789", "۰۱۰۰۱۲۳۴۵۶۷"},
		{"norm00000000000000000006", "12345", "not a phone"},
	}
	for _, r := range rows {
		if _, err := sqldb.Exec(
			`INSERT INTO customers (public_id, name, phone, whatsapp, balance)
			 VALUES (?, 'عميل', ?, ?, 0)`, r.pub, r.phone, r.whatsapp); err != nil {
			t.Fatal(err)
		}
	}
	// Roll back to the pre-079 schema so reopening is a real upgrade.
	for _, q := range []string{
		`DROP INDEX idx_customers_phone_norm`,
		`DROP INDEX idx_customers_whatsapp_norm`,
		`ALTER TABLE customers DROP COLUMN phone_norm`,
		`ALTER TABLE customers DROP COLUMN whatsapp_norm`,
		`DELETE FROM schema_migrations WHERE version LIKE '079%'`,
	} {
		if _, err := sqldb.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := sqldb.Close(); err != nil {
		t.Fatal(err)
	}
	sqldb, err = db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()
	want := map[string][2]string{
		"norm00000000000000000001": {"01001234567", ""},
		"norm00000000000000000002": {"01001234567", ""},
		"norm00000000000000000003": {"01001234567", ""},
		"norm00000000000000000004": {"01001234567", ""},
		"norm00000000000000000005": {"", "01001234567"},
		"norm00000000000000000006": {"", ""},
	}
	for pub, w := range want {
		var pn, wn string
		if err := sqldb.QueryRow(
			`SELECT phone_norm, whatsapp_norm FROM customers WHERE public_id = ?`, pub).Scan(&pn, &wn); err != nil {
			t.Fatal(err)
		}
		if pn != w[0] || wn != w[1] {
			t.Fatalf("%s norm = %q/%q, want %q/%q", pub, pn, wn, w[0], w[1])
		}
	}
}
