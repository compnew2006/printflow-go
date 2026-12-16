package db_test

import (
	"fmt"
	"path/filepath"
	"testing"

	"printflow-go/internal/db"
	"printflow-go/internal/store"
)

// TestMigration080PhoneNormGoExact (Instinct #243/#244 caveats):
// migration 079's SQL backfill stripped '+' anywhere, so a stored
// '0100+1234567' got a phone_norm even though NormalizeEgyptianMobile
// (the source of truth for maintained writes) rejects a '+' after
// the first digit; it also missed numbers padded with tab/NBSP
// whitespace, which Go's TrimSpace accepts. Migration 080 recomputes
// phone_norm/whatsapp_norm with Go-exact rules. This test populates a
// pre-080 database (079 applied, norm columns holding stale 079-era
// values) with every divergent and boundary shape, upgrades, and
// asserts the norms equal hardcoded NormalizeEgyptianMobile results.
func TestMigration080PhoneNormGoExact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tenant.db")
	sqldb, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	rows := []struct {
		phone, whatsapp         string
		wantPhone, wantWhatsapp string
	}{
		// '+' after digits: Go rejects, 079 normalised. Trailing '+' too.
		{"0100+1234567", "01001234567+", "", ""},
		// Leading '+': +20 form, and Go-exact multiple '+' before any
		// digit (digits.Len() == 0 still holds for the second '+').
		{"+20 100-123-4567", "++201112223333", "01001234567", "01112223333"},
		// Separators before the '+': still before the first digit.
		{"(+20) 100 123 4567", "- +20 111 222 3333", "01001234567", "01112223333"},
		// Edge whitespace Go's TrimSpace removes (tab/newline, NBSP,
		// ideographic space): 079 left these unnormalised.
		{"\t01001234567\n", "\u00a001112223333\u3000", "01001234567", "01112223333"},
		// Internal tab / NBSP are not separators: rejected.
		{"0100\t1234567", "0100\u00a01234567", "", ""},
		// Arabic-Indic with leading '+', Eastern Arabic digits.
		{"+٢٠١٠٠١٢٣٤٥٦٧", "۰۱۰۰۱۲۳۴۵۶۷", "01001234567", "01001234567"},
		// Mixed Latin/Arabic-Indic digits with parentheses and dash.
		{"(0100) 987-٦٥٤٣", "(((0111)))---222---3333", "01009876543", "01112223333"},
		// 0020 prefix, and '+' before 0020 (digits still start 0020).
		{"00201001234567", "+00201112223333", "01001234567", "01112223333"},
		// '+' after the 0020 digits: rejected.
		{"0020+1001234567", "0+201001234567", "", ""},
		// Bare 20 prefix needs exactly 12 digits.
		{"201001234567", "20100123456", "01001234567", ""},
		// 13 digits starting 20, and 0020 with too many digits.
		{"2001001234567", "002010012345678", "", ""},
		// Junk separators Go does not allow.
		{"0100.1234567", "0100/1234567", "", ""},
		{"0100abc4567", "0100 123 456a", "", ""},
		// Other digit scripts (Devanagari, fullwidth) are not converted.
		{"०१००१२३४५६७", "０１００１２３４５６７", "", ""},
		// Prefix and length validation: 013, short, long, landline.
		{"01312345678", "0101234567", "", ""},
		{"010123456789", "0223456789", "", ""},
		// International but not an Egyptian mobile.
		{"+20 131 234 5678", "+44 20 7946 0958", "", ""},
		// Separators everywhere, including the edges.
		{" - ( 0100 ) - 123 - 4567 - ", "(011) 5555-1234", "01001234567", "01155551234"},
		// Empty and punctuation-only.
		{"", " -()+ ", "", ""},
		// Embedded NUL: Go rejects it, but SQLite's GLOB/length stop
		// at the NUL, so without an explicit instr(..., char(0))
		// rejection the valid prefix before it would be normalised.
		{"01001234567\x00junk", "+201001234567\x00", "", ""},
		// Plain valid numbers stay valid.
		{"01001234567", "01598765432", "01001234567", "01598765432"},
	}
	for i, r := range rows {
		// The hardcoded wants must themselves be exactly what Go
		// produces, so the table cannot drift from the source of truth.
		for _, tc := range []struct{ raw, want string }{
			{r.phone, r.wantPhone}, {r.whatsapp, r.wantWhatsapp},
		} {
			got, ok := store.NormalizeEgyptianMobile(tc.raw)
			if !ok {
				got = ""
			}
			if got != tc.want {
				t.Fatalf("row %d: NormalizeEgyptianMobile(%q) = %q, hardcoded want %q",
					i, tc.raw, got, tc.want)
			}
		}
		// Stale 079-era norms: a sentinel no correct recompute can
		// leave behind, proving 080 rewrites every row.
		if _, err := sqldb.Exec(
			`INSERT INTO customers (public_id, name, phone, whatsapp, phone_norm, whatsapp_norm, balance)
			 VALUES (?, 'عميل', ?, ?, 'stale079', 'stale079', 0)`,
			fmt.Sprintf("norm080%017d", i), r.phone, r.whatsapp); err != nil {
			t.Fatal(err)
		}
	}

	// Roll back to pre-080 (079 stays applied, as on a real shop that
	// already upgraded) so reopening runs only 080.
	if _, err := sqldb.Exec(
		`DELETE FROM schema_migrations WHERE version = '080_customer_phone_norm_go_exact'`,
	); err != nil {
		t.Fatal(err)
	}
	if err := sqldb.Close(); err != nil {
		t.Fatal(err)
	}

	sqldb, err = db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()

	for i, r := range rows {
		var phone, whatsapp, phoneNorm, whatsappNorm string
		if err := sqldb.QueryRow(
			`SELECT phone, whatsapp, phone_norm, whatsapp_norm FROM customers WHERE public_id = ?`,
			fmt.Sprintf("norm080%017d", i)).
			Scan(&phone, &whatsapp, &phoneNorm, &whatsappNorm); err != nil {
			t.Fatal(err)
		}
		if phone != r.phone || whatsapp != r.whatsapp {
			t.Fatalf("row %d stored numbers changed: %q/%q, want %q/%q",
				i, phone, whatsapp, r.phone, r.whatsapp)
		}
		if phoneNorm != r.wantPhone || whatsappNorm != r.wantWhatsapp {
			t.Fatalf("row %d norm = %q/%q, want %q/%q (phone %q, whatsapp %q)",
				i, phoneNorm, whatsappNorm, r.wantPhone, r.wantWhatsapp,
				r.phone, r.whatsapp)
		}
	}

	var recorded int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE version = '080_customer_phone_norm_go_exact'`,
	).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 1 {
		t.Fatalf("schema_migrations 080 rows = %d, want 1", recorded)
	}
	var integrity string
	if err := sqldb.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatal(err)
	}
	if integrity != "ok" {
		t.Fatalf("integrity_check after 080 = %q, want ok", integrity)
	}
}

// NULL phone/whatsapp (Instinct #249): current schema is NOT NULL,
// but a legacy/imported DB may carry NULLs. Migration 080 must
// recompute norms to ” (coalesce) without failing or touching the
// stored NULLs. The fixture recreates customers with nullable
// phone/whatsapp to reproduce that legacy shape pre-080.
func TestMigration080NullPhone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tenant.db")
	sqldb, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`PRAGMA foreign_keys = OFF`,
		`PRAGMA legacy_alter_table = ON`,
		`ALTER TABLE customers RENAME TO customers_real`,
		`CREATE TABLE customers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			public_id TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL,
			phone TEXT,
			whatsapp TEXT,
			phone_norm TEXT NOT NULL DEFAULT '',
			whatsapp_norm TEXT NOT NULL DEFAULT '',
			balance INTEGER NOT NULL DEFAULT 0
		)`,
		`INSERT INTO customers (public_id, name, phone, whatsapp, phone_norm, whatsapp_norm, balance)
		 VALUES ('nullphone000000000000001', 'عميل', NULL, NULL, 'stale079', 'stale079', 0)`,
		`INSERT INTO customers (public_id, name, phone, whatsapp, phone_norm, whatsapp_norm, balance)
		 VALUES ('nullphone000000000000002', 'عميل', NULL, '01001234567', 'stale079', 'stale079', 0)`,
		`DELETE FROM schema_migrations WHERE version = '080_customer_phone_norm_go_exact'`,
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
		t.Fatalf("upgrade with NULL phone failed: %v", err)
	}
	defer sqldb.Close()
	for pub, wantWhatsappNorm := range map[string]string{
		"nullphone000000000000001": "",
		"nullphone000000000000002": "01001234567",
	} {
		var whatsappNorm, phoneNorm string
		var phoneIsNull int
		if err := sqldb.QueryRow(
			`SELECT phone IS NULL, phone_norm, whatsapp_norm FROM customers WHERE public_id = ?`, pub,
		).Scan(&phoneIsNull, &phoneNorm, &whatsappNorm); err != nil {
			t.Fatal(err)
		}
		if phoneIsNull != 1 || phoneNorm != "" || whatsappNorm != wantWhatsappNorm {
			t.Fatalf("%s: phoneIsNull=%d phoneNorm=%q whatsappNorm=%q, want 1/\"\"/%q",
				pub, phoneIsNull, phoneNorm, whatsappNorm, wantWhatsappNorm)
		}
	}
}
