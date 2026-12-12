package store_test

import (
	"context"
	"database/sql"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// Activity-log atomicity (fix Log→LogTx): every audited create writes
// its activity_log row in the SAME transaction as the business row.
// Failure injection: a trigger aborts every activity_log insert; the
// create must then fail AND leave no business row behind (previously
// handlers logged after the commit via logActivityAfter, so the row
// survived unaudited). The success path pins the exact log fields the
// handlers used to write after the fact.

func failActivityLog(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`CREATE TRIGGER fail_activity_log
		BEFORE INSERT ON activity_log
		BEGIN SELECT RAISE(ABORT, 'injected activity log failure'); END`); err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// atomicityStore has generous limits so limit checks never mask the
// log-failure path.
func atomicityStore(db *sql.DB) *store.Store {
	return store.NewStore(db, limits.Limits{
		MaxBranches: 3, MaxCustomers: 500, MaxEmployees: 100,
	})
}

func TestAddCustomerRollsBackWhenActivityLogFails(t *testing.T) {
	db := openTenantDB(t)
	failActivityLog(t, db)
	st := atomicityStore(db)
	_, err := st.AddCustomer(context.Background(), store.Customer{
		Name: "عميل", Phone: "0100", ActorID: 7, ActorBranchID: 1,
	})
	if err == nil {
		t.Fatal("AddCustomer succeeded despite activity log failure")
	}
	if n := countRows(t, db, "customers"); n != 0 {
		t.Fatalf("customers = %d, want 0 (create must roll back with its log row)", n)
	}
}

func TestAddExpenseRollsBackWhenActivityLogFails(t *testing.T) {
	db := openTenantDB(t)
	if _, err := db.Exec(`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
		VALUES (1, 'wal000000000000000000001', 'خزينة', 'cash', 100000, 1)`); err != nil {
		t.Fatalf("seed wallet: %v", err)
	}
	failActivityLog(t, db)
	st := atomicityStore(db)
	_, err := st.AddExpense(context.Background(), store.Expense{
		Label: "ورق", Amount: 500, WalletID: 1, CreatedBy: 7, ActorBranchID: 1,
	})
	if err == nil {
		t.Fatal("AddExpense succeeded despite activity log failure")
	}
	if n := countRows(t, db, "expenses"); n != 0 {
		t.Fatalf("expenses = %d, want 0 (create must roll back with its log row)", n)
	}
	if n := countRows(t, db, "movements"); n != 0 {
		t.Fatalf("movements = %d, want 0 (wallet movement must roll back too)", n)
	}
}

// TestAuditedCreatesRollBackWhenActivityLogFails covers the remaining
// creates that used to log after commit: asset, employee, quotation,
// wallet, treasury movement, counter reading.
func TestAuditedCreatesRollBackWhenActivityLogFails(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		table string
		seed  string
		run   func(st *store.Store) error
	}{
		{"asset", "fixed_assets", "", func(st *store.Store) error {
			_, err := st.AddAsset(ctx, store.FixedAsset{Name: "ماكينة", Value: 100, BranchID: 1, ActorID: 7})
			return err
		}},
		{"employee", "employees", "", func(st *store.Store) error {
			_, err := st.AddEmployee(ctx, store.Employee{Name: "موظف", Salary: 100, BranchID: 1, ActorID: 7})
			return err
		}},
		{"quotation", "quotations", "", func(st *store.Store) error {
			_, err := st.AddQuotation(ctx, store.Quotation{
				CustomerName: "عميل", Total: 100, ValidUntil: "2027-01-01", BranchID: 1, CreatedBy: 7,
			})
			return err
		}},
		{"wallet", "wallets", "", func(st *store.Store) error {
			_, err := st.AddWallet(ctx, store.Wallet{Name: "خزينة", Kind: "cash", BranchID: 1, ActorID: 7})
			return err
		}},
		{"movement", "movements",
			`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
			 VALUES (1, 'wal000000000000000000001', 'خزينة', 'cash', 100000, 1)`,
			func(st *store.Store) error {
				_, err := st.AddMovement(ctx, 1, store.Movement{
					Kind: store.MovementIn, Amount: 500, Label: "إيداع", CreatedBy: 7,
				})
				return err
			}},
		// machine 1 is seeded by migration 016.
		{"counter", "machine_counters", "",
			func(st *store.Store) error {
				_, err := st.RecordCounter(ctx, 1, 100, 0, 7, 1)
				return err
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openTenantDB(t)
			if tc.seed != "" {
				if _, err := db.Exec(tc.seed); err != nil {
					t.Fatalf("seed: %v", err)
				}
			}
			failActivityLog(t, db)
			if err := tc.run(atomicityStore(db)); err == nil {
				t.Fatalf("%s create succeeded despite activity log failure", tc.name)
			}
			if n := countRows(t, db, tc.table); n != 0 {
				t.Fatalf("%s rows = %d, want 0 (create must roll back with its log row)", tc.table, n)
			}
		})
	}
}

