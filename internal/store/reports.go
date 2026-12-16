package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"time"

	"printflow-go/internal/money"
)

// Reports (Stage 7, Task 30): equal-period comparison + monthly
// summary, fixing audit B6 (December's 31 days were compared against
// November 1-10) and B8 (collections total had a 5,861.34 gap against
// its components).
//
// Everything is recomputed from source rows — invoice lines
// (qty x unit_price, never the stored line_total), pricing_json cost,
// expense rows, movement rows. No stored total is read and no cost is
// invented: a line whose pricing_json carries no usable true cost
// (pricingJSONCost) is counted as cost-unknown and excluded
// from profit, with its count and subtotal reported so the
// exclusion is visible, not silent.
//
// Periods are inclusive calendar dates (YYYY-MM-DD). A row belongs to
// the period when its server-local calendar day —
// date(created_at, 'localtime'), the same convention the
// invoices/month limit uses — falls between from and to inclusive.
// Expenses use spent_at the same way. Branch-scoped unless the scope
// is cross-branch (branches.cross): invoices, movements, wallets and
// employees filter on their branch_id; an expense inherits its branch
// from its wallet (MT7), so a wallet-less expense belongs to no branch
// — it joins the total only in cross-branch scope and is always
// reported separately (ExpensesNoWallet*) so it is never silently
// dropped in a branch view or double-counted across branches.

// reportDateLayout is the one date format reports accept and return.
const reportDateLayout = "2006-01-02"

// parseReportPeriod validates an inclusive from..to pair of real
// YYYY-MM-DD dates with from <= to.
func parseReportPeriod(from, to string) (time.Time, time.Time, error) {
	f, err := time.Parse(reportDateLayout, from)
	if err != nil {
		return time.Time{}, time.Time{}, validationErrorf("تاريخ البداية مش صح — اكتبه بصيغة سنة-شهر-يوم")
	}
	t, err := time.Parse(reportDateLayout, to)
	if err != nil {
		return time.Time{}, time.Time{}, validationErrorf("تاريخ النهاية مش صح — اكتبه بصيغة سنة-شهر-يوم")
	}
	if t.Before(f) {
		return time.Time{}, time.Time{}, validationErrorf("تاريخ البداية لازم يكون قبل تاريخ النهاية أو زيّه")
	}
	return f, t, nil
}

// ComparisonPeriod returns the previous period with EXACTLY the same
// number of days as from..to (audit B6): it ends the day before from
// and starts (length-1) days before that. Inclusive both ends, so
// Dec 1-31 (31 days) compares against Oct 31-Nov 30 — not Nov 1-30
// (30 days) and never Nov 1-10.
func ComparisonPeriod(from, to string) (prevFrom, prevTo string, err error) {
	f, t, err := parseReportPeriod(from, to)
	if err != nil {
		return "", "", err
	}
	days := int(t.Sub(f).Hours()/24) + 1
	prevToT := f.AddDate(0, 0, -1)
	prevFromT := prevToT.AddDate(0, 0, -(days - 1))
	return prevFromT.Format(reportDateLayout), prevToT.Format(reportDateLayout), nil
}

// CollectionComponent is one named slice of the period's wallet
// movements. Amount is signed (in positive, out negative) so the
// components sum exactly to CollectionsTotal — a gap like B8's is
// impossible by construction: every movement in the period falls in
// exactly one component.
type CollectionComponent struct {
	Name   string
	Count  int
	Amount money.Piaster // signed
}

// WalletReconciliation is one wallet's period reconciliation:
// StartBalance (opening + every movement before the period) +
// PeriodIn - PeriodOut = EndBalance. CurrentBalance is the treasury
// definition (opening + all in - all out, walletBalanceExpr), which
// differs from EndBalance when movements exist after the period.
type WalletReconciliation struct {
	WalletID       int64
	Name           string
	Kind           string
	BranchID       int64
	Opening        money.Piaster
	StartBalance   money.Piaster
	PeriodIn       money.Piaster
	PeriodOut      money.Piaster
	EndBalance     money.Piaster
	CurrentBalance money.Piaster
}

