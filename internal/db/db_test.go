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
