package db_test

import (
	"testing"

	"printflow-go/internal/db"
)

func TestOpenAppliesPragmas(t *testing.T) {
	sqldb, err := db.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()
	var mode string
	if err := sqldb.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode=%q, want wal", mode)
	}
}

func TestOpenCreatesAuthTables(t *testing.T) {
	sqldb, err := db.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()
	for table, wantCols := range map[string][]string{
		"users":    {"id", "public_id", "login", "password_hash", "name", "role", "active", "created_at", "must_change", "branch_id"},
		"sessions": {"id", "user_id", "token_hash", "expires_at", "created_at", "csrf_token", "tenant_slug"},
	} {
		rows, err := sqldb.Query("SELECT name FROM pragma_table_info(?)", table)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			got = append(got, name)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(got) != len(wantCols) {
			t.Fatalf("%s columns = %v, want %v", table, got, wantCols)
		}
		for i, col := range wantCols {
			if got[i] != col {
				t.Fatalf("%s column %d = %q, want %q", table, i, got[i], col)
			}
		}
	}
}

// Migration 027: an existing tenant with no owner gets its earliest
// admin promoted to owner (the tenant creator); a tenant that already
// has an owner is untouched.
func TestMigration027PromotesEarliestAdmin(t *testing.T) {
	path := t.TempDir() + "/t.db"
	sqldb, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a pre-027 tenant: two admins, no owner.
	for _, u := range [][3]string{
		{"0123456789abcdef01234561", "first", "admin"},
		{"0123456789abcdef01234562", "second", "admin"},
	} {
		if _, err := sqldb.Exec(
			"INSERT INTO users (public_id, login, password_hash, name, role) VALUES (?, ?, 'x', ?, ?)",
			u[0], u[1], u[1], u[2]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sqldb.Exec("DELETE FROM schema_migrations WHERE version LIKE '027%'"); err != nil {
		t.Fatal(err)
	}
	sqldb.Close()

	sqldb, err = db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()
	roles := map[string]string{}
	rows, err := sqldb.Query("SELECT login, role FROM users")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var login, role string
		if err := rows.Scan(&login, &role); err != nil {
			t.Fatal(err)
		}
		roles[login] = role
	}
	if roles["first"] != "owner" || roles["second"] != "admin" {
		t.Fatalf("roles = %v, want first=owner second=admin", roles)
	}

	// Owner already present: re-running 027 promotes nobody else.
	if _, err := sqldb.Exec("DELETE FROM schema_migrations WHERE version LIKE '027%'"); err != nil {
		t.Fatal(err)
	}
	sqldb.Close()
	sqldb, err = db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()
	var owners int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM users WHERE role='owner'").Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if owners != 1 {
		t.Fatalf("owners = %d, want 1 (existing owner untouched)", owners)
	}
}

// TestTransactionsBeginImmediate (Task 38): _txlock=immediate makes
// every transaction take the write lock at BEGIN, so check-then-write
// sequences (limits) cannot race a second writer between the check
// and the insert. Proof: a transaction that has only read still
// blocks a writer on another connection (deferred would not, in WAL).
func TestTransactionsBeginImmediate(t *testing.T) {
	path := t.TempDir() + "/t.db"
	a, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	b.SetMaxOpenConns(1)
	if _, err := b.Exec("PRAGMA busy_timeout=200"); err != nil {
		t.Fatal(err)
	}
	tx, err := a.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM users").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Exec("INSERT INTO branches (public_id, name) VALUES ('txlock000000000000000001', 'فرع')"); err == nil {
		t.Fatal("second writer succeeded while first tx open: BEGIN is not IMMEDIATE")
	}
}