// TopCustomer is one customer's finalised-invoice total in the
// period. Invoices with no customer link (customer_id NULL) are
// excluded — the list is honestly empty when none are linked.
type TopCustomer struct {
	Name         string
	InvoiceCount int
	Grand        money.Piaster // net after discount + per-invoice VAT
}

// TopService is one invoice-line label's period total: the gross
// line sum (qty x unit_price), BEFORE discount and VAT — unlike
// SalesSubtotal, which is net of discount. The discount is
// per-invoice and is never allocated back to lines/services, so no
// net-of-discount per-service figure exists; the page labels the
// column «المبيعات قبل الخصم والضريبة» to keep the two apart.
type TopService struct {
	Label     string
	LineCount int
	Amount    money.Piaster
}

// EmployeePerformance is one employee's assigned-order count (all
// assigned orders, not just the report period — orders carry no
// completion date to period-filter honestly; the page labels it as
// such). The count joins through the employees.user_id link only
// (Task 32): Linked is false for an unlinked employee, whose count
// the page shows as —, never a coinciding user id's orders.
type EmployeePerformance struct {
	EmployeeID int64
	Name       string
	OrderCount int
	Linked     bool
}

// AssigneePerformance is one login USER's assigned-order count
// (all assigned orders in scope, not just the report period — orders
// carry no completion date to period-filter honestly; the page labels
// it as such). It is a user-account figure, NOT an employee figure:
// it is never joined onto an employee by numeric id equality
// (FIX-EMP-COUNT). See AssigneeOrderCounts.
type AssigneePerformance struct {
	UserID     int64
	Name       string
	OrderCount int
}

// MonthlySummary is the whole report for one inclusive period. All
// money is int64 piasters in the BASE currency: foreign-currency
// invoices convert at their snapshot rate (per invoice for
// discount/VAT/grand, per line for TopServices/CostUnknownSubtotal
// and the cost-known subtotal behind GrossProfit).
//
// Period basis: invoices are selected by their own date (the
// original invoice's month), and POS refunds against an invoice
// follow that invoice — they are deducted in the invoice's period
// at their ex-VAT share (POSRefunds below), whenever the refund
// itself happened. A refund recorded in a later month is therefore
// NOT charged to that later month; re-running the invoice month's
// report after the refund restates that month's gross profit.
type MonthlySummary struct {
	From string
	To   string

	// Sales: finalised invoices in the period, recomputed per
	// invoice from its lines exactly like InvoiceTotals (discount
	// subtracted per invoice, VAT 14% of each invoice's net,
	// half-up), then summed. SalesSubtotal is the net after
	// discount plus any stored POS fee (revenue before VAT, never
	// in the VAT base), so SalesSubtotal + VAT == SalesGrand;
	// SalesDiscount
	// is the period's total discount amount.
	InvoiceCount  int
	SalesDiscount money.Piaster
	SalesSubtotal money.Piaster
	VAT           money.Piaster
	SalesGrand    money.Piaster
	AvgOrder      money.Piaster // SalesGrand / InvoiceCount, 0 when none

	// Cost/profit on the same effective-cost basis as job
	// profitability (JobProfitability): the pricing_json TRUE cost
	// (pricingJSONCost: the line's total cost as the calculators
	// record it — not per unit; an external line's margin is
	// profit, never cost) PLUS BOM material actually deducted
	// (stock_consumptions snapshot), with the paper_cost_piasters
	// part of the pricing cost removed only where deducted
	// material replaced it (same line first, then the invoice's
	// remaining material as the cap) — paper is neither counted
	// twice nor made to vanish. A line whose cost is known either
	// way (pricing record or a BOM deduction) is cost-known; a
	// line with neither is unknown: counted, subtotalled
	// (CostUnknownSubtotal is their GROSS line sum, before discount
	// and VAT, like TopService.Amount), and excluded from
	// GrossProfit — never silently zeroed into it. CostKnown is
	// the effective cost (material + other) of the cost-known
	// lines. GrossProfit = (cost-known lines' gross subtotal)
	// - CostKnown - the cost-known share of the discount
	// - POSRefunds + the cost-known share of POS fees, each
	// allocated per invoice by the cost-known lines' share of
	// the invoice gross (summarySales) — exact when every line's
	// cost is known, where it then equals job profitability's
	// profit for the same invoices. VAT is not revenue and never
	// enters profit.
	CostKnown money.Piaster
	// POSRefunds is the ex-VAT share of POS refunds against the
	// period's invoices that was deducted from GrossProfit: the
	// same refundExVAT basis as job profitability, allocated to
	// cost-known lines by their share of each invoice's gross
	// (like the discount), so with every line cost-known monthly
	// gross equals job profitability profit exactly.
	//
	// Basis: the ORIGINAL INVOICE's period, not the refund's.
	// Every refund recorded against a period invoice counts here
	// regardless of the refund's own date — a partial refund in
	// the invoice month and another in a later month both deduct
	// from the invoice month, and the later month (which has no
	// such invoice) is charged neither. The refund subquery in
	// summarySales therefore deliberately has no date filter.
	POSRefunds            money.Piaster
	CostKnownLines        int
	CostUnknownLines      int
	CostUnknownSubtotal   money.Piaster
	GrossProfit           money.Piaster
	NetAfterExpenses      money.Piaster // GrossProfit - ExpensesTotal
	ExpensesTotal         money.Piaster
	ExpensesCount         int
	ExpensesNoWalletTotal money.Piaster // subset spent with no wallet
	ExpensesNoWalletCount int

	// Collections: every wallet movement in the period, in named
	// signed components summing to CollectionsTotal (net).
	// CollectionsIn/Out are the unsigned direction totals.
	Collections      []CollectionComponent
	CollectionsTotal money.Piaster
	CollectionsIn    money.Piaster
	CollectionsOut   money.Piaster

	Wallets      []WalletReconciliation
	TopCustomers []TopCustomer
	TopServices  []TopService
	Employees    []EmployeePerformance
	Assignees    []AssigneePerformance
}

