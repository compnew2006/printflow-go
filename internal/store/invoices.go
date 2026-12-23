package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
)

// InvoiceStatusDraft is the status every invoice starts in. It is a
// stable code, not display text — the UI translates it; later tasks
// transition the invoice out of draft (issue/pay/cancel).
const InvoiceStatusDraft = "draft"

// InvoiceStatusFinalised is the status a draft transitions to at
// finalise (Task 17): the number is assigned, the lines are locked,
// and an activity_log entry records who did it.
const InvoiceStatusFinalised = "finalised"

// ErrInvoiceNotFound is returned when no invoice matches the lookup
// (by id or public id). The handler maps it to 404.
var ErrInvoiceNotFound = errors.New("الفاتورة غير موجودة")

// ErrInvoiceAlreadyFinalised is returned when finalise is attempted on
// an invoice that is no longer a draft: no second number is assigned
// and no duplicate activity_log entry is written.
var ErrInvoiceAlreadyFinalised = errors.New("الفاتورة اتقفلت قبل كده — ماينفعش تتقفل مرتين")

// ErrInvoiceEmpty is returned when finalise is attempted on a draft
// with zero lines: no number is burned on a 0.00 invoice and no
// activity_log entry is written; the invoice stays a draft.
var ErrInvoiceEmpty = errors.New("الفاتورة فاضية — ضيف بند واحد على الأقل قبل ما تقفلها")

// InvoiceVATPercent is the historical default VAT percent (14%,
// audit-verified against the demo). The tenant rate is configurable
// in org_settings.vat_bps (migration 051) and snapshotted onto each
// invoice at creation (invoices.vat_bps); this constant only backs
// the no-invoice-context TotalsFor wrapper.
const InvoiceVATPercent = 14

// ErrDiscountOutOfRange is returned when a discount percent outside
// [0, 100] is offered. The handler maps it to 422; nothing is stored.
var ErrDiscountOutOfRange = errors.New("نسبة الخصم لازم تكون من 0 لـ 100")

// ErrInvoiceDiscountLocked is returned when a discount change is
// attempted on an invoice that is no longer a draft: finalising locks
// the discount with the lines.
var ErrInvoiceDiscountLocked = errors.New("الفاتورة اتقفلت — ماينفعش تعدل الخصم بعد القفل")

// ErrInvoiceCustomerNotFound is returned when the customer offered
// for an invoice does not exist in this tenant (a foreign or stale
// id): nothing is stored. invoices.customer_id carries no REFERENCES
// (migration 017 predates the customers table), so this check — in
// the same transaction as the guarded UPDATE — is the integrity rule.
var ErrInvoiceCustomerNotFound = errors.New("العميل المختار مش موجود — اختار العميل من القايمة")

// ErrInvoiceLineNotInDraft is returned when a draft-line delete
// names a line that is not on that draft invoice: already deleted,
// on another invoice, or the invoice is no longer a draft (finalised
// lines are locked). Nothing is deleted.
var ErrInvoiceLineNotInDraft = errors.New("السطر ده مش موجود في المسودة الحالية — يمكن اتحذف قبل كده أو الفاتورة اتقفلت")

// ErrInvoiceCustomerLocked is returned when a customer change is
// attempted on an invoice that is no longer a draft: finalising
// locks the customer link with the lines and the discount, so debt,
// statements and the portal never re-point after issue.
var ErrInvoiceCustomerLocked = errors.New("الفاتورة اتقفلت — ماينفعش تغير العميل بعد القفل")

// Invoice is one invoice row. Number is empty while the invoice is a
// draft (assigned at issue time by a later task); CustomerID is 0
// until a customer is attached.
type Invoice struct {
	ID         int64
	PublicID   string
	Number     string
	CustomerID int64
	Status     string
	CreatedBy  int64
	CreatedAt  string
	BranchID   int64
	// DiscountPct is the stored discount percent (0-100, migration
	// 038). The discount AMOUNT is never stored: it is derived from
	// the lines at read time (TotalsFor), so adding a line to a
	// discounted draft rescales it instead of drifting.
	DiscountPct int
	// FeeAmount is the stored POS payment-method surcharge in
	// piasters (migration 042): exact, set once at POS checkout,
	// part of the grand total but never of the VAT base. 0 for
	// every non-POS invoice.
	FeeAmount money.Piaster
	// VATBps is the VAT rate snapshot (basis points) taken from the
	// tenant setting at draft creation (migration 051).
	VATBps int
	// CurrencyCode is the invoice currency ("" = base) and
	// ExchangeRateMicro its snapshot rate to base (migration 052).
	CurrencyCode      string
	ExchangeRateMicro int64
}

