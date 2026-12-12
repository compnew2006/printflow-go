package seed_test

import (
	"context"
	"database/sql"
	"regexp"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/seed"
	"printflow-go/internal/store"
)

// demoDate is the original demo's frozen clock (Thu 10 Dec 2026):
// quotation expiry and order overdue are asserted as of this date so
// the seed is deterministic no matter when the test runs.
const demoDate = "2026-12-10"

func countSum(t *testing.T, db *sql.DB, query string) (int, int64) {
	t.Helper()
	var n int
	var sum int64
	if err := db.QueryRow(query).Scan(&n, &sum); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n, sum
}

// TestSeedTotals is the Task 37 audit-parity gate: every seeded count
// and money total (int64 piasters) matches the audit figures exactly,
// through the real tables and the store's own computed semantics
// (wallet balances opening+movements, quotation open predicate).
func TestSeedTotals(t *testing.T) {
	tdb := openTenant(t)
	if err := seed.SeedDemo(tdb); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}

	// Customers: 15, including the one audit-named row. The stored
	// balance column is the OPENING balance: audit reconciled debt
	// 6,027,000 minus the seeded finalised invoice grands 8,282,100
	// = −2,255,100 (most openings are credit; never clamped). The
	// reconciled audit total itself is pinned by
	// TestSeedCustomerReconciledDebt.
	if n, sum := countSum(t, tdb, "SELECT COUNT(*), COALESCE(SUM(balance),0) FROM customers"); n != 15 || sum != -2255100 {
		t.Errorf("customers = %d rows / opening %d piasters, want 15 / -2255100", n, sum)
	}
	var phone string
	var balance int64
	if err := tdb.QueryRow(
		"SELECT phone, balance FROM customers WHERE name = ?", "كافيه روستري",
	).Scan(&phone, &balance); err != nil {
		t.Fatalf("audit customer كافيه روستري: %v", err)
	}
	// كافيه روستري opening = audit 2,986,420 − seeded grands
	// (171,000 + 91,200) = 2,724,220; reconciled stays 2,986,420.
	if phone != "01276543210" || balance != 2724220 {
		t.Errorf("كافيه روستري phone/opening = %q/%d, want 01276543210/2724220", phone, balance)
	}

	// Suppliers: 4, owed 3,350,000 piasters (33,500 EGP).
	if n, sum := countSum(t, tdb, "SELECT COUNT(*), COALESCE(SUM(balance),0) FROM suppliers"); n != 4 || sum != 3350000 {
		t.Errorf("suppliers = %d rows / %d piasters, want 4 / 3350000", n, sum)
	}

	// Wallets: 5, COMPUTED balance total 20,375,277 piasters
	// (203,752.77 EGP) — opening + in - out, the store's only balance
	// definition. December expenses are paid from wallets, so opening
	// balances alone sum higher; the computed total is the audit one.
	st := store.NewStore(tdb, limits.Limits{MaxBranches: 3})
	wallets, walletTotal, err := st.ListWallets(context.Background(), store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatalf("ListWallets: %v", err)
	}
	if len(wallets) != 5 || int64(walletTotal) != 20375277 {
		t.Errorf("wallets = %d rows / computed %d piasters, want 5 / 20375277", len(wallets), walletTotal)
	}
	for _, w := range wallets {
		if w.Balance < 0 {
			t.Errorf("wallet %q computed balance %d < 0", w.Name, w.Balance)
		}
		if w.BranchID != 1 {
			t.Errorf("wallet %q branch = %d, want default branch 1", w.Name, w.BranchID)
		}
	}

	// Expenses: 11, all spent in December 2026, 3,023,000 piasters
	// (30,230 EGP), each linked to a wallet (a wallet-less expense is
	// invisible in a branch scope) with a matching 'out' movement.
	if n, sum := countSum(t, tdb,
		"SELECT COUNT(*), COALESCE(SUM(amount),0) FROM expenses WHERE strftime('%Y-%m', spent_at) = '2026-12'",
	); n != 11 || sum != 3023000 {
		t.Errorf("December 2026 expenses = %d rows / %d piasters, want 11 / 3023000", n, sum)
	}
	if n, _ := countSum(t, tdb,
		"SELECT COUNT(*), 0 FROM expenses WHERE wallet_id IS NULL",
	); n != 0 {
		t.Errorf("wallet-less expenses = %d, want 0", n)
	}
	if n, sum := countSum(t, tdb,
		"SELECT COUNT(*), COALESCE(SUM(amount),0) FROM movements WHERE kind = 'out'",
	); n != 11 || sum != 3023000 {
		t.Errorf("'out' movements = %d rows / %d piasters, want 11 / 3023000 (one per expense)", n, sum)
	}

	// Quotations: 6 stored, 734,700 piasters total (7,347 EGP). The
	// audit's B7 bug counted 5 expired quotes as open; the seed keeps
	// that shape (5 expired, 1 open as of the demo date) so the fixed
	// open predicate is exercised: open = 1 quote / 185,000 piasters.
	if n, sum := countSum(t, tdb, "SELECT COUNT(*), COALESCE(SUM(total),0) FROM quotations"); n != 6 || sum != 734700 {
		t.Errorf("quotations = %d rows / %d piasters, want 6 / 734700", n, sum)
	}
	openCount, err := st.OpenQuotationCount(context.Background(), store.BranchScope{BranchID: 1}, demoDate)
	if err != nil {
		t.Fatalf("OpenQuotationCount: %v", err)
	}
	openTotal, err := st.OpenQuotationTotal(context.Background(), store.BranchScope{BranchID: 1}, demoDate)
	if err != nil {
		t.Fatalf("OpenQuotationTotal: %v", err)
	}
	if openCount != 1 || int64(openTotal) != 185000 {
		t.Errorf("open quotations as of %s = %d / %d piasters, want 1 / 185000 (5 expired excluded, B7)",
			demoDate, openCount, openTotal)
	}

	// Employees: 4, branch 1, positive salaries.
	if n, _ := countSum(t, tdb, "SELECT COUNT(*), 0 FROM employees WHERE branch_id = 1 AND salary > 0"); n != 4 {
		t.Errorf("employees = %d, want 4 on branch 1 with salary > 0", n)
	}

	// Orders: 16 across all six stages, each linked to a finalised
	// invoice (so the tracking list shows customer + total), 4 overdue
	// as of the demo date, ready flag only on جاهز للتسليم.
	if n, _ := countSum(t, tdb, "SELECT COUNT(*), 0 FROM orders"); n != 16 {
		t.Errorf("orders = %d, want 16", n)
	}
	if n, _ := countSum(t, tdb, "SELECT COUNT(DISTINCT stage_id), 0 FROM orders"); n != 6 {
		t.Errorf("distinct order stages = %d, want all 6", n)
	}
	overdue, err := st.OverdueOrders(context.Background(), store.BranchScope{BranchID: 1}, demoDate)
	if err != nil {
		t.Fatalf("OverdueOrders: %v", err)
	}
	if len(overdue) != 4 {
		t.Errorf("overdue orders as of %s = %d, want 4", demoDate, len(overdue))
	}
	if n, _ := countSum(t, tdb,
		"SELECT COUNT(*), 0 FROM orders WHERE ready_for_delivery != (stage_id = 5)",
	); n != 0 {
		t.Errorf("orders with wrong ready_for_delivery flag = %d, want 0", n)
	}
	if n, _ := countSum(t, tdb,
		`SELECT COUNT(*), 0 FROM orders o JOIN invoices i ON i.id = o.invoice_id
		  WHERE i.status = 'finalised' AND i.customer_id IS NOT NULL`,
	); n != 16 {
		t.Errorf("orders linked to a finalised customer invoice = %d, want 16", n)
	}

	// Activity: exactly 77 rows, exactly one seed.demo marker (the
	// idempotency key), branch 1, no secret-shaped content.
	if n, _ := countSum(t, tdb, "SELECT COUNT(*), 0 FROM activity_log WHERE branch_id = 1"); n != 77 {
		t.Errorf("activity rows = %d, want 77", n)
	}
	if n, _ := countSum(t, tdb, "SELECT COUNT(*), 0 FROM activity_log WHERE action = 'seed.demo'"); n != 1 {
		t.Errorf("seed.demo marker rows = %d, want 1", n)
	}

	// Every seeded public_id is the system-wide 24 lowercase hex.
	hexID := regexp.MustCompile(`^[0-9a-f]{24}$`)
	for _, table := range []string{
		"customers", "suppliers", "wallets", "expenses", "quotations",
		"employees", "orders", "invoices", "activity_log",
	} {
		rows, err := tdb.Query("SELECT public_id FROM " + table)
		if err != nil {
			t.Fatalf("public ids %s: %v", table, err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			if !hexID.MatchString(id) {
				t.Errorf("%s public_id %q is not 24 lowercase hex", table, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSeedDemoIdempotent: a second run is a no-op success (the
// seed.demo marker), changing no counts or totals — even though the
// DB is now non-empty.
func TestSeedDemoIdempotent(t *testing.T) {
	tdb := openTenant(t)
	if err := seed.SeedDemo(tdb); err != nil {
		t.Fatalf("first SeedDemo: %v", err)
	}
	if err := seed.SeedDemo(tdb); err != nil {
		t.Fatalf("second SeedDemo (idempotent re-run): %v", err)
	}
	if n, sum := countSum(t, tdb, "SELECT COUNT(*), COALESCE(SUM(balance),0) FROM customers"); n != 15 || sum != -2255100 {
		t.Errorf("after re-run customers = %d / opening %d, want unchanged 15 / -2255100", n, sum)
	}
	if n, _ := countSum(t, tdb, "SELECT COUNT(*), 0 FROM activity_log"); n != 77 {
		t.Errorf("after re-run activity rows = %d, want unchanged 77", n)
	}
}

// TestSeedDemoRefusesNonEmptyDB: real (non-seed) data in any seeded
// table refuses the whole seed atomically — nothing partial lands.
func TestSeedDemoRefusesNonEmptyDB(t *testing.T) {
	tdb := openTenant(t)
	if _, err := tdb.Exec(
		"INSERT INTO customers (public_id, name, phone, balance) VALUES ('aaaaaaaaaaaaaaaaaaaaaaaa', 'عميل حقيقي', '0100', 500)",
	); err != nil {
		t.Fatal(err)
	}
	err := seed.SeedDemo(tdb)
	if err == nil {
		t.Fatal("SeedDemo on a non-empty DB succeeded, want a refusal")
	}
	if !strings.Contains(err.Error(), "customers") {
		t.Errorf("refusal %q does not name the non-empty table", err)
	}
	for _, table := range []string{
		"suppliers", "wallets", "movements", "expenses", "quotations",
		"employees", "orders", "invoices", "activity_log",
	} {
		if n, _ := countSum(t, tdb, "SELECT COUNT(*), 0 FROM "+table); n != 0 {
			t.Errorf("%s rows = %d after refused seed, want 0 (atomic refusal)", table, n)
		}
	}
	if n, _ := countSum(t, tdb, "SELECT COUNT(*), 0 FROM customers"); n != 1 {
		t.Errorf("customers = %d after refused seed, want the original 1 untouched", n)
	}
}

// TestSeedDemoNilDB: a missing tenant DB is a clear error, not a panic.
func TestSeedDemoNilDB(t *testing.T) {
	if err := seed.SeedDemo(nil); err == nil {
		t.Fatal("SeedDemo(nil) succeeded, want a clear error")
	}
}

// TestSeedCustomerReconciledDebt: the audit debt figures are the
// customers' RECONCILED balances (opening + finalised invoice
// grands − payments — the list formula; profile reconciled in
// PR #95), not the opening column alone. The seed attaches 16
// finalised unpaid invoices, so opening balances are adjusted
// down by each customer's seeded
// grands; EACH customer's reconciled balance is pinned to its
// audit figure below (not just the total — a compensating pair of
// errors must not pass), and the positive reconciled total is
// exactly 6,027,000 (60,270 EGP).
func TestSeedCustomerReconciledDebt(t *testing.T) {
	// Audit reconciled debt per customer, piasters, in seed order.
	want := []struct {
		name       string
		reconciled int64
	}{
		{"كافيه روستري", 2986420},
		{"عميل تجريبي 02", 450000},
		{"عميل تجريبي 03", 380000},
		{"عميل تجريبي 04", 320000},
		{"عميل تجريبي 05", 275000},
		{"عميل تجريبي 06", 255580},
		{"عميل تجريبي 07", 240000},
		{"عميل تجريبي 08", 210000},
		{"عميل تجريبي 09", 185000},
		{"عميل تجريبي 10", 160000},
		{"عميل تجريبي 11", 145000},
		{"عميل تجريبي 12", 130000},
		{"عميل تجريبي 13", 115000},
		{"عميل تجريبي 14", 95000},
		{"عميل تجريبي 15", 80000},
	}
	tdb := openTenant(t)
	if err := seed.SeedDemo(tdb); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	rows, err := tdb.Query(
		`SELECT c.name, c.balance
		   + COALESCE((SELECT SUM(sub + (sub * 14 + 50) / 100) FROM (
		                 SELECT COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines
		                                   WHERE invoice_id = i.id), 0) AS sub
		                   FROM invoices i
		                  WHERE i.customer_id = c.id AND i.status = 'finalised')), 0)
		   - COALESCE((SELECT SUM(p.amount) FROM payments p
		                 JOIN invoices i ON i.id = p.invoice_id
		                WHERE i.customer_id = c.id), 0)
		   FROM customers c ORDER BY c.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var n int
	var positiveTotal int64
	for rows.Next() {
		var name string
		var reconciled int64
		if err := rows.Scan(&name, &reconciled); err != nil {
			t.Fatal(err)
		}
		if n < len(want) {
			if name != want[n].name || reconciled != want[n].reconciled {
				t.Errorf("customer #%d = %q reconciled %d, want %q / audit %d",
					n, name, reconciled, want[n].name, want[n].reconciled)
			}
		}
		n++
		if reconciled > 0 {
			positiveTotal += reconciled
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != 15 || positiveTotal != 6027000 {
		t.Errorf("seeded customers = %d rows / positive reconciled %d piasters, want 15 / 6027000 (60,270 EGP)",
			n, positiveTotal)
	}
}
