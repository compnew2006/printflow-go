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