// Totals is one invoice's full money breakdown, all int64 piasters:
// Gross (SUM(qty x unit_price), the after-profit line sum) minus the
// Discount amount = Net, the taxable base; VAT is InvoiceVATPercent
// of Net; Fee is the stored POS payment-method surcharge (0 unless
// the sale carried one); Grand = Net + VAT + Fee. This is the
// pricing pipeline's order (profit -> discount -> VAT) at invoice
// level, with the fee added last, untaxed.
type Totals struct {
	Gross       money.Piaster
	DiscountPct int
	Discount    money.Piaster
	Net         money.Piaster
	VATBps      int
	VAT         money.Piaster
	Fee         money.Piaster
	Grand       money.Piaster
}

// TotalsFor derives Totals from a gross line sum and a discount
// percent. The discount amount is RoundHalfUp(gross*pct, 100) — the
// same half-up piaster rounding as profit and VAT — then
// pricing.Total applies discount-then-VAT, so the invoice totals can
// never disagree with the pricing pipeline (audit variant: gross
// 121200 at 10% -> discount 12120, net 109080, VAT 15271, grand
// 124351). pct is clamped to [0, 100] and a negative gross to 0 as
// defence in depth; stored values are already validated (store +
// CHECK) and line CHECKs keep gross non-negative.
func TotalsFor(gross money.Piaster, discountPct int) Totals {
	return TotalsForVAT(gross, discountPct, DefaultVATBps)
}

// TotalsForVAT is TotalsFor at an explicit VAT rate in basis points
// (1400 = 14%, 1500 = 15%): VAT = RoundHalfUp(net * vatBps, 10000),
// the same half-up piaster rounding as discount and profit. At
// 1400 bps this is identical to the old RoundHalfUp(net*14, 100).
// vatBps is clamped to [0, 10000] as defence in depth.
func TotalsForVAT(gross money.Piaster, discountPct int, vatBps int) Totals {
	if gross < 0 {
		gross = 0
	}
	if discountPct < 0 {
		discountPct = 0
	}
	if discountPct > 100 {
		discountPct = 100
	}
	if vatBps < 0 {
		vatBps = 0
	}
	if vatBps > 10000 {
		vatBps = 10000
	}
	discount := money.Piaster(money.RoundHalfUp(int64(gross)*int64(discountPct), 100))
	net := gross - discount
	vat := money.Piaster(money.RoundHalfUp(int64(net)*int64(vatBps), 10000))
	return Totals{
		Gross: gross, DiscountPct: discountPct, Discount: discount,
		Net: net, VATBps: vatBps, VAT: vat, Grand: net + vat,
	}
}

// TotalsWithFee is TotalsFor plus the invoice's stored POS fee
// (migration 042): the fee joins the grand total exactly as stored,
// outside the discount and the VAT base. Every reader that loads an
// invoice row's fee_amount derives its totals through here so the
// grand can never disagree between pages, exports and balances.
func TotalsWithFee(gross money.Piaster, discountPct int, fee money.Piaster) Totals {
	return TotalsWithFeeVAT(gross, discountPct, fee, DefaultVATBps)
}

// TotalsWithFeeVAT is TotalsWithFee at the invoice's snapshotted
// VAT rate — the form every invoice-context reader must use.
func TotalsWithFeeVAT(gross money.Piaster, discountPct int, fee money.Piaster, vatBps int) Totals {
	totals := TotalsForVAT(gross, discountPct, vatBps)
	if fee < 0 {
		fee = 0
	}
	totals.Fee = fee
	totals.Grand += fee
	return totals
}

// LineInput is one invoice line as supplied by the caller. There is
// deliberately no total field: line_total is computed server-side from
// Qty × UnitPrice and never taken from the caller (audit B13).
// PricingJSON optionally carries the calculator inputs that produced
// the line, stored verbatim for audit/recompute; empty means none.
type LineInput struct {
	Label       string
	Qty         int
	UnitPrice   money.Piaster
	PricingJSON string
}