// MonthlySummary computes the report for the inclusive period
// from..to under the branch scope sc, from source rows only.
// Invoices (and, with them, their POS refunds — see POSRefunds)
// belong to the period by the invoice's date, not the refund's.
func (s *Store) MonthlySummary(ctx context.Context, sc BranchScope, from, to string) (MonthlySummary, error) {
	if _, _, err := parseReportPeriod(from, to); err != nil {
		return MonthlySummary{}, err
	}
	sum := MonthlySummary{From: from, To: to}
	if err := s.summarySales(ctx, sc, from, to, &sum); err != nil {
		return MonthlySummary{}, err
	}
	if sum.InvoiceCount > 0 {
		sum.AvgOrder = money.Piaster(money.RoundHalfUp(int64(sum.SalesGrand), int64(sum.InvoiceCount)))
	}
	if err := s.summaryExpenses(ctx, sc, from, to, &sum); err != nil {
		return MonthlySummary{}, err
	}
	sum.NetAfterExpenses = sum.GrossProfit - sum.ExpensesTotal
	if err := s.summaryCollections(ctx, sc, from, to, &sum); err != nil {
		return MonthlySummary{}, err
	}
	if err := s.summaryWallets(ctx, sc, from, to, &sum); err != nil {
		return MonthlySummary{}, err
	}
	if err := s.summaryEmployees(ctx, sc, &sum); err != nil {
		return MonthlySummary{}, err
	}
	if err := s.summaryAssignees(ctx, sc, &sum); err != nil {
		return MonthlySummary{}, err
	}
	return sum, nil
}

