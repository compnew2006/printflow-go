// Job stages + tracking list (Stage 6, Task 26): the real orders
// table behind the workshop ↔ management views (MT8), closing
// Instinct blocker 4.
//
// Stage identity: the seeded stages.id (1-6) matches the index into
// workshop.Stages — the ONE state machine. Name/colour/position in
// the stages table are display settings (rename/reorder/recolour);
// GetOrderStage/SetStage always speak canonical workshop.Stages names
// so a rename can never break workshop.ValidTransition. The tracking
// list shows the display name; the transition form posts the
// canonical name.
//
// ready_for_delivery is owned here: SetStage sets it when the order
// enters جاهز للتسليم and clears it when the order leaves that stage
// (backward for rework or forward to تم التسليم). Nothing else
// writes the flag.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"printflow-go/internal/money"
	"printflow-go/internal/workshop"
)

// ErrStageNotFound is returned when a stage-settings update names a
// stage id that does not exist.
var ErrStageNotFound = errors.New("المرحلة غير موجودة")

// Stage is one display row of the stages table. ID is the canonical
// identity (workshop.Stages[ID-1]); Name/Colour/Position are the
// manager-editable display settings.
type Stage struct {
	ID       int64
	Name     string
	Colour   string
	Position int
}

// TrackingOrder is one row of the tracking list. Stage is the display
// name from the stages table; CanonicalStage is the workshop.Stages
// name the transition form posts. TotalPiasters is the linked
// invoice's grand total (net after discount + VAT + stored POS fee,
// int64 piasters) and FeePiasters that fee part of it, meaningful
// only when HasInvoice — callers must gate both behind
// workshop.CanSeePricing before rendering.
type TrackingOrder struct {
	ID               int64
	PublicID         string
	HasInvoice       bool
	InvoicePublicID  string
	InvoiceNumber    string
	CustomerName     string
	StageID          int64
	Stage            string
	CanonicalStage   string
	StageColour      string
	AssigneeName     string
	DueDate          string
	BranchID         int64
	ReadyForDelivery bool
	TotalPiasters    int64
	FeePiasters      int64
	Overdue          bool
	OverdueDays      int
	CreatedAt        string
}

// canonicalStageID maps a workshop.Stages name to its seeded stages.id.
func canonicalStageID(name string) (int64, bool) {
	for i, s := range workshop.Stages {
		if s == name {
			return int64(i + 1), true
		}
	}
	return 0, false
}

// canonicalStageName maps a seeded stages.id back to its
// workshop.Stages name.
func canonicalStageName(id int64) (string, bool) {
	if id < 1 || id > int64(len(workshop.Stages)) {
		return "", false
	}
	return workshop.Stages[id-1], true
}

// deliveredStageID / readyStageID are the canonical ids the overdue
// filter and the ready flag key on — ids, not names, so renames and
// reorders cannot change their meaning.
func deliveredStageID() int64 {
	id, _ := canonicalStageID(workshop.Stages[len(workshop.Stages)-1])
	return id
}

func readyStageID() int64 {
	id, _ := canonicalStageID("جاهز للتسليم")
	return id
}

// ListStages returns the display stages in position order.
func (s *Store) ListStages(ctx context.Context) ([]Stage, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, name, colour, position FROM stages ORDER BY position",
	)
	if err != nil {
		return nil, fmt.Errorf("list stages: %w", err)
	}
	defer rows.Close()
	var stages []Stage
	for rows.Next() {
		var st Stage
		if err := rows.Scan(&st.ID, &st.Name, &st.Colour, &st.Position); err != nil {
			return nil, fmt.Errorf("scan stage: %w", err)
		}
		stages = append(stages, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list stages: %w", err)
	}
	return stages, nil
}

