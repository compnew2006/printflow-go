package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"printflow-go/internal/barcode"
)

// Barcode/QR job tracking (Stage 10, Task F9).
//
// A floor scan is one floor_scans row (migration 037): the work
// order, its branch (inherited), who scanned, and the SERVER
// timestamp — scanned_at is the column default, never a client
// value, so a scan cannot be backdated from the browser.
//
// Measured labour (LabourMinutes) pairs the order's scans
// start/stop (barcode.LabourMinutes). It is a measurement for the
// costing comparison only: nothing in this file writes a price, an
// invoice line, orders.stage_id / ready_for_delivery, or a
// notifications row. Pricing stays server-computed from the pricing
// inputs exactly as before.
//
// Scope: RecordFloorScan names the order by public id under the
// caller's BranchScope; an order outside the scope and an unknown
// id are both ErrFloorScanNotFound — indistinguishable, so existence
// never leaks across branches.

var ErrFloorScanNotFound = errors.New("أمر الشغل غير موجود")

// FloorScan is one recorded floor scan, with the order's measured
// labour minutes including this scan (an unpaired scan adds nothing
// yet — see barcode.LabourMinutes).
type FloorScan struct {
	ID            int64
	PublicID      string
	OrderID       int64
	OrderPublicID string
	BranchID      int64
	ScannedBy     int64
	ScannedAt     string
	LabourMinutes int
}

// RecordFloorScanInput is one scan of the named order under the
// caller's branch scope. There is deliberately no timestamp field:
// the server stamps the scan. ActorID 0 (seed/test) skips the
// activity row, like the other creates; handlers always pass the
// session user.
type RecordFloorScanInput struct {
	OrderPublicID string
	Scope         BranchScope
	ActorID       int64
}

// RecordFloorScan records one floor scan of the named order in one
// transaction: the scan row and its activity row commit together,
// and the returned LabourMinutes is measured over the order's scans
// including this one. The order's stage and prices are not read for
// writing and never change; no message is sent.
func (s *Store) RecordFloorScan(ctx context.Context, in RecordFloorScanInput) (FloorScan, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return FloorScan{}, fmt.Errorf("begin floor scan: %w", err)
	}
	defer tx.Rollback()

	query := `SELECT id, branch_id FROM orders WHERE public_id = ?`
	args := []any{in.OrderPublicID}
	if clause, cargs := BranchScopeClause(in.Scope); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	var orderID, branchID int64
	err = tx.QueryRowContext(ctx, query, args...).Scan(&orderID, &branchID)
	if errors.Is(err, sql.ErrNoRows) {
		return FloorScan{}, ErrFloorScanNotFound
	}
	if err != nil {
		return FloorScan{}, fmt.Errorf("load scanned order: %w", err)
	}

	publicID, err := newPublicID()
	if err != nil {
		return FloorScan{}, fmt.Errorf("generate floor scan public id: %w", err)
	}
	// scanned_at is omitted on purpose: the column default is the
	// server timestamp.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO floor_scans (public_id, order_id, branch_id, scanned_by)
		 VALUES (?, ?, ?, ?)`,
		publicID, orderID, branchID, in.ActorID)
	if err != nil {
		return FloorScan{}, fmt.Errorf("insert floor scan: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return FloorScan{}, fmt.Errorf("floor scan row id: %w", err)
	}
	var scannedAt string
	if err := tx.QueryRowContext(ctx,
		`SELECT scanned_at FROM floor_scans WHERE id = ?`, id).Scan(&scannedAt); err != nil {
		return FloorScan{}, fmt.Errorf("read floor scan timestamp: %w", err)
	}
	minutes, err := labourMinutesTx(ctx, tx, orderID)
	if err != nil {
		return FloorScan{}, err
	}
	if err := s.logCreateTx(ctx, tx, in.ActorID, "workshop.scan", "order", in.OrderPublicID, branchID); err != nil {
		return FloorScan{}, err
	}
	if err := tx.Commit(); err != nil {
		return FloorScan{}, fmt.Errorf("commit floor scan: %w", err)
	}
	return FloorScan{
		ID: id, PublicID: publicID, OrderID: orderID,
		OrderPublicID: in.OrderPublicID, BranchID: branchID,
		ScannedBy: in.ActorID, ScannedAt: scannedAt,
		LabourMinutes: minutes,
	}, nil
}

// LabourMinutes returns the measured labour minutes for one order
// from its floor scans (start/stop pairs; an unpaired trailing scan
// adds nothing yet). An order with no scans measures 0, not an
// error. This is an internal measurement query keyed by the row id
// the caller already resolved under branch scope (RecordFloorScan
// returns it scoped); it is never exposed to a request directly,
// and it feeds no automatic price change.
func (s *Store) LabourMinutes(ctx context.Context, orderID int64) (int, error) {
	return labourMinutesTx(ctx, s.db, orderID)
}

// scanQuerier is the read surface labourMinutesTx needs, satisfied
// by both *sql.DB and *sql.Tx.
type scanQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func labourMinutesTx(ctx context.Context, q scanQuerier, orderID int64) (int, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT scanned_at FROM floor_scans WHERE order_id = ? ORDER BY scanned_at, id`,
		orderID)
	if err != nil {
		return 0, fmt.Errorf("list floor scans: %w", err)
	}
	defer rows.Close()
	var scans []time.Time
	for rows.Next() {
		var scannedAt string
		if err := rows.Scan(&scannedAt); err != nil {
			return 0, fmt.Errorf("scan floor scan: %w", err)
		}
		at, err := time.Parse("2006-01-02T15:04:05.999Z07:00", scannedAt)
		if err != nil {
			return 0, fmt.Errorf("parse floor scan timestamp %q: %w", scannedAt, err)
		}
		scans = append(scans, at)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("list floor scans: %w", err)
	}
	return barcode.LabourMinutes(scans), nil
}