// summarySales fills the sales, cost/profit, top-customer and
// top-service fields from finalised invoices and their lines.
func (s *Store) summarySales(ctx context.Context, sc BranchScope, from, to string, sum *MonthlySummary) error {
	scopeClause := ""
	var scopeArgs []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		scopeClause = " AND i." + clause
		scopeArgs = cargs
	}

	// Finalised invoices in the period (count + customer link). A
	// finalised invoice always has lines (Finalise guard), but the
	// count comes from the invoice rows themselves, not the lines.
	// The refund subquery sums ALL refunds against the invoice with
	// no date filter on purpose: refunds belong to the original
	// invoice's period even when refunded in a later month (see
	// POSRefunds), so the refund month is never charged.
	type invoiceRef struct {
		customerID   int64
		customerName string
		subtotal     int64 // gross, before discount
		discountPct  int
		fee          int64 // stored POS surcharge (migration 042)
		vatBps       int   // invoice VAT snapshot (migration 051)
		rateMicro    int64 // invoice exchange-rate snapshot (migration 052)
		refunded     int64 // POS refunds against the invoice (incl VAT+fee)
		knownGross   int64 // cost-known lines' gross, base currency
		grossBase    int64 // all lines' gross, base currency
	}
	invoices := map[int64]*invoiceRef{}
	rows, err := s.db.QueryContext(ctx,
		`SELECT i.id, i.customer_id, COALESCE(c.name, ''), i.discount_pct, i.fee_amount, i.vat_bps, i.exchange_rate_micro,
		        COALESCE((SELECT SUM(amount) FROM pos_sales WHERE invoice_id = i.id AND kind = 'refund'), 0)
		 FROM invoices i LEFT JOIN customers c ON c.id = i.customer_id
		 WHERE i.status = ? AND date(i.created_at, 'localtime') BETWEEN ? AND ?`+scopeClause,
		append([]any{InvoiceStatusFinalised, from, to}, scopeArgs...)...)
	if err != nil {
		return fmt.Errorf("report invoices: %w", err)
	}
	for rows.Next() {
		var id int64
		var customerID sql.NullInt64
		ref := &invoiceRef{}
		if err := rows.Scan(&id, &customerID, &ref.customerName, &ref.discountPct, &ref.fee, &ref.vatBps, &ref.rateMicro, &ref.refunded); err != nil {
			rows.Close()
			return fmt.Errorf("scan report invoice: %w", err)
		}
		ref.customerID = customerID.Int64
		invoices[id] = ref
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("report invoices: %w", err)
	}
	rows.Close()
	sum.InvoiceCount = len(invoices)

	// Lines of those invoices: subtotals, cost, top services — all
	// recomputed from qty x unit_price, pricing_json and the BOM
	// material actually deducted per line (stock_consumptions).
	services := map[string]*TopService{}
	var knownSubtotal int64
	// Per-invoice effective-cost accumulator, mirroring
	// JobProfitability: pricing cost, paper replaced by same-line
	// material, remaining paper awaiting the invoice material cap,
	// and total material deducted on the invoice.
	type costAcc struct {
		cost           int64
		replaced       int64
		remainingPaper int64
		material       int64
	}
	accByInvoice := map[int64]*costAcc{}
	lineRows, err := s.db.QueryContext(ctx,
		`SELECT l.invoice_id, l.label, l.qty, l.unit_price, l.pricing_json,
		        COALESCE((SELECT SUM(total_cost) FROM stock_consumptions WHERE invoice_line_id = l.id), 0),
		        (SELECT COUNT(*) FROM stock_consumptions WHERE invoice_line_id = l.id)
		 FROM invoice_lines l JOIN invoices i ON i.id = l.invoice_id
		 WHERE i.status = ? AND date(i.created_at, 'localtime') BETWEEN ? AND ?`+scopeClause,
		append([]any{InvoiceStatusFinalised, from, to}, scopeArgs...)...)
	if err != nil {
		return fmt.Errorf("report invoice lines: %w", err)
	}
	defer lineRows.Close()
	for lineRows.Next() {
		var invoiceID int64
		var label, pricingJSON string
		var qty int
		var unitPrice, lineMaterial int64
		var consumptions int
		if err := lineRows.Scan(&invoiceID, &label, &qty, &unitPrice, &pricingJSON, &lineMaterial, &consumptions); err != nil {
			return fmt.Errorf("scan report line: %w", err)
		}
		lineSubtotal := int64(qty) * unitPrice
		// Report figures are base currency: the line subtotal is in
		// the invoice's currency, so convert it per line at the
		// invoice's snapshot rate (migration 052) for every
		// line-derived aggregate below. ref.subtotal stays in
		// invoice currency — discount/VAT derive from it per
		// invoice and convert once, below. pricing_json cost is
		// already base (paper/external cost), never converted.
		lineBase := money.Piaster(lineSubtotal)
		if ref := invoices[invoiceID]; ref != nil {
			ref.subtotal += lineSubtotal
			lineBase = money.ConvertMinor(lineBase, ref.rateMicro)
			ref.grossBase += int64(lineBase)
		}
		svc := services[label]
		if svc == nil {
			svc = &TopService{Label: label}
			services[label] = svc
		}
		svc.LineCount++
		svc.Amount += lineBase
		cost, costOK := pricingJSONCost(pricingJSON)
		if !costOK && consumptions == 0 {
			// No pricing cost and no BOM deduction: honestly
			// unknown, excluded from profit with its subtotal
			// reported — never counted at zero cost.
			sum.CostUnknownLines++
			sum.CostUnknownSubtotal += lineBase
			continue
		}
		sum.CostKnownLines++
		knownSubtotal += int64(lineBase)
		if ref := invoices[invoiceID]; ref != nil {
			ref.knownGross += int64(lineBase)
		}
		acc := accByInvoice[invoiceID]
		if acc == nil {
			acc = &costAcc{}
			accByInvoice[invoiceID] = acc
		}
		acc.material += lineMaterial
		if costOK {
			acc.cost += cost
			var record struct {
				PaperCostPiasters *int64 `json:"paper_cost_piasters"`
			}
			if err := json.Unmarshal([]byte(pricingJSON), &record); err == nil &&
				record.PaperCostPiasters != nil && *record.PaperCostPiasters > 0 {
				paper := *record.PaperCostPiasters
				if paper > cost {
					paper = cost // paper is part of cost; never remove more
				}
				replaced := paper
				if lineMaterial < replaced {
					replaced = lineMaterial
				}
				if replaced < 0 {
					replaced = 0
				}
				acc.replaced += replaced
				acc.remainingPaper += paper - replaced
			}
		}
	}
	if err := lineRows.Err(); err != nil {
		return fmt.Errorf("report invoice lines: %w", err)
	}
	// Effective known cost per invoice: material deducted + other
	// (pricing) cost less paper that material replaced, capped at
	// the material actually deducted — JobProfitability's rule.
	for _, acc := range accByInvoice {
		pool := acc.material - acc.replaced
		if pool < 0 {
			pool = 0
		}
		extra := acc.remainingPaper
		if pool < extra {
			extra = pool
		}
		sum.CostKnown += money.Piaster(acc.material + acc.cost - acc.replaced - extra)
	}
	sum.GrossProfit = money.Piaster(knownSubtotal) - sum.CostKnown

	// Per-invoice discount + VAT (InvoiceTotals semantics), then
	// aggregate; top customers from the same per-invoice grand
	// totals. The discount is revenue given up, so its cost-known
	// share comes off GrossProfit; POS refunds likewise at their
	// ex-VAT share (refundExVAT, job profitability's basis),
	// allocated by the same known-gross ratio.
	customers := map[int64]*TopCustomer{}
	for _, ref := range invoices {
		totals := TotalsWithFeeVAT(money.Piaster(ref.subtotal), ref.discountPct, money.Piaster(ref.fee), ref.vatBps)
		// Reports are base-currency: convert this invoice's
		// components at its snapshot rate. Grand and VAT convert
		// directly; subtotal is derived (grand - VAT) so the
		// SalesSubtotal + VAT == SalesGrand invariant holds exact.
		grandBase := money.ConvertMinor(totals.Grand, ref.rateMicro)
		vatBase := money.ConvertMinor(totals.VAT, ref.rateMicro)
		discountBase := money.ConvertMinor(totals.Discount, ref.rateMicro)
		sum.SalesDiscount += discountBase
		// Allocate discount + refunds to cost-known lines by their
		// share of the invoice gross (knownGrossShare).
		sum.GrossProfit -= knownGrossShare(discountBase, ref.knownGross, ref.grossBase)
		revenue := money.ConvertMinor(totals.Net+totals.Fee, ref.rateMicro)
		refundShare := knownGrossShare(refundExVAT(money.Piaster(ref.refunded), revenue, grandBase), ref.knownGross, ref.grossBase)
		sum.POSRefunds += refundShare
		sum.GrossProfit -= refundShare
		// The POS fee is revenue before VAT (never in the VAT base),
		// so it joins SalesSubtotal and the invariant
		// SalesSubtotal + VAT == SalesGrand holds; with no cost of
		// its own it is also gross profit, like the grossed-up fee
		// line it replaced — allocated to cost-known lines by the
		// same share as discount/refunds.
		sum.SalesSubtotal += grandBase - vatBase
		sum.VAT += vatBase
		sum.SalesGrand += grandBase
		sum.GrossProfit += knownGrossShare(money.ConvertMinor(totals.Fee, ref.rateMicro), ref.knownGross, ref.grossBase)
		if ref.customerID > 0 {
			top := customers[ref.customerID]
			if top == nil {
				top = &TopCustomer{Name: ref.customerName}
				customers[ref.customerID] = top
			}
			top.InvoiceCount++
			top.Grand += grandBase
		}
	}
	for _, top := range customers {
		sum.TopCustomers = append(sum.TopCustomers, *top)
	}
	sort.Slice(sum.TopCustomers, func(i, j int) bool {
		if sum.TopCustomers[i].Grand != sum.TopCustomers[j].Grand {
			return sum.TopCustomers[i].Grand > sum.TopCustomers[j].Grand
		}
		return sum.TopCustomers[i].Name < sum.TopCustomers[j].Name
	})
	if len(sum.TopCustomers) > 5 {
		sum.TopCustomers = sum.TopCustomers[:5]
	}
	for _, svc := range services {
		sum.TopServices = append(sum.TopServices, *svc)
	}
	sort.Slice(sum.TopServices, func(i, j int) bool {
		if sum.TopServices[i].Amount != sum.TopServices[j].Amount {
			return sum.TopServices[i].Amount > sum.TopServices[j].Amount
		}
		return sum.TopServices[i].Label < sum.TopServices[j].Label
	})
	if len(sum.TopServices) > 5 {
		sum.TopServices = sum.TopServices[:5]
	}
	return nil
}

