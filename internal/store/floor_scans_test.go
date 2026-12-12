// Tests for floor-scan recording + measured labour (Stage 10,
// Task F9): server timestamp, branch scope (foreign = unknown), and
// the hard rule that a scan is a measurement only — it never moves
// the stage, sends a message, or changes a price.
package store_test

import (
	"context"
	"errors"
	"testing"

	"printflow-go/internal/store"
)

const (
	scanOrderPublicID   = "0123456789abcdef01234567"
	scanForeignPublicID = "0123456789abcdef01234568"
)

func TestRecordFloorScanAndLabourMinutes(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO orders (public_id, branch_id, stage_id) VALUES ('` + scanOrderPublicID + `', 1, 3)`,
		`INSERT INTO orders (public_id, branch_id, stage_id) VALUES ('` + scanForeignPublicID + `', 2, 3)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	sc := store.BranchScope{BranchID: 1}

	// Foreign-branch and unknown orders are the same error.
	for _, publicID := range []string{scanForeignPublicID, "ffffffffffffffffffffffff"} {
		_, err := s.RecordFloorScan(ctx, store.RecordFloorScanInput{
			OrderPublicID: publicID, Scope: sc, ActorID: 7,
		})
		if !errors.Is(err, store.ErrFloorScanNotFound) {
			t.Fatalf("scan %s err = %v, want ErrFloorScanNotFound", publicID, err)
		}
	}

	// A scan from 45 minutes ago (inserted directly — the store only
	// ever stamps server time, so history is seeded at SQL level),
	// then a live scan closes the pair: measured labour is ~45.
	var orderID int64
	if err := db.QueryRow(`SELECT id FROM orders WHERE public_id = ?`, scanOrderPublicID).Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO floor_scans (public_id, order_id, branch_id, scanned_by, scanned_at)
		 VALUES ('0123456789abcdef01234569', ?, 1, 7, strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-45 minutes'))`,
		orderID); err != nil {
		t.Fatal(err)
	}
	scan, err := s.RecordFloorScan(ctx, store.RecordFloorScanInput{
		OrderPublicID: scanOrderPublicID, Scope: sc, ActorID: 7,
	})
	if err != nil {
		t.Fatalf("record floor scan: %v", err)
	}
	if scan.PublicID == "" || scan.OrderID != orderID || scan.BranchID != 1 ||
		scan.ScannedBy != 7 || scan.ScannedAt == "" {
		t.Fatalf("recorded scan = %+v", scan)
	}
	if scan.LabourMinutes < 44 || scan.LabourMinutes > 45 {
		t.Fatalf("labour minutes after closing scan = %d, want ~45", scan.LabourMinutes)
	}
	minutes, err := s.LabourMinutes(ctx, orderID)
	if err != nil {
		t.Fatal(err)
	}
	if minutes != scan.LabourMinutes {
		t.Fatalf("LabourMinutes = %d, want %d", minutes, scan.LabourMinutes)
	}
	// An order with no scans measures zero, not an error.
	if minutes, err := s.LabourMinutes(ctx, orderID+999); err != nil || minutes != 0 {
		t.Fatalf("LabourMinutes(no scans) = %d, %v; want 0, nil", minutes, err)
	}

	// Measurement only: stage untouched, no notification, and the
	// scan is in the activity log under its actor.
	stageID, notifications := shipmentStageAndNotifications(t, db, scanOrderPublicID)
	if stageID != 3 || notifications != 0 {
		t.Fatalf("stage/notifications = %d/%d, want 3/0 unchanged", stageID, notifications)
	}
	var logged int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM activity_log WHERE action = 'workshop.scan' AND entity_public_id = ?`,
		scanOrderPublicID).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	if logged != 1 {
		t.Fatalf("workshop.scan activity rows = %d, want 1", logged)
	}
}

// TestRecordFloorScanDedupesWithin60Seconds (Instinct #91): rapid
// repeated scans of the same order must not each record — a scan
// within 60 seconds of the previous recorded scan for that order is
// a duplicate (no new row, no activity row, current minutes
// returned); a scan at/after the window records normally.
func TestRecordFloorScanDedupesWithin60Seconds(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	if _, err := db.Exec(
		`INSERT INTO orders (public_id, branch_id, stage_id) VALUES (?, 1, 3)`,
		scanOrderPublicID); err != nil {
		t.Fatal(err)
	}
	var orderID int64
	if err := db.QueryRow(`SELECT id FROM orders WHERE public_id = ?`, scanOrderPublicID).Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	// Opening scan 45 minutes ago; the first live scan closes the pair.
	if _, err := db.Exec(
		`INSERT INTO floor_scans (public_id, order_id, branch_id, scanned_by, scanned_at)
		 VALUES ('0123456789abcdef01234569', ?, 1, 7, strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-45 minutes'))`,
		orderID); err != nil {
		t.Fatal(err)
	}
	in := store.RecordFloorScanInput{OrderPublicID: scanOrderPublicID, Scope: store.BranchScope{BranchID: 1}, ActorID: 7}
	counts := func() (scans, logged int) {
		t.Helper()
		if err := db.QueryRow(`SELECT COUNT(*) FROM floor_scans WHERE order_id = ?`, orderID).Scan(&scans); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(
			`SELECT COUNT(*) FROM activity_log WHERE action = 'workshop.scan' AND entity_public_id = ?`,
			scanOrderPublicID).Scan(&logged); err != nil {
			t.Fatal(err)
		}
		return scans, logged
	}

	first, err := s.RecordFloorScan(ctx, in)
	if err != nil {
		t.Fatalf("first scan: %v", err)
	}
	if first.Duplicate {
		t.Fatalf("first scan marked duplicate: %+v", first)
	}
	if first.LabourMinutes < 44 || first.LabourMinutes > 45 {
		t.Fatalf("first scan minutes = %d, want ~45", first.LabourMinutes)
	}

	// Two more scans seconds later: both duplicates, nothing stored,
	// current minutes still reported.
	for i := 0; i < 2; i++ {
		dup, err := s.RecordFloorScan(ctx, in)
		if err != nil {
			t.Fatalf("duplicate scan %d: %v", i, err)
		}
		if !dup.Duplicate {
			t.Fatalf("scan %d within window not marked duplicate: %+v", i, dup)
		}
		if dup.LabourMinutes != first.LabourMinutes {
			t.Fatalf("duplicate minutes = %d, want current %d", dup.LabourMinutes, first.LabourMinutes)
		}
		if dup.OrderPublicID != scanOrderPublicID || dup.OrderID != orderID {
			t.Fatalf("duplicate scan identity = %+v", dup)
		}
	}
	if scans, logged := counts(); scans != 2 || logged != 1 {
		t.Fatalf("after duplicates scans/activity = %d/%d, want 2/1", scans, logged)
	}

	// Age the last recorded scan past the window: the next scan
	// records normally (start/stop pairing unchanged).
	if _, err := db.Exec(
		`UPDATE floor_scans SET scanned_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-61 seconds')
		 WHERE id = (SELECT MAX(id) FROM floor_scans WHERE order_id = ?)`, orderID); err != nil {
		t.Fatal(err)
	}
	after, err := s.RecordFloorScan(ctx, in)
	if err != nil {
		t.Fatalf("scan after window: %v", err)
	}
	if after.Duplicate {
		t.Fatalf("scan after window marked duplicate: %+v", after)
	}
	if scans, logged := counts(); scans != 3 || logged != 2 {
		t.Fatalf("after window scans/activity = %d/%d, want 3/2", scans, logged)
	}

	// Exactly at the window edge (>= 60s apart) also records.
	if _, err := db.Exec(
		`UPDATE floor_scans SET scanned_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-60 seconds')
		 WHERE id = (SELECT MAX(id) FROM floor_scans WHERE order_id = ?)`, orderID); err != nil {
		t.Fatal(err)
	}
	edge, err := s.RecordFloorScan(ctx, in)
	if err != nil {
		t.Fatalf("scan at window edge: %v", err)
	}
	if edge.Duplicate {
		t.Fatalf("scan 60s after previous marked duplicate: %+v", edge)
	}
	if scans, _ := counts(); scans != 4 {
		t.Fatalf("after edge scan rows = %d, want 4", scans)
	}
}

