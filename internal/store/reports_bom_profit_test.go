package store_test

import (
	"context"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// Simulation regression: a finalised BOM product line sells for
// 57.00 (ex-VAT) with no pricing_json cost — its cost is the BOM
// material actually deducted (7.00 in stock_consumptions), so job
// profitability shows 50.00 profit. The monthly report used to read
// only pricing_json, call the line cost-unknown, exclude it and show
// gross profit 0 (net -10.00 after a 10.00 expense). Both must agree:
// gross 50.00, known cost 7.00, net 40.00.
func TestMonthlySummaryUsesBOMMaterialCost(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	stmts := []string{
		`INSERT INTO papers (id, public_id, kind, gsm, width_mm, height_mm, price_per_sheet)
		 VALUES (1, 'pap000000000000000000001', 'كوشيه', 300, 700, 1000, 700)`,
		`INSERT INTO pos_products (id, public_id, name, price, branch_id)
		 VALUES (1, 'prd000000000000000000001', 'منتج', 5700, 1)`,
		`INSERT INTO product_bom_lines (id, public_id, product_id, paper_id, basis, qty_x10000, branch_id)
		 VALUES (1, 'bom000000000000000000001', 1, 1, 'fixed', 10000, 1)`,
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (id, invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 1, 'منتج', 1, 5700, 5700, '{}', 1)`,
		`INSERT INTO stock_consumptions (public_id, invoice_id, invoice_line_id, bom_line_id, product_id, paper_id, branch_id, basis, qty_sheets, unit_cost, total_cost)
		 VALUES ('con000000000000000000001', 1, 1, 1, 1, 1, 1, 'fixed', 1, 700, 700)`,
		`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
		 VALUES (1, 'wal000000000000000000001', 'خزينة', 'cash', 100000, 1)`,
		`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000001', 'مصروف', 1000, 1, '2026-12-11T12:00:00.000Z')`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})

	sum, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if sum.CostKnown != 700 || sum.CostKnownLines != 1 || sum.CostUnknownLines != 0 {
		t.Fatalf("cost = %d knownLines %d unknownLines %d, want 700/1/0 (BOM material is known cost)",
			sum.CostKnown, sum.CostKnownLines, sum.CostUnknownLines)
	}
	if sum.GrossProfit != 5000 {
		t.Fatalf("gross profit = %d, want 5000 (5700 sale - 700 BOM cost)", sum.GrossProfit)
	}
	if sum.NetAfterExpenses != 4000 {
		t.Fatalf("net after expenses = %d, want 4000 (5000-1000)", sum.NetAfterExpenses)
	}

	// And it agrees with job profitability for the same period.
	_, totals, err := s.JobProfitability(ctx, store.BranchScope{BranchID: 1}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if totals.Profit != sum.GrossProfit {
		t.Fatalf("job profit %d != report gross profit %d, want agreement", totals.Profit, sum.GrossProfit)
	}
}

// TestMonthlySummaryRefundsAndDiscountAllocation (Instinct): POS
// refunds hit monthly gross at their ex-VAT share, consistently
// with job profitability, and the invoice discount is allocated
// to cost-known lines by their share of the invoice gross instead
// of charging the whole discount against known-line profit.
func TestMonthlySummaryRefundsAndDiscountAllocation(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	stmts := []string{
		// Invoice 1: all cost-known. Gross 5700, cost 700, VAT 798,
		// grand 6498; half refunded (3249 incl VAT = 2850 ex-VAT).
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (id, invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 1, 'منتج', 1, 5700, 5700, '{"cost_piasters":700}', 1)`,
		// Invoice 2: gross 10000, 10% discount; known line 6000
		// (cost 3000), unknown line 4000. Discount 1000, known
		// share 600. Grand 10260, half refunded 5130 = 4500 ex-VAT,
		// known share 2700.
		`INSERT INTO invoices (id, public_id, number, status, discount_pct, created_by, created_at, branch_id)
		 VALUES (2, 'inv000000000000000000002', '2', 'finalised', 10, 1, '2026-12-10T13:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (id, invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (2, 2, 'معروف', 1, 6000, 6000, '{"cost_piasters":3000}', 1)`,
		`INSERT INTO invoice_lines (id, invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (3, 2, 'مجهول', 1, 4000, 4000, '{}', 1)`,
		`INSERT INTO pos_terminals (id, public_id, name, branch_id) VALUES (99, 'trm000000000000000000001', 'كاشير', 1)`,
		`INSERT INTO pos_shifts (id, public_id, terminal_id, branch_id, status) VALUES (99, 'shf000000000000000000001', 99, 1, 'closed')`,
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, branch_id)
		 VALUES ('ref000000000000000000001', 99, 1, 'cash', 'refund', 3249, 1)`,
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, branch_id)
		 VALUES ('ref000000000000000000002', 99, 2, 'cash', 'refund', 5130, 1)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	sum, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	// Allocated refunds deducted: 2850 (inv1, all known) + 2700
	// (inv2 known share) = 5550.
	if sum.POSRefunds != 5550 {
		t.Fatalf("POS refunds deducted = %d, want 5550", sum.POSRefunds)
	}
	// Gross: inv1 5700-700-2850=2150; inv2 6000-3000-600-2700=-300.
	if sum.GrossProfit != 1850 {
		t.Fatalf("gross profit = %d, want 1850 (2150 + -300)", sum.GrossProfit)
	}
	if sum.SalesDiscount != 1000 {
		t.Fatalf("sales discount = %d, want 1000 (full discount still reported)", sum.SalesDiscount)
	}
}

// TestMonthlySummaryRefundBelongsToInvoiceMonth (Instinct v0.6.1
// queue item 2): POS refunds are deducted on the ORIGINAL INVOICE
// month basis, not the refund month. A cost-known invoice
// finalised in Dec 2026 is partially refunded in Dec 2026 and
// again in Jan 2027; December's summary must deduct BOTH refunds'
// ex-VAT shares, and January's summary (no invoice) neither.
func TestMonthlySummaryRefundBelongsToInvoiceMonth(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	stmts := []string{
		// Invoice finalised 2026-12-10: gross 10000, cost 3000
		// (cost-known), VAT 1400, grand 11400.
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (id, invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 1, 'منتج', 1, 10000, 10000, '{"cost_piasters":3000}', 1)`,
		`INSERT INTO pos_terminals (id, public_id, name, branch_id) VALUES (99, 'trm000000000000000000001', 'كاشير', 1)`,
		`INSERT INTO pos_shifts (id, public_id, terminal_id, branch_id, status) VALUES (99, 'shf000000000000000000001', 99, 1, 'closed')`,
		// Partial refund in the invoice month: 2850 incl VAT =
		// 2500 ex-VAT (2850 x 10000/11400).
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, branch_id, created_at)
		 VALUES ('ref000000000000000000001', 99, 1, 'cash', 'refund', 2850, 1, '2026-12-20T12:00:00.000Z')`,
		// Partial refund in the NEXT month: 1710 incl VAT =
		// 1500 ex-VAT (1710 x 10000/11400).
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, branch_id, created_at)
		 VALUES ('ref000000000000000000002', 99, 1, 'cash', 'refund', 1710, 1, '2027-01-15T12:00:00.000Z')`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})

	dec, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if dec.InvoiceCount != 1 {
		t.Fatalf("December invoice count = %d, want 1", dec.InvoiceCount)
	}
	// Both refunds deduct in the invoice month: 2500 + 1500.
	if dec.POSRefunds != 4000 {
		t.Fatalf("December POS refunds deducted = %d, want 4000 (2500 Dec refund + 1500 Jan refund, ex-VAT)", dec.POSRefunds)
	}
	// Gross: 10000 - 3000 cost - 4000 refunds.
	if dec.GrossProfit != 3000 {
		t.Fatalf("December gross profit = %d, want 3000 (10000-3000-4000)", dec.GrossProfit)
	}

	jan, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1}, "2027-01-01", "2027-01-31")
	if err != nil {
		t.Fatal(err)
	}
	// The refund month is charged neither refund: no invoice
	// falls in January, so no refund deduction and no profit.
	if jan.InvoiceCount != 0 || jan.POSRefunds != 0 || jan.GrossProfit != 0 {
		t.Fatalf("January = invoices %d refunds %d gross %d, want 0/0/0 (refunds belong to the invoice month)",
			jan.InvoiceCount, jan.POSRefunds, jan.GrossProfit)
	}
}

