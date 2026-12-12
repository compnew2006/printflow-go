// Tests for job stages + tracking list (Stage 6, Task 26): the real
// orders table, the overdue filter, ready_for_delivery ownership in
// SetStage, stage settings, and the finalise-creates-order hook.
//
// TDD: written before the implementation (RED first).
package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/workshop"
)

// seedTrackingOrder inserts one real order row directly (stage by
// canonical name, resolved through the seeded stages table) and
// returns its public id.
func seedTrackingOrder(t *testing.T, tenantDB *sql.DB, publicID, stage, dueDate string, branchID int64) string {
	t.Helper()
	var due any
	if dueDate != "" {
		due = dueDate
	}
	if _, err := tenantDB.Exec(
		`INSERT INTO orders (public_id, stage_id, due_date, branch_id)
		 SELECT ?, id, ?, ? FROM stages WHERE name = ?`,
		publicID, due, branchID, stage,
	); err != nil {
		t.Fatalf("seed order %s: %v", publicID, err)
	}
	return publicID
}

// TestStagesSeededMatchesWorkshop pins the one-state-machine rule:
// migration 022 seeds exactly workshop.Stages, in order, positions 1-6.
func TestStagesSeededMatchesWorkshop(t *testing.T) {
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)
	stages, err := s.ListStages(context.Background())
	if err != nil {
		t.Fatalf("ListStages: %v", err)
	}
	if len(stages) != len(workshop.Stages) {
		t.Fatalf("ListStages = %d stages, want %d", len(stages), len(workshop.Stages))
	}
	for i, st := range stages {
		if st.Name != workshop.Stages[i] {
			t.Fatalf("stages[%d].Name = %q, want %q (workshop.Stages)", i, st.Name, workshop.Stages[i])
		}
		if st.Position != i+1 {
			t.Fatalf("stages[%d].Position = %d, want %d", i, st.Position, i+1)
		}
		if st.Colour == "" {
			t.Fatalf("stages[%d].Colour is empty, want a seeded colour", i)
		}
	}
}

// TestOverdueFilter is the brief's acceptance test: 2 orders due
// 2026-12-05, 1 due 2026-12-15, a delivered overdue order excluded;
// OverdueOrders(2026-12-10) is exactly the 2 (audit: Dec 5 vs Dec 10
// is متأخر 5 يوم). Due-today and no-due-date orders are not overdue,
// and another branch's overdue order stays invisible to a branch scope.
func TestOverdueFilter(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatalf("create branch 2: %v", err)
	}
	seedTrackingOrder(t, tenantDB, "aaaaaaaaaaaaaaaaaaaaaaaa", "طباعة", "2026-12-05", 1)
	seedTrackingOrder(t, tenantDB, "bbbbbbbbbbbbbbbbbbbbbbbb", "تصميم", "2026-12-05", 1)
	seedTrackingOrder(t, tenantDB, "cccccccccccccccccccccccc", "طباعة", "2026-12-15", 1)
	seedTrackingOrder(t, tenantDB, "dddddddddddddddddddddddd", "تم التسليم", "2026-12-01", 1)
	seedTrackingOrder(t, tenantDB, "eeeeeeeeeeeeeeeeeeeeeeee", "طباعة", "2026-12-10", 1)
	seedTrackingOrder(t, tenantDB, "ffffffffffffffffffffffff", "طباعة", "", 1)
	seedTrackingOrder(t, tenantDB, "999999999999999999999999", "طباعة", "2026-12-05", 2)

	overdue, err := s.OverdueOrders(ctx, store.BranchScope{BranchID: 1}, "2026-12-10")
	if err != nil {
		t.Fatalf("OverdueOrders: %v", err)
	}
	if len(overdue) != 2 {
		t.Fatalf("OverdueOrders(2026-12-10) = %d orders (%+v), want exactly 2", len(overdue), overdue)
	}
	for _, o := range overdue {
		if !o.Overdue || o.OverdueDays != 5 {
			t.Fatalf("order %s overdue=%v days=%d, want true/5 (Dec 5 vs Dec 10)", o.PublicID, o.Overdue, o.OverdueDays)
		}
		if o.BranchID != 1 {
			t.Fatalf("order %s branch = %d, want 1 (branch scope)", o.PublicID, o.BranchID)
		}
	}

	// Cross-branch (management) sees the branch-2 overdue order too.
	all, err := s.OverdueOrders(ctx, store.BranchScope{CrossBranch: true}, "2026-12-10")
	if err != nil {
		t.Fatalf("OverdueOrders cross-branch: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("cross-branch OverdueOrders = %d, want 3", len(all))
	}

	// ListOrders lateOnly is the same filter; without it every
	// branch-1 order shows, overdue flags computed against today.
	late, err := s.ListOrders(ctx, store.BranchScope{BranchID: 1}, true, "2026-12-10")
	if err != nil {
		t.Fatalf("ListOrders late: %v", err)
	}
	if len(late) != 2 {
		t.Fatalf("ListOrders(lateOnly) = %d, want 2", len(late))
	}
	every, err := s.ListOrders(ctx, store.BranchScope{BranchID: 1}, false, "2026-12-10")
	if err != nil {
		t.Fatalf("ListOrders all: %v", err)
	}
	if len(every) != 6 {
		t.Fatalf("ListOrders(all, branch 1) = %d, want 6", len(every))
	}
}