// validColour reports whether colour is a #rrggbb hex colour — the
// only shape the tracking template may put in a style attribute.
func validColour(colour string) bool {
	if len(colour) != 7 || colour[0] != '#' {
		return false
	}
	for _, c := range colour[1:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// UpdateStage updates one stage's display name, colour and position.
// The reorder is a move: the stage takes the requested position and
// the stages between shift by one, so positions stay a permutation of
// 1..N (the UNIQUE(position) constraint is honoured by parking every
// position negative inside the same transaction first). A blank or
// duplicate name, a non-#rrggbb colour, and an out-of-range position
// are rejected with Arabic errors and change nothing.
func (s *Store) UpdateStage(ctx context.Context, id int64, name, colour string, position int) error {
	name = strings.TrimSpace(name)
	colour = strings.TrimSpace(colour)
	if name == "" {
		return fmt.Errorf("اسم المرحلة مطلوب")
	}
	if !validColour(colour) {
		return fmt.Errorf("لون المرحلة لازم يكون بصيغة #rrggbb")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update stage: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, "SELECT id, name FROM stages ORDER BY position")
	if err != nil {
		return fmt.Errorf("list stages for update: %w", err)
	}
	var order []int64
	found := false
	for rows.Next() {
		var stageID int64
		var stageName string
		if err := rows.Scan(&stageID, &stageName); err != nil {
			rows.Close()
			return fmt.Errorf("scan stage for update: %w", err)
		}
		if stageID == id {
			found = true
		} else if stageName == name {
			rows.Close()
			return fmt.Errorf("فيه مرحلة تانية بنفس الاسم")
		}
		order = append(order, stageID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("list stages for update: %w", err)
	}
	rows.Close()
	if !found {
		return ErrStageNotFound
	}
	if position < 1 || position > len(order) {
		return fmt.Errorf("ترتيب المرحلة لازم يكون من 1 لـ %d", len(order))
	}

	// Move id to the requested position, shifting the rest.
	next := make([]int64, 0, len(order))
	for _, stageID := range order {
		if stageID != id {
			next = append(next, stageID)
		}
	}
	next = append(next, 0)
	copy(next[position:], next[position-1:])
	next[position-1] = id

	if _, err := tx.ExecContext(ctx, "UPDATE stages SET position = -position"); err != nil {
		return fmt.Errorf("park stage positions: %w", err)
	}
	for i, stageID := range next {
		if _, err := tx.ExecContext(ctx,
			"UPDATE stages SET position = ? WHERE id = ?", i+1, stageID,
		); err != nil {
			return fmt.Errorf("reorder stage %d: %w", stageID, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE stages SET name = ?, colour = ? WHERE id = ?", name, colour, id,
	); err != nil {
		return fmt.Errorf("update stage %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update stage: %w", err)
	}
	return nil
}

// listOrders is the shared tracking query. lateOnly applies the exact
// overdue predicate: due_date < today AND stage is not تم التسليم.
// today is a YYYY-MM-DD date; empty means the server's today.
func (s *Store) listOrders(ctx context.Context, sc BranchScope, lateOnly bool, today string) ([]TrackingOrder, error) {
	if today == "" {
		today = time.Now().Format("2006-01-02")
	}
	todayDate, err := time.Parse("2006-01-02", today)
	if err != nil {
		return nil, fmt.Errorf("تاريخ اليوم غير صالح")
	}
	query := `
		SELECT o.id, o.public_id, o.invoice_id,
		       COALESCE(i.public_id, ''), COALESCE(i.number, ''),
		       COALESCE(c.name, ''), o.stage_id, st.name, st.colour,
		       COALESCE(u.name, ''), COALESCE(o.due_date, ''), o.branch_id,
		       o.ready_for_delivery, o.created_at,
		       COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines
		                 WHERE invoice_id = o.invoice_id), 0),
		       COALESCE(i.discount_pct, 0), COALESCE(i.fee_amount, 0), COALESCE(i.vat_bps, 1400), COALESCE(i.exchange_rate_micro, 1000000)
		FROM orders o
		JOIN stages st ON st.id = o.stage_id
		LEFT JOIN invoices i ON i.id = o.invoice_id
		LEFT JOIN customers c ON c.id = i.customer_id
		LEFT JOIN users u ON u.id = o.assignee_id`
	var conds []string
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		conds = append(conds, "o."+clause)
		args = append(args, cargs...)
	}
	if lateOnly {
		conds = append(conds, "o.due_date IS NOT NULL AND o.due_date < ? AND o.stage_id != ?")
		args = append(args, today, deliveredStageID())
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY o.due_date IS NULL, o.due_date, o.id"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	defer rows.Close()
	var orders []TrackingOrder
	for rows.Next() {
		var o TrackingOrder
		var invoiceID sql.NullInt64
		var ready int
		var subtotal int64
		var discountPct int
		var feeAmount int64
		var vatBps int
		var rateMicro int64
		if err := rows.Scan(&o.ID, &o.PublicID, &invoiceID, &o.InvoicePublicID,
			&o.InvoiceNumber, &o.CustomerName, &o.StageID, &o.Stage,
			&o.StageColour, &o.AssigneeName, &o.DueDate, &o.BranchID,
			&ready, &o.CreatedAt, &subtotal, &discountPct, &feeAmount, &vatBps, &rateMicro); err != nil {
			return nil, fmt.Errorf("scan order: %w", err)
		}
		o.HasInvoice = invoiceID.Valid
		o.ReadyForDelivery = ready != 0
		if canonical, ok := canonicalStageName(o.StageID); ok {
			o.CanonicalStage = canonical
		}
		if o.HasInvoice {
			// Grand total exactly as InvoiceTotals computes it:
			// gross from stored lines, discount subtracted, 14%
			// VAT on the net rounded half up, plus any stored
			// POS fee.
			totals := TotalsWithFeeVAT(money.Piaster(subtotal), discountPct, money.Piaster(feeAmount), vatBps)
			o.TotalPiasters = int64(money.ConvertMinor(totals.Grand, rateMicro))
			o.FeePiasters = int64(money.ConvertMinor(totals.Fee, rateMicro))
		}
		if o.DueDate != "" && o.StageID != deliveredStageID() {
			if due, err := time.Parse("2006-01-02", o.DueDate); err == nil && due.Before(todayDate) {
				o.Overdue = true
				o.OverdueDays = int(todayDate.Sub(due).Hours() / 24)
			}
		}
		orders = append(orders, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list orders: %w", err)
	}
	return orders, nil
}

// ListOrders returns the tracking list under scope sc; lateOnly keeps
// only overdue orders (due_date < today, not تم التسليم).
func (s *Store) ListOrders(ctx context.Context, sc BranchScope, lateOnly bool, today string) ([]TrackingOrder, error) {
	return s.listOrders(ctx, sc, lateOnly, today)
}

// OverdueOrders returns exactly the overdue orders under scope sc:
// due_date < today AND stage != تم التسليم.
func (s *Store) OverdueOrders(ctx context.Context, sc BranchScope, today string) ([]TrackingOrder, error) {
	return s.listOrders(ctx, sc, true, today)
}

// GetOrderStage implements workshop.OrderStageStore on real orders:
// the canonical workshop.Stages name of the order's stage, or
// sql.ErrNoRows for an unknown public id.
func (s *Store) GetOrderStage(ctx context.Context, publicID string) (string, error) {
	var stageID int64
	err := s.db.QueryRowContext(ctx,
		"SELECT stage_id FROM orders WHERE public_id = ?", publicID,
	).Scan(&stageID)
	if err != nil {
		return "", err
	}
	name, ok := canonicalStageName(stageID)
	if !ok {
		return "", fmt.Errorf("طلب %s على مرحلة غير معروفة (%d)", publicID, stageID)
	}
	return name, nil
}

// SetStage implements workshop.OrderStageStore on real orders: it
// moves the order to the canonical stage, owns ready_for_delivery
// (set on entering جاهز للتسليم, cleared on leaving it), and writes
// an activity_log entry — all in one transaction. An unknown public
// id is sql.ErrNoRows; an unknown stage name is an Arabic error.
func (s *Store) SetStage(ctx context.Context, publicID, stage string, byUser int64) error {
	stageID, ok := canonicalStageID(stage)
	if !ok {
		return fmt.Errorf("مرحلة غير معروفة: %s", stage)
	}
	ready := 0
	if stageID == readyStageID() {
		ready = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set stage: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		"UPDATE orders SET stage_id = ?, ready_for_delivery = ? WHERE public_id = ?",
		stageID, ready, publicID,
	)
	if err != nil {
		return fmt.Errorf("set stage: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set stage rows affected: %w", err)
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	var branchID int64
	var invoiceID sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		"SELECT branch_id, invoice_id FROM orders WHERE public_id = ?", publicID,
	).Scan(&branchID, &invoiceID); err != nil {
		return fmt.Errorf("read order branch: %w", err)
	}
	// EgyPrint item 4: entering جاهز للتسليم/تم التسليم is "produced" —
	// consume any BOM not yet deducted at finalise (idempotent
	// ledger, guarded debit; insufficient stock blocks the move).
	if invoiceID.Valid && (stageID == readyStageID() || stageID == deliveredStageID()) {
		if err := consumeBOMTx(ctx, tx, invoiceID.Int64, false); err != nil {
			return err
		}
	}
	if err := s.LogTx(ctx, tx, byUser, "order.stage", "order", publicID, branchID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit set stage: %w", err)
	}
	return nil
}

// ensureOrderForInvoiceTx creates the work order for a finalised
// invoice inside the caller's transaction: stage جديد, branch
// inherited from the invoice, only when no order exists for the
// invoice yet (the partial UNIQUE index on invoice_id is the
// backstop). Called by Finalise so the order and the finalise commit
// or roll back together.
func ensureOrderForInvoiceTx(ctx context.Context, tx *sql.Tx, invoiceID int64) error {
	publicID, err := newPublicID()
	if err != nil {
		return fmt.Errorf("generate order public id: %w", err)
	}
	newStageID, _ := canonicalStageID(workshop.Stages[0])
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO orders (public_id, invoice_id, stage_id, branch_id)
		 SELECT ?, i.id, ?, i.branch_id FROM invoices i
		 WHERE i.id = ?
		   AND NOT EXISTS (SELECT 1 FROM orders WHERE invoice_id = i.id)`,
		publicID, newStageID, invoiceID,
	); err != nil {
		return fmt.Errorf("create order for invoice %d: %w", invoiceID, err)
	}
	return nil
}

// OrderBranch returns the branch an order belongs to, or
// sql.ErrNoRows for an unknown public id. The transition endpoint
// uses it to branch-scope stage moves without listing orders.
func (s *Store) OrderBranch(ctx context.Context, publicID string) (int64, error) {
	var branchID int64
	err := s.db.QueryRowContext(ctx,
		"SELECT branch_id FROM orders WHERE public_id = ?", publicID,
	).Scan(&branchID)
	return branchID, err
}

// OrderStatus is one order's current stage for the live status
// fragment (Task L2): the display stage name + colour, the
// canonical workshop.Stages name (FIX-SELECT-LIVE: the fragment's
// data-stage, matching the tracking row's transition-select option
// values so live.js can sync the select — the display name cannot,
// it is tenant-renamable) and the order's branch (for scoping). It
// deliberately carries nothing else — no customer, no invoice, no
// prices — so the fragment built from it is workshop-safe for every
// role.
type OrderStatus struct {
	Stage          string
	CanonicalStage string
	StageColour    string
	BranchID       int64
}

// OrderStatus returns the order's current display stage, or
// sql.ErrNoRows for an unknown public id. Stage is the (possibly
// renamed) display name from the stages table — callers rendering
// it must escape it, like every tenant-renamable string.
// CanonicalStage is empty only if stage_id is outside the seeded
// 1-6 range (corrupt data); the fragment then syncs nothing.
func (s *Store) OrderStatus(ctx context.Context, publicID string) (OrderStatus, error) {
	var status OrderStatus
	var stageID int64
	err := s.db.QueryRowContext(ctx,
		`SELECT st.name, st.colour, o.branch_id, o.stage_id
		 FROM orders o JOIN stages st ON st.id = o.stage_id
		 WHERE o.public_id = ?`, publicID,
	).Scan(&status.Stage, &status.StageColour, &status.BranchID, &stageID)
	if err == nil {
		if canonical, ok := canonicalStageName(stageID); ok {
			status.CanonicalStage = canonical
		}
	}
	return status, err
}
