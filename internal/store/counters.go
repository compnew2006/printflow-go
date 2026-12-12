package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"printflow-go/internal/money"
)

// Machine counters (Stage 6, Task 28). Audit B4: the original
// counters page dropdown had zero options — Machines() reads the
// catalog machines seeded in migration 016 (GTO 52, Kord 64, SM74,
// SM102), so the dropdown is populated from the same 4 machines and
// never empty while machines exist.
//
// A reading's counter_value is monotonic non-decreasing per machine
// AND branch: RecordCounter refuses a decrease in Arabic and stores
// nothing, with a guarded insert so a race cannot store a decrease
// either. Every surface is branch-scoped unless branches.cross
// (MT7): the readings list, each machine's latest value in
// Machines(), the per-reading delta in ListCounters(), and the
// monotonic guard + its refusal message in RecordCounter() — one
// branch's reading must never surface in, or block, another branch
// (FIX-COUNTERS-BRANCH, Instinct defect PR #47).
//
// Plate stock note (audit: 486 full-sheet 102 plate deduction): that
// is catalog/stock behaviour and is deliberately NOT invented here —
// recording a counter reading deducts nothing.

// Machine is one catalog machine with its latest counter reading, if
// any (computed, not stored on the machine row).
type Machine struct {
	ID              int64
	PublicID        string
	Name            string
	PlatePrice      money.Piaster
	ImpressionPrice money.Piaster
	LatestValue     int64 // latest recorded counter_value
	HasLatest       bool
}

