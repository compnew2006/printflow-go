package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"printflow-go/internal/money"
)

// Purchase orders with partial receiving (Stage 10, Task F5).
//
// A PO is placed with one supplier for one branch; its lines name
// catalog papers with an ordered quantity and a unit price (int64
// piasters per sheet). Receiving is partial and cumulative: each
// ReceivePO adds to a line's qty_received, never beyond qty_ordered
// (over-receiving is refused with ErrOverReceive, never clamped), and
// increments that branch's branch_stock — plus papers.stock_sheets,
// the display total, which a receipt genuinely increases (a transfer
// does not touch it because the tenant total is unchanged there).
// Status is recomputed from the lines in the same transaction:
// 'ordered' until something arrives, 'partial' while any line is
// short, 'received' only when every line is fully received.

const (
	POStatusOrdered  = "ordered"
	POStatusPartial  = "partial"
	POStatusReceived = "received"
)

// ErrPurchaseOrderNotFound is returned for an unknown PO (or line), and
// for a PO outside the caller's branch scope — a foreign branch's PO
// is indistinguishable from a nonexistent one.
var ErrPurchaseOrderNotFound = errors.New("purchase order not found")

// ErrOverReceive refuses a receipt that would push a line's cumulative
// received quantity past its ordered quantity.
var ErrOverReceive = errors.New("over-receive")

// OverReceiveError carries the Arabic refusal shown to the user;
// Error() returns that message alone (the sentinel never leaks).
type OverReceiveError struct{ Msg string }

func (e *OverReceiveError) Error() string { return e.Msg }

// Is reports ErrOverReceive so errors.Is(err, ErrOverReceive) holds.
func (e *OverReceiveError) Is(target error) bool { return target == ErrOverReceive }

// PurchaseOrderLine is one ordered paper on a PO.
type PurchaseOrderLine struct {
	ID          int64
	PublicID    string
	POID        int64
	PaperID     int64
	PaperKind   string
	PaperGSM    int
	QtyOrdered  int
	QtyReceived int
	UnitPrice   money.Piaster
}

// LineTotal is qty_ordered * unit_price in piasters.
func (l PurchaseOrderLine) LineTotal() money.Piaster {
	return money.Piaster(int64(l.QtyOrdered) * int64(l.UnitPrice))
}

// PurchaseOrder is one supplier order with its lines and total.
type PurchaseOrder struct {
	ID              int64
	PublicID        string
	SupplierID      int64
	SupplierName    string
	BranchID        int64
	Status          string
	ConfirmationRef string
	CreatedBy       int64
	CreatedAt       string
	Lines           []PurchaseOrderLine
	Total           money.Piaster
}

// PurchaseOrderLineInput is one line of a PO being created.
type PurchaseOrderLineInput struct {
	PaperID    int64
	QtyOrdered int
	UnitPrice  money.Piaster
}

// CreatePurchaseOrderInput is a new PO: supplier, receiving branch,
// the supplier's confirmation reference (may be empty), the acting
// user, and at least one line.
type CreatePurchaseOrderInput struct {
	SupplierID      int64
	BranchID        int64
	ConfirmationRef string
	CreatedBy       int64
	Lines           []PurchaseOrderLineInput
}