// knownGrossShare allocates an invoice-level amount (discount,
// ex-VAT refunds, POS fee) to the invoice's cost-known lines by
// their share of the invoice gross, half-up and capped at the
// whole amount. MonthlySummary and JobProfitability share it so
// both reports exclude unknown-cost lines on exactly the same
// basis: no known lines (knownGross 0) means no share at all.
func knownGrossShare(amount money.Piaster, knownGross, grossBase int64) money.Piaster {
	if amount <= 0 || knownGross <= 0 || grossBase <= 0 {
		return 0
	}
	if knownGross >= grossBase {
		return amount
	}
	// big.Int: amount x knownGross overflows int64 on large
	// invoices (same care as refundExVAT).
	num := big.NewInt(int64(amount))
	num.Mul(num, big.NewInt(knownGross))
	den := big.NewInt(grossBase)
	num.Add(num, new(big.Int).Div(den, big.NewInt(2))) // half-up
	share := money.Piaster(new(big.Int).Div(num, den).Int64())
	if share > amount {
		return amount
	}
	return share
}

// pricingJSONCost extracts the line's TRUE total cost from
// pricing_json. Present only when the cost is a non-negative integer
// (the calculators' record); '{}', a missing field, a malformed
// document or a negative/fractional value is honestly unknown.
//
// External lines: the true cost is external_cost_piasters (what was
// paid outside). Historical records stored cost_piasters already
// inflated by the margin — the margin is profit, never cost — so it
// is derived back out here and no backfill is needed (same rule as
// ListExternalCosts). New records store the true cost in both fields.
// An external record with no usable external_cost_piasters falls back
// to cost_piasters (older/manual records), exactly like
// ListExternalCosts.
func pricingJSONCost(pricingJSON string) (int64, bool) {
	var record struct {
		Tab                  string `json:"tab"`
		CostPiasters         *int64 `json:"cost_piasters"`
		ExternalCostPiasters *int64 `json:"external_cost_piasters"`
	}
	if err := json.Unmarshal([]byte(pricingJSON), &record); err != nil {
		return 0, false
	}
	if record.Tab == "external" && record.ExternalCostPiasters != nil &&
		*record.ExternalCostPiasters >= 0 {
		return *record.ExternalCostPiasters, true
	}
	if record.CostPiasters == nil || *record.CostPiasters < 0 {
		return 0, false
	}
	return *record.CostPiasters, true
}

