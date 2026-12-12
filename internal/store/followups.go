// Follow-ups + notification log (Stage 10, Task F3): the two lists
// management chases, ranked by value descending so the biggest
// money is always first —
//
//   - quiet quotations: still open (saved, not expired — the B7
//     predicate) with no activity for QuietQuoteDays. Activity is
//     the latest of the quote's creation, any activity_log row for
//     it, and any successfully sent quote_followup notification, so
//     chasing a quote takes it off the list for another 7 days.
//   - unchased overdue invoices: finalised OverdueInvoiceDays or
//     more ago with no successfully sent invoice_reminder. There is
//     no invoice due-date or payment model yet (that is Task F4),
//     so "overdue" is honestly defined as finalised 7+ days ago and
//     still unchased; F4's payments/aging will refine it. A failed
//     reminder does not count as chased. The finalise time is the
//     latest invoice.finalise activity_log row, NOT
//     invoices.created_at (that is when the draft was started — an
//     old draft finalised yesterday is not overdue); created_at is
//     only the fallback for a finalised invoice with no finalise
//     activity row.
//
// Value is piasters: a quote's stored total, an invoice's grand
// total recomputed from its lines + VAT exactly as InvoiceTotals
// computes it. Both lists are branch-scoped like every other
// surface (BranchScope; branches.cross sees all).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"printflow-go/internal/money"
)

// Follow-up kinds (the entity codes notifications/activity use).
const (
	FollowUpQuotation = "quotation"
	FollowUpInvoice   = "invoice"
)

// QuietQuoteDays is how long an open quote may sit with no activity
// before it needs a follow-up (plan Task F3: 7 days).
const QuietQuoteDays = 7

// OverdueInvoiceDays is how long after finalising an invoice counts
// as overdue for follow-up purposes (no due-date/payment model
// exists until Task F4 — see the package comment above).
const OverdueInvoiceDays = 7

// Notification statuses (migration 032 CHECK).
const (
	NotificationSent   = "sent"
	NotificationFailed = "failed"
)

// FollowUp is one chase-list row: a quiet quote or an unchased
// overdue invoice. Since is the timestamp it went quiet / was
// issued; AgeDays is whole days from Since to the query's now.
type FollowUp struct {
	Kind          string
	PublicID      string
	Number        string
	CustomerName  string
	CustomerPhone string
	Value         money.Piaster
	BranchID      int64
	Since         string
	AgeDays       int
}

// FollowUps returns the chase list under scope sc as of now, ranked
// by value descending (ties: oldest first). now is a parameter so
// tests pin the clock instead of sleeping or backdating around the
// real one.
func (s *Store) FollowUps(ctx context.Context, sc BranchScope, now time.Time) ([]FollowUp, error) {
	quotes, err := s.quietQuotes(ctx, sc, now)
	if err != nil {
		return nil, err
	}
	invoices, err := s.unchasedInvoices(ctx, sc, now)
	if err != nil {
		return nil, err
	}
	rows := append(quotes, invoices...)
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Value != rows[j].Value {
			return rows[i].Value > rows[j].Value
		}
		return rows[i].Since < rows[j].Since
	})
	return rows, nil
}

// isoCutoff formats t the way created_at is stored
// (strftime '%Y-%m-%dT%H:%M:%fZ'), so string comparison in SQL is
// chronological comparison.
func isoCutoff(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func ageDays(since string, now time.Time) int {
	t, err := time.Parse("2006-01-02T15:04:05.999Z07:00", since)
	if err != nil {
		return 0
	}
	days := int(now.UTC().Sub(t).Hours() / 24)
	if days < 0 {
		return 0
	}
	return days
}

func (s *Store) quietQuotes(ctx context.Context, sc BranchScope, now time.Time) ([]FollowUp, error) {
	cutoff := isoCutoff(now.AddDate(0, 0, -QuietQuoteDays))
	today := now.Format("2006-01-02")
	query := `
		SELECT q.public_id, q.number, q.customer_name,
		       COALESCE(c.phone, ''), q.total, q.branch_id,
		       MAX(q.created_at,
		           COALESCE((SELECT MAX(a.created_at) FROM activity_log a
		                     WHERE a.entity = 'quotation'
		                       AND a.entity_public_id = q.public_id), q.created_at),
		           COALESCE((SELECT MAX(n.created_at) FROM notifications n
		                     WHERE n.entity = 'quotation'
		                       AND n.entity_public_id = q.public_id
		                       AND n.template = 'quote_followup'
		                       AND n.status = 'sent'), q.created_at)) AS last_activity
		FROM quotations q
		LEFT JOIN customers c ON c.id = q.customer_id
		WHERE q.status = 'saved' AND q.valid_until >= ?`
	args := []any{today}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND q." + clause
		args = append(args, cargs...)
	}
	query += " GROUP BY q.id HAVING last_activity <= ?"
	args = append(args, cutoff)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("quiet quotes: %w", err)
	}
	defer rows.Close()
	var out []FollowUp
	for rows.Next() {
		f := FollowUp{Kind: FollowUpQuotation}
		var total int64
		if err := rows.Scan(&f.PublicID, &f.Number, &f.CustomerName,
			&f.CustomerPhone, &total, &f.BranchID, &f.Since); err != nil {
			return nil, fmt.Errorf("scan quiet quote: %w", err)
		}
		f.Value = money.Piaster(total)
		f.AgeDays = ageDays(f.Since, now)
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("quiet quotes: %w", err)
	}
	return out, nil
}

