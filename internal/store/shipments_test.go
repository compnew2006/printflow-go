// Tests for shipment/delivery tracking (Stage 10, Task F8): multiple
// parcels per order, pickup/delivery, auditable corrections, and the
// hard rule that a shipment change never moves the job stage and
// never sends a message on its own.
package store_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"printflow-go/internal/store"
)

func shipmentStageAndNotifications(t *testing.T, db *sql.DB, orderPublicID string) (int64, int) {
	t.Helper()
	var stageID int64
	var notifications int
	if err := db.QueryRow(`SELECT stage_id FROM orders WHERE public_id = ?`, orderPublicID).Scan(&stageID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM notifications`).Scan(&notifications); err != nil {
		t.Fatal(err)
	}
	return stageID, notifications
}

func TestShipmentAddCorrectAuditStageUnchanged(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatal(err)
	}
	// Order already جاهز للتسليم (stage 5): a shipment correction must
	// not silently advance it to تم التسليم (stage 6).
	if _, err := db.Exec(
		`INSERT INTO orders (public_id, branch_id, stage_id, ready_for_delivery)
		 VALUES ('shipord00000000000000001', 1, 5, 1)`); err != nil {
		t.Fatal(err)
	}
	seedOrder(t, db, "shipord00000000000000002", 2)
	sc := store.BranchScope{BranchID: 1}

	ship, err := s.AddShipment(ctx, store.AddShipmentInput{
		OrderPublicID: "shipord00000000000000001",
		Method:        store.ShipmentMethodDelivery,
		TrackingNo:    " TRK-123 ",
		HandedTo:      "مندوب الشحن",
		Scope:         sc,
		ActorID:       7,
	})
	if err != nil {
		t.Fatalf("add delivery shipment: %v", err)
	}
	if ship.PublicID == "" || ship.Status != store.ShipmentStatusPending ||
		ship.TrackingNo != "TRK-123" || ship.HandedTo != "مندوب الشحن" || ship.BranchID != 1 {
		t.Fatalf("created shipment = %+v", ship)
	}
	// A second parcel (pickup, no tracking ref needed) on the same order.
	pickup, err := s.AddShipment(ctx, store.AddShipmentInput{
		OrderPublicID: "shipord00000000000000001",
		Method:        store.ShipmentMethodPickup,
		Scope:         sc,
		ActorID:       7,
	})
	if err != nil {
		t.Fatalf("add pickup shipment: %v", err)
	}

	order, listed, err := s.ShipmentsForOrder(ctx, "shipord00000000000000001", sc)
	if err != nil {
		t.Fatal(err)
	}
	if order.PublicID != "shipord00000000000000001" || order.StageID != 5 || len(listed) != 2 {
		t.Fatalf("order/list = %+v / %d shipments, want stage 5 and 2 parcels", order, len(listed))
	}

	// Correct status + tracking ref: old values kept in shipment_events.
	if err := s.CorrectShipment(ctx, store.CorrectShipmentInput{
		OrderPublicID:    "shipord00000000000000001",
		ShipmentPublicID: ship.PublicID,
		Status:           store.ShipmentStatusDelivered,
		TrackingNo:       "TRK-999",
		Scope:            sc,
		ActorID:          9,
	}); err != nil {
		t.Fatalf("correct shipment: %v", err)
	}
	_, listed, err = s.ShipmentsForOrder(ctx, "shipord00000000000000001", sc)
	if err != nil {
		t.Fatal(err)
	}
	var corrected store.Shipment
	for _, sh := range listed {
		if sh.PublicID == ship.PublicID {
			corrected = sh
		}
	}
	if corrected.Status != store.ShipmentStatusDelivered || corrected.TrackingNo != "TRK-999" {
		t.Fatalf("corrected shipment = %+v", corrected)
	}
	if len(corrected.Events) != 2 {
		t.Fatalf("events = %+v, want creation + correction", corrected.Events)
	}
	ev := corrected.Events[1]
	if ev.OldStatus != store.ShipmentStatusPending || ev.NewStatus != store.ShipmentStatusDelivered ||
		ev.OldTrackingNo != "TRK-123" || ev.NewTrackingNo != "TRK-999" || ev.ChangedBy != 9 {
		t.Fatalf("correction event = %+v, want old pending/TRK-123 kept", ev)
	}

	// Stage and ready flag untouched; no notification row was created.
	stageID, notifications := shipmentStageAndNotifications(t, db, "shipord00000000000000001")
	var ready int
	if err := db.QueryRow(
		`SELECT ready_for_delivery FROM orders WHERE public_id = 'shipord00000000000000001'`).Scan(&ready); err != nil {
		t.Fatal(err)
	}
	if stageID != 5 || ready != 1 {
		t.Fatalf("stage/ready = %d/%d, want 5/1 unchanged", stageID, ready)
	}
	if notifications != 0 {
		t.Fatalf("notifications = %d, want 0 (shipment change sends nothing alone)", notifications)
	}

	// Activity audit rows exist for create + correct.
	var actions int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM activity_log WHERE entity = 'shipment' AND entity_public_id = ?`,
		ship.PublicID).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if actions != 2 {
		t.Fatalf("activity rows for shipment = %d, want 2", actions)
	}
	_ = pickup
}

