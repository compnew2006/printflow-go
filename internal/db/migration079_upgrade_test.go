package db_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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

// dumpRows079 returns every row of query as a comparable string, so a
// whole table can be snapshotted before an upgrade and compared
// after it, column for column.
func dumpRows079(t *testing.T, sqldb *sql.DB, query string) []string {
	t.Helper()
	rows, err := sqldb.Query(query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%#v", vals))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestMigration079UpgradeOnCopyOfPopulatedDB (Instinct v0.6.1 queue):
// the upgrade a real shop runs — a populated pre-079 tenant database
// (customers with balances and every phone shape, a second branch, a
// wallet with movements, invoices with lines, a payment) is copied
// byte-for-byte to a second file and THAT copy is opened, so 079 runs
// against existing data. The copy must gain exactly the
// NormalizeEgyptianMobile backfill plus the norm indexes and the
// schema_migrations row, with every pre-existing record preserved
// unchanged; the original file must stay pre-079, byte-identical.
func TestMigration079UpgradeOnCopyOfPopulatedDB(t *testing.T) {
	dir := t.TempDir()
	origPath := filepath.Join(dir, "tenant.db")
	copyPath := filepath.Join(dir, "tenant-copy.db")

	sqldb, err := db.Open(origPath)
	if err != nil {
		t.Fatal(err)
	}

	// Customers: every stored shape the backfill must handle, with
	// non-zero balances (debt and credit) and credit limits.
	type customer struct {
		pub, name, phone, whatsapp string
		balance, creditLimit       int64
		wantPhoneNorm              string
		wantWhatsappNorm           string
	}
	customers := []customer{
		// Spaced local mobile; dashed +20 whatsapp.
		{"copy00000000000000000001", "عميل مسافات", "0100 123 4567", "+20 111-222-3333", 123456, 500000, "01001234567", "01112223333"},
		// Arabic-Indic phone; Arabic-Indic whatsapp; credit balance.
		{"copy00000000000000000002", "عميل عربي", "٠١٢٣٤٥٦٧٨٩٠", "٠١٥٩٨٧٦٥٤٣٢", -5000, 0, "01234567890", "01598765432"},
		// Mixed Latin/Arabic-Indic digits with parentheses and dash;
		// Eastern Arabic (Persian) whatsapp digits.
		{"copy00000000000000000003", "عميل مختلط", "(0100) 987-٦٥٤٣", "۰۱۱۱۲۳۴۵۶۷۸", 999, 10000, "01009876543", "01112345678"},
		// +20 phone; 0020 whatsapp.
		{"copy00000000000000000004", "عميل دولي", "+20 155 123 4567", "0020 122 345 6789", 77700, 0, "01551234567", "01223456789"},
		// 0020 phone with dashes; landline whatsapp stays empty.
		{"copy00000000000000000005", "عميل أرضي واتساب", "0020100-555-1234", "02 2345 6789", 4200, 0, "01005551234", ""},
		// Landline phone and junk whatsapp both stay empty.
		{"copy00000000000000000006", "عميل أرضي", "0223456789", "not a phone", -1, 0, "", ""},
		// 013 is not an Egyptian mobile prefix; short whatsapp.
		{"copy00000000000000000007", "عميل غير صالح", "01312345678", "010123", 42, 0, "", ""},
		// No numbers at all, large balance.
		{"copy00000000000000000008", "عميل بلا أرقام", "", "", 1000000, 2000000, "", ""},
		// Parenthesised local phone; +20 with Arabic-Indic digits.
		{"copy00000000000000000009", "عميل أقواس", "(011) 5555-1234", "+٢٠١٠٠١١١٢٢٢٣", 31337, 0, "01155551234", "01001112223"},
	}
	customerIDs := map[string]int64{}
	for _, c := range customers {
		res, err := sqldb.Exec(
			`INSERT INTO customers (public_id, name, phone, whatsapp, balance, credit_limit, notes)
			 VALUES (?, ?, ?, ?, ?, ?, 'ملحوظة قبل الترقية')`,
			c.pub, c.name, c.phone, c.whatsapp, c.balance, c.creditLimit)
		if err != nil {
			t.Fatal(err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		customerIDs[c.pub] = id
	}

	// Related records: second branch, wallet + movements in it, an
	// finalised invoice with two lines and a payment into the wallet,
	// and a draft invoice with one line in the main branch.
	exec := func(query string, args ...any) int64 {
		t.Helper()
		res, err := sqldb.Exec(query, args...)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	branch2 := exec(`INSERT INTO branches (public_id, name, address, phone)
		VALUES ('copybranch00000000000002', 'فرع ثانٍ', 'عنوان الفرع', '0223456789')`)
	walletID := exec(`INSERT INTO wallets (public_id, name, kind, opening_balance, branch_id)
		VALUES ('copywallet00000000000001', 'خزنة الفرع الثاني', 'cash', 500000, ?)`, branch2)
	exec(`INSERT INTO movements (wallet_id, kind, amount, label, branch_id)
		VALUES (?, 'in', 25000, 'إيداع قبل الترقية', ?)`, walletID, branch2)
	exec(`INSERT INTO movements (wallet_id, kind, amount, label, branch_id)
		VALUES (?, 'out', 3000, 'مصروف قبل الترقية', ?)`, walletID, branch2)
	invoice1 := exec(`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
		VALUES ('copyinvoice0000000000001', '079-1', ?, 'finalised', 7, ?)`,
		customerIDs["copy00000000000000000001"], branch2)
	exec(`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		VALUES (?, 'كروت', 100, 150, 15000, ?)`, invoice1, branch2)
	exec(`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		VALUES (?, 'بانر', 2, 40000, 80000, ?)`, invoice1, branch2)
	exec(`INSERT INTO payments (public_id, invoice_id, branch_id, amount, method, wallet_id, created_by)
		VALUES ('copypayment0000000000001', ?, ?, 20000, 'cash', ?, 7)`, invoice1, branch2, walletID)
	invoice2 := exec(`INSERT INTO invoices (public_id, customer_id, status, created_by, branch_id)
		VALUES ('copyinvoice0000000000002', ?, 'draft', 7, 1)`,
		customerIDs["copy00000000000000000002"])
	exec(`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		VALUES (?, 'فلاير', 500, 80, 40000, 1)`, invoice2)

	// Snapshot every pre-existing record (norm columns excluded —
	// they are what the upgrade adds) plus the full migration list,
	// which the upgraded copy must reproduce exactly.
	snapshotQueries := map[string]string{
		"customers": `SELECT id, public_id, name, phone, whatsapp, balance,
			credit_limit, price_level, notes, created_at
			FROM customers ORDER BY id`,
		"branches":      `SELECT * FROM branches ORDER BY id`,
		"wallets":       `SELECT * FROM wallets ORDER BY id`,
		"movements":     `SELECT * FROM movements ORDER BY id`,
		"invoices":      `SELECT * FROM invoices ORDER BY id`,
		"invoice_lines": `SELECT * FROM invoice_lines ORDER BY id`,
		"payments":      `SELECT * FROM payments ORDER BY id`,
		"migrations":    `SELECT version FROM schema_migrations ORDER BY version`,
	}
	snapshot := map[string][]string{}
	for name, q := range snapshotQueries {
		snapshot[name] = dumpRows079(t, sqldb, q)
	}
	wantCounts := map[string]int{
		"customers": 9, "branches": 2, "wallets": 1, "movements": 2,
		"invoices": 2, "invoice_lines": 3, "payments": 1,
	}
	for table, want := range wantCounts {
		if got := len(snapshot[table]); got != want {
			t.Fatalf("pre-upgrade %s count = %d, want %d", table, got, want)
		}
	}

	// Roll back to the pre-079 schema, checkpoint so the file on
	// disk is the whole database, and close.
	for _, q := range []string{
		`DROP INDEX idx_customers_phone_norm`,
		`DROP INDEX idx_customers_whatsapp_norm`,
		`ALTER TABLE customers DROP COLUMN phone_norm`,
		`ALTER TABLE customers DROP COLUMN whatsapp_norm`,
		`DELETE FROM schema_migrations WHERE version = '079_customer_phone_norm'`,
		`PRAGMA wal_checkpoint(TRUNCATE)`,
	} {
		if _, err := sqldb.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := sqldb.Close(); err != nil {
		t.Fatal(err)
	}

	// Byte-for-byte copy; the upgrade runs on the copy only.
	origBytes, err := os.ReadFile(origPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copyPath, origBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	copyBytes, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(origBytes, copyBytes) {
		t.Fatal("copy is not byte-identical to the original before upgrade")
	}
	origHash := sha256.Sum256(origBytes)

	upgraded, err := db.Open(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()

	// Backfill: exactly NormalizeEgyptianMobile's result per row,
	// and the stored phone/whatsapp/balance are untouched.
	for _, c := range customers {
		var phone, whatsapp, phoneNorm, whatsappNorm string
		var balance, creditLimit int64
		if err := upgraded.QueryRow(
			`SELECT phone, whatsapp, phone_norm, whatsapp_norm, balance, credit_limit
			 FROM customers WHERE public_id = ?`, c.pub).
			Scan(&phone, &whatsapp, &phoneNorm, &whatsappNorm, &balance, &creditLimit); err != nil {
			t.Fatal(err)
		}
		if phone != c.phone || whatsapp != c.whatsapp {
			t.Fatalf("%s stored numbers changed: %q/%q, want %q/%q",
				c.pub, phone, whatsapp, c.phone, c.whatsapp)
		}
		if phoneNorm != c.wantPhoneNorm || whatsappNorm != c.wantWhatsappNorm {
			t.Fatalf("%s norm = %q/%q, want %q/%q (phone %q, whatsapp %q)",
				c.pub, phoneNorm, whatsappNorm, c.wantPhoneNorm, c.wantWhatsappNorm,
				c.phone, c.whatsapp)
		}
		if balance != c.balance || creditLimit != c.creditLimit {
			t.Fatalf("%s balance/credit = %d/%d, want %d/%d",
				c.pub, balance, creditLimit, c.balance, c.creditLimit)
		}
	}

	// Every pre-existing record preserved unchanged, counts and
	// balances included; schema_migrations back to the full set.
	for name, q := range snapshotQueries {
		got := dumpRows079(t, upgraded, q)
		if !reflect.DeepEqual(got, snapshot[name]) {
			t.Fatalf("%s changed across the 079 upgrade on the copy:\nbefore: %q\nafter:  %q",
				name, snapshot[name], got)
		}
	}
	var balanceSum int64
	if err := upgraded.QueryRow(`SELECT COALESCE(SUM(balance), 0) FROM customers`).Scan(&balanceSum); err != nil {
		t.Fatal(err)
	}
	var wantBalanceSum int64
	for _, c := range customers {
		wantBalanceSum += c.balance
	}
	if balanceSum != wantBalanceSum {
		t.Fatalf("customer balance sum = %d, want %d", balanceSum, wantBalanceSum)
	}

	// 079 recorded exactly once; both norm indexes exist on
	// customers over the right columns.
	var recorded int
	if err := upgraded.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE version = '079_customer_phone_norm'`,
	).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 1 {
		t.Fatalf("schema_migrations 079 rows = %d, want 1", recorded)
	}
	for index, column := range map[string]string{
		"idx_customers_phone_norm":    "phone_norm",
		"idx_customers_whatsapp_norm": "whatsapp_norm",
	} {
		var tbl, sqlText string
		if err := upgraded.QueryRow(
			`SELECT tbl_name, sql FROM sqlite_master WHERE type = 'index' AND name = ?`,
			index).Scan(&tbl, &sqlText); err != nil {
			t.Fatalf("index %s: %v", index, err)
		}
		if tbl != "customers" || !bytes.Contains([]byte(sqlText), []byte(column)) {
			t.Fatalf("index %s = on %s (%s), want customers(%s)", index, tbl, sqlText, column)
		}
	}
	var integrity string
	if err := upgraded.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatal(err)
	}
	if integrity != "ok" {
		t.Fatalf("integrity_check on upgraded copy = %q, want ok", integrity)
	}
	if fk := dumpRows079(t, upgraded, `PRAGMA foreign_key_check`); len(fk) != 0 {
		t.Fatalf("foreign_key_check on upgraded copy = %q, want no violations", fk)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}

	// The original was never touched by upgrading the copy: same
	// bytes, and opened without migrations it is still pre-079 —
	// no norm columns, no norm indexes, no 079 migration row, but
	// all the populated data still there.
	afterBytes, err := os.ReadFile(origPath)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(afterBytes) != origHash {
		t.Fatal("original file bytes changed while upgrading the copy")
	}
	orig, err := db.OpenExisting(origPath)
	if err != nil {
		t.Fatal(err)
	}
	defer orig.Close()
	cols := dumpRows079(t, orig, `SELECT name FROM pragma_table_info('customers')`)
	for _, col := range cols {
		if bytes.Contains([]byte(col), []byte("phone_norm")) ||
			bytes.Contains([]byte(col), []byte("whatsapp_norm")) {
			t.Fatalf("original customers has norm column %s; want pre-079 schema", col)
		}
	}
	var origNormIndexes, orig079, origCustomers int
	if err := orig.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index'
		 AND name IN ('idx_customers_phone_norm', 'idx_customers_whatsapp_norm')`,
	).Scan(&origNormIndexes); err != nil {
		t.Fatal(err)
	}
	if err := orig.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE version LIKE '079%'`,
	).Scan(&orig079); err != nil {
		t.Fatal(err)
	}
	if err := orig.QueryRow(`SELECT COUNT(*) FROM customers`).Scan(&origCustomers); err != nil {
		t.Fatal(err)
	}
	if origNormIndexes != 0 || orig079 != 0 || origCustomers != len(customers) {
		t.Fatalf("original after copy upgrade: norm indexes %d, 079 rows %d, customers %d; want 0, 0, %d",
			origNormIndexes, orig079, origCustomers, len(customers))
	}
}