// Machines returns the tenant's catalog machines in id order, each
// with its latest counter value under sc when readings exist: only
// the scope branch's readings count toward LatestValue, unless
// branches.cross, which sees every branch's latest.
func (s *Store) Machines(ctx context.Context, sc BranchScope) ([]Machine, error) {
	branchCond := ""
	var args []any
	if !sc.CrossBranch {
		branchCond = " AND c.branch_id = ?"
		args = append(args, sc.BranchID)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT m.id, m.public_id, m.name, m.plate_price, m.impression_price,
		        (SELECT c.counter_value FROM machine_counters c
		         WHERE c.machine_id = m.id`+branchCond+` ORDER BY c.id DESC LIMIT 1)
		 FROM machines m ORDER BY m.id`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("list machines: %w", err)
	}
	defer rows.Close()
	var machines []Machine
	for rows.Next() {
		var m Machine
		var plate, impression int64
		var latest sql.NullInt64
		if err := rows.Scan(&m.ID, &m.PublicID, &m.Name, &plate, &impression, &latest); err != nil {
			return nil, fmt.Errorf("scan machine: %w", err)
		}
		m.PlatePrice = money.Piaster(plate)
		m.ImpressionPrice = money.Piaster(impression)
		if latest.Valid {
			m.LatestValue = latest.Int64
			m.HasLatest = true
		}
		machines = append(machines, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list machines: %w", err)
	}
	return machines, nil
}

// CounterReading is one recorded machine-counter reading. Delta is
// the impressions since the previous reading of the same machine
// (computed by ListCounters; HasDelta is false for a machine's first
// reading).
type CounterReading struct {
	ID          int64
	PublicID    string
	MachineID   int64
	MachineName string
	RecordedAt  string
	Value       int64
	Waste       int64
	Delta       int64
	HasDelta    bool
	RecordedBy  int64
	BranchID    int64
}

// RecordCounter stores one reading for machineID in branchID (<= 0
// defaults to the default branch 1), recorded by recordedBy. The
// machine must exist and value must be >= the machine's latest
// recorded value IN THE SAME BRANCH (equal is accepted; another
// branch's higher reading neither blocks nor is named); waste must
// be >= 0. Every refusal is Arabic and stores nothing. The insert
// itself is guarded — INSERT ... SELECT ... WHERE value >=
// COALESCE(MAX(...), 0) over machine+branch — so two concurrent
// readings cannot race a decrease in.
func (s *Store) RecordCounter(ctx context.Context, machineID, value, waste, recordedBy, branchID int64) (CounterReading, error) {
	if value < 0 {
		return CounterReading{}, validationErrorf("قراءة العداد ما تنفعش تكون بالسالب")
	}
	if waste < 0 {
		return CounterReading{}, validationErrorf("الهالك ما ينفعش يكون بالسالب")
	}
	if branchID <= 0 {
		branchID = 1
	}
	var machineName string
	err := s.db.QueryRowContext(ctx,
		"SELECT name FROM machines WHERE id = ?", machineID,
	).Scan(&machineName)
	if errors.Is(err, sql.ErrNoRows) {
		return CounterReading{}, validationErrorf("الماكينة دي مش موجودة — اختار ماكينة من القايمة")
	}
	if err != nil {
		return CounterReading{}, fmt.Errorf("look up machine: %w", err)
	}
	publicID, err := newPublicID()
	if err != nil {
		return CounterReading{}, fmt.Errorf("generate counter public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CounterReading{}, fmt.Errorf("begin record counter: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO machine_counters
		   (public_id, machine_id, counter_value, waste_sheets, recorded_by, branch_id)
		 SELECT ?, ?, ?, ?, ?, ?
		 WHERE ? >= COALESCE((SELECT MAX(counter_value) FROM machine_counters WHERE machine_id = ? AND branch_id = ?), 0)`,
		publicID, machineID, value, waste, recordedBy, branchID, value, machineID, branchID,
	)
	if err != nil {
		return CounterReading{}, fmt.Errorf("insert counter reading: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return CounterReading{}, fmt.Errorf("counter insert rows affected: %w", err)
	}
	if affected == 0 {
		var latest int64
		if err := tx.QueryRowContext(ctx,
			"SELECT COALESCE(MAX(counter_value), 0) FROM machine_counters WHERE machine_id = ? AND branch_id = ?",
			machineID, branchID,
		).Scan(&latest); err != nil {
			return CounterReading{}, fmt.Errorf("read latest counter: %w", err)
		}
		return CounterReading{}, validationErrorf(
			"قراءة العداد (%d) أقل من آخر قراءة متسجلة للماكينة %s (%d) — العداد ما بيرجعش لورا، اتأكد من الرقم",
			value, machineName, latest)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return CounterReading{}, fmt.Errorf("counter row id: %w", err)
	}
	reading := CounterReading{
		ID: id, PublicID: publicID, MachineID: machineID, MachineName: machineName,
		Value: value, Waste: waste, RecordedBy: recordedBy, BranchID: branchID,
	}
	if err := tx.QueryRowContext(ctx,
		"SELECT recorded_at FROM machine_counters WHERE id = ?", id,
	).Scan(&reading.RecordedAt); err != nil {
		return CounterReading{}, fmt.Errorf("read counter recorded_at: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, recordedBy, "counter.record", "counter", publicID, branchID); err != nil {
		return CounterReading{}, err
	}
	if err := tx.Commit(); err != nil {
		return CounterReading{}, fmt.Errorf("commit record counter: %w", err)
	}
	return reading, nil
}

// ListCounters returns readings newest first, branch-scoped under sc
// unless branches.cross, optionally filtered to one machine
// (machineID <= 0 = all machines). Each reading carries its delta
// since the same machine's previous reading in the same branch — a
// branch's first reading has no delta, never one computed from
// another branch. Under branches.cross the delta is since the
// previous reading overall.
func (s *Store) ListCounters(ctx context.Context, sc BranchScope, machineID int64) ([]CounterReading, error) {
	prevBranchCond := ""
	if !sc.CrossBranch {
		prevBranchCond = " AND p.branch_id = c.branch_id"
	}
	query := `SELECT c.id, c.public_id, c.machine_id, m.name, c.recorded_at,
	                 c.counter_value, c.waste_sheets, c.recorded_by, c.branch_id,
	                 (SELECT p.counter_value FROM machine_counters p
	                  WHERE p.machine_id = c.machine_id AND p.id < c.id` + prevBranchCond + `
	                  ORDER BY p.id DESC LIMIT 1)
	          FROM machine_counters c
	          JOIN machines m ON m.id = c.machine_id`
	var conds []string
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		conds = append(conds, "c."+clause)
		args = append(args, cargs...)
	}
	if machineID > 0 {
		conds = append(conds, "c.machine_id = ?")
		args = append(args, machineID)
	}
	for i, cond := range conds {
		if i == 0 {
			query += " WHERE " + cond
		} else {
			query += " AND " + cond
		}
	}
	query += " ORDER BY c.id DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list counters: %w", err)
	}
	defer rows.Close()
	var readings []CounterReading
	for rows.Next() {
		var r CounterReading
		var prev sql.NullInt64
		if err := rows.Scan(&r.ID, &r.PublicID, &r.MachineID, &r.MachineName,
			&r.RecordedAt, &r.Value, &r.Waste, &r.RecordedBy, &r.BranchID, &prev); err != nil {
			return nil, fmt.Errorf("scan counter reading: %w", err)
		}
		if prev.Valid {
			r.Delta = r.Value - prev.Int64
			r.HasDelta = true
		}
		readings = append(readings, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list counters: %w", err)
	}
	return readings, nil
}