// TestSetStageReadyFlag pins the MT8 ruling: SetStage owns
// ready_for_delivery — set when entering جاهز للتسليم, cleared when
// leaving it (backward for rework, or forward to تم التسليم).
func TestSetStageReadyFlag(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)
	publicID := seedTrackingOrder(t, tenantDB, "aaaaaaaaaaaaaaaaaaaaaaaa", "تشطيب", "", 1)

	ready := func() int {
		t.Helper()
		var v int
		if err := tenantDB.QueryRow(
			"SELECT ready_for_delivery FROM orders WHERE public_id = ?", publicID,
		).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	if stage, err := s.GetOrderStage(ctx, publicID); err != nil || stage != "تشطيب" {
		t.Fatalf("GetOrderStage = %q, %v; want تشطيب", stage, err)
	}
	if err := s.SetStage(ctx, publicID, "جاهز للتسليم", 1); err != nil {
		t.Fatalf("SetStage ready: %v", err)
	}
	if ready() != 1 {
		t.Fatalf("ready_for_delivery after entering جاهز للتسليم = %d, want 1", ready())
	}
	// Management sends it back for rework: the flag clears.
	if err := s.SetStage(ctx, publicID, "تشطيب", 1); err != nil {
		t.Fatalf("SetStage back: %v", err)
	}
	if ready() != 0 {
		t.Fatalf("ready_for_delivery after leaving جاهز للتسليم backward = %d, want 0", ready())
	}
	if err := s.SetStage(ctx, publicID, "جاهز للتسليم", 1); err != nil {
		t.Fatalf("SetStage ready again: %v", err)
	}
	if err := s.SetStage(ctx, publicID, "تم التسليم", 1); err != nil {
		t.Fatalf("SetStage delivered: %v", err)
	}
	if ready() != 0 {
		t.Fatalf("ready_for_delivery after تم التسليم = %d, want 0", ready())
	}
	if stage, err := s.GetOrderStage(ctx, publicID); err != nil || stage != "تم التسليم" {
		t.Fatalf("GetOrderStage = %q, %v; want تم التسليم", stage, err)
	}

	// Unknown order / unknown stage fail without touching the row.
	if _, err := s.GetOrderStage(ctx, "does-not-exist"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetOrderStage unknown err = %v, want sql.ErrNoRows", err)
	}
	if err := s.SetStage(ctx, "does-not-exist", "طباعة", 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("SetStage unknown order err = %v, want sql.ErrNoRows", err)
	}
	if err := s.SetStage(ctx, publicID, "مجهولة", 1); err == nil {
		t.Fatal("SetStage unknown stage succeeded, want an error")
	}
}

// TestListOrdersInvoiceTotalCustomer: a linked invoice contributes its
// customer and its grand total (subtotal + 14% VAT, piasters) to the
// tracking row; an unlinked order carries neither.
func TestListOrdersInvoiceTotalCustomer(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 10})

	if _, err := tenantDB.Exec(
		"INSERT INTO customers (public_id, name) VALUES ('cust00000000000000000001', 'عميل التتبع')",
	); err != nil {
		t.Fatal(err)
	}
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := tenantDB.Exec("UPDATE invoices SET customer_id = 1 WHERE id = ?", inv.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{
		Label: "كروت", Qty: 2, UnitPrice: money.Piaster(50000),
	}); err != nil {
		t.Fatalf("AddLine: %v", err)
	}
	if _, err := tenantDB.Exec(
		`INSERT INTO orders (public_id, invoice_id, stage_id, branch_id)
		 SELECT 'aaaaaaaaaaaaaaaaaaaaaaaa', ?, id, 1 FROM stages WHERE name = 'جديد'`,
		inv.ID,
	); err != nil {
		t.Fatal(err)
	}
	seedTrackingOrder(t, tenantDB, "bbbbbbbbbbbbbbbbbbbbbbbb", "جديد", "", 1)

	orders, err := s.ListOrders(ctx, store.BranchScope{BranchID: 1}, false, "2026-12-10")
	if err != nil {
		t.Fatalf("ListOrders: %v", err)
	}
	if len(orders) != 2 {
		t.Fatalf("ListOrders = %d, want 2", len(orders))
	}
	linked := orders[0]
	if linked.CustomerName != "عميل التتبع" {
		t.Fatalf("linked customer = %q, want عميل التتبع", linked.CustomerName)
	}
	// 2 × 500.00 = 1000.00 subtotal, +14% VAT = 1140.00 = 114000 piasters.
	if linked.TotalPiasters != 114000 {
		t.Fatalf("linked total = %d piasters, want 114000", linked.TotalPiasters)
	}
	if orders[1].CustomerName != "" || orders[1].TotalPiasters != 0 || orders[1].HasInvoice {
		t.Fatalf("unlinked order = %+v, want no customer/total/invoice", orders[1])
	}
}