// summaryExpenses fills the expense fields. Branch scope uses the
// effective branch COALESCE(wallet branch, expenses.branch_id)
// (MT7 + migration 048, same rule as ListExpenses); tenant-level
// expenses (no wallet, no branch) join the total only cross-branch
// and are always reported as their own subset.
func (s *Store) summaryExpenses(ctx context.Context, sc BranchScope, from, to string, sum *MonthlySummary) error {
	query := `SELECT COUNT(*), COALESCE(SUM(e.amount), 0)
		FROM expenses e LEFT JOIN wallets w ON w.id = e.wallet_id
		WHERE date(e.spent_at, 'localtime') BETWEEN ? AND ?`
	args := []any{from, to}
	if !sc.CrossBranch {
		query += " AND COALESCE(w.branch_id, e.branch_id) = ?"
		args = append(args, sc.BranchID)
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&sum.ExpensesCount, &total); err != nil {
		return fmt.Errorf("report expenses: %w", err)
	}
	sum.ExpensesTotal = money.Piaster(total)

	var noWallet int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(amount), 0) FROM expenses
		 WHERE wallet_id IS NULL AND branch_id IS NULL AND date(spent_at, 'localtime') BETWEEN ? AND ?`,
		from, to).Scan(&sum.ExpensesNoWalletCount, &noWallet); err != nil {
		return fmt.Errorf("report wallet-less expenses: %w", err)
	}
	sum.ExpensesNoWalletTotal = money.Piaster(noWallet)
	return nil
}

// summaryCollections fills the B8 components: every movement in the
// period classified by kind and label source. The expense source is
// the 'مصروف: ' label prefix AddExpense writes — movements carry no
// source column or expense FK, so the prefix is the only marker the
// schema has (a manual movement typed with that prefix would land in
// the expense component; documented, not hidden). All three
// components are always listed, zero included, and their signed sum
// is CollectionsTotal by construction.
func (s *Store) summaryCollections(ctx context.Context, sc BranchScope, from, to string, sum *MonthlySummary) error {
	query := `SELECT kind,
			CASE WHEN kind = 'out' AND label LIKE 'مصروف: %' THEN 'expense' ELSE 'manual' END,
			COUNT(*), COALESCE(SUM(amount), 0)
		FROM movements
		WHERE date(created_at, 'localtime') BETWEEN ? AND ?`
	args := []any{from, to}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	query += " GROUP BY kind, 2"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("report collections: %w", err)
	}
	defer rows.Close()

	components := []CollectionComponent{
		{Name: "وارد يدوي"},
		{Name: "صادر مصروفات"},
		{Name: "صادر يدوي"},
	}
	for rows.Next() {
		var kind, source string
		var count int
		var amount int64
		if err := rows.Scan(&kind, &source, &count, &amount); err != nil {
			return fmt.Errorf("scan report collection: %w", err)
		}
		switch {
		case kind == MovementIn:
			components[0].Count += count
			components[0].Amount += money.Piaster(amount)
			sum.CollectionsIn += money.Piaster(amount)
		case source == "expense":
			components[1].Count += count
			components[1].Amount -= money.Piaster(amount)
			sum.CollectionsOut += money.Piaster(amount)
		default:
			components[2].Count += count
			components[2].Amount -= money.Piaster(amount)
			sum.CollectionsOut += money.Piaster(amount)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report collections: %w", err)
	}
	sum.Collections = components
	for _, c := range components {
		sum.CollectionsTotal += c.Amount
	}
	return nil
}

// summaryWallets fills the per-wallet reconciliation, reusing the
// treasury balance definition for CurrentBalance.
func (s *Store) summaryWallets(ctx context.Context, sc BranchScope, from, to string, sum *MonthlySummary) error {
	query := `SELECT w.id, w.name, w.kind, w.opening_balance, w.branch_id,
			` + walletBalanceExpr + `,
			COALESCE((SELECT SUM(CASE m.kind WHEN 'in' THEN m.amount ELSE -m.amount END)
				FROM movements m WHERE m.wallet_id = w.id
				AND date(m.created_at, 'localtime') < ?), 0),
			COALESCE((SELECT SUM(m.amount) FROM movements m WHERE m.wallet_id = w.id
				AND m.kind = 'in'
				AND date(m.created_at, 'localtime') BETWEEN ? AND ?), 0),
			COALESCE((SELECT SUM(m.amount) FROM movements m WHERE m.wallet_id = w.id
				AND m.kind = 'out'
				AND date(m.created_at, 'localtime') BETWEEN ? AND ?), 0)
		FROM wallets w`
	args := []any{from, from, to, from, to}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " WHERE w." + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY w.id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("report wallets: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var w WalletReconciliation
		var opening, current, pre, periodIn, periodOut int64
		if err := rows.Scan(&w.WalletID, &w.Name, &w.Kind, &opening, &w.BranchID,
			&current, &pre, &periodIn, &periodOut); err != nil {
			return fmt.Errorf("scan report wallet: %w", err)
		}
		w.Opening = money.Piaster(opening)
		w.StartBalance = money.Piaster(opening + pre)
		w.PeriodIn = money.Piaster(periodIn)
		w.PeriodOut = money.Piaster(periodOut)
		w.EndBalance = w.StartBalance + w.PeriodIn - w.PeriodOut
		w.CurrentBalance = money.Piaster(current)
		sum.Wallets = append(sum.Wallets, w)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report wallets: %w", err)
	}
	return nil
}

// summaryEmployees fills employee performance from the branch-scoped
// employee list, counts joined through employees.user_id only
// (Task 32): an unlinked employee is Linked=false (shown as —),
// never credited with a coinciding user id's orders.
func (s *Store) summaryEmployees(ctx context.Context, sc BranchScope, sum *MonthlySummary) error {
	employees, err := s.ListEmployees(ctx, sc)
	if err != nil {
		return err
	}
	for _, emp := range employees {
		sum.Employees = append(sum.Employees, EmployeePerformance{
			EmployeeID: emp.ID,
			Name:       emp.Name,
			OrderCount: emp.OrderCount,
			Linked:     emp.UserID != 0,
		})
	}
	sort.Slice(sum.Employees, func(i, j int) bool {
		if sum.Employees[i].OrderCount != sum.Employees[j].OrderCount {
			return sum.Employees[i].OrderCount > sum.Employees[j].OrderCount
		}
		return sum.Employees[i].Name < sum.Employees[j].Name
	})
	return nil
}

// summaryAssignees fills assignee (user-account) performance from
// AssigneeOrderCounts under the branch scope. Deliberately NOT
// employees: joining user counts onto employee rows by numeric id
// equality attributed one person's orders to another (FIX-EMP-COUNT).
func (s *Store) summaryAssignees(ctx context.Context, sc BranchScope, sum *MonthlySummary) error {
	counts, err := s.AssigneeOrderCounts(ctx, sc)
	if err != nil {
		return err
	}
	for _, c := range counts {
		sum.Assignees = append(sum.Assignees, AssigneePerformance{
			UserID:     c.UserID,
			Name:       c.Name,
			OrderCount: c.OrderCount,
		})
	}
	return nil
}
