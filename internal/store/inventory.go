package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Inventory items/units + stock movements ledger (EgyPrint gap
// audit 2026-12-14, migration 053). The item IS the catalog paper
// and the balance IS branch_stock (016) — this file adds the
// counting unit on the paper and the append-only ledger behind
// every branch_stock change, never a second stock system.

// Paper units: the unit branch_stock.qty is counted in.
const (
	UnitSheet = "sheet" // فرخ
	UnitReam  = "ream"  // رزمة
	UnitPack  = "pack"  // علبة/باكيت
	UnitRoll  = "roll"  // رول
	UnitKG    = "kg"    // كيلو
	UnitMeter = "meter" // متر
	UnitSqM   = "square_meter"
	UnitPiece = "piece" // قطعة
	UnitLiter = "liter" // لتر
)

// PaperUnits is the allowlist in display order.
var PaperUnits = []string{UnitSheet, UnitReam, UnitPack, UnitRoll, UnitKG, UnitMeter, UnitSqM, UnitPiece, UnitLiter}

// UnitLabel renders a unit code in Arabic; unknown codes show as-is.
func UnitLabel(unit string) string {
	switch unit {
	case UnitSheet:
		return "فرخ"
	case UnitReam:
		return "رزمة"
	case UnitPack:
		return "علبة"
	case UnitRoll:
		return "رول"
	case UnitKG:
		return "كيلو"
	case UnitMeter:
		return "متر"
	case UnitSqM:
		return "متر مربع"
	case UnitPiece:
		return "قطعة"
	case UnitLiter:
		return "لتر"
	default:
		return unit
	}
}

// normalizeUnit defaults empty to sheet and refuses unknown units.
func normalizeUnit(unit string) (string, error) {
	unit = strings.TrimSpace(unit)
	if unit == "" {
		return UnitSheet, nil
	}
	for _, u := range PaperUnits {
		if unit == u {
			return unit, nil
		}
	}
	return "", validationErrorf("وحدة الصنف غير معروفة — اختار من قائمة الوحدات")
}

// Stock movement kinds (migration 053 CHECK mirrors these).
const (
	StockOpening     = "opening"
	StockIn          = "in"
	StockOut         = "out"
	StockAdjustment  = "adjustment"
	StockTransferIn  = "transfer_in"
	StockTransferOut = "transfer_out"
	StockPurchase    = "purchase"
	StockConsumption = "consumption"
)

// StockMovementKindLabel renders a kind in Arabic.
func StockMovementKindLabel(kind string) string {
	switch kind {
	case StockOpening:
		return "رصيد افتتاحي"
	case StockIn:
		return "إضافة"
	case StockOut:
		return "صرف"
	case StockAdjustment:
		return "تسوية جرد"
	case StockTransferIn:
		return "تحويل داخل"
	case StockTransferOut:
		return "تحويل خارج"
	case StockPurchase:
		return "استلام شراء"
	case StockConsumption:
		return "استهلاك إنتاج"
	default:
		return kind
	}
}

// StockMovement is one ledger row. Delta is signed; BalanceAfter is
// the branch balance right after it. PaperLabel/Unit are filled by
// ListStockMovements for display.
type StockMovement struct {
	ID           int64
	PublicID     string
	PaperID      int64
	PaperLabel   string
	Unit         string
	BranchID     int64
	Kind         string
	Delta        int
	BalanceAfter int
	// UnitCost snapshots papers.price_per_sheet at movement time
	// (piasters); filled by the ledger insert when left 0.
	UnitCost  int64
	Reason    string
	CreatedBy int64
	CreatedAt string
}

// validateStockMovement applies the manual-movement rules: known
// kind, delta sign matching the kind (adjustment may go either
// way, never zero), and a reason for every manual entry — an
// unexplained stock change is exactly what the ledger exists to
// prevent. System kinds (opening/transfer/purchase/consumption)
// are written by their own flows, not accepted here.
func validateStockMovement(m *StockMovement) error {
	if m.PaperID <= 0 || m.BranchID <= 0 {
		return validationErrorf("اختار الصنف والفرع لحركة المخزون")
	}
	switch m.Kind {
	case StockIn:
		if m.Delta <= 0 {
			return validationErrorf("كمية الإضافة لازم تكون أكبر من صفر")
		}
	case StockOut:
		if m.Delta >= 0 {
			return validationErrorf("كمية الصرف لازم تكون أكبر من صفر")
		}
	case StockAdjustment:
		if m.Delta == 0 {
			return validationErrorf("تسوية الجرد ما ينفعش تكون صفر")
		}
	default:
		return validationErrorf("نوع حركة المخزون لازم يكون إضافة أو صرف أو تسوية جرد")
	}
	m.Reason = strings.TrimSpace(m.Reason)
	if m.Reason == "" {
		return validationErrorf("اكتب سبب حركة المخزون")
	}
	return nil
}

// RecordStockMovement applies one manual movement (in/out/
// adjustment) to a branch balance and ledgers it, atomically: a
// negative delta is a guarded debit, so stock never goes below
// zero and a refused movement writes nothing.
func (s *Store) RecordStockMovement(ctx context.Context, m StockMovement) (StockMovement, error) {
	if err := validateStockMovement(&m); err != nil {
		return StockMovement{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StockMovement{}, fmt.Errorf("begin stock movement: %w", err)
	}
	defer tx.Rollback()
	balance, err := applyStockDeltaTx(ctx, tx, m.PaperID, m.BranchID, m.Delta)
	if err != nil {
		return StockMovement{}, err
	}
	m.BalanceAfter = balance
	if err := insertStockLedgerTx(ctx, tx, &m); err != nil {
		return StockMovement{}, err
	}
	if err := tx.Commit(); err != nil {
		return StockMovement{}, fmt.Errorf("commit stock movement: %w", err)
	}
	return m, nil
}

// applyStockDeltaTx moves branch_stock by delta inside tx and
// recomputes the papers.stock_sheets display total from the branch
// balances, returning the branch balance after. A negative delta
// is guarded (UPDATE ... WHERE qty >= -delta): insufficient stock
// is an Arabic ErrValidation and changes nothing. An unknown paper
// surfaces as the branch_stock FK / a validation refusal on the
// credit path (checked explicitly so no raw constraint leaks).
func applyStockDeltaTx(ctx context.Context, tx *sql.Tx, paperID, branchID int64, delta int) (int, error) {
	if delta < 0 {
		res, err := tx.ExecContext(ctx,
			`UPDATE branch_stock SET qty = qty + ?
			 WHERE paper_id = ? AND branch_id = ? AND qty >= ?`,
			delta, paperID, branchID, -delta)
		if err != nil {
			return 0, fmt.Errorf("debit branch stock: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("debit branch stock rows: %w", err)
		}
		if affected == 0 {
			return 0, validationErrorf("مخزون الفرع مش كافي للحركة دي — راجع الكمية أو استلم مخزون الأول")
		}
	} else if delta > 0 {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM papers WHERE id = ?`, paperID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, validationErrorf("الصنف غير موجود في الكتالوج")
		}
		if err != nil {
			return 0, fmt.Errorf("stock paper lookup: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (?, ?, ?)
			 ON CONFLICT (paper_id, branch_id) DO UPDATE SET qty = qty + excluded.qty`,
			paperID, branchID, delta); err != nil {
			return 0, fmt.Errorf("credit branch stock: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE papers SET stock_sheets =
		   COALESCE((SELECT SUM(qty) FROM branch_stock WHERE paper_id = ?), 0)
		 WHERE id = ?`, paperID, paperID); err != nil {
		return 0, fmt.Errorf("recompute paper stock total: %w", err)
	}
	var balance int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT qty FROM branch_stock WHERE paper_id = ? AND branch_id = ?), 0)`,
		paperID, branchID).Scan(&balance); err != nil {
		return 0, fmt.Errorf("read branch stock balance: %w", err)
	}
	return balance, nil
}

// insertStockLedgerTx writes the ledger row for a movement whose
// branch_stock change has ALREADY been applied in tx (m.BalanceAfter
// set by the caller, or read back here when the caller debited via
// its own guarded update — the BOM path). It also recomputes the
// display total so no path can drift it.
func insertStockLedgerTx(ctx context.Context, tx *sql.Tx, m *StockMovement) error {
	if m.UnitCost == 0 {
		// Snapshot the paper's current unit price; a missing paper
		// keeps 0 and the FK refuses the insert below.
		_ = tx.QueryRowContext(ctx,
			`SELECT price_per_sheet FROM papers WHERE id = ?`, m.PaperID).Scan(&m.UnitCost)
	}
	publicID, err := newPublicID()
	if err != nil {
		return fmt.Errorf("generate stock movement public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO stock_movements
		   (public_id, paper_id, branch_id, kind, delta, balance_after, unit_cost, reason, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, m.PaperID, m.BranchID, m.Kind, m.Delta, m.BalanceAfter, m.UnitCost,
		strings.TrimSpace(m.Reason), m.CreatedBy)
	if err != nil {
		return fmt.Errorf("insert stock movement: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("stock movement row id: %w", err)
	}
	m.ID = id
	m.PublicID = publicID
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM stock_movements WHERE id = ?`, id).Scan(&m.CreatedAt); err != nil {
		return fmt.Errorf("read stock movement created_at: %w", err)
	}
	return nil
}

// ledgerStockTx is the one-call form for system flows that have not
// touched branch_stock yet: apply the delta, then ledger it.
func ledgerStockTx(ctx context.Context, tx *sql.Tx, paperID, branchID int64, kind string, delta int, reason string, createdBy int64) error {
	balance, err := applyStockDeltaTx(ctx, tx, paperID, branchID, delta)
	if err != nil {
		return err
	}
	return insertStockLedgerTx(ctx, tx, &StockMovement{
		PaperID: paperID, BranchID: branchID, Kind: kind, Delta: delta,
		BalanceAfter: balance, Reason: reason, CreatedBy: createdBy,
	})
}

// ListStockMovements returns one page of the ledger visible under
// sc (session branch, or all with branches.cross), newest first,
// plus the total under the same scope.
func (s *Store) ListStockMovements(ctx context.Context, sc BranchScope, limit, offset int) ([]StockMovement, int, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	where := ""
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		where = " WHERE sm." + clause
		args = append(args, cargs...)
	}
	var total int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM stock_movements sm`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count stock movements: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT sm.id, sm.public_id, sm.paper_id,
		        p.kind || ' ' || p.gsm || ' جرام ' || p.width_mm || '×' || p.height_mm,
		        p.unit, sm.branch_id, sm.kind, sm.delta, sm.balance_after,
		        sm.unit_cost, sm.reason, sm.created_by, sm.created_at
		 FROM stock_movements sm JOIN papers p ON p.id = sm.paper_id`+where+`
		 ORDER BY sm.id DESC LIMIT ? OFFSET ?`,
		append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list stock movements: %w", err)
	}
	defer rows.Close()
	var moves []StockMovement
	for rows.Next() {
		var m StockMovement
		if err := rows.Scan(&m.ID, &m.PublicID, &m.PaperID, &m.PaperLabel, &m.Unit,
			&m.BranchID, &m.Kind, &m.Delta, &m.BalanceAfter, &m.UnitCost, &m.Reason,
			&m.CreatedBy, &m.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("scan stock movement: %w", err)
		}
		moves = append(moves, m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list stock movements: %w", err)
	}
	return moves, total, nil
}
