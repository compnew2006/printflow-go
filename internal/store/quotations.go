package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
)

// Quotations (Stage 7, Task 29). Audit B7: expired quotes were
// counted as open («عروض مفتوحة: 6 — 7,347» with 5/6 expired) and
// the filter labels disagreed with the row labels. The fix is one
// computed predicate used everywhere: a quotation is OPEN iff
// status='saved' AND valid_until >= today. Expiry is computed from
// valid_until, never stored — the stored status is only 'saved' or
// 'converted' (migration 025 CHECK), so no row can drift out of
// sync with the calendar. OpenQuotationCount, OpenQuotationTotal,
// ListQuotations filters and DisplayStatus all derive from that
// same predicate.
//
// Customer link: customer_id is nullable (walk-in quote), and
// customer_name is a required snapshot. When a customer_id is
// given it must exist; the snapshot is filled from the customer
// when the caller omits it.

const (
	QuotationStatusSaved     = "saved"
	QuotationStatusConverted = "converted"
)

// ErrQuotationNotFound: unknown public ID, or outside the caller's
// branch scope (indistinguishable, like other branch-scoped rows).
var ErrQuotationNotFound = errors.New("عرض السعر غير موجود")

// ErrQuotationAlreadyConverted refuses a double convert.
var ErrQuotationAlreadyConverted = errors.New("عرض السعر ده اتحوّل قبل كده — ما ينفعش يتحوّل تاني")

// Quotation is one price quote. Total is int64 piasters.
type Quotation struct {
	ID           int64
	PublicID     string
	Number       string
	CustomerID   int64 // 0 = no linked customer
	CustomerName string
	Total        money.Piaster
	ValidUntil   string // YYYY-MM-DD
	Status       string // saved | converted (expiry never stored)
	BranchID     int64
	CreatedBy    int64
	CreatedAt    string
	// InvoiceID/InvoicePublicID link a converted quote to the draft
	// invoice its conversion created (migration 049); 0/"" until then.
	InvoiceID       int64
	InvoicePublicID string
}

// IsExpired reports the computed expiry for today (YYYY-MM-DD): a
// saved quote whose valid_until is before today. A converted quote
// is not "expired" — it converted, whatever the date.
func (q Quotation) IsExpired(today string) bool {
	return q.Status == QuotationStatusSaved && q.ValidUntil < today
}

// DisplayStatus is the Arabic label consistent with the filters:
// مفتوح (open) / منتهي (expired) / اتحوّل (converted).
func (q Quotation) DisplayStatus(today string) string {
	switch {
	case q.Status == QuotationStatusConverted:
		return "اتحوّل"
	case q.IsExpired(today):
		return "منتهي"
	default:
		return "مفتوح"
	}
}

// AddQuotation stores one saved quotation, assigning the next
// number per tenant (numbering settings prefix + counter, like
// invoice numbers) inside the same transaction so concurrent
// creates cannot collide.
// Validations (all Arabic, nothing stored): total >= 0, valid_until
// a real YYYY-MM-DD date, customer_name non-empty (after snapshot
// fill), and a given customer_id must exist.
func (s *Store) AddQuotation(ctx context.Context, q Quotation) (Quotation, error) {
	return s.addQuotation(ctx, q, nil)
}