// CreatePurchaseOrder inserts a PO and its lines in one transaction.
// Validation (all ErrValidation, nothing stored): at least one line,
// every qty > 0, every unit price >= 0, no paper twice, and the
// supplier, branch and every paper must exist.
func (s *Store) CreatePurchaseOrder(ctx context.Context, in CreatePurchaseOrderInput) (PurchaseOrder, error) {
	if len(in.Lines) == 0 {
		return PurchaseOrder{}, validationErrorf("أمر الشراء لازم يكون فيه بند واحد على الأقل")
	}
	seen := make(map[int64]bool, len(in.Lines))
	var total int64
	for _, line := range in.Lines {
		if line.QtyOrdered <= 0 {
			return PurchaseOrder{}, validationErrorf("كمية كل بند لازم تكون أكبر من صفر")
		}
		if line.UnitPrice < 0 {
			return PurchaseOrder{}, validationErrorf("سعر الوحدة مينفعش يكون سالب")
		}
		if seen[line.PaperID] {
			return PurchaseOrder{}, validationErrorf("نفس الورق مكرر في أمر الشراء — اجمعه في بند واحد")
		}
		seen[line.PaperID] = true
		lineTotal := int64(line.QtyOrdered) * int64(line.UnitPrice)
		if line.UnitPrice > 0 && lineTotal/int64(line.UnitPrice) != int64(line.QtyOrdered) {
			return PurchaseOrder{}, validationErrorf("قيمة البند كبيرة زيادة عن اللزوم")
		}
		total += lineTotal
		if total < 0 {
			return PurchaseOrder{}, validationErrorf("إجمالي أمر الشراء كبير زيادة عن اللزوم")
		}
	}
	if in.BranchID <= 0 {
		in.BranchID = 1
	}
	in.ConfirmationRef = strings.TrimSpace(in.ConfirmationRef)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("begin create purchase order: %w", err)
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM suppliers WHERE id = ?`, in.SupplierID).Scan(&exists); err != nil {
		return PurchaseOrder{}, fmt.Errorf("check supplier: %w", err)
	}
	if exists == 0 {
		return PurchaseOrder{}, validationErrorf("المورد المختار مش موجود")
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM branches WHERE id = ?`, in.BranchID).Scan(&exists); err != nil {
		return PurchaseOrder{}, fmt.Errorf("check branch: %w", err)
	}
	if exists == 0 {
		return PurchaseOrder{}, validationErrorf("الفرع المختار مش موجود")
	}
	for _, line := range in.Lines {
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM papers WHERE id = ?`, line.PaperID).Scan(&exists); err != nil {
			return PurchaseOrder{}, fmt.Errorf("check paper: %w", err)
		}
		if exists == 0 {
			return PurchaseOrder{}, validationErrorf("الورق المختار مش موجود في الكتالوج")
		}
	}

	publicID, err := newPublicID()
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("generate purchase order public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO purchase_orders (public_id, supplier_id, branch_id, status, confirmation_ref, created_by)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		publicID, in.SupplierID, in.BranchID, POStatusOrdered, in.ConfirmationRef, in.CreatedBy)
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("insert purchase order: %w", err)
	}
	poID, err := res.LastInsertId()
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("purchase order row id: %w", err)
	}
	for _, line := range in.Lines {
		linePublicID, err := newPublicID()
		if err != nil {
			return PurchaseOrder{}, fmt.Errorf("generate purchase order line public id: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO purchase_order_lines (public_id, po_id, paper_id, qty_ordered, unit_price)
			 VALUES (?, ?, ?, ?, ?)`,
			linePublicID, poID, line.PaperID, line.QtyOrdered, int64(line.UnitPrice)); err != nil {
			return PurchaseOrder{}, fmt.Errorf("insert purchase order line: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return PurchaseOrder{}, fmt.Errorf("commit create purchase order: %w", err)
	}
	return s.PurchaseOrderByPublicID(ctx, publicID, BranchScope{BranchID: in.BranchID})
}

// purchaseOrderQuery is the PO header projection (supplier name joined).
const purchaseOrderQuery = `
	SELECT po.id, po.public_id, po.supplier_id, sup.name, po.branch_id,
	       po.status, po.confirmation_ref, po.created_by, po.created_at
	FROM purchase_orders po
	JOIN suppliers sup ON sup.id = po.supplier_id`

func scanPurchaseOrder(row interface{ Scan(...any) error }) (PurchaseOrder, error) {
	var po PurchaseOrder
	err := row.Scan(&po.ID, &po.PublicID, &po.SupplierID, &po.SupplierName,
		&po.BranchID, &po.Status, &po.ConfirmationRef, &po.CreatedBy, &po.CreatedAt)
	return po, err
}