// CreateDraft creates an empty draft invoice in its creator's branch
// (branchID <= 0 means the default branch, id 1). It checks the
// tenant-wide invoices/month limit FIRST via limits.CheckInvoicesMonth
// (MT7 delta) and refuses with the limit's Arabic error when the month
// is full. As in CreateBranch, the insert itself is a guarded single
// statement — INSERT ... SELECT ... WHERE (this month's count) <
// MaxInvoicesMonth — so it is atomic under SQLite's write lock and two
// concurrent creates at the limit cannot both insert; the preceding
// check runs in a plain deferred transaction and alone would not close
// that race.
func (s *Store) CreateDraft(ctx context.Context, userID int64, branchID int64) (Invoice, error) {
	if branchID <= 0 {
		branchID = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Invoice{}, fmt.Errorf("begin create draft: %w", err)
	}
	defer tx.Rollback()
	if err := limits.CheckInvoicesMonth(tx, s.lim); err != nil {
		return Invoice{}, err
	}
	publicID, err := newPublicID()
	if err != nil {
		return Invoice{}, fmt.Errorf("generate invoice public id: %w", err)
	}
	// The month predicate mirrors limits.countRowsThisMonth exactly:
	// created_at is a UTC ISO timestamp, compared by server local month.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO invoices (public_id, status, created_by, branch_id, vat_bps)
		 SELECT ?, ?, ?, ?, COALESCE((SELECT vat_bps FROM org_settings WHERE id = 1), 1400)
		 WHERE (SELECT COUNT(*) FROM invoices
		        WHERE strftime('%Y-%m', created_at, 'localtime') = strftime('%Y-%m', 'now', 'localtime')) < ?`,
		publicID, InvoiceStatusDraft, userID, branchID, s.lim.MaxInvoicesMonth,
	)
	if err != nil {
		return Invoice{}, fmt.Errorf("insert draft invoice: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Invoice{}, fmt.Errorf("draft insert rows affected: %w", err)
	}
	if affected == 0 {
		// The guarded insert refused: the month filled up after
		// CheckInvoicesMonth passed (a concurrent create took the last
		// slot). Re-derive the limit error so the message stays in one
		// place.
		if err := limits.CheckInvoicesMonth(tx, s.lim); err != nil {
			return Invoice{}, err
		}
		return Invoice{}, limits.NewLimitError("وصلت للحد الأقصى لعدد الفواتير في الشهر (%d) — تواصل مع الإدارة لزيادة الحد", s.lim.MaxInvoicesMonth)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Invoice{}, fmt.Errorf("draft invoice row id: %w", err)
	}
	inv := Invoice{
		ID:        id,
		PublicID:  publicID,
		Status:    InvoiceStatusDraft,
		CreatedBy: userID,
		BranchID:  branchID,
	}
	if err := tx.QueryRowContext(ctx,
		"SELECT created_at, vat_bps FROM invoices WHERE id = ?", id,
	).Scan(&inv.CreatedAt, &inv.VATBps); err != nil {
		return Invoice{}, fmt.Errorf("read draft created_at: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Invoice{}, fmt.Errorf("commit create draft: %w", err)
	}
	return inv, nil
}

// AddLine adds one line to a draft invoice, validating server-side
// (audit B3/B13: the demo accepted an empty label with qty 0 as a
// phantom 45.00 line, and qty -100 outright). An empty label, qty <= 0,
// and a negative unit price are each rejected with a clear Arabic
// error; a zero unit price is allowed (a free line). line_total is
// computed here from qty × unit_price — the caller never supplies it.
// The line inherits the invoice's branch. Lines can only be added
// while the invoice is still a draft.
func (s *Store) AddLine(ctx context.Context, invoiceID int64, line LineInput) error {
	label := strings.TrimSpace(line.Label)
	if label == "" {
		return fmt.Errorf("اسم البند مطلوب")
	}
	if line.Qty <= 0 {
		return fmt.Errorf("كمية البند يجب أن تكون أكبر من صفر")
	}
	if line.UnitPrice < 0 {
		return fmt.Errorf("سعر الوحدة لا يمكن أن يكون سالبًا")
	}
	if line.UnitPrice > 0 && int64(line.Qty) > math.MaxInt64/int64(line.UnitPrice) {
		return fmt.Errorf("إجمالي البند أكبر من الحد المسموح")
	}
	pricingJSON := strings.TrimSpace(line.PricingJSON)
	if pricingJSON == "" {
		pricingJSON = "{}"
	} else if !json.Valid([]byte(pricingJSON)) {
		return fmt.Errorf("بيانات التسعير غير صالحة")
	}

	// A storefront-linked draft's lines are the approved quote:
	// no generic line edits while the request is unconverted.
	if err := guardStorefrontInvoice(ctx, s.db, invoiceID); err != nil {
		return err
	}

	// Guarded single-statement insert (Task 15 review minor, closed in
	// Task 17): the line — inheriting the invoice's branch — is inserted
	// only while the invoice is still a draft, atomically under SQLite's
	// write lock. A check-then-insert pair would let a line land on an
	// invoice finalised between the two statements.
	lineTotal := int64(line.Qty) * int64(line.UnitPrice)
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 SELECT ?, ?, ?, ?, ?, ?, branch_id FROM invoices
		 WHERE id = ? AND status = ?`,
		invoiceID, label, line.Qty, int64(line.UnitPrice), lineTotal, pricingJSON,
		invoiceID, InvoiceStatusDraft,
	)
	if err != nil {
		return fmt.Errorf("insert invoice line: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("invoice line insert rows affected: %w", err)
	}
	if affected == 0 {
		// The guard refused: either no such invoice, or it is no
		// longer a draft. Read once to say which.
		var status string
		err := s.db.QueryRowContext(ctx,
			"SELECT status FROM invoices WHERE id = ?", invoiceID,
		).Scan(&status)
		if err == sql.ErrNoRows {
			return ErrInvoiceNotFound
		}
		if err != nil {
			return fmt.Errorf("read invoice %d: %w", invoiceID, err)
		}
		return fmt.Errorf("لا يمكن إضافة بند لفاتورة ليست مسودة")
	}
	return nil
}

