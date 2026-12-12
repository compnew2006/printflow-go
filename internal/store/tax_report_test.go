package store_test

import (
	"context"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// seedVATData: December 2026 fixture. Output VAT is per-invoice
// (InvoiceTotals semantics: 14% of each invoice's subtotal, half-up),
// never 14% of the period aggregate — invoices 1+2 (25 piasters each)
// pin that: 4+4=8, while the aggregate would give 7.
func TestVATReportSums(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	stmts := []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')`,
		// Inv 1+2: finalised Dec branch 1, subtotal 25 each -> VAT 4 each.
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (1, 'طباعة', 1, 25, 999999, 1)`,
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (2, 'inv000000000000000000002', '2', 'finalised', 1, '2026-12-11T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (2, 'طباعة', 1, 25, 25, 1)`,
		// Inv 3: finalised Dec branch 1, subtotal 10000 -> VAT 1400.
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (3, 'inv000000000000000000003', '3', 'finalised', 1, '2026-12-20T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (3, 'طباعة', 2, 5000, 10000, 1)`,
		// Inv 4: draft Dec — excluded. Inv 5: finalised Nov — outside.
		// Inv 6: finalised Dec branch 2 — cross-branch only, VAT 980.
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (4, 'inv000000000000000000004', NULL, 'draft', 1, '2026-12-15T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (4, 'طباعة', 1, 77700, 77700, 1)`,
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (5, 'inv000000000000000000005', '5', 'finalised', 1, '2026-11-15T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (5, 'طباعة', 1, 88800, 88800, 1)`,
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (6, 'inv000000000000000000006', '6', 'finalised', 1, '2026-12-11T12:00:00.000Z', 2)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (6, 'طباعة', 1, 7000, 7000, 2)`,
		`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
		 VALUES (1, 'wal000000000000000000001', 'خزينة', 'cash', 100000, 1)`,
		`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
		 VALUES (2, 'wal000000000000000000002', 'خزينة فرع تاني', 'cash', 100000, 2)`,
		// Expenses Dec: VAT-bearing wallet branch1 (vat 140), non-VAT
		// wallet branch1 (vat 0), VAT-bearing wallet-less (vat 70,
		// cross-branch only), VAT-bearing branch2 wallet (vat 28),
		// VAT-bearing Nov (outside).
		`INSERT INTO expenses (public_id, label, amount, vat_amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000001', 'ورق', 1140, 140, 1, '2026-12-13T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, vat_amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000002', 'إيجار', 5000, 0, 1, '2026-12-14T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, vat_amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000003', 'حبر', 570, 70, NULL, '2026-12-15T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, vat_amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000004', 'ورق فرع تاني', 228, 28, 2, '2026-12-16T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, vat_amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000005', 'ورق نوفمبر', 1140, 140, 1, '2026-11-13T12:00:00.000Z')`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}

	// Branch 1 scope: output 4+4+1400=1408, input 140, net 1268.
	got, err := s.VATReport(ctx, store.BranchScope{BranchID: 1}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatalf("VATReport branch1: %v", err)
	}
	if got.InvoiceCount != 3 || got.SalesSubtotal != 10050 || got.OutputVAT != 1408 {
		t.Fatalf("branch1 output: %+v, want count 3 subtotal 10050 output 1408", got)
	}
	if got.ExpenseCount != 2 || got.VATBearingCount != 1 || got.InputVAT != 140 || got.NetVAT != 1268 {
		t.Fatalf("branch1 input/net: %+v, want expenses 2 bearing 1 input 140 net 1268", got)
	}
	if got.InputNoWalletCount != 1 || got.InputNoWalletVAT != 70 {
		t.Fatalf("branch1 no-wallet subset: %+v, want 1 / 70 reported separately", got)
	}

	// Cross-branch: +branch2 invoice VAT 980, +wallet-less 70,
	// +branch2 expense 28. Output 2388, input 238, net 2150.
	got, err = s.VATReport(ctx, store.BranchScope{CrossBranch: true}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatalf("VATReport cross: %v", err)
	}
	if got.InvoiceCount != 4 || got.OutputVAT != 2388 || got.InputVAT != 238 || got.NetVAT != 2150 {
		t.Fatalf("cross: %+v, want count 4 output 2388 input 238 net 2150", got)
	}
	if got.ExpenseCount != 4 || got.VATBearingCount != 3 {
		t.Fatalf("cross counts: %+v, want expenses 4 bearing 3", got)
	}
}

// Empty period: zeros, not an error. Bad period: error.
func TestVATReportEmptyAndBadPeriod(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	got, err := s.VATReport(ctx, store.BranchScope{CrossBranch: true}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatalf("empty VATReport: %v", err)
	}
	if got.OutputVAT != 0 || got.InputVAT != 0 || got.NetVAT != 0 || got.InvoiceCount != 0 || got.ExpenseCount != 0 {
		t.Fatalf("empty: %+v, want all zeros", got)
	}
	if _, err := s.VATReport(ctx, store.BranchScope{CrossBranch: true}, "2026-12-31", "2026-12-01"); err == nil {
		t.Fatal("from after to accepted, want error")
	}
}

// Recorded input VAT is validated: 0 <= vat_amount <= amount (the VAT
// portion included in the amount paid). Never derived by a rate.
func TestExpenseVATAmountValidation(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	for _, vat := range []money.Piaster{-1, 1141} {
		if _, err := s.AddExpense(ctx, store.Expense{Label: "ورق", Amount: 1140, VATAmount: vat}); err == nil {
			t.Fatalf("vat_amount %d on amount 1140 accepted", vat)
		}
	}
	got, err := s.AddExpense(ctx, store.Expense{Label: "ورق", Amount: 1140, VATAmount: 140})
	if err != nil {
		t.Fatalf("AddExpense with VAT: %v", err)
	}
	if got.VATAmount != 140 {
		t.Fatalf("VATAmount = %d, want 140", got.VATAmount)
	}
	list, _, _, err := s.ListExpenses(ctx, store.BranchScope{CrossBranch: true}, 20, 0)
	if err != nil || len(list) != 1 || list[0].VATAmount != 140 {
		t.Fatalf("list VAT: %+v err=%v", list, err)
	}
}

// Regression: an invoice enters the VAT period when it is finalised
// (latest invoice.finalise activity row), not when its draft was
// created. A finalised invoice with no finalise activity row falls
// back to created_at.
func TestVATReportPeriodByFinaliseDate(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	stmts := []string{
		// Created in November, finalised in December: December only.
		// Subtotal 10000 -> VAT 1400.
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (1, 'invvatfinalise0000000001', '1', 'finalised', 1, '2026-11-15T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (1, 'طباعة', 2, 5000, 10000, 1)`,
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('actvatfinalise0000000001', 1, 'invoice.finalise', 'invoice', 'invvatfinalise0000000001', 1, '2026-12-10T12:00:00.000Z')`,
		// No finalise activity row: falls back to created_at (December).
		// Subtotal 7000 -> VAT 980.
		`INSERT INTO invoices (id, public_id, number, status, created_by, created_at, branch_id)
		 VALUES (2, 'invvatfallback0000000001', '2', 'finalised', 1, '2026-12-11T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (2, 'طباعة', 1, 7000, 7000, 1)`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}

	nov, err := s.VATReport(ctx, store.BranchScope{BranchID: 1}, "2026-11-01", "2026-11-30")
	if err != nil {
		t.Fatalf("VATReport november: %v", err)
	}
	if nov.InvoiceCount != 0 || nov.SalesSubtotal != 0 || nov.OutputVAT != 0 {
		t.Fatalf("november: %+v, want no invoices (finalised in december)", nov)
	}

	dec, err := s.VATReport(ctx, store.BranchScope{BranchID: 1}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatalf("VATReport december: %v", err)
	}
	if dec.InvoiceCount != 2 || dec.SalesSubtotal != 17000 || dec.OutputVAT != 2380 {
		t.Fatalf("december: %+v, want count 2 subtotal 17000 output 2380", dec)
	}
}