// TestRecordFloorScanConcurrentDuplicates: simultaneous scans of the
// same order record exactly once — the guarded insert cannot race.
func TestRecordFloorScanConcurrentDuplicates(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	if _, err := db.Exec(
		`INSERT INTO orders (public_id, branch_id, stage_id) VALUES (?, 1, 3)`,
		scanOrderPublicID); err != nil {
		t.Fatal(err)
	}
	in := store.RecordFloorScanInput{OrderPublicID: scanOrderPublicID, Scope: store.BranchScope{BranchID: 1}, ActorID: 7}

	const workers = 8
	results := make(chan store.FloorScan, workers)
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			scan, err := s.RecordFloorScan(ctx, in)
			results <- scan
			errs <- err
		}()
	}
	recorded := 0
	for i := 0; i < workers; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent scan: %v", err)
		}
		if scan := <-results; !scan.Duplicate {
			recorded++
		}
	}
	if recorded != 1 {
		t.Fatalf("concurrent scans recorded = %d, want exactly 1", recorded)
	}
	var rows, logged int
	if err := db.QueryRow(`SELECT COUNT(*) FROM floor_scans`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM activity_log WHERE action = 'workshop.scan'`).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || logged != 1 {
		t.Fatalf("concurrent scans rows/activity = %d/%d, want 1/1", rows, logged)
	}
}
