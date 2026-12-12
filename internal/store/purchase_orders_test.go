// Tests for purchase orders with partial receiving (Stage 10, Task
// F5). Money is int64 piasters throughout.
package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// seedPOData inserts a supplier and two papers, returning their ids.
func seedPOData(t *testing.T, db *sql.DB) (supplierID, paperA, paperB int64) {
	t.Helper()
	res, err := db.Exec(
		`INSERT INTO suppliers (public_id, name, phone) VALUES ('suppo0000000000000000001', 'مورد الورق', '01000000002')`)
	if err != nil {
		t.Fatal(err)
	}
	supplierID, _ = res.LastInsertId()
	for i, p := range []struct {
		publicID, kind string
		gsm            int
	}{
		{"paperpo00000000000000001", "كوشيه", 300},
		{"paperpo00000000000000002", "دوبلكس", 350},
	} {
		res, err := db.Exec(
			`INSERT INTO papers (public_id, kind, gsm, width_mm, height_mm, price_per_sheet)
			 VALUES (?, ?, ?, 700, 1000, 875)`, p.publicID, p.kind, p.gsm)
		if err != nil {
			t.Fatalf("seed paper %d: %v", i, err)
		}
		id, _ := res.LastInsertId()
		if i == 0 {
			paperA = id
		} else {
			paperB = id
		}
	}
	return supplierID, paperA, paperB
}

func branchStockQty(t *testing.T, db *sql.DB, paperID, branchID int64) int {
	t.Helper()
	var qty int
	err := db.QueryRow(
		`SELECT COALESCE((SELECT qty FROM branch_stock WHERE paper_id = ? AND branch_id = ?), 0)`,
		paperID, branchID).Scan(&qty)
	if err != nil {
		t.Fatal(err)
	}
	return qty
}