// addQuotation is AddQuotation plus optional priced lines inserted in
// the SAME transaction (EgyPrint item 3): quote, lines and activity
// land together or not at all.
func (s *Store) addQuotation(ctx context.Context, q Quotation, priced []pricedSizedLine) (Quotation, error) {
	if q.Total < 0 {
		return Quotation{}, validationErrorf("إجمالي عرض السعر ما ينفعش يكون بالسالب")
	}
	q.ValidUntil = strings.TrimSpace(q.ValidUntil)
	if _, err := time.Parse("2006-01-02", q.ValidUntil); err != nil {
		return Quotation{}, validationErrorf("تاريخ صلاحية العرض مطلوب ولازم يكون تاريخ صحيح")
	}
	q.CustomerName = strings.TrimSpace(q.CustomerName)
	if q.CustomerID > 0 {
		var name string
		err := s.db.QueryRowContext(ctx,
			"SELECT name FROM customers WHERE id = ?", q.CustomerID).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return Quotation{}, validationErrorf("العميل ده مش موجود — اختار عميل من القايمة")
		}
		if err != nil {
			return Quotation{}, fmt.Errorf("look up quotation customer: %w", err)
		}
		if q.CustomerName == "" {
			q.CustomerName = name
		}
	}
	if q.CustomerName == "" {
		return Quotation{}, validationErrorf("اسم العميل مطلوب لعرض السعر")
	}
	if q.BranchID <= 0 {
		q.BranchID = 1
	}
	publicID, err := newPublicID()
	if err != nil {
		return Quotation{}, fmt.Errorf("generate quotation public id: %w", err)
	}
	var customerID any
	if q.CustomerID > 0 {
		customerID = q.CustomerID
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Quotation{}, fmt.Errorf("begin add quotation: %w", err)
	}
	defer tx.Rollback()
	numberText, err := claimNumberTx(ctx, tx, "quote")
	if err != nil {
		return Quotation{}, err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO quotations
		   (public_id, number, customer_id, customer_name, total, valid_until, status, branch_id, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, 'saved', ?, ?)`,
		publicID, numberText, customerID, q.CustomerName, int64(q.Total), q.ValidUntil, q.BranchID, q.CreatedBy,
	)
	if err != nil {
		return Quotation{}, fmt.Errorf("insert quotation: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Quotation{}, fmt.Errorf("quotation row id: %w", err)
	}
	q.ID = id
	q.PublicID = publicID
	q.Status = QuotationStatusSaved
	if err := tx.QueryRowContext(ctx,
		"SELECT number, created_at FROM quotations WHERE id = ?", id,
	).Scan(&q.Number, &q.CreatedAt); err != nil {
		return Quotation{}, fmt.Errorf("read quotation number: %w", err)
	}
	for _, line := range priced {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO quotation_lines (quotation_id, label, qty, unit_price, line_total, pricing_json, branch_id)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			q.ID, line.label, line.qty, int64(line.unitPrice), int64(line.total),
			line.pricingJSON, q.BranchID); err != nil {
			return Quotation{}, fmt.Errorf("insert quotation line: %w", err)
		}
	}
	if err := s.logCreateTx(ctx, tx, q.CreatedBy, "quotation.create", "quotation", publicID, q.BranchID); err != nil {
		return Quotation{}, err
	}
	if err := tx.Commit(); err != nil {
		return Quotation{}, fmt.Errorf("commit add quotation: %w", err)
	}
	return q, nil
}

// openPredicate is the B7 predicate, shared by count, total and the
// open filter so they can never disagree.
const openPredicate = "status = 'saved' AND valid_until >= ?"

// OpenQuotationCount counts open (saved, not expired) quotations
// visible under sc as of today (YYYY-MM-DD). Expired excluded.
func (s *Store) OpenQuotationCount(ctx context.Context, sc BranchScope, today string) (int, error) {
	query := "SELECT COUNT(*) FROM quotations WHERE " + openPredicate
	args := []any{today}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("open quotation count: %w", err)
	}
	return n, nil
}

// OpenQuotationTotal sums open quotations (piasters) under sc as of
// today — same predicate as the count, so expired money is excluded
// from the total exactly as expired rows are from the count (B7).
func (s *Store) OpenQuotationTotal(ctx context.Context, sc BranchScope, today string) (money.Piaster, error) {
	query := "SELECT COALESCE(SUM(total), 0) FROM quotations WHERE " + openPredicate
	args := []any{today}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("open quotation total: %w", err)
	}
	return money.Piaster(total), nil
}

// ListQuotations returns quotations visible under sc, newest first,
// filtered by computed status as of today: "open" (saved, not
// expired), "expired" (saved, valid_until < today), "converted",
// or "all"/"" (everything). DisplayStatus(today) on each row
// matches the filter it was returned under.
func (s *Store) ListQuotations(ctx context.Context, sc BranchScope, filter, today string) ([]Quotation, error) {
	query := `SELECT quotations.id, quotations.public_id, quotations.number,
	                 quotations.customer_id, quotations.customer_name, quotations.total,
	                 quotations.valid_until, quotations.status, quotations.branch_id,
	                 quotations.created_by, quotations.created_at,
	                 COALESCE(quotations.invoice_id, 0), COALESCE(i.public_id, '')
	          FROM quotations
	          LEFT JOIN invoices i ON i.id = quotations.invoice_id`
	var conds []string
	var args []any
	switch filter {
	case "", "all":
	case "open":
		conds = append(conds, "quotations.status = 'saved' AND quotations.valid_until >= ?")
		args = append(args, today)
	case "expired":
		conds = append(conds, "quotations.status = 'saved' AND quotations.valid_until < ?")
		args = append(args, today)
	case "converted":
		conds = append(conds, "quotations.status = 'converted'")
	default:
		return nil, fmt.Errorf("فلتر حالة عروض الأسعار مش معروف")
	}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		conds = append(conds, "quotations."+clause)
		args = append(args, cargs...)
	}
	for i, cond := range conds {
		if i == 0 {
			query += " WHERE " + cond
		} else {
			query += " AND " + cond
		}
	}
	query += " ORDER BY quotations.id DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list quotations: %w", err)
	}
	defer rows.Close()
	var quotations []Quotation
	for rows.Next() {
		var q Quotation
		var customerID sql.NullInt64
		var total int64
		if err := rows.Scan(&q.ID, &q.PublicID, &q.Number, &customerID, &q.CustomerName,
			&total, &q.ValidUntil, &q.Status, &q.BranchID, &q.CreatedBy, &q.CreatedAt,
			&q.InvoiceID, &q.InvoicePublicID); err != nil {
			return nil, fmt.Errorf("scan quotation: %w", err)
		}
		q.CustomerID = customerID.Int64
		q.Total = money.Piaster(total)
		quotations = append(quotations, q)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list quotations: %w", err)
	}
	return quotations, nil
}

// QuotationConversion is what converting a quotation created: the
// linked draft invoice and its work order.
type QuotationConversion struct {
	InvoiceID       int64
	InvoicePublicID string
	OrderPublicID   string
}

// ConvertQuotation converts a saved quotation into real work: a
// draft invoice (customer + branch carried over, lines copied —
// sized lines as qty=1 x line_total, the invoice convention, so the
// recomputed gross equals the quotation total; a legacy total-only
// quote becomes one line carrying its total) plus its work order in
// جديد, the quotation flipped to converted and linked via
// quotations.invoice_id (migration 049), and the activity_log entry
// — one transaction, so a refusal (double convert, month limits,
// storefront guard) creates nothing. It used to flip the status
// only and create nothing (owner simulation). The draft's
// created_by is 0 so it never becomes a staff cart (the storefront
// pricing rule); staff open it from the redirect / converted row.
// Outside sc reads as not-found.
func (s *Store) ConvertQuotation(ctx context.Context, publicID string, userID int64, sc BranchScope) (QuotationConversion, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return QuotationConversion{}, fmt.Errorf("begin convert quotation: %w", err)
	}
	defer tx.Rollback()
	// A storefront-linked quotation converts only inside
	// ConvertStorefrontRequest, after customer approvals.
	if err := guardStorefrontQuotation(ctx, tx, publicID, sc); err != nil {
		return QuotationConversion{}, err
	}
	lookup := `SELECT id, number, customer_id, customer_name, total, status, branch_id
	             FROM quotations WHERE public_id = ?`
	args := []any{publicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		lookup += " AND " + clause
		args = append(args, cargs...)
	}
	var q Quotation
	var customerID sql.NullInt64
	var total int64
	err = tx.QueryRowContext(ctx, lookup, args...).Scan(
		&q.ID, &q.Number, &customerID, &q.CustomerName, &total, &q.Status, &q.BranchID)
	if errors.Is(err, sql.ErrNoRows) {
		return QuotationConversion{}, ErrQuotationNotFound
	}
	if err != nil {
		return QuotationConversion{}, fmt.Errorf("read quotation for convert: %w", err)
	}
	if q.Status != QuotationStatusSaved {
		return QuotationConversion{}, ErrQuotationAlreadyConverted
	}
	q.CustomerID = customerID.Int64
	q.Total = money.Piaster(total)
	if err := limits.CheckInvoicesMonth(tx, s.lim); err != nil {
		return QuotationConversion{}, err
	}
	if err := limits.CheckWorkOrdersMonth(tx, s.lim); err != nil {
		return QuotationConversion{}, err
	}
	invoicePublicID, err := newPublicID()
	if err != nil {
		return QuotationConversion{}, fmt.Errorf("generate invoice public id: %w", err)
	}
	// Guarded insert mirrors CreateDraft's invoices/month race guard
	// and its VAT snapshot: vat_bps comes from org_settings at
	// conversion time (migration 051), never the column default.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO invoices (public_id, customer_id, status, created_by, branch_id, vat_bps)
		 SELECT ?, ?, ?, 0, ?, COALESCE((SELECT vat_bps FROM org_settings WHERE id = 1), 1400)
		 WHERE (SELECT COUNT(*) FROM invoices
		        WHERE strftime('%Y-%m', created_at, 'localtime') = strftime('%Y-%m', 'now', 'localtime')) < ?`,
		invoicePublicID, customerID, InvoiceStatusDraft, q.BranchID, s.lim.MaxInvoicesMonth,
	)
	if err != nil {
		return QuotationConversion{}, fmt.Errorf("insert converted draft invoice: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected == 0 {
		if err != nil {
			return QuotationConversion{}, fmt.Errorf("converted draft insert rows: %w", err)
		}
		if err := limits.CheckInvoicesMonth(tx, s.lim); err != nil {
			return QuotationConversion{}, err
		}
		return QuotationConversion{}, limits.NewLimitError(
			"وصلت للحد الأقصى لعدد الفواتير في الشهر (%d) — تواصل مع الإدارة لزيادة الحد", s.lim.MaxInvoicesMonth)
	}
	invoiceID, err := res.LastInsertId()
	if err != nil {
		return QuotationConversion{}, fmt.Errorf("converted draft row id: %w", err)
	}
	// Copy the quotation lines; legacy total-only quotes get one
	// line carrying the total.
	lineRes, err := tx.ExecContext(ctx,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 SELECT ?, label, 1, line_total, line_total, pricing_json, branch_id
		   FROM quotation_lines WHERE quotation_id = ? ORDER BY id`,
		invoiceID, q.ID)
	if err != nil {
		return QuotationConversion{}, fmt.Errorf("copy quotation lines: %w", err)
	}
	if copied, err := lineRes.RowsAffected(); err != nil {
		return QuotationConversion{}, fmt.Errorf("copy quotation lines rows: %w", err)
	} else if copied == 0 {
		label := fmt.Sprintf("عرض سعر رقم %s — %s", q.Number, q.CustomerName)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
			 VALUES (?, ?, 1, ?, ?, '{}', ?)`,
			invoiceID, label, int64(q.Total), int64(q.Total), q.BranchID); err != nil {
			return QuotationConversion{}, fmt.Errorf("insert converted total line: %w", err)
		}
	}
	if err := ensureOrderForInvoiceTx(ctx, tx, invoiceID); err != nil {
		return QuotationConversion{}, err
	}
	var orderPublicID string
	if err := tx.QueryRowContext(ctx,
		"SELECT public_id FROM orders WHERE invoice_id = ?", invoiceID,
	).Scan(&orderPublicID); err != nil {
		return QuotationConversion{}, fmt.Errorf("read converted work order: %w", err)
	}
	res, err = tx.ExecContext(ctx,
		"UPDATE quotations SET status = 'converted', invoice_id = ? WHERE id = ? AND status = 'saved'",
		invoiceID, q.ID)
	if err != nil {
		return QuotationConversion{}, fmt.Errorf("convert quotation: %w", err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected == 0 {
		if err != nil {
			return QuotationConversion{}, fmt.Errorf("convert quotation rows affected: %w", err)
		}
		return QuotationConversion{}, ErrQuotationAlreadyConverted
	}
	if err := logQuotationActivity(ctx, tx, "quotation.convert", publicID, userID, sc); err != nil {
		return QuotationConversion{}, err
	}
	if err := tx.Commit(); err != nil {
		return QuotationConversion{}, fmt.Errorf("commit convert quotation: %w", err)
	}
	return QuotationConversion{
		InvoiceID: invoiceID, InvoicePublicID: invoicePublicID, OrderPublicID: orderPublicID,
	}, nil
}

// DeleteQuotation deletes the quotation and writes the activity_log
// entry in the same transaction. Authorisation (manager role +
// confirm) is the handler's job; the store enforces branch scope
// (outside sc = not-found).
func (s *Store) DeleteQuotation(ctx context.Context, publicID string, userID int64, sc BranchScope) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete quotation: %w", err)
	}
	defer tx.Rollback()
	if err := guardStorefrontQuotation(ctx, tx, publicID, sc); err != nil {
		return err
	}
	// A converted quote is linked to its draft invoice (migration
	// 049): deleting it would orphan the link, so refuse in Arabic.
	linkedQuery := "SELECT COUNT(*) FROM quotations WHERE public_id = ? AND invoice_id IS NOT NULL"
	linkedArgs := []any{publicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		linkedQuery += " AND " + clause
		linkedArgs = append(linkedArgs, cargs...)
	}
	var linked int
	if err := tx.QueryRowContext(ctx, linkedQuery, linkedArgs...).Scan(&linked); err != nil {
		return fmt.Errorf("check converted quotation link: %w", err)
	}
	if linked > 0 {
		return validationErrorf("عرض السعر ده اتحوّل لفاتورة وأمر شغل — ما ينفعش يتمسح")
	}
	// Lines first (FK, migration 044), only for the in-scope quote.
	lineQuery := `DELETE FROM quotation_lines WHERE quotation_id IN
		(SELECT id FROM quotations WHERE public_id = ?`
	lineArgs := []any{publicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		lineQuery += " AND " + clause
		lineArgs = append(lineArgs, cargs...)
	}
	lineQuery += ")"
	if _, err := tx.ExecContext(ctx, lineQuery, lineArgs...); err != nil {
		return fmt.Errorf("delete quotation lines: %w", err)
	}
	query := "DELETE FROM quotations WHERE public_id = ?"
	args := []any{publicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("delete quotation: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete quotation rows affected: %w", err)
	}
	if affected == 0 {
		return ErrQuotationNotFound
	}
	if err := logQuotationActivity(ctx, tx, "quotation.delete", publicID, userID, sc); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete quotation: %w", err)
	}
	return nil
}

