package store

import (
	"context"
	"database/sql"
	"encoding/json"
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

// InvoiceVATPercent is the VAT rate applied to an invoice subtotal:
// 14%, audit-verified against the demo. It is a constant for now; a
// later settings task may make it tenant-configurable — do not invent
// a settings table here.
const InvoiceVATPercent = 14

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
		`INSERT INTO invoices (public_id, status, created_by, branch_id)
		 SELECT ?, ?, ?, ?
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
		return Invoice{}, fmt.Errorf("وصلت للحد الأقصى لعدد الفواتير في الشهر (%d) — تواصل مع الإدارة لزيادة الحد", s.lim.MaxInvoicesMonth)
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
		"SELECT created_at FROM invoices WHERE id = ?", id,
	).Scan(&inv.CreatedAt); err != nil {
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

	var status string
	var branchID int64
	err := s.db.QueryRowContext(ctx,
		"SELECT status, branch_id FROM invoices WHERE id = ?", invoiceID,
	).Scan(&status, &branchID)
	if err == sql.ErrNoRows {
		return fmt.Errorf("الفاتورة غير موجودة")
	}
	if err != nil {
		return fmt.Errorf("read invoice %d: %w", invoiceID, err)
	}
	if status != InvoiceStatusDraft {
		return fmt.Errorf("لا يمكن إضافة بند لفاتورة ليست مسودة")
	}

	lineTotal := int64(line.Qty) * int64(line.UnitPrice)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		invoiceID, label, line.Qty, int64(line.UnitPrice), lineTotal, pricingJSON, branchID,
	); err != nil {
		return fmt.Errorf("insert invoice line: %w", err)
	}
	return nil
}

// InvoiceTotals recomputes an invoice's subtotal, VAT, and grand total
// from its stored lines only — SUM(qty × unit_price), never a
// caller-supplied total and not even the stored line_total column, so
// tampering with either cannot move the result (audit B13). VAT is
// InvoiceVATPercent (14%, audit-verified) of the subtotal, rounded half
// up via money.RoundHalfUp.
func (s *Store) InvoiceTotals(ctx context.Context, invoiceID int64) (subtotal, vat, grand money.Piaster, err error) {
	var exists int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM invoices WHERE id = ?", invoiceID,
	).Scan(&exists); err != nil {
		return 0, 0, 0, fmt.Errorf("read invoice %d: %w", invoiceID, err)
	}
	if exists == 0 {
		return 0, 0, 0, fmt.Errorf("الفاتورة غير موجودة")
	}
	var sum int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COALESCE(SUM(qty * unit_price), 0) FROM invoice_lines WHERE invoice_id = ?",
		invoiceID,
	).Scan(&sum); err != nil {
		return 0, 0, 0, fmt.Errorf("sum invoice lines: %w", err)
	}
	subtotal = money.Piaster(sum)
	vat = money.Piaster(money.RoundHalfUp(sum*InvoiceVATPercent, 100))
	grand = subtotal + vat
	return subtotal, vat, grand, nil
}
