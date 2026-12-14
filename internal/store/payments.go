// Partial payments, aging buckets and customer statements
// (Stage 10, Task F4).
//
// Money is int64 piasters. An invoice's balance is ALWAYS computed —
// grand total (lines - discount + 14% VAT on the net, the
// InvoiceTotals rule) minus
// SUM(payments.amount) — never a stored column, so it cannot drift
// from the payment rows. Only a finalised invoice can receive a
// payment; amount must be > 0 and <= the remaining balance
// (overpayment is rejected, never clamped or stored as credit).
//
// The overpayment guard lives inside the INSERT statement itself
// (INSERT ... SELECT ... WHERE amount <= grand - paid), evaluated
// under SQLite's write lock, so two concurrent payments that each
// fit alone cannot both land and overpay together. When a treasury
// wallet is named, the matching 'in' movement (treasury.go's
// reserved hook) and the activity row commit in the same
// transaction as the payment — all or nothing. The wallet must be
// in the invoice's branch.
//
// Aging is by finalise date (there is no invoice due-date column):
// the latest invoice.finalise activity row, falling back to
// invoices.created_at — the same issued-at definition follow-ups
// use. Buckets by whole days since finalising: current <= 30,
// d30 31–60, d60 61–90, d90plus > 90. Only finalised invoices with
// a positive balance age; the buckets sum to total receivables.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"printflow-go/internal/money"
)

// Payment methods (migration 033 CHECK). Stable codes; the UI
// translates them.
const (
	PaymentMethodCash  = "cash"
	PaymentMethodBank  = "bank"
	PaymentMethodCard  = "card"
	PaymentMethodOther = "other"
)

// PaymentMethodLabel is the Arabic display name of a method code.
func PaymentMethodLabel(method string) string {
	switch method {
	case PaymentMethodCash:
		return "كاش"
	case PaymentMethodBank:
		return "تحويل بنكي"
	case PaymentMethodCard:
		return "كارت"
	default:
		return "أخرى"
	}
}

// Pay statuses, derived from paid vs grand — never stored.
const (
	PayStatusUnpaid  = "unpaid"
	PayStatusPartial = "partial"
	PayStatusPaid    = "paid"
)

// PayStatus derives an invoice's pay status from what was paid
// against its grand total.
func PayStatus(paid, grand money.Piaster) string {
	if grand <= 0 || paid >= grand {
		return PayStatusPaid
	}
	if paid <= 0 {
		return PayStatusUnpaid
	}
	return PayStatusPartial
}

// PayStatusLabel is the Arabic display name of a pay status.
func PayStatusLabel(status string) string {
	switch status {
	case PayStatusPaid:
		return "مدفوعة بالكامل"
	case PayStatusPartial:
		return "مدفوعة جزئيًا"
	default:
		return "غير مدفوعة"
	}
}

// ErrOverpayment is returned when a payment exceeds the invoice's
// remaining balance (including any payment on a settled invoice).
// Nothing is stored.
var ErrOverpayment = errors.New("الدفعة أكبر من المتبقي على الفاتورة")

// Payment is one payment row against a finalised invoice.
type Payment struct {
	ID        int64
	PublicID  string
	InvoiceID int64
	BranchID  int64
	// Amount is BASE-currency minor units (treasury/reports);
	// AmountCurrency is what was handed over in CurrencyCode
	// ("" = base, then the two are equal). Migration 052.
	Amount            money.Piaster
	AmountCurrency    money.Piaster
	CurrencyCode      string
	ExchangeRateMicro int64
	Method            string
	WalletID          int64 // 0 = no treasury wallet named
	PaidAt            string
	CreatedBy         int64
}

// RecordPaymentInput is one payment to record. Method "" means
// cash. WalletID 0 records no treasury movement. PaidAt zero means
// now (a late-recorded payment may be backdated). ActorID 0 skips
// the activity row (seed/test).
type RecordPaymentInput struct {
	InvoiceID int64
	// Amount is in CurrencyCode minor units ("" = base currency).
	Amount       money.Piaster
	CurrencyCode string
	Method       string
	WalletID     int64
	PaidAt       time.Time
	ActorID      int64
	// resolved by RecordPaymentWith: base amount + rate snapshot.
	amountBase        money.Piaster
	exchangeRateMicro int64
}