func (s *Store) unchasedInvoices(ctx context.Context, sc BranchScope, now time.Time) ([]FollowUp, error) {
	cutoff := isoCutoff(now.AddDate(0, 0, -OverdueInvoiceDays))
	// issued_at: when the invoice was finalised (latest
	// invoice.finalise activity row), falling back to the draft's
	// created_at only when no finalise row exists. The same
	// expression drives the overdue filter and the Since/AgeDays
	// the caller sees, so they can never disagree.
	const issuedAt = `COALESCE((SELECT MAX(a.created_at) FROM activity_log a
		                     WHERE a.action = 'invoice.finalise'
		                       AND a.entity = 'invoice'
		                       AND a.entity_public_id = i.public_id),
		                    i.created_at)`
	query := `
		SELECT i.public_id, COALESCE(i.number, ''),
		       COALESCE(c.name, ''), COALESCE(c.phone, ''),
		       COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines
		                 WHERE invoice_id = i.id), 0),
		       i.branch_id, ` + issuedAt + ` AS issued_at
		FROM invoices i
		LEFT JOIN customers c ON c.id = i.customer_id
		WHERE i.status = ? AND ` + issuedAt + ` <= ?
		  AND NOT EXISTS (SELECT 1 FROM notifications n
		                  WHERE n.entity = 'invoice'
		                    AND n.entity_public_id = i.public_id
		                    AND n.template = 'invoice_reminder'
		                    AND n.status = 'sent')`
	args := []any{InvoiceStatusFinalised, cutoff}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND i." + clause
		args = append(args, cargs...)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("unchased invoices: %w", err)
	}
	defer rows.Close()
	var out []FollowUp
	for rows.Next() {
		f := FollowUp{Kind: FollowUpInvoice}
		var subtotal int64
		if err := rows.Scan(&f.PublicID, &f.Number, &f.CustomerName,
			&f.CustomerPhone, &subtotal, &f.BranchID, &f.Since); err != nil {
			return nil, fmt.Errorf("scan unchased invoice: %w", err)
		}
		// Grand total exactly as InvoiceTotals computes it.
		f.Value = money.Piaster(subtotal + money.RoundHalfUp(subtotal*InvoiceVATPercent, 100))
		if f.Value <= 0 {
			continue // nothing to chase on a zero-value invoice
		}
		f.AgeDays = ageDays(f.Since, now)
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("unchased invoices: %w", err)
	}
	return out, nil
}

// NotificationRecord is one attempted send to log (migration 032).
type NotificationRecord struct {
	Template       string
	Entity         string
	EntityPublicID string
	Recipient      string
	Status         string // NotificationSent | NotificationFailed
	Error          string
	BranchID       int64
	CreatedBy      int64
}

// RecordNotification appends one row to the notifications log. It
// is called after the send attempt, never inside the transition /
// finalise transaction: a logging failure must not roll back work
// that already committed (callers log and move on).
func (s *Store) RecordNotification(ctx context.Context, rec NotificationRecord) error {
	if rec.Status != NotificationSent && rec.Status != NotificationFailed {
		return fmt.Errorf("حالة إشعار غير معروفة: %s", rec.Status)
	}
	if rec.BranchID <= 0 {
		rec.BranchID = 1
	}
	publicID, err := newPublicID()
	if err != nil {
		return fmt.Errorf("generate notification public id: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO notifications
		   (public_id, template, entity, entity_public_id, recipient, status, error, branch_id, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, rec.Template, rec.Entity, rec.EntityPublicID, rec.Recipient,
		rec.Status, rec.Error, rec.BranchID, rec.CreatedBy,
	); err != nil {
		return fmt.Errorf("record notification: %w", err)
	}
	return nil
}

// CustomerContact is who to notify about an order/invoice: the
// linked customer's name and phone (empty when no customer is
// linked or no phone is recorded — the caller then skips the send),
// the invoice number for the message, and the branch the
// notification row inherits.
type CustomerContact struct {
	CustomerName  string
	CustomerPhone string
	InvoiceNumber string
	BranchID      int64
}

// OrderCustomerContact resolves an order's customer contact through
// its invoice. sql.ErrNoRows for an unknown order.
func (s *Store) OrderCustomerContact(ctx context.Context, orderPublicID string) (CustomerContact, error) {
	var contact CustomerContact
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(c.name, ''), COALESCE(c.phone, ''),
		        COALESCE(i.number, ''), o.branch_id
		 FROM orders o
		 LEFT JOIN invoices i ON i.id = o.invoice_id
		 LEFT JOIN customers c ON c.id = i.customer_id
		 WHERE o.public_id = ?`, orderPublicID,
	).Scan(&contact.CustomerName, &contact.CustomerPhone, &contact.InvoiceNumber, &contact.BranchID)
	if errors.Is(err, sql.ErrNoRows) {
		return CustomerContact{}, sql.ErrNoRows
	}
	if err != nil {
		return CustomerContact{}, fmt.Errorf("order customer contact: %w", err)
	}
	return contact, nil
}

// InvoiceCustomerContact resolves an invoice's customer contact.
// ErrInvoiceNotFound for an unknown invoice.
func (s *Store) InvoiceCustomerContact(ctx context.Context, invoicePublicID string) (CustomerContact, error) {
	var contact CustomerContact
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(c.name, ''), COALESCE(c.phone, ''),
		        COALESCE(i.number, ''), i.branch_id
		 FROM invoices i
		 LEFT JOIN customers c ON c.id = i.customer_id
		 WHERE i.public_id = ?`, invoicePublicID,
	).Scan(&contact.CustomerName, &contact.CustomerPhone, &contact.InvoiceNumber, &contact.BranchID)
	if errors.Is(err, sql.ErrNoRows) {
		return CustomerContact{}, ErrInvoiceNotFound
	}
	if err != nil {
		return CustomerContact{}, fmt.Errorf("invoice customer contact: %w", err)
	}
	return contact, nil
}
