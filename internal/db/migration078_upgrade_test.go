package db_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"printflow-go/internal/db"
)

// TestMigration078UpgradeMultiBranch (Instinct v0.6.0): a tenant
// created before migration 078, with several branches and unlinked
// cash methods, gets each cash method linked to the earliest wallet
// of ITS OWN branch on upgrade. A branch with no wallet stays
// unlinked (EnsurePOSDefaults creates+links on first POS use) and
// card methods are untouched.
func TestMigration078UpgradeMultiBranch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tenant.db")
	sqldb, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) sql.Result {
		t.Helper()
		res, err := sqldb.Exec(q, args...)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return res
	}
	// Roll the tenant back to its pre-078 state: 078 is a pure
	// UPDATE (no schema change), so un-recording it and recreating
	// the pre-078 data reproduces the upgrade exactly.
	exec(`DELETE FROM schema_migrations WHERE version LIKE '078%'`)
	// Branch 1 (seeded) + two more.
	exec(`INSERT INTO branches (public_id, name) VALUES ('branch2pubid000000000001', 'فرع تاني')`)
	exec(`INSERT INTO branches (public_id, name) VALUES ('branch3pubid000000000001', 'فرع تالت')`)
	var b2, b3 int64
	if err := sqldb.QueryRow(`SELECT id FROM branches WHERE name = 'فرع تاني'`).Scan(&b2); err != nil {
		t.Fatal(err)
	}
	if err := sqldb.QueryRow(`SELECT id FROM branches WHERE name = 'فرع تالت'`).Scan(&b3); err != nil {
		t.Fatal(err)
	}
	// Wallets: branch 1 gets two (earliest must win), branch 2 one,
	// branch 3 none.
	w1a := mustID(t, exec(`INSERT INTO wallets (public_id, name, kind, branch_id) VALUES ('wallet1apubid00000000001', 'خزنة أ', 'cash', 1)`))
	exec(`INSERT INTO wallets (public_id, name, kind, branch_id) VALUES ('wallet1bpubid00000000001', 'خزنة ب', 'cash', 1)`)
	w2 := mustID(t, exec(`INSERT INTO wallets (public_id, name, kind, branch_id) VALUES ('wallet2pubid000000000001', 'خزنة فرع تاني', 'cash', ?)`, b2))
	// Unlinked cash in every branch + unlinked card in branch 1.
	exec(`UPDATE pos_payment_methods SET wallet_id = NULL WHERE kind = 'cash'`)
	exec(`INSERT INTO pos_payment_methods (public_id, name, kind, fee_bps, wallet_id, branch_id)
	      VALUES ('cashb2pubid0000000000001', 'كاش', 'cash', 0, NULL, ?)`, b2)
	exec(`INSERT INTO pos_payment_methods (public_id, name, kind, fee_bps, wallet_id, branch_id)
	      VALUES ('cashb3pubid0000000000001', 'كاش', 'cash', 0, NULL, ?)`, b3)
	exec(`INSERT INTO pos_payment_methods (public_id, name, kind, fee_bps, wallet_id, branch_id)
	      VALUES ('cardb1pubid0000000000001', 'فيزا', 'card', 0, NULL, 1)`)
	if err := sqldb.Close(); err != nil {
		t.Fatal(err)
	}

	// Upgrade: reopening applies 078.
	sqldb, err = db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer sqldb.Close()
	walletOf := func(kind string, branchID int64) sql.NullInt64 {
		t.Helper()
		var w sql.NullInt64
		if err := sqldb.QueryRow(
			`SELECT wallet_id FROM pos_payment_methods WHERE kind = ? AND branch_id = ?`,
			kind, branchID).Scan(&w); err != nil {
			t.Fatalf("%s branch %d: %v", kind, branchID, err)
		}
		return w
	}
	if w := walletOf("cash", 1); !w.Valid || w.Int64 != w1a {
		t.Fatalf("branch1 cash wallet = %v, want earliest branch wallet %d", w, w1a)
	}
	if w := walletOf("cash", b2); !w.Valid || w.Int64 != w2 {
		t.Fatalf("branch2 cash wallet = %v, want its own branch wallet %d", w, w2)
	}
	if w := walletOf("cash", b3); w.Valid {
		t.Fatalf("branch3 cash wallet = %v, want NULL (no wallet in branch)", w)
	}
	if w := walletOf("card", 1); w.Valid {
		t.Fatalf("card wallet = %v, want NULL (078 links cash only)", w)
	}
}

func mustID(t *testing.T, res sql.Result) int64 {
	t.Helper()
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}