func TestPurchaseOrderPartialOverAndFull(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	supplierID, paperA, paperB := seedPOData(t, db)

	po, err := s.CreatePurchaseOrder(ctx, store.CreatePurchaseOrderInput{
		SupplierID:      supplierID,
		BranchID:        1,
		ConfirmationRef: "CONF-123",
		CreatedBy:       7,
		Lines: []store.PurchaseOrderLineInput{
			{PaperID: paperA, QtyOrdered: 100, UnitPrice: money.Piaster(800)},
			{PaperID: paperB, QtyOrdered: 50, UnitPrice: money.Piaster(1250)},
		},
	})
	if err != nil {
		t.Fatalf("create PO: %v", err)
	}
	if po.Status != store.POStatusOrdered || po.ConfirmationRef != "CONF-123" ||
		po.SupplierID != supplierID || po.BranchID != 1 || po.PublicID == "" {
		t.Fatalf("created PO = %+v", po)
	}
	// Total = 100*800 + 50*1250 = 142500 piasters.
	if po.Total != 142500 {
		t.Fatalf("PO total = %d, want 142500", po.Total)
	}
	if len(po.Lines) != 2 || po.Lines[0].QtyOrdered != 100 || po.Lines[0].QtyReceived != 0 ||
		po.Lines[0].UnitPrice != 800 || po.Lines[0].PublicID == "" {
		t.Fatalf("PO lines = %+v", po.Lines)
	}
	lineA, lineB := po.Lines[0].ID, po.Lines[1].ID

	// Partial receive: 30 of 100 -> line 30/100, PO partial, stock +30
	// in the PO's branch only.
	if err := s.ReceivePO(ctx, po.ID, lineA, 30); err != nil {
		t.Fatalf("receive 30: %v", err)
	}
	got, err := s.PurchaseOrderByPublicID(ctx, po.PublicID, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.POStatusPartial || got.Lines[0].QtyReceived != 30 {
		t.Fatalf("after partial: status %q received %d, want partial/30", got.Status, got.Lines[0].QtyReceived)
	}
	if qty := branchStockQty(t, db, paperA, 1); qty != 30 {
		t.Fatalf("branch 1 stock paperA = %d, want 30", qty)
	}
	if qty := branchStockQty(t, db, paperA, 2); qty != 0 {
		t.Fatalf("branch 2 stock paperA = %d, want 0 (branch-scoped)", qty)
	}

	// Over-receive: 80 more exceeds 100 cumulative -> rejected, and
	// neither the line nor the stock moves.
	if err := s.ReceivePO(ctx, po.ID, lineA, 80); !errors.Is(err, store.ErrOverReceive) {
		t.Fatalf("over-receive err = %v, want ErrOverReceive", err)
	}
	for _, qty := range []int{0, -5} {
		if err := s.ReceivePO(ctx, po.ID, lineA, qty); err == nil {
			t.Fatalf("receive qty %d accepted, want error", qty)
		}
	}
	got, _ = s.PurchaseOrderByPublicID(ctx, po.PublicID, store.BranchScope{BranchID: 1})
	if got.Lines[0].QtyReceived != 30 || branchStockQty(t, db, paperA, 1) != 30 {
		t.Fatalf("rejected receives moved state: received %d stock %d",
			got.Lines[0].QtyReceived, branchStockQty(t, db, paperA, 1))
	}

	// Completing line A alone does not finish the PO (line B open).
	if err := s.ReceivePO(ctx, po.ID, lineA, 70); err != nil {
		t.Fatalf("receive remaining 70: %v", err)
	}
	got, _ = s.PurchaseOrderByPublicID(ctx, po.PublicID, store.BranchScope{BranchID: 1})
	if got.Status != store.POStatusPartial {
		t.Fatalf("status with line B open = %q, want partial", got.Status)
	}
	// Any further receive on the full line over-receives.
	if err := s.ReceivePO(ctx, po.ID, lineA, 1); !errors.Is(err, store.ErrOverReceive) {
		t.Fatalf("receive on full line err = %v, want ErrOverReceive", err)
	}

	// Completing every line -> received; stock reflects both papers.
	if err := s.ReceivePO(ctx, po.ID, lineB, 50); err != nil {
		t.Fatalf("receive line B: %v", err)
	}
	got, _ = s.PurchaseOrderByPublicID(ctx, po.PublicID, store.BranchScope{BranchID: 1})
	if got.Status != store.POStatusReceived {
		t.Fatalf("status after all lines full = %q, want received", got.Status)
	}
	if branchStockQty(t, db, paperA, 1) != 100 || branchStockQty(t, db, paperB, 1) != 50 {
		t.Fatalf("stock = A %d B %d, want 100/50",
			branchStockQty(t, db, paperA, 1), branchStockQty(t, db, paperB, 1))
	}
}

func TestPurchaseOrderValidationAndScope(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	supplierID, paperA, _ := seedPOData(t, db)
	good := store.CreatePurchaseOrderInput{
		SupplierID: supplierID, BranchID: 1,
		Lines: []store.PurchaseOrderLineInput{{PaperID: paperA, QtyOrdered: 10, UnitPrice: 100}},
	}

	bad := []struct {
		name   string
		mutate func(*store.CreatePurchaseOrderInput)
	}{
		{"no lines", func(in *store.CreatePurchaseOrderInput) { in.Lines = nil }},
		{"zero qty", func(in *store.CreatePurchaseOrderInput) { in.Lines[0].QtyOrdered = 0 }},
		{"negative price", func(in *store.CreatePurchaseOrderInput) { in.Lines[0].UnitPrice = -1 }},
		{"unknown supplier", func(in *store.CreatePurchaseOrderInput) { in.SupplierID = 99999 }},
		{"unknown paper", func(in *store.CreatePurchaseOrderInput) { in.Lines[0].PaperID = 99999 }},
		{"duplicate paper", func(in *store.CreatePurchaseOrderInput) {
			in.Lines = append(in.Lines, in.Lines[0])
		}},
	}
	for _, tc := range bad {
		in := good
		in.Lines = append([]store.PurchaseOrderLineInput(nil), good.Lines...)
		tc.mutate(&in)
		if _, err := s.CreatePurchaseOrder(ctx, in); err == nil {
			t.Fatalf("%s: create accepted, want error", tc.name)
		}
	}
	if pos, err := s.ListPurchaseOrders(ctx, store.BranchScope{BranchID: 1}); err != nil || len(pos) != 0 {
		t.Fatalf("rejected creates stored %d POs (err %v), want 0", len(pos), err)
	}

	po, err := s.CreatePurchaseOrder(ctx, good)
	if err != nil {
		t.Fatal(err)
	}
	// Branch scope: another branch sees nothing and cannot load it;
	// cross-branch sees it.
	if pos, _ := s.ListPurchaseOrders(ctx, store.BranchScope{BranchID: 2}); len(pos) != 0 {
		t.Fatalf("branch 2 list = %d POs, want 0", len(pos))
	}
	if _, err := s.PurchaseOrderByPublicID(ctx, po.PublicID, store.BranchScope{BranchID: 2}); !errors.Is(err, store.ErrPurchaseOrderNotFound) {
		t.Fatalf("foreign branch load err = %v, want ErrPurchaseOrderNotFound", err)
	}
	if pos, _ := s.ListPurchaseOrders(ctx, store.BranchScope{CrossBranch: true}); len(pos) != 1 {
		t.Fatalf("cross-branch list = %d POs, want 1", len(pos))
	}
	// Receive against a line of another PO / unknown ids: not found.
	if err := s.ReceivePO(ctx, po.ID, 99999, 1); !errors.Is(err, store.ErrPurchaseOrderNotFound) {
		t.Fatalf("receive unknown line err = %v, want ErrPurchaseOrderNotFound", err)
	}
	if err := s.ReceivePO(ctx, 99999, po.Lines[0].ID, 1); !errors.Is(err, store.ErrPurchaseOrderNotFound) {
		t.Fatalf("receive unknown PO err = %v, want ErrPurchaseOrderNotFound", err)
	}
}