// DeleteDraftLine removes one line from a draft invoice (live tour
// 2026-12-23: draft lines had no visible delete, so a mistyped line
// could only be abandoned with the whole draft). The DELETE is
// guarded in one statement — line on THIS invoice and invoice still
// a draft — so a finalised invoice's lines can never be deleted
// through it and a concurrent finalise cannot slip a delete past
// the lock. A storefront-linked draft keeps its approved-quote lock
// (guardStorefrontInvoice, the AddLine rule). The activity entry
// (invoice.line_delete) commits or rolls back with the delete;
// actorID <= 0 (seed/test) skips it, like the other draft edits.
// Totals are always recomputed from the remaining lines at read
// time, so nothing else needs adjusting.
func (s *Store) DeleteDraftLine(ctx context.Context, invoiceID, lineID, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete draft line: %w", err)
	}
	defer tx.Rollback()
	if err := guardStorefrontInvoice(ctx, tx, invoiceID); err != nil {
		return err
	}
	var publicID string
	var branchID int64
	err = tx.QueryRowContext(ctx,
		"SELECT public_id, branch_id FROM invoices WHERE id = ?", invoiceID,
	).Scan(&publicID, &branchID)
	if err == sql.ErrNoRows {
		return ErrInvoiceNotFound
	}
	if err != nil {
		return fmt.Errorf("read invoice %d: %w", invoiceID, err)
	}
	res, err := tx.ExecContext(ctx,
		`DELETE FROM invoice_lines
		 WHERE id = ? AND invoice_id = ?
		   AND EXISTS (SELECT 1 FROM invoices
		               WHERE id = invoice_lines.invoice_id AND status = ?)`,
		lineID, invoiceID, InvoiceStatusDraft)
	if err != nil {
		return fmt.Errorf("delete draft line: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("draft line delete rows affected: %w", err)
	}
	if affected == 0 {
		return ErrInvoiceLineNotInDraft
	}
	if err := s.logCreateTx(ctx, tx, actorID, "invoice.line_delete", "invoice", publicID, branchID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete draft line: %w", err)
	}
	return nil
}