// Regression: a POS sale whose product cost is unknown (100.00, no
// pricing cost, no BOM deduction) is excluded from monthly gross
// profit (0.00), but job profitability used to count its full
// revenue at zero cost: cost 0, profit 100.00, margin 100%. Both
// reports must use the same basis: unknown-cost lines are shown as
// unknown/excluded, never as zero-cost profit. A mixed invoice
// (known 60.00/cost 30.00 + unknown 40.00, 10% discount, half
// refunded) must agree too: job profit totals == monthly gross.
func TestJobProfitabilityExcludesUnknownCostLikeMonthly(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	stmts := []string{
		// Invoice 1: POS product, unknown cost. Gross 10000.
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (id, invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 1, 'منتج كاشير', 1, 10000, 10000, '{}', 1)`,
		// Invoice 2: known 6000 (cost 3000) + unknown 4000, 10%
		// discount, half refunded (5130 incl VAT = 4500 ex-VAT,
		// known share 2700).
		`INSERT INTO invoices (id, public_id, number, status, discount_pct, created_by, created_at, branch_id)
		 VALUES (2, 'inv000000000000000000002', '2', 'finalised', 10, 1, '2026-12-10T13:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (id, invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (2, 2, 'معروف', 1, 6000, 6000, '{"cost_piasters":3000}', 1)`,
		`INSERT INTO invoice_lines (id, invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (3, 2, 'مجهول', 1, 4000, 4000, '{}', 1)`,
		`INSERT INTO pos_terminals (id, public_id, name, branch_id) VALUES (99, 'trm000000000000000000001', 'كاشير', 1)`,
		`INSERT INTO pos_shifts (id, public_id, terminal_id, branch_id, status) VALUES (99, 'shf000000000000000000001', 99, 1, 'closed')`,
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, branch_id)
		 VALUES ('ref000000000000000000001', 99, 2, 'cash', 'refund', 5130, 1)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})

	sum, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	// Monthly basis: inv1 excluded (0); inv2 6000-3000-600-2700.
	if sum.GrossProfit != -300 || sum.CostUnknownLines != 2 || sum.CostUnknownSubtotal != 14000 {
		t.Fatalf("monthly gross %d unknown %d/%d, want -300 and 2/14000",
			sum.GrossProfit, sum.CostUnknownLines, sum.CostUnknownSubtotal)
	}

	jobs, totals, err := s.JobProfitability(ctx, store.BranchScope{BranchID: 1}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("jobs = %+v, want 2", jobs)
	}
	byNumber := map[string]store.JobProfit{}
	for _, j := range jobs {
		byNumber[j.Number] = j
	}
	// Unknown-only job: excluded, not revenue 10000 / profit 10000.
	if j := byNumber["1"]; j.Revenue != 0 || j.Refunds != 0 || j.MaterialCost != 0 ||
		j.OtherCost != 0 || j.Profit != 0 || j.CostKnownLines != 0 ||
		j.OtherUnknownLines != 1 || j.UnknownSubtotal != 10000 {
		t.Fatalf("unknown-only job = %+v, want revenue/refunds/material/other/profit 0, 0 known lines, 1 unknown line / 10000 excluded", j)
	}
	// Mixed job: cost-known share only — revenue 6000-600 discount
	// share, refunds 2700 known share, other cost 3000.
	if j := byNumber["2"]; j.Revenue != 5400 || j.Refunds != 2700 || j.OtherCost != 3000 ||
		j.Profit != -300 || j.CostKnownLines != 1 ||
		j.OtherUnknownLines != 1 || j.UnknownSubtotal != 4000 {
		t.Fatalf("mixed job = %+v, want revenue 5400 refunds 2700 other 3000 profit -300 known 1 unknown 1/4000", j)
	}
	if totals.Profit != sum.GrossProfit || totals.OtherUnknownLines != sum.CostUnknownLines ||
		totals.UnknownSubtotal != sum.CostUnknownSubtotal || totals.Revenue != 5400 {
		t.Fatalf("job totals profit %d unknown %d/%d revenue %d != monthly gross %d unknown %d/%d, want agreement",
			totals.Profit, totals.OtherUnknownLines, totals.UnknownSubtotal, totals.Revenue,
			sum.GrossProfit, sum.CostUnknownLines, sum.CostUnknownSubtotal)
	}
}
