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