func logQuotationActivity(ctx context.Context, tx *sql.Tx, action, publicID string, userID int64, sc BranchScope) error {
	return logActivity(ctx, tx, userID, action, "quotation", publicID, sc.BranchID)
}

// QuotationLine is one stored quotation line (migration 044).
type QuotationLine struct {
	ID          int64
	QuotationID int64
	Label       string
	Qty         int
	UnitPrice   money.Piaster // resolved rate (per piece/m²/linear-m)
	LineTotal   money.Piaster
	PricingJSON string
	BranchID    int64
}

// AddQuotationWithLines stores a quotation whose total is computed
// SERVER-side from its lines (unit/area/linear, price levels via the
// linked customer) — q.Total is ignored. Lines and quotation land in
// one transaction; any invalid line stores nothing.
func (s *Store) AddQuotationWithLines(ctx context.Context, q Quotation, lines []SizedLineInput) (Quotation, error) {
	if len(lines) == 0 {
		return Quotation{}, validationErrorf("ضيف بند واحد على الأقل لعرض السعر")
	}
	if q.BranchID <= 0 {
		q.BranchID = 1
	}
	level := s.CustomerPriceLevel(ctx, q.CustomerID)
	priced := make([]pricedSizedLine, 0, len(lines))
	var total money.Piaster
	for _, in := range lines {
		line, err := s.computeSizedLine(ctx, in, level, q.BranchID)
		if err != nil {
			return Quotation{}, err
		}
		if line.total > 0 && total > money.Piaster(1<<62)-line.total {
			return Quotation{}, validationErrorf("إجمالي عرض السعر أكبر من الحد المسموح")
		}
		total += line.total
		priced = append(priced, line)
	}
	q.Total = total
	return s.addQuotation(ctx, q, priced)
}

// ListQuotationLines returns a quotation's lines in entry order
// (empty for legacy total-only quotations).
func (s *Store) ListQuotationLines(ctx context.Context, quotationID int64) ([]QuotationLine, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, quotation_id, label, qty, unit_price, line_total, pricing_json, branch_id
		 FROM quotation_lines WHERE quotation_id = ? ORDER BY id`, quotationID)
	if err != nil {
		return nil, fmt.Errorf("list quotation lines: %w", err)
	}
	defer rows.Close()
	var lines []QuotationLine
	for rows.Next() {
		var line QuotationLine
		var unit, total int64
		if err := rows.Scan(&line.ID, &line.QuotationID, &line.Label, &line.Qty,
			&unit, &total, &line.PricingJSON, &line.BranchID); err != nil {
			return nil, fmt.Errorf("scan quotation line: %w", err)
		}
		line.UnitPrice, line.LineTotal = money.Piaster(unit), money.Piaster(total)
		lines = append(lines, line)
	}
	return lines, rows.Err()
}