func TestShipmentValidationAndForeignScope(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatal(err)
	}
	seedOrder(t, db, "shipord00000000000000011", 1)
	seedOrder(t, db, "shipord00000000000000012", 2)
	sc := store.BranchScope{BranchID: 1}
	base := store.AddShipmentInput{
		OrderPublicID: "shipord00000000000000011",
		Method:        store.ShipmentMethodDelivery,
		TrackingNo:    "TRK-1",
		Scope:         sc,
		ActorID:       7,
	}
	for _, tc := range []struct {
		name   string
		mutate func(*store.AddShipmentInput)
	}{
		{"bad method", func(in *store.AddShipmentInput) { in.Method = "drone" }},
		{"delivery without tracking", func(in *store.AddShipmentInput) { in.TrackingNo = "  " }},
		{"tracking too long", func(in *store.AddShipmentInput) {
			in.TrackingNo = strings.Repeat("x", 121)
		}},
	} {
		in := base
		tc.mutate(&in)
		if _, err := s.AddShipment(ctx, in); !errors.Is(err, store.ErrValidation) {
			t.Fatalf("%s: err = %v, want ErrValidation", tc.name, err)
		}
	}
	// Foreign-branch order: not found, exactly like unknown.
	foreign := base
	foreign.OrderPublicID = "shipord00000000000000012"
	if _, err := s.AddShipment(ctx, foreign); !errors.Is(err, store.ErrShipmentNotFound) {
		t.Fatalf("foreign order add err = %v, want ErrShipmentNotFound", err)
	}
	if _, _, err := s.ShipmentsForOrder(ctx, "shipord00000000000000012", sc); !errors.Is(err, store.ErrShipmentNotFound) {
		t.Fatalf("foreign order list err = %v, want ErrShipmentNotFound", err)
	}

	ship, err := s.AddShipment(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	// Correction under the wrong order / foreign scope: not found.
	for _, in := range []store.CorrectShipmentInput{
		{OrderPublicID: "shipord00000000000000012", ShipmentPublicID: ship.PublicID,
			Status: store.ShipmentStatusDelivered, TrackingNo: "TRK-1", Scope: sc, ActorID: 7},
		{OrderPublicID: "shipord00000000000000011", ShipmentPublicID: ship.PublicID,
			Status: store.ShipmentStatusDelivered, TrackingNo: "TRK-1",
			Scope: store.BranchScope{BranchID: 2}, ActorID: 7},
		{OrderPublicID: "shipord00000000000000011", ShipmentPublicID: "unknownshipment000000001",
			Status: store.ShipmentStatusDelivered, TrackingNo: "TRK-1", Scope: sc, ActorID: 7},
	} {
		if err := s.CorrectShipment(ctx, in); !errors.Is(err, store.ErrShipmentNotFound) {
			t.Fatalf("correct %+v err = %v, want ErrShipmentNotFound", in, err)
		}
	}
	// Bad status, blanked delivery tracking, and no-change corrections
	// are validation refusals that store no event.
	for _, in := range []store.CorrectShipmentInput{
		{OrderPublicID: base.OrderPublicID, ShipmentPublicID: ship.PublicID,
			Status: "lost", TrackingNo: "TRK-1", Scope: sc, ActorID: 7},
		{OrderPublicID: base.OrderPublicID, ShipmentPublicID: ship.PublicID,
			Status: store.ShipmentStatusInTransit, TrackingNo: "", Scope: sc, ActorID: 7},
		{OrderPublicID: base.OrderPublicID, ShipmentPublicID: ship.PublicID,
			Status: store.ShipmentStatusPending, TrackingNo: "TRK-1", Scope: sc, ActorID: 7},
	} {
		if err := s.CorrectShipment(ctx, in); !errors.Is(err, store.ErrValidation) {
			t.Fatalf("correct %+v err = %v, want ErrValidation", in, err)
		}
	}
	var events int
	if err := db.QueryRow(`SELECT COUNT(*) FROM shipment_events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("shipment_events = %d, want only the creation event", events)
	}
}
