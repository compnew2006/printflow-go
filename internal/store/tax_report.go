package store

import (
	"context"
	"fmt"

	"printflow-go/internal/money"
)

// VAT report (Stage 10, Task F7): output VAT − recorded input VAT
// for one inclusive period, with the equal-length comparison period
// supplied by ComparisonPeriod (audit B6 rule, same as Task 30).
//
// Schema facts this is built on (verified, not assumed):
//   - Invoices store NO vat column. Output VAT is derived exactly
//     like InvoiceTotals and MonthlySummary: per finalised invoice,
//     InvoiceVATPercent (14%) of that invoice's NET (gross recomputed
//     from qty × unit_price, never the stored line_total, minus the
//     stored discount percent), rounded half-up per invoice, then
//     summed. 14% of the period aggregate would round differently
//     and disagree with the invoices.
//   - Expenses/suppliers/purchase orders stored NO vat amount and
//     NO VAT-bearing flag, and never stated whether an amount was
//     VAT-inclusive. Input VAT is therefore NOT derived by a rate:
//     migration 035 adds expenses.vat_amount, the VAT portion
//     included in the amount as recorded from the supplier invoice
//     at entry time. 0 means "none recorded" (every pre-F7 row).
//     There is no supplier-invoice table to sum; a supplier purchase
//     enters input VAT when it is recorded as an expense with its
//     VAT portion.
//
// Period/branch conventions: inclusive YYYY-MM-DD calendar days.
// An invoice enters the VAT period on its finalise date, not its
// draft creation date: date(invoiceIssuedAtExpr,'localtime'), the
// latest invoice.finalise activity row falling back to created_at
// when no finalise row exists (payments.go, shared with follow-ups
// and aging). Expenses use date(spent_at,'localtime'). Invoices
// filter on branch_id, expenses inherit their wallet's branch
// (MT7) so a wallet-less expense joins only cross-branch scope
// and is always
// reported separately (InputNoWallet*) — never silently dropped in
// a branch view or double-counted across branches. An empty period
// is zeros, not an error. All money is int64 piasters.

// VATSummary is one period's VAT position.
type VATSummary struct {
	From string
	To   string

	// Output side: finalised invoices in the period.
	InvoiceCount  int
	SalesSubtotal money.Piaster // net after discount, before VAT
	OutputVAT     money.Piaster // sum of per-invoice VAT

	// Input side: expenses in scope in the period; VATBearingCount
	// is the subset with a recorded VAT portion > 0.
	ExpenseCount    int
	VATBearingCount int
	InputVAT        money.Piaster // SUM(expenses.vat_amount) in scope

	// NetVAT = OutputVAT − InputVAT. Negative means recorded input
	// exceeded output for the period (a credit position), shown
	// as-is, never clamped to zero.
	NetVAT money.Piaster

	// Wallet-less subset of the period's recorded input VAT,
	// regardless of scope (inside InputVAT only cross-branch).
	InputNoWalletCount int
	InputNoWalletVAT   money.Piaster
}

// VATReport computes the VAT summary for the inclusive period
// from..to under branch scope sc.
func (s *Store) VATReport(ctx context.Context, sc BranchScope, from, to string) (VATSummary, error) {
	if _, _, err := parseReportPeriod(from, to); err != nil {
		return VATSummary{}, err
	}
	sum := VATSummary{From: from, To: to}

	scopeClause := ""
	var scopeArgs []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		scopeClause = " AND i." + clause
		scopeArgs = cargs
	}

	// Per-invoice subtotals of finalised invoices in the period,
	// recomputed from lines; VAT rounded per invoice, then summed.
	rows, err := s.db.QueryContext(ctx,
		`SELECT i.id, COALESCE(SUM(l.qty * l.unit_price), 0), i.discount_pct, i.vat_bps, i.exchange_rate_micro
		 FROM invoices i LEFT JOIN invoice_lines l ON l.invoice_id = i.id
		 WHERE i.status = ? AND date(`+invoiceIssuedAtExpr+`, 'localtime') BETWEEN ? AND ?`+scopeClause+`
		 GROUP BY i.id`,
		append([]any{InvoiceStatusFinalised, from, to}, scopeArgs...)...)
	if err != nil {
		return VATSummary{}, fmt.Errorf("vat report invoices: %w", err)
	}
	for rows.Next() {
		var id, subtotal int64
		var discountPct, vatBps int
		var rateMicro int64
		if err := rows.Scan(&id, &subtotal, &discountPct, &vatBps, &rateMicro); err != nil {
			rows.Close()
			return VATSummary{}, fmt.Errorf("scan vat report invoice: %w", err)
		}
		// TotalsFor (no fee): the stored POS fee is a surcharge on
		// the already-taxed total, never part of the VAT base or
		// the taxable sales subtotal.
		totals := TotalsForVAT(money.Piaster(subtotal), discountPct, vatBps)
		sum.InvoiceCount++
		// Base currency (migration 052): convert per invoice at
		// its snapshot rate, then sum.
		sum.SalesSubtotal += money.ConvertMinor(totals.Net, rateMicro)
		sum.OutputVAT += money.ConvertMinor(totals.VAT, rateMicro)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return VATSummary{}, fmt.Errorf("vat report invoices: %w", err)
	}
	rows.Close()

	// Recorded input VAT: expenses in scope (effective branch
	// COALESCE(wallet branch, branch_id), MT7 + migration 048).
	query := `SELECT COUNT(*),
			COALESCE(SUM(CASE WHEN e.vat_amount > 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(e.vat_amount), 0)
		FROM expenses e LEFT JOIN wallets w ON w.id = e.wallet_id
		WHERE date(e.spent_at, 'localtime') BETWEEN ? AND ?`
	args := []any{from, to}
	if !sc.CrossBranch {
		query += " AND COALESCE(w.branch_id, e.branch_id) = ?"
		args = append(args, sc.BranchID)
	}
	var inputVAT int64
	if err := s.db.QueryRowContext(ctx, query, args...).
		Scan(&sum.ExpenseCount, &sum.VATBearingCount, &inputVAT); err != nil {
		return VATSummary{}, fmt.Errorf("vat report expenses: %w", err)
	}
	sum.InputVAT = money.Piaster(inputVAT)

	var noWalletVAT int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(vat_amount), 0) FROM expenses
		 WHERE wallet_id IS NULL AND branch_id IS NULL AND vat_amount > 0
		   AND date(spent_at, 'localtime') BETWEEN ? AND ?`,
		from, to).Scan(&sum.InputNoWalletCount, &noWalletVAT); err != nil {
		return VATSummary{}, fmt.Errorf("vat report wallet-less expenses: %w", err)
	}
	sum.InputNoWalletVAT = money.Piaster(noWalletVAT)

	sum.NetVAT = sum.OutputVAT - sum.InputVAT
	return sum, nil
}