// InvoiceByPublicID looks an invoice up by its public ID (the only id
// that ever leaves the server). An unknown public ID is
// ErrInvoiceNotFound. Number is "" while the invoice is a draft.
func (s *Store) InvoiceByPublicID(ctx context.Context, publicID string) (Invoice, error) {
	var inv Invoice
	var number sql.NullString
	var customerID sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, public_id, number, customer_id, status, created_by, created_at, branch_id, discount_pct, fee_amount, vat_bps, currency_code, exchange_rate_micro
		 FROM invoices WHERE public_id = ?`, publicID,
	).Scan(&inv.ID, &inv.PublicID, &number, &customerID, &inv.Status,
		&inv.CreatedBy, &inv.CreatedAt, &inv.BranchID, &inv.DiscountPct, &inv.FeeAmount, &inv.VATBps, &inv.CurrencyCode, &inv.ExchangeRateMicro)
	if err == sql.ErrNoRows {
		return Invoice{}, ErrInvoiceNotFound
	}
	if err != nil {
		return Invoice{}, fmt.Errorf("read invoice by public id: %w", err)
	}
	inv.Number = number.String
	inv.CustomerID = customerID.Int64
	return inv, nil
}

// Finalise locks a draft invoice: status becomes 'finalised', the
// invoice number is assigned (numbering settings: prefix + next
// counter per tenant, claimNumberTx; empty prefix = plain integer), an activity_log entry records the
// actor, and the invoice's work order is created (Task 26, stage
// جديد, branch inherited, idempotent) — all in ONE transaction, so a
// failure anywhere leaves the draft untouched with no number burned,
// no orphan log entry, and no orphan order.
//
// The work-orders/month limit (D2) is enforced in this same
// transaction, after the guarded transition succeeds and before the
// activity_log entry and the order creation: a refusal rolls the whole
// transaction back, so the invoice stays a numberless draft with no
// order and no log entry — never a finalised invoice without its order
// or an order past the cap. Checking after the guard (not before)
// keeps the not-found / empty / already-finalised errors ahead of the
// limit error; the BEGIN IMMEDIATE lock (_txlock=immediate) makes the
// count and the order insert atomic against concurrent finalises.
//
// The transition itself is a guarded UPDATE ... WHERE status='draft',
// atomic under SQLite's write lock: a concurrent finalise of the same
// invoice (or a second call after the first committed) affects zero
// rows and is refused with ErrInvoiceAlreadyFinalised — no double
// number, no duplicate log entry. The guard also requires at least
// one line (EXISTS on invoice_lines): finalising an empty draft is
// refused with ErrInvoiceEmpty inside the same transaction, so no
// number is burned on a 0.00 invoice. The number is claimed inside the same transaction after the
// guard passes, so two concurrent finalises cannot take the same
// number either (numbers are UNIQUE as the backstop).
func (s *Store) Finalise(ctx context.Context, invoiceID, userID int64) (Invoice, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Invoice{}, fmt.Errorf("begin finalise: %w", err)
	}
	defer tx.Rollback()
	// A storefront-linked draft finalises only through
	// ConvertStorefrontRequest (approvals + re-verification), never
	// directly. finaliseTx stays unguarded for that caller and POS.
	if err := guardStorefrontInvoice(ctx, tx, invoiceID); err != nil {
		return Invoice{}, err
	}
	inv, err := s.finaliseTx(ctx, tx, invoiceID, userID)
	if err != nil {
		return Invoice{}, err
	}
	if err := tx.Commit(); err != nil {
		return Invoice{}, fmt.Errorf("commit finalise: %w", err)
	}
	return inv, nil
}

// finaliseTx is Finalise inside the caller's transaction — the POS
// checkout (pos.go) finalises, records the payment and links the
// shift in ONE transaction, reusing this exact transition instead of
// duplicating number assignment / work-order creation.
func (s *Store) finaliseTx(ctx context.Context, tx *sql.Tx, invoiceID, userID int64) (Invoice, error) {

	res, err := tx.ExecContext(ctx,
		`UPDATE invoices SET status = ?
		 WHERE id = ? AND status = ?
		   AND EXISTS (SELECT 1 FROM invoice_lines WHERE invoice_id = invoices.id)`,
		InvoiceStatusFinalised, invoiceID, InvoiceStatusDraft,
	)
	if err != nil {
		return Invoice{}, fmt.Errorf("finalise invoice %d: %w", invoiceID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Invoice{}, fmt.Errorf("finalise rows affected: %w", err)
	}
	if affected == 0 {
		var status string
		err := tx.QueryRowContext(ctx,
			"SELECT status FROM invoices WHERE id = ?", invoiceID,
		).Scan(&status)
		if err == sql.ErrNoRows {
			return Invoice{}, ErrInvoiceNotFound
		}
		if err != nil {
			return Invoice{}, fmt.Errorf("read invoice %d: %w", invoiceID, err)
		}
		if status == InvoiceStatusDraft {
			// Still a draft, so the EXISTS guard refused: zero lines.
			return Invoice{}, ErrInvoiceEmpty
		}
		return Invoice{}, ErrInvoiceAlreadyFinalised
	}
	// Numbering settings (migration 053): prefix + next counter,
	// claimed only after the guarded transition succeeded so a
	// refused finalise burns no number; claimNumberTx never reissues
	// an existing suffix. Same transaction — a later failure rolls
	// the counter back with everything else.
	numberText, err := claimNumberTx(ctx, tx, "invoice")
	if err != nil {
		return Invoice{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE invoices SET number = ? WHERE id = ?`, numberText, invoiceID,
	); err != nil {
		return Invoice{}, fmt.Errorf("assign invoice number %d: %w", invoiceID, err)
	}

	var inv Invoice
	var number sql.NullString
	var customerID sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		`SELECT id, public_id, number, customer_id, status, created_by, created_at, branch_id, discount_pct, fee_amount, vat_bps, currency_code, exchange_rate_micro
		 FROM invoices WHERE id = ?`, invoiceID,
	).Scan(&inv.ID, &inv.PublicID, &number, &customerID, &inv.Status,
		&inv.CreatedBy, &inv.CreatedAt, &inv.BranchID, &inv.DiscountPct, &inv.FeeAmount, &inv.VATBps, &inv.CurrencyCode, &inv.ExchangeRateMicro); err != nil {
		return Invoice{}, fmt.Errorf("read finalised invoice %d: %w", invoiceID, err)
	}
	inv.Number = number.String
	inv.CustomerID = customerID.Int64
	if inv.Number == "" {
		return Invoice{}, fmt.Errorf("finalised invoice %d has no number", invoiceID)
	}

	// Work-orders/month cap: only when this finalise CREATES the
	// order. A storefront conversion's order already exists (created
	// and cap-checked at pricing) — counting it again would stick an
	// approved request at the cap for the rest of the month.
	var existingOrders int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM orders WHERE invoice_id = ?", invoiceID).Scan(&existingOrders); err != nil {
		return Invoice{}, fmt.Errorf("check existing order for invoice %d: %w", invoiceID, err)
	}
	if existingOrders == 0 {
		if err := limits.CheckWorkOrdersMonth(tx, s.lim); err != nil {
			return Invoice{}, err
		}
	}

	if err := s.LogTx(ctx, tx, userID, "invoice.finalise", "invoice", inv.PublicID, inv.BranchID); err != nil {
		return Invoice{}, err
	}
	// Task 26: the finalised invoice's work order is created in the
	// same transaction (stage جديد, branch inherited, idempotent via
	// NOT EXISTS + the partial UNIQUE index on orders.invoice_id), so
	// a finalise can never commit without its order or with two.
	if err := ensureOrderForInvoiceTx(ctx, tx, invoiceID); err != nil {
		return Invoice{}, err
	}
	// EgyPrint item 4: BOM stock consumption in the same transaction
	// (guarded debit, idempotent ledger — see bom.go). Insufficient
	// branch stock refuses the whole finalise atomically.
	if err := consumeBOMTx(ctx, tx, invoiceID, true); err != nil {
		return Invoice{}, err
	}
	return inv, nil
}