// TestAuditedCreatesWriteLogInTransaction pins the success path: each
// create writes exactly one activity row with the same user/action/
// entity/branch the handler's old logActivityAfter call wrote.
func TestAuditedCreatesWriteLogInTransaction(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	st := atomicityStore(db)
	// machine 1 is seeded by migration 016.
	cust, err := st.AddCustomer(ctx, store.Customer{Name: "عميل", ActorID: 7, ActorBranchID: 1})
	if err != nil {
		t.Fatalf("AddCustomer: %v", err)
	}
	asset, err := st.AddAsset(ctx, store.FixedAsset{Name: "أصل", Value: 1, BranchID: 1, ActorID: 7})
	if err != nil {
		t.Fatalf("AddAsset: %v", err)
	}
	emp, err := st.AddEmployee(ctx, store.Employee{Name: "موظف", Salary: 1, BranchID: 1, ActorID: 7})
	if err != nil {
		t.Fatalf("AddEmployee: %v", err)
	}
	quote, err := st.AddQuotation(ctx, store.Quotation{
		CustomerName: "عميل", Total: 1, ValidUntil: "2027-01-01", BranchID: 1, CreatedBy: 7,
	})
	if err != nil {
		t.Fatalf("AddQuotation: %v", err)
	}
	wallet, err := st.AddWallet(ctx, store.Wallet{
		Name: "خزينة", Kind: "cash", OpeningBalance: 100000, BranchID: 1, ActorID: 7,
	})
	if err != nil {
		t.Fatalf("AddWallet: %v", err)
	}
	expense, err := st.AddExpense(ctx, store.Expense{
		Label: "ورق", Amount: 5, WalletID: wallet.ID, CreatedBy: 7, ActorBranchID: 1,
	})
	if err != nil {
		t.Fatalf("AddExpense: %v", err)
	}
	if _, err := st.AddMovement(ctx, wallet.ID, store.Movement{
		Kind: store.MovementIn, Amount: 5, Label: "إيداع", CreatedBy: 7,
	}); err != nil {
		t.Fatalf("AddMovement: %v", err)
	}
	reading, err := st.RecordCounter(ctx, 1, 100, 0, 7, 1)
	if err != nil {
		t.Fatalf("RecordCounter: %v", err)
	}

	want := []struct{ action, entity, publicID string }{
		{"customer.create", "customer", cust.PublicID},
		{"asset.create", "asset", asset.PublicID},
		{"employee.create", "employee", emp.PublicID},
		{"quotation.create", "quotation", quote.PublicID},
		{"wallet.create", "wallet", wallet.PublicID},
		{"expense.create", "expense", expense.PublicID},
		{"treasury.movement.create", "wallet", wallet.PublicID},
		{"counter.record", "counter", reading.PublicID},
	}
	for _, w := range want {
		var userID, branchID int64
		err := db.QueryRow(`SELECT user_id, branch_id FROM activity_log
			WHERE action = ? AND entity = ? AND entity_public_id = ?`,
			w.action, w.entity, w.publicID).Scan(&userID, &branchID)
		if err != nil {
			t.Fatalf("activity row %s/%s/%s: %v", w.action, w.entity, w.publicID, err)
		}
		if userID != 7 || branchID != 1 {
			t.Fatalf("%s log user/branch = %d/%d, want 7/1", w.action, userID, branchID)
		}
	}
	if n := countRows(t, db, "activity_log"); n != len(want) {
		t.Fatalf("activity_log rows = %d, want exactly %d (one per create)", n, len(want))
	}
}