// SQL fragments for an invoices row aliased i. The grand-total
// expression mirrors InvoiceTotals/TotalsWithFee exactly: gross from
// stored lines, discount amount RoundHalfUp(gross*discount_pct, 100)
// subtracted, VAT 14% of the net rounded half up — (x*n + 50) / 100
// is RoundHalfUp(x*n, 100) for the non-negative values the line and
// discount_pct CHECKs guarantee, in SQLite integer arithmetic — plus
// the stored POS fee_amount (migration 042, 0 for non-POS rows).
// With discount_pct = 0 and fee_amount = 0 this is the old expression.
const invoiceSubtotalExpr = `COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines
	                 WHERE invoice_id = i.id), 0)`
const invoiceDiscountExpr = `((` + invoiceSubtotalExpr + ` * i.discount_pct + 50) / 100)`
const invoiceNetExpr = `(` + invoiceSubtotalExpr + ` - ` + invoiceDiscountExpr + `)`
const invoiceGrandExpr = `(` + invoiceNetExpr + ` + (` + invoiceNetExpr + ` * i.vat_bps + 5000) / 10000 + i.fee_amount)`

// invoiceGrandBaseExpr is the grand total converted to BASE minor
// units at the invoice's snapshot rate — money.ConvertMinor in SQL:
// RoundHalfUp(grand * rate_micro, 1e6). Balances, payment guards,
// customer debt and aging are all base-currency (payments.amount is
// base), so they use this; invoice-currency display uses the plain
// grand. Exact while grand*rate_micro < 9.22e18 (see ConvertMinor).
const invoiceGrandBaseExpr = `((` + invoiceGrandExpr + ` * i.exchange_rate_micro + 500000) / 1000000)`
const invoicePaidExpr = `COALESCE((SELECT SUM(amount) FROM payments
	                 WHERE invoice_id = i.id), 0)`

// invoiceIssuedAtExpr is when invoice i was finalised: the latest
// invoice.finalise activity row, falling back to the draft's
// created_at only when no finalise row exists (shared by follow-ups
// and aging so the two can never disagree).
const invoiceIssuedAtExpr = `COALESCE((SELECT MAX(a.created_at) FROM activity_log a
	                     WHERE a.action = 'invoice.finalise'
	                       AND a.entity = 'invoice'
	                       AND a.entity_public_id = i.public_id),
	                    i.created_at)`

// RecordPayment records a cash payment of amount piasters against a
// finalised invoice and returns the remaining balance. It is the
// plan's F4 signature; RecordPaymentWith is the full form.
func (s *Store) RecordPayment(ctx context.Context, invoiceID int64, amount money.Piaster) (money.Piaster, error) {
	_, balance, err := s.RecordPaymentWith(ctx, RecordPaymentInput{
		InvoiceID: invoiceID, Amount: amount, Method: PaymentMethodCash,
	})
	return balance, err
}

// resolvePaymentCurrency converts in.Amount (payment-currency minor
// units) to base minor units. Base payment: identity. Payment in
// the invoice's own currency: the invoice's snapshot rate, so
// paying the exact invoice grand closes the balance to zero.
// Any other registered currency: its current rate, snapshotted on
// the payment row. Unknown currency: ErrCurrencyNotFound, nothing
// stored.
func (s *Store) resolvePaymentCurrency(ctx context.Context, in *RecordPaymentInput) error {
	code := strings.ToUpper(strings.TrimSpace(in.CurrencyCode))
	org, err := s.OrgSettings(ctx)
	if err != nil {
		return err
	}
	if code == "" || code == org.BaseCurrency {
		in.CurrencyCode = ""
		in.amountBase = in.Amount
		in.exchangeRateMicro = money.RateMicroUnit
		return nil
	}
	var invCode string
	var invRate int64
	err = s.db.QueryRowContext(ctx,
		"SELECT currency_code, exchange_rate_micro FROM invoices WHERE id = ?", in.InvoiceID,
	).Scan(&invCode, &invRate)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvoiceNotFound
	}
	if err != nil {
		return fmt.Errorf("payment invoice currency: %w", err)
	}
	rate := invRate
	if code != invCode {
		cur, err := s.CurrencyByCode(ctx, code)
		if err != nil {
			return err
		}
		rate = cur.RateMicro
	}
	in.CurrencyCode = code
	in.exchangeRateMicro = rate
	in.amountBase = money.ConvertMinor(in.Amount, rate)
	if in.amountBase <= 0 {
		return validationErrorf("مبلغ الدفعة بعد التحويل للعملة الأساسية صغير زيادة — كبّر المبلغ")
	}
	return nil
}