// loadPOLines fills po.Lines and po.Total from the line rows.
func (s *Store) loadPOLines(ctx context.Context, po *PurchaseOrder) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT l.id, l.public_id, l.po_id, l.paper_id, p.kind, p.gsm,
		        l.qty_ordered, l.qty_received, l.unit_price
		 FROM purchase_order_lines l
		 JOIN papers p ON p.id = l.paper_id
		 WHERE l.po_id = ? ORDER BY l.id`, po.ID)
	if err != nil {
		return fmt.Errorf("list purchase order lines: %w", err)
	}
	defer rows.Close()
	po.Lines = nil
	po.Total = 0
	for rows.Next() {
		var line PurchaseOrderLine
		var price int64
		if err := rows.Scan(&line.ID, &line.PublicID, &line.POID, &line.PaperID,
			&line.PaperKind, &line.PaperGSM, &line.QtyOrdered, &line.QtyReceived, &price); err != nil {
			return fmt.Errorf("scan purchase order line: %w", err)
		}
		line.UnitPrice = money.Piaster(price)
		po.Total += line.LineTotal()
		po.Lines = append(po.Lines, line)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list purchase order lines: %w", err)
	}
	return nil
}

// ListPurchaseOrders returns the POs visible under sc (newest first),
// each with its lines and total.
func (s *Store) ListPurchaseOrders(ctx context.Context, sc BranchScope) ([]PurchaseOrder, error) {
	query := purchaseOrderQuery
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		// The clause names branch_id; qualify it for the join.
		query += " WHERE po." + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY po.id DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list purchase orders: %w", err)
	}
	defer rows.Close()
	var pos []PurchaseOrder
	for rows.Next() {
		po, err := scanPurchaseOrder(rows)
		if err != nil {
			return nil, fmt.Errorf("scan purchase order: %w", err)
		}
		pos = append(pos, po)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list purchase orders: %w", err)
	}
	for i := range pos {
		if err := s.loadPOLines(ctx, &pos[i]); err != nil {
			return nil, err
		}
	}
	return pos, nil
}

// PurchaseOrderByPublicID loads one PO by public id under sc; a PO of
// another branch (without branches.cross) is ErrPurchaseOrderNotFound,
// exactly like an unknown id.
func (s *Store) PurchaseOrderByPublicID(ctx context.Context, publicID string, sc BranchScope) (PurchaseOrder, error) {
	query := purchaseOrderQuery + " WHERE po.public_id = ?"
	args := []any{publicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND po." + clause
		args = append(args, cargs...)
	}
	po, err := scanPurchaseOrder(s.db.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return PurchaseOrder{}, ErrPurchaseOrderNotFound
	}
	if err != nil {
		return PurchaseOrder{}, fmt.Errorf("load purchase order: %w", err)
	}
	if err := s.loadPOLines(ctx, &po); err != nil {
		return PurchaseOrder{}, err
	}
	return po, nil
}

// ReceivePO records a (possibly partial) receipt of qty sheets against
// one line of a PO, in one transaction:
//
//   - qty must be > 0;
//   - the guarded line update only applies while the cumulative
//     received stays <= ordered — a receipt past that is ErrOverReceive
//     and changes nothing (line, stock and status all untouched);
//   - branch_stock for the PO's branch (and the papers.stock_sheets
//     display total) increase by qty;
//   - the PO status is recomputed from its lines: 'received' only
//     when every line is fully received, else 'partial' once anything
//     has arrived.
func (s *Store) ReceivePO(ctx context.Context, poID, lineID int64, qty int) error {
	if qty <= 0 {
		return validationErrorf("كمية الاستلام لازم تكون أكبر من صفر")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin receive purchase order: %w", err)
	}
	defer tx.Rollback()

	var branchID int64
	err = tx.QueryRowContext(ctx,
		`SELECT branch_id FROM purchase_orders WHERE id = ?`, poID).Scan(&branchID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPurchaseOrderNotFound
	}
	if err != nil {
		return fmt.Errorf("load purchase order for receive: %w", err)
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE purchase_order_lines SET qty_received = qty_received + ?
		 WHERE id = ? AND po_id = ? AND qty_received + ? <= qty_ordered`,
		qty, lineID, poID, qty)
	if err != nil {
		return fmt.Errorf("receive purchase order line: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("receive purchase order line rows affected: %w", err)
	}
	if affected == 0 {
		// Either the line does not belong to this PO, or the receipt
		// would exceed the ordered quantity.
		var ordered, received int
		err := tx.QueryRowContext(ctx,
			`SELECT qty_ordered, qty_received FROM purchase_order_lines
			 WHERE id = ? AND po_id = ?`, lineID, poID).Scan(&ordered, &received)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPurchaseOrderNotFound
		}
		if err != nil {
			return fmt.Errorf("check purchase order line: %w", err)
		}
		return &OverReceiveError{Msg: fmt.Sprintf(
			"الاستلام ده هيعدّي الكمية المطلوبة (المطلوب %d، المستلم %d، الباقي %d)",
			ordered, received, ordered-received)}
	}

	var paperID int64
	if err := tx.QueryRowContext(ctx,
		`SELECT paper_id FROM purchase_order_lines WHERE id = ?`, lineID).Scan(&paperID); err != nil {
		return fmt.Errorf("load received paper: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (?, ?, ?)
		 ON CONFLICT (paper_id, branch_id) DO UPDATE SET qty = qty + excluded.qty`,
		paperID, branchID, qty); err != nil {
		return fmt.Errorf("credit branch stock on receive: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE papers SET stock_sheets = stock_sheets + ? WHERE id = ?`,
		qty, paperID); err != nil {
		return fmt.Errorf("credit paper stock total on receive: %w", err)
	}

	// Status from the lines, in the same transaction.
	var lines, fullLines, receivedTotal int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*),
		        COALESCE(SUM(qty_received >= qty_ordered), 0),
		        COALESCE(SUM(qty_received), 0)
		 FROM purchase_order_lines WHERE po_id = ?`, poID).
		Scan(&lines, &fullLines, &receivedTotal); err != nil {
		return fmt.Errorf("recompute purchase order status: %w", err)
	}
	status := POStatusOrdered
	switch {
	case lines > 0 && fullLines == lines:
		status = POStatusReceived
	case receivedTotal > 0:
		status = POStatusPartial
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE purchase_orders SET status = ? WHERE id = ?`, status, poID); err != nil {
		return fmt.Errorf("update purchase order status: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit receive purchase order: %w", err)
	}
	return nil
}
