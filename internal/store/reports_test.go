package store_test

import (
	"context"
	"database/sql"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// B6: the comparison period is the SAME number of days, ending the day
// before the period starts (inclusive dates both ends). Dec 1-31
// (31 days) compares against Oct 31-Nov 30 — never Nov 1-10.
func TestComparisonPeriodEqualDays(t *testing.T) {
	cases := []struct {
		from, to         string
		wantFrom, wantTo string
	}{
		{"2026-12-01", "2026-12-31", "2026-10-31", "2026-11-30"}, // 31d
		{"2026-12-01", "2026-12-10", "2026-11-21", "2026-11-30"}, // 10d
		{"2026-01-01", "2026-01-31", "2025-12-01", "2025-12-31"}, // year edge
		{"2024-02-01", "2024-02-29", "2024-01-03", "2024-01-31"}, // leap Feb, 29d
		{"2026-12-10", "2026-12-10", "2026-12-09", "2026-12-09"}, // single day
		{"2026-03-01", "2026-03-31", "2026-01-29", "2026-02-28"}, // 31d over Feb
	}
	for _, tc := range cases {
		gotFrom, gotTo, err := store.ComparisonPeriod(tc.from, tc.to)
		if err != nil {
			t.Fatalf("ComparisonPeriod(%s,%s): %v", tc.from, tc.to, err)
		}
		if gotFrom != tc.wantFrom || gotTo != tc.wantTo {
			t.Fatalf("ComparisonPeriod(%s,%s) = %s..%s, want %s..%s",
				tc.from, tc.to, gotFrom, gotTo, tc.wantFrom, tc.wantTo)
		}
	}
	for _, bad := range [][2]string{
		{"", "2026-12-31"},
		{"2026-12-01", ""},
		{"31/12/2026", "2026-12-31"},
		{"2026-12-31", "2026-12-01"}, // from after to
		{"2026-02-30", "2026-03-01"}, // not a real date
	} {
		if _, _, err := store.ComparisonPeriod(bad[0], bad[1]); err == nil {
			t.Fatalf("ComparisonPeriod(%q,%q) accepted, want error", bad[0], bad[1])
		}
	}
}

// seedReportData builds the December 2026 fixture the summary tests
// assert against. Rows are inserted directly so created_at/spent_at
// land inside/outside the period deterministically (midday UTC, so the
// server-local calendar day is the same in any realistic timezone).
// One line_total is deliberately tampered: totals must be recomputed
// from qty x unit_price, never read from the stored column.
func seedReportData(t *testing.T, db *sql.DB) {
	t.Helper()
	stmts := []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')`,
		`INSERT INTO customers (id, public_id, name) VALUES (1, 'cust00000000000000000001', 'عميل أ')`,
		`INSERT INTO customers (id, public_id, name) VALUES (2, 'cust00000000000000000002', 'عميل ب')`,
		// Invoice 1: finalised Dec, branch 1, customer A.
		// Lines: 1x12000 (cost 10000, tampered line_total) + 2x5000 (no cost).
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 1, 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'طباعة', 1, 12000, 999999, '{"cost_piasters":10000}', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'تصميم', 2, 5000, 10000, '{}', 1)`,
		// Invoice 2: finalised Dec, branch 1, customer B. 1x10000, cost 6000.
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (2, 'inv000000000000000000002', '2', 2, 'finalised', 1, '2026-12-20T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (2, 'طباعة', 1, 10000, 10000, '{"cost_piasters":6000}', 1)`,
		// Invoice 3: draft in Dec — excluded. Invoice 4: finalised Nov — outside.
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (3, 'inv000000000000000000003', NULL, 1, 'draft', 1, '2026-12-15T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (3, 'طباعة', 1, 77700, 77700, '{"cost_piasters":1}', 1)`,
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (4, 'inv000000000000000000004', '4', 1, 'finalised', 1, '2026-11-15T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (4, 'طباعة', 1, 88800, 88800, '{"cost_piasters":1}', 1)`,
		// Invoice 5: finalised Dec, branch 2 — only in cross-branch scope.
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (5, 'inv000000000000000000005', '5', NULL, 'finalised', 1, '2026-12-11T12:00:00.000Z', 2)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (5, 'طباعة', 1, 7000, 7000, '{"cost_piasters":5000}', 2)`,
		// Wallets: W1/W2 branch 1, W3 branch 2.
		`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
		 VALUES (1, 'wal000000000000000000001', 'خزينة', 'cash', 100000, 1)`,
		`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
		 VALUES (2, 'wal000000000000000000002', 'بنك', 'bank', 5000, 1)`,
		`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
		 VALUES (3, 'wal000000000000000000003', 'خزينة فرع تاني', 'cash', 777, 2)`,
		// W1 movements: pre-period in, Dec in x2, Dec expense-out,
		// Dec manual-out, post-period in.
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at)
		 VALUES (1, 'in', 20000, 'تحصيل نوفمبر', 1, '2026-11-20T12:00:00.000Z')`,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at)
		 VALUES (1, 'in', 30000, 'تحصيل عميل', 1, '2026-12-10T12:00:00.000Z')`,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at)
		 VALUES (1, 'in', 5000, 'تحصيل آخر', 1, '2026-12-12T12:00:00.000Z')`,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at)
		 VALUES (1, 'out', 8000, 'مصروف: ورق', 1, '2026-12-13T12:00:00.000Z')`,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at)
		 VALUES (1, 'out', 2000, 'سحب يدوي', 1, '2026-12-14T12:00:00.000Z')`,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at)
		 VALUES (1, 'in', 9999, 'تحصيل يناير', 1, '2027-01-05T12:00:00.000Z')`,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at)
		 VALUES (2, 'out', 1000, 'مصروف: حبر', 1, '2026-12-16T12:00:00.000Z')`,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at)
		 VALUES (3, 'in', 4444, 'تحصيل فرع تاني', 2, '2026-12-10T12:00:00.000Z')`,
		// Expenses: two wallet-paid in Dec, one wallet-less in Dec,
		// one wallet-paid in Nov (outside).
		`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000001', 'ورق', 8000, 1, '2026-12-13T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000002', 'حبر', 1000, 2, '2026-12-16T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000003', 'نثريات', 3000, NULL, '2026-12-17T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000004', 'مصروف نوفمبر', 50000, 1, '2026-11-13T12:00:00.000Z')`,
		// Employee + assignee performance: user 41 (مستخدم أ) has 2
		// assigned orders; employee 41 (موظف أ) is LINKED to user 41
		// (Task 32), employee 42 unlinked. The employee count joins
		// through the link only, never by numeric id equality
		// (FIX-EMP-COUNT); the assignee count stays the USER's.
		`INSERT INTO users (id, public_id, login, password_hash, name, role)
		 VALUES (41, 'usr000000000000000000041', 'emp41', 'x', 'مستخدم أ', 'workshop')`,
		`INSERT INTO employees (id, public_id, name, branch_id, user_id)
		 VALUES (41, 'emp000000000000000000041', 'موظف أ', 1, 41)`,
		`INSERT INTO employees (id, public_id, name, branch_id)
		 VALUES (42, 'emp000000000000000000042', 'موظف ب', 1)`,
		`INSERT INTO orders (public_id, stage_id, assignee_id, branch_id)
		 VALUES ('ord000000000000000000001', 1, 41, 1)`,
		`INSERT INTO orders (public_id, stage_id, assignee_id, branch_id)
		 VALUES ('ord000000000000000000002', 1, 41, 1)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
}

// Summary on seeded data: sales/VAT/grand recomputed from lines,
// cost/profit only from pricing_json with the unknown line counted
// honestly, expenses exact, collections components sum to the total
// (B8), average order exact, wallet reconciliation balances.
func TestMonthlySummarySeeded(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	seedReportData(t, db)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})

	sum, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if sum.InvoiceCount != 2 || sum.SalesSubtotal != 32000 || sum.VAT != 4480 || sum.SalesGrand != 36480 {
		t.Fatalf("sales = count %d subtotal %d vat %d grand %d, want 2/32000/4480/36480",
			sum.InvoiceCount, sum.SalesSubtotal, sum.VAT, sum.SalesGrand)
	}
	if sum.AvgOrder != 18240 {
		t.Fatalf("avg order = %d, want 18240 (36480/2)", sum.AvgOrder)
	}
	// Cost: 10000+6000 known; the تصميم line has no cost — counted as
	// unknown, excluded from profit, never invented.
	if sum.CostKnown != 16000 || sum.CostKnownLines != 2 || sum.CostUnknownLines != 1 ||
		sum.CostUnknownSubtotal != 10000 {
		t.Fatalf("cost = %d knownLines %d unknownLines %d unknownSubtotal %d, want 16000/2/1/10000",
			sum.CostKnown, sum.CostKnownLines, sum.CostUnknownLines, sum.CostUnknownSubtotal)
	}
	// Gross profit on cost-known lines only: (12000+10000) - 16000.
	if sum.GrossProfit != 6000 {
		t.Fatalf("gross profit = %d, want 6000", sum.GrossProfit)
	}
	// Expenses: wallet-paid Dec only in branch scope; the wallet-less
	// 3000 is reported separately, not silently dropped or doubled.
	if sum.ExpensesTotal != 9000 || sum.ExpensesCount != 2 ||
		sum.ExpensesNoWalletTotal != 3000 || sum.ExpensesNoWalletCount != 1 {
		t.Fatalf("expenses = %d/%d noWallet %d/%d, want 9000/2 and 3000/1",
			sum.ExpensesTotal, sum.ExpensesCount, sum.ExpensesNoWalletTotal, sum.ExpensesNoWalletCount)
	}
	if sum.NetAfterExpenses != -3000 {
		t.Fatalf("net after expenses = %d, want -3000 (6000-9000)", sum.NetAfterExpenses)
	}
	// B8: named components, signed, summing exactly to the total.
	var compSum int64
	byName := map[string]store.CollectionComponent{}
	for _, c := range sum.Collections {
		compSum += int64(c.Amount)
		byName[c.Name] = c
	}
	if compSum != int64(sum.CollectionsTotal) {
		t.Fatalf("components sum %d != collections total %d", compSum, sum.CollectionsTotal)
	}
	if sum.CollectionsTotal != 24000 || sum.CollectionsIn != 35000 || sum.CollectionsOut != 11000 {
		t.Fatalf("collections = total %d in %d out %d, want 24000/35000/11000",
			sum.CollectionsTotal, sum.CollectionsIn, sum.CollectionsOut)
	}
	if len(sum.Collections) != 3 {
		t.Fatalf("components = %+v, want 3 named components", sum.Collections)
	}
	for name, want := range map[string]struct {
		count  int
		amount int64
	}{
		"وارد يدوي":    {2, 35000},
		"صادر مصروفات": {2, -9000},
		"صادر يدوي":    {1, -2000},
	} {
		got, ok := byName[name]
		if !ok || got.Count != want.count || int64(got.Amount) != want.amount {
			t.Fatalf("component %q = %+v (present %v), want count %d amount %d",
				name, got, ok, want.count, want.amount)
		}
	}
	// Wallet reconciliation: start + period in - period out = end,
	// and the current balance matches the treasury definition.
	if len(sum.Wallets) != 2 {
		t.Fatalf("wallets = %+v, want 2 branch-1 wallets", sum.Wallets)
	}
	w1 := sum.Wallets[0]
	if w1.Opening != 100000 || w1.StartBalance != 120000 || w1.PeriodIn != 35000 ||
		w1.PeriodOut != 10000 || w1.EndBalance != 145000 || w1.CurrentBalance != 154999 {
		t.Fatalf("w1 reconciliation = %+v, want opening 100000 start 120000 in 35000 out 10000 end 145000 current 154999", w1)
	}
	for _, w := range sum.Wallets {
		if w.StartBalance+w.PeriodIn-w.PeriodOut != w.EndBalance {
			t.Fatalf("wallet %q does not reconcile: %+v", w.Name, w)
		}
		bal, err := s.WalletBalance(ctx, w.WalletID)
		if err != nil || bal != w.CurrentBalance {
			t.Fatalf("wallet %q current %d != treasury balance %d (%v)", w.Name, w.CurrentBalance, bal, err)
		}
	}
	// Top customers/services from real rows.
	if len(sum.TopCustomers) != 2 || sum.TopCustomers[0].Name != "عميل أ" ||
		sum.TopCustomers[0].Grand != 25080 || sum.TopCustomers[1].Grand != 11400 {
		t.Fatalf("top customers = %+v, want عميل أ 25080 then عميل ب 11400", sum.TopCustomers)
	}
	if len(sum.TopServices) != 2 || sum.TopServices[0].Label != "طباعة" ||
		sum.TopServices[0].Amount != 22000 || sum.TopServices[0].LineCount != 2 {
		t.Fatalf("top services = %+v, want طباعة 22000/2 first", sum.TopServices)
	}
	// Employee counts join through the user link (all assigned orders);
	// the unlinked employee is flagged Linked=false (shown as —).
	if len(sum.Employees) != 2 || sum.Employees[0].Name != "موظف أ" || sum.Employees[0].OrderCount != 2 ||
		!sum.Employees[0].Linked || sum.Employees[1].Linked {
		t.Fatalf("employees = %+v, want موظف أ linked 2 then موظف ب unlinked", sum.Employees)
	}
	// Assignee counts are USER-account figures (all assigned orders
	// in scope), never employee figures (FIX-EMP-COUNT).
	if len(sum.Assignees) != 1 || sum.Assignees[0].UserID != 41 ||
		sum.Assignees[0].Name != "مستخدم أ" || sum.Assignees[0].OrderCount != 2 {
		t.Fatalf("assignees = %+v, want only user 41 مستخدم أ with 2", sum.Assignees)
	}

	// Cross-branch: branch-2 invoice/wallet/movement join, wallet-less
	// expense joins the total.
	cross, err := s.MonthlySummary(ctx, store.BranchScope{CrossBranch: true}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if cross.InvoiceCount != 3 || cross.SalesSubtotal != 39000 || cross.ExpensesTotal != 12000 ||
		cross.ExpensesCount != 3 || len(cross.Wallets) != 3 {
		t.Fatalf("cross = count %d subtotal %d expenses %d/%d wallets %d, want 3/39000/12000/3/3",
			cross.InvoiceCount, cross.SalesSubtotal, cross.ExpensesTotal, cross.ExpensesCount, len(cross.Wallets))
	}
	if cross.CollectionsIn != 35000+4444 {
		t.Fatalf("cross collections in = %d, want %d", cross.CollectionsIn, 35000+4444)
	}
}

// An empty period is honest zeros: avg order 0 (no divide-by-zero),
// components still listed and summing to 0, top lists empty.
func TestMonthlySummaryEmptyPeriod(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	seedReportData(t, db)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	sum, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1}, "2025-01-01", "2025-01-31")
	if err != nil {
		t.Fatal(err)
	}
	if sum.InvoiceCount != 0 || sum.SalesGrand != 0 || sum.AvgOrder != 0 ||
		sum.ExpensesTotal != 0 || sum.CollectionsTotal != 0 {
		t.Fatalf("empty summary = %+v, want zeros", sum)
	}
	if len(sum.Collections) != 3 || len(sum.TopCustomers) != 0 || len(sum.TopServices) != 0 {
		t.Fatalf("empty collections/top = %+v / %+v / %+v", sum.Collections, sum.TopCustomers, sum.TopServices)
	}
	for _, c := range sum.Collections {
		if c.Count != 0 || c.Amount != 0 {
			t.Fatalf("empty component = %+v, want zero", c)
		}
	}
	// Wallets still reconcile (opening = start = end in Jan 2025).
	for _, w := range sum.Wallets {
		if w.StartBalance != w.Opening || w.EndBalance != w.Opening {
			t.Fatalf("empty-period wallet = %+v, want start=end=opening", w)
		}
	}
	if _, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1}, "2026-12-31", "2026-12-01"); err == nil {
		t.Fatal("from after to accepted")
	}
	if _, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1}, "banana", "2026-12-01"); err == nil {
		t.Fatal("bad date accepted")
	}
}