// TestUpdateStageRenameReorderColour: stage settings update the
// display name/colour/position, validation rejects blank/duplicate
// names and bad colours, and the state machine identity survives a
// rename (GetOrderStage/SetStage keep speaking workshop.Stages).
func TestUpdateStageRenameReorderColour(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)
	publicID := seedTrackingOrder(t, tenantDB, "aaaaaaaaaaaaaaaaaaaaaaaa", "تصميم", "", 1)

	stages, err := s.ListStages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	design := stages[1] // تصميم, position 2
	if err := s.UpdateStage(ctx, design.ID, "التصميم والمراجعة", "#123abc", 1); err != nil {
		t.Fatalf("UpdateStage: %v", err)
	}
	stages, err = s.ListStages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stages[0].ID != design.ID || stages[0].Name != "التصميم والمراجعة" ||
		stages[0].Colour != "#123abc" || stages[0].Position != 1 {
		t.Fatalf("stages[0] = %+v, want renamed/recoloured design stage at position 1", stages[0])
	}
	// Positions stay a permutation of 1..6 after the reorder.
	seen := map[int]bool{}
	for _, st := range stages {
		if st.Position < 1 || st.Position > 6 || seen[st.Position] {
			t.Fatalf("positions not a permutation of 1..6: %+v", stages)
		}
		seen[st.Position] = true
	}
	// Identity: the order still reports the canonical stage name, and
	// a canonical SetStage still lands on the same stage row.
	if stage, err := s.GetOrderStage(ctx, publicID); err != nil || stage != "تصميم" {
		t.Fatalf("GetOrderStage after rename = %q, %v; want canonical تصميم", stage, err)
	}
	if err := s.SetStage(ctx, publicID, "طباعة", 1); err != nil {
		t.Fatalf("SetStage after rename: %v", err)
	}
	// The tracking list shows the display (renamed) name.
	if err := s.SetStage(ctx, publicID, "تصميم", 1); err != nil {
		t.Fatal(err)
	}
	orders, err := s.ListOrders(ctx, store.BranchScope{BranchID: 1}, false, "2026-12-10")
	if err != nil {
		t.Fatal(err)
	}
	if len(orders) != 1 || orders[0].Stage != "التصميم والمراجعة" {
		t.Fatalf("tracking stage display = %+v, want renamed stage", orders)
	}

	for _, bad := range []struct {
		name, colour string
		position     int
	}{
		{"  ", "#123abc", 1},
		{"طباعة", "#123abc", 1}, // duplicate of another stage's name
		{"اسم", "red", 1},
		{"اسم", "#123ab", 1},
		{"اسم", "#123abc", 0},
		{"اسم", "#123abc", 7},
	} {
		if err := s.UpdateStage(ctx, design.ID, bad.name, bad.colour, bad.position); err == nil {
			t.Fatalf("UpdateStage(%q, %q, %d) succeeded, want a validation error",
				bad.name, bad.colour, bad.position)
		}
	}
	if err := s.UpdateStage(ctx, 999, "اسم", "#123abc", 1); err == nil {
		t.Fatal("UpdateStage unknown id succeeded, want an error")
	}
}

// TestFinaliseCreatesOrderOnce: finalising an invoice creates its
// work order in stage جديد, branch inherited from the invoice, in the
// same transaction; a second finalise is refused by the Task 17 guard
// and creates no second order.
func TestFinaliseCreatesOrderOnce(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 10, MaxWorkOrdersMonth: 10})
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatalf("create branch 2: %v", err)
	}
	inv, err := s.CreateDraft(ctx, 1, 2)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{
		Label: "فلاير", Qty: 1, UnitPrice: money.Piaster(10000),
	}); err != nil {
		t.Fatalf("AddLine: %v", err)
	}
	if _, err := s.Finalise(ctx, inv.ID, 1); err != nil {
		t.Fatalf("Finalise: %v", err)
	}
	var count, branchID int
	var stageName, orderPublicID string
	if err := tenantDB.QueryRow(
		`SELECT COUNT(*), COALESCE(MAX(o.branch_id), 0), COALESCE(MAX(st.name), ''),
		        COALESCE(MAX(o.public_id), '')
		 FROM orders o JOIN stages st ON st.id = o.stage_id
		 WHERE o.invoice_id = ?`, inv.ID,
	).Scan(&count, &branchID, &stageName, &orderPublicID); err != nil {
		t.Fatal(err)
	}
	if count != 1 || branchID != 2 || stageName != "جديد" || len(orderPublicID) != 24 {
		t.Fatalf("order after finalise: count=%d branch=%d stage=%q public_id=%q, want 1/2/جديد/24-char",
			count, branchID, stageName, orderPublicID)
	}

	if _, err := s.Finalise(ctx, inv.ID, 1); !errors.Is(err, store.ErrInvoiceAlreadyFinalised) {
		t.Fatalf("second Finalise err = %v, want ErrInvoiceAlreadyFinalised", err)
	}
	if err := tenantDB.QueryRow(
		"SELECT COUNT(*) FROM orders WHERE invoice_id = ?", inv.ID,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("orders after double finalise = %d, want exactly 1", count)
	}
}