// RecordPaymentWith records one payment and returns it with the
// invoice's remaining balance. Amount must be > 0 and <= the
// remaining balance; the invoice must exist and be finalised; a
// named wallet must exist and sit in the invoice's branch. The
// payment row, the wallet's 'in' movement and the activity row
// commit together or not at all.
func (s *Store) RecordPaymentWith(ctx context.Context, in RecordPaymentInput) (Payment, money.Piaster, error) {
	if in.Amount <= 0 {
		return Payment{}, 0, validationErrorf("مبلغ الدفعة يجب أن يكون أكبر من صفر")
	}
	if in.Method == "" {
		in.Method = PaymentMethodCash
	}
	switch in.Method {
	case PaymentMethodCash, PaymentMethodBank, PaymentMethodCard, PaymentMethodOther:
	default:
		return Payment{}, 0, validationErrorf("طريقة دفع غير معروفة")
	}
	if err := s.resolvePaymentCurrency(ctx, &in); err != nil {
		return Payment{}, 0, err
	}
	paidAt := in.PaidAt
	if paidAt.IsZero() {
		paidAt = time.Now()
	}
	paidAtStr := isoCutoff(paidAt)
	publicID, err := newPublicID()
	if err != nil {
		return Payment{}, 0, fmt.Errorf("generate payment public id: %w", err)
	}
	var walletArg any
	if in.WalletID > 0 {
		walletArg = in.WalletID
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Payment{}, 0, fmt.Errorf("begin record payment: %w", err)
	}
	defer tx.Rollback()
	payment, balance, err := s.recordPaymentTx(ctx, tx, in, publicID, paidAtStr, walletArg)
	if err != nil {
		return Payment{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Payment{}, 0, fmt.Errorf("commit record payment: %w", err)
	}
	return payment, balance, nil
}

// recordPaymentTx is RecordPaymentWith inside the caller's
// transaction — the POS checkout (pos.go) finalises the invoice,
// records this payment and links the shift atomically, reusing the
// guarded insert + wallet movement instead of duplicating them. The
// caller supplies the generated public id, paid-at stamp and wallet
// argument; the amount is re-validated here so no caller can reach
// the payments amount CHECK with a zero/negative payment.
func (s *Store) recordPaymentTx(ctx context.Context, tx *sql.Tx, in RecordPaymentInput, publicID, paidAtStr string, walletArg any) (Payment, money.Piaster, error) {
	if in.amountBase == 0 {
		// Direct caller (POS checkout): base-currency payment.
		in.amountBase = in.Amount
		in.exchangeRateMicro = money.RateMicroUnit
	}
	if in.Amount <= 0 || in.amountBase <= 0 {
		return Payment{}, 0, validationErrorf("مبلغ الدفعة يجب أن يكون أكبر من صفر")
	}

	// Guarded insert FIRST (no prior reads in this transaction): the
	// finalised + amount <= remaining predicates are evaluated by
	// the statement itself under the write lock.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO payments (public_id, invoice_id, branch_id, amount, method, wallet_id, paid_at, created_by, currency_code, amount_currency, exchange_rate_micro)
		 SELECT ?, i.id, i.branch_id, ?, ?, ?, ?, ?, ?, ?, ?
		   FROM invoices i
		  WHERE i.id = ? AND i.status = ?
		    AND ? <= `+invoiceGrandBaseExpr+` - `+invoicePaidExpr,
		publicID, int64(in.amountBase), in.Method, walletArg, paidAtStr, in.ActorID,
		in.CurrencyCode, int64(in.Amount), in.exchangeRateMicro,
		in.InvoiceID, InvoiceStatusFinalised, int64(in.amountBase),
	)
	if err != nil {
		return Payment{}, 0, fmt.Errorf("insert payment: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Payment{}, 0, fmt.Errorf("payment insert rows affected: %w", err)
	}
	if affected == 0 {
		var status string
		err := tx.QueryRowContext(ctx,
			"SELECT status FROM invoices WHERE id = ?", in.InvoiceID,
		).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return Payment{}, 0, ErrInvoiceNotFound
		}
		if err != nil {
			return Payment{}, 0, fmt.Errorf("read invoice %d: %w", in.InvoiceID, err)
		}
		if status != InvoiceStatusFinalised {
			return Payment{}, 0, validationErrorf("الفاتورة لسه مسودة — اقفلها الأول قبل ما تسجل دفعة")
		}
		return Payment{}, 0, ErrOverpayment
	}
	paymentID, err := res.LastInsertId()
	if err != nil {
		return Payment{}, 0, fmt.Errorf("payment row id: %w", err)
	}

	var invPublicID, invNumber string
	var branchID int64
	var grand, paid int64
	if err := tx.QueryRowContext(ctx,
		`SELECT i.public_id, COALESCE(i.number, ''), i.branch_id,
		        `+invoiceGrandBaseExpr+`, `+invoicePaidExpr+`
		   FROM invoices i WHERE i.id = ?`, in.InvoiceID,
	).Scan(&invPublicID, &invNumber, &branchID, &grand, &paid); err != nil {
		return Payment{}, 0, fmt.Errorf("read invoice after payment: %w", err)
	}

	if in.WalletID > 0 {
		var walletBranch int64
		err := tx.QueryRowContext(ctx,
			"SELECT branch_id FROM wallets WHERE id = ?", in.WalletID,
		).Scan(&walletBranch)
		if errors.Is(err, sql.ErrNoRows) {
			return Payment{}, 0, ErrWalletNotFound
		}
		if err != nil {
			return Payment{}, 0, fmt.Errorf("payment wallet lookup: %w", err)
		}
		if walletBranch != branchID {
			return Payment{}, 0, validationErrorf("المحفظة دي من فرع تاني غير فرع الفاتورة")
		}
		label := "دفعة على فاتورة"
		if invNumber != "" {
			label = "دفعة على فاتورة رقم " + invNumber
		}
		if _, err := s.AddMovementTx(ctx, tx, in.WalletID, Movement{
			Kind: MovementIn, Amount: in.amountBase, Label: label, CreatedBy: in.ActorID,
		}); err != nil {
			return Payment{}, 0, err
		}
	}
	if err := s.logCreateTx(ctx, tx, in.ActorID, "invoice.payment", "invoice", invPublicID, branchID); err != nil {
		return Payment{}, 0, err
	}
	payment := Payment{
		ID: paymentID, PublicID: publicID, InvoiceID: in.InvoiceID,
		BranchID: branchID, Amount: in.amountBase, AmountCurrency: in.Amount,
		CurrencyCode: in.CurrencyCode, ExchangeRateMicro: in.exchangeRateMicro,
		Method: in.Method, WalletID: in.WalletID, PaidAt: paidAtStr, CreatedBy: in.ActorID,
	}
	return payment, money.Piaster(grand - paid), nil
}

// InvoiceBalance returns what was paid against an invoice and what
// remains: paid = SUM(payments), balance = grand total - paid.
// ErrInvoiceNotFound for an unknown invoice.
func (s *Store) InvoiceBalance(ctx context.Context, invoiceID int64) (paid, balance money.Piaster, err error) {
	var grand, paidSum int64
	err = s.db.QueryRowContext(ctx,
		`SELECT `+invoiceGrandBaseExpr+`, `+invoicePaidExpr+`
		   FROM invoices i WHERE i.id = ?`, invoiceID,
	).Scan(&grand, &paidSum)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, ErrInvoiceNotFound
	}
	if err != nil {
		return 0, 0, fmt.Errorf("invoice balance: %w", err)
	}
	return money.Piaster(paidSum), money.Piaster(grand - paidSum), nil
}

// ListPayments returns an invoice's payments in the order they were
// received (paid_at, then insertion order).
func (s *Store) ListPayments(ctx context.Context, invoiceID int64) ([]Payment, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, invoice_id, branch_id, amount, method,
		        COALESCE(wallet_id, 0), paid_at, created_by,
		        currency_code, amount_currency, exchange_rate_micro
		   FROM payments WHERE invoice_id = ? ORDER BY paid_at, id`, invoiceID,
	)
	if err != nil {
		return nil, fmt.Errorf("list payments: %w", err)
	}
	defer rows.Close()
	var out []Payment
	for rows.Next() {
		var p Payment
		var amount int64
		if err := rows.Scan(&p.ID, &p.PublicID, &p.InvoiceID, &p.BranchID,
			&amount, &p.Method, &p.WalletID, &p.PaidAt, &p.CreatedBy,
			&p.CurrencyCode, &p.AmountCurrency, &p.ExchangeRateMicro); err != nil {
			return nil, fmt.Errorf("scan payment: %w", err)
		}
		p.Amount = money.Piaster(amount)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list payments: %w", err)
	}
	return out, nil
}