// SetInvoiceDiscount stores a draft invoice's discount percent
// (D5) and writes its activity_log entry in the same transaction
// (LogTx policy — a discount change is never silently unaudited and
// never half-committed). The percent is validated server-side to
// [0, 100] (ErrDiscountOutOfRange, nothing stored, nothing logged);
// a finalised invoice returns ErrInvoiceDiscountLocked and an
// unknown one ErrInvoiceNotFound, likewise logging nothing.
//
// The entry's actor is actorID (handlers pass the session user;
// actorID <= 0 is a seed/test caller and skips the row, the
// logCreateTx rule), the entity is the invoice's public id in its
// branch, and the old->new percent rides in the action code
// ("invoice.discount:10->0") because activity_log has no details
// column — the activity page translates the prefix and shows the
// percents. The old percent is read inside the transaction, and
// the UPDATE stays guarded to drafts, so a discount can never land
// (or log) on an invoice finalised between the read and the write.
func (s *Store) SetInvoiceDiscount(ctx context.Context, invoiceID int64, discountPct int, actorID int64) error {
	if discountPct < 0 || discountPct > 100 {
		return ErrDiscountOutOfRange
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set invoice discount: %w", err)
	}
	defer tx.Rollback()
	if err := guardStorefrontInvoice(ctx, tx, invoiceID); err != nil {
		return err
	}
	var publicID, status string
	var oldPct int
	var branchID int64
	err = tx.QueryRowContext(ctx,
		"SELECT public_id, status, discount_pct, branch_id FROM invoices WHERE id = ?",
		invoiceID,
	).Scan(&publicID, &status, &oldPct, &branchID)
	if err == sql.ErrNoRows {
		return ErrInvoiceNotFound
	}
	if err != nil {
		return fmt.Errorf("read invoice %d: %w", invoiceID, err)
	}
	if status != InvoiceStatusDraft {
		return ErrInvoiceDiscountLocked
	}
	res, err := tx.ExecContext(ctx,
		"UPDATE invoices SET discount_pct = ? WHERE id = ? AND status = ?",
		discountPct, invoiceID, InvoiceStatusDraft)
	if err != nil {
		return fmt.Errorf("set invoice discount: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("invoice discount rows affected: %w", err)
	}
	if affected == 0 {
		// Finalised between the read and the guarded update.
		return ErrInvoiceDiscountLocked
	}
	action := fmt.Sprintf("invoice.discount:%d->%d", oldPct, discountPct)
	if err := s.logCreateTx(ctx, tx, actorID, action, "invoice", publicID, branchID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit set invoice discount: %w", err)
	}
	return nil
}

// SetInvoiceCustomer links a draft invoice to a customer (customerID
// > 0), changes the link, or clears it back to walk-in (customerID
// == 0, stored NULL). It is the production writer for
// invoices.customer_id: the portal, customer debt/statement,
// follow-ups and the profile invoice list all read that column, and
// until the work-order picker nothing but the demo seed set it.
//
// Customers are tenant-shared (migration 019: no branch_id), so any
// branch's draft may link any customer of the tenant; branch scoping
// of the resulting figures stays with the readers, which filter by
// the invoice's branch. A nonexistent customer is
// ErrInvoiceCustomerNotFound and a finalised invoice is
// ErrInvoiceCustomerLocked — in both cases the stored value is
// untouched. The UPDATE is guarded to drafts (and to an existing
// customer) inside one transaction with the activity entry
// (invoice.customer, written only when the link actually changes),
// so a concurrent finalise cannot slip a re-point past the lock and
// the audit row commits or rolls back with the change. actorID <= 0
// (seed/test) skips the log row, like the other creates.
func (s *Store) SetInvoiceCustomer(ctx context.Context, invoiceID, customerID, actorID int64) error {
	if customerID < 0 {
		return ErrInvoiceCustomerNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set invoice customer: %w", err)
	}
	defer tx.Rollback()
	if err := guardStorefrontInvoice(ctx, tx, invoiceID); err != nil {
		return err
	}

	var publicID, status string
	var branchID int64
	var current sql.NullInt64
	err = tx.QueryRowContext(ctx,
		"SELECT public_id, status, branch_id, customer_id FROM invoices WHERE id = ?", invoiceID,
	).Scan(&publicID, &status, &branchID, &current)
	if err == sql.ErrNoRows {
		return ErrInvoiceNotFound
	}
	if err != nil {
		return fmt.Errorf("read invoice %d: %w", invoiceID, err)
	}
	if status != InvoiceStatusDraft {
		return ErrInvoiceCustomerLocked
	}
	if customerID > 0 {
		var exists int
		err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM customers WHERE id = ?", customerID,
		).Scan(&exists)
		if err != nil {
			return fmt.Errorf("look up customer %d: %w", customerID, err)
		}
		if exists == 0 {
			return ErrInvoiceCustomerNotFound
		}
	}
	var customerArg any
	if customerID > 0 {
		customerArg = customerID
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE invoices SET customer_id = ?
		 WHERE id = ? AND status = ?
		   AND (? IS NULL OR EXISTS (SELECT 1 FROM customers WHERE customers.id = ?))`,
		customerArg, invoiceID, InvoiceStatusDraft, customerArg, customerArg)
	if err != nil {
		return fmt.Errorf("set invoice customer: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("invoice customer rows affected: %w", err)
	}
	if affected == 0 {
		// The guard refused inside the transaction: the invoice was
		// finalised (or the customer deleted) after the reads above.
		// Re-read once to say which; nothing was stored either way.
		var nowStatus string
		err := tx.QueryRowContext(ctx,
			"SELECT status FROM invoices WHERE id = ?", invoiceID,
		).Scan(&nowStatus)
		if err == sql.ErrNoRows {
			return ErrInvoiceNotFound
		}
		if err != nil {
			return fmt.Errorf("read invoice %d: %w", invoiceID, err)
		}
		if nowStatus != InvoiceStatusDraft {
			return ErrInvoiceCustomerLocked
		}
		return ErrInvoiceCustomerNotFound
	}
	changed := current.Valid != (customerID > 0) ||
		(current.Valid && current.Int64 != customerID)
	if changed {
		if err := s.logCreateTx(ctx, tx, actorID, "invoice.customer", "invoice", publicID, branchID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit set invoice customer: %w", err)
	}
	return nil
}

// InvoiceTotalsDetailed recomputes an invoice's full Totals from its
// stored lines and stored discount percent only — gross is
// SUM(qty x unit_price), never a caller-supplied total and not even
// the stored line_total column, so tampering with either cannot move
// the result (audit B13). VAT is charged on the discounted net
// (TotalsFor / pricing.Total order).
func (s *Store) InvoiceTotalsDetailed(ctx context.Context, invoiceID int64) (Totals, error) {
	var discountPct int
	var feeAmount int64
	var vatBps int
	err := s.db.QueryRowContext(ctx,
		"SELECT discount_pct, fee_amount, vat_bps FROM invoices WHERE id = ?", invoiceID,
	).Scan(&discountPct, &feeAmount, &vatBps)
	if err == sql.ErrNoRows {
		return Totals{}, ErrInvoiceNotFound
	}
	if err != nil {
		return Totals{}, fmt.Errorf("read invoice %d: %w", invoiceID, err)
	}
	var sum int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COALESCE(SUM(qty * unit_price), 0) FROM invoice_lines WHERE invoice_id = ?",
		invoiceID,
	).Scan(&sum); err != nil {
		return Totals{}, fmt.Errorf("sum invoice lines: %w", err)
	}
	return TotalsWithFeeVAT(money.Piaster(sum), discountPct, money.Piaster(feeAmount), vatBps), nil
}

// InvoiceTotals is the legacy triple over InvoiceTotalsDetailed:
// subtotal is the NET after discount (the taxable base) plus any
// stored POS fee, so subtotal + VAT == grand holds for every caller
// exactly as before D5 — with no discount and no fee, net == gross
// and nothing changes.
func (s *Store) InvoiceTotals(ctx context.Context, invoiceID int64) (subtotal, vat, grand money.Piaster, err error) {
	totals, err := s.InvoiceTotalsDetailed(ctx, invoiceID)
	if err != nil {
		// Preserve the pre-D5 not-found wording for this entry point.
		if errors.Is(err, ErrInvoiceNotFound) {
			return 0, 0, 0, fmt.Errorf("الفاتورة غير موجودة")
		}
		return 0, 0, 0, err
	}
	return totals.Net + totals.Fee, totals.VAT, totals.Grand, nil
}