// AgingBuckets sums the remaining balances of finalised invoices
// under scope sc into age buckets by whole days since finalising
// (see the package comment for the boundaries), as of now. The four
// buckets sum to total receivables under the scope.
func (s *Store) AgingBuckets(ctx context.Context, sc BranchScope, now time.Time) (current, d30, d60, d90plus money.Piaster, err error) {
	query := `SELECT ` + invoiceIssuedAtExpr + ` AS issued_at,
	                 ` + invoiceGrandBaseExpr + ` - ` + invoicePaidExpr + ` AS balance
	            FROM invoices i WHERE i.status = ?`
	args := []any{InvoiceStatusFinalised}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND i." + clause
		args = append(args, cargs...)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("aging buckets: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var issuedAt string
		var balance int64
		if err := rows.Scan(&issuedAt, &balance); err != nil {
			return 0, 0, 0, 0, fmt.Errorf("scan aging row: %w", err)
		}
		if balance <= 0 {
			continue // settled (or zero-value): nothing receivable
		}
		switch days := ageDays(issuedAt, now); {
		case days <= 30:
			current += money.Piaster(balance)
		case days <= 60:
			d30 += money.Piaster(balance)
		case days <= 90:
			d60 += money.Piaster(balance)
		default:
			d90plus += money.Piaster(balance)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, 0, 0, 0, fmt.Errorf("aging buckets: %w", err)
	}
	return current, d30, d60, d90plus, nil
}

// Statement line kinds.
const (
	StatementInvoice = "invoice"
	StatementPayment = "payment"
)

// StatementLine is one line of a customer statement: an invoice
// (Debit = its grand total) or a payment (Credit = its amount),
// with the running balance after the line. Positive running balance
// = the customer still owes the shop.
type StatementLine struct {
	At             string
	Kind           string // StatementInvoice | StatementPayment
	InvoiceNumber  string
	Method         string // payments only
	Debit          money.Piaster
	Credit         money.Piaster
	RunningBalance money.Piaster
}

// Statement returns the customer's chronological statement under
// scope sc: every finalised invoice (debit, at its finalise time)
// and every payment against one (credit, at paid_at), with a
// running balance. Drafts never appear; another customer's rows
// never appear. ErrCustomerNotFound for an unknown customer.
func (s *Store) Statement(ctx context.Context, customerID int64, sc BranchScope) ([]StatementLine, error) {
	var exists int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM customers WHERE id = ?", customerID,
	).Scan(&exists); err != nil {
		return nil, fmt.Errorf("statement customer lookup: %w", err)
	}
	if exists == 0 {
		return nil, ErrCustomerNotFound
	}

	type entry struct {
		line StatementLine
		seq  int64
	}
	var entries []entry

	query := `SELECT i.id, COALESCE(i.number, ''), ` + invoiceIssuedAtExpr + `,
	                 ` + invoiceGrandBaseExpr + `
	            FROM invoices i
	           WHERE i.customer_id = ? AND i.status = ?`
	args := []any{customerID, InvoiceStatusFinalised}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND i." + clause
		args = append(args, cargs...)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("statement invoices: %w", err)
	}
	for rows.Next() {
		var id, grand int64
		var number, issuedAt string
		if err := rows.Scan(&id, &number, &issuedAt, &grand); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan statement invoice: %w", err)
		}
		entries = append(entries, entry{
			line: StatementLine{
				At: issuedAt, Kind: StatementInvoice,
				InvoiceNumber: number, Debit: money.Piaster(grand),
			},
			seq: id,
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("statement invoices: %w", err)
	}
	rows.Close()

	query = `SELECT p.id, COALESCE(i.number, ''), p.paid_at, p.amount, p.method
	           FROM payments p JOIN invoices i ON i.id = p.invoice_id
	          WHERE i.customer_id = ?`
	args = []any{customerID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND i." + clause
		args = append(args, cargs...)
	}
	rows, err = s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("statement payments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, amount int64
		var number, paidAt, method string
		if err := rows.Scan(&id, &number, &paidAt, &amount, &method); err != nil {
			return nil, fmt.Errorf("scan statement payment: %w", err)
		}
		entries = append(entries, entry{
			line: StatementLine{
				At: paidAt, Kind: StatementPayment,
				InvoiceNumber: number, Method: method,
				Credit: money.Piaster(amount),
			},
			seq: id,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("statement payments: %w", err)
	}

	// Chronological; an invoice and a payment at the same instant
	// order invoice-first (the debt exists before it is paid), then
	// by row id within a kind.
	sort.SliceStable(entries, func(a, b int) bool {
		if entries[a].line.At != entries[b].line.At {
			return entries[a].line.At < entries[b].line.At
		}
		if entries[a].line.Kind != entries[b].line.Kind {
			return entries[a].line.Kind == StatementInvoice
		}
		return entries[a].seq < entries[b].seq
	})
	lines := make([]StatementLine, 0, len(entries))
	var running money.Piaster
	for _, e := range entries {
		running += e.line.Debit - e.line.Credit
		e.line.RunningBalance = running
		lines = append(lines, e.line)
	}
	return lines, nil
}
