package store_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"printflow-go/internal/store"
)

// TestDuplicatePaperRejected is the brief's acceptance test (audit B5:
// دوبلكس 350g existed at both 8.75 and 12.50 EGP): the same
// (kind, gsm, width, height) at a different price must be rejected by
// the unique constraint, and only the first row may exist.
func TestDuplicatePaperRejected(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)
	if err := s.AddPaper(ctx, store.Paper{Kind: "دوبلكس", GSM: 350, WidthMM: 700, HeightMM: 1000, PricePerSheet: 875}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPaper(ctx, store.Paper{Kind: "دوبلكس", GSM: 350, WidthMM: 700, HeightMM: 1000, PricePerSheet: 1250}); err == nil {
		t.Fatal("duplicate paper accepted")
	}
	papers, err := s.ListPapers(ctx)
	if err != nil {
		t.Fatalf("ListPapers: %v", err)
	}
	if len(papers) != 1 || papers[0].PricePerSheet != 875 {
		t.Fatalf("papers = %+v, want exactly the first دوبلكس at 875 piasters", papers)
	}
	if papers[0].ID == 0 || len(papers[0].PublicID) != 24 {
		t.Fatalf("paper id/public_id = %d/%q, want a row id and 24-char public id", papers[0].ID, papers[0].PublicID)
	}
}

// seedPaperWithStock adds one paper via the store and seeds its
// branch-1 stock directly (there is no stock-intake API in Task 14),
// returning the paper id. Branch 2 is created so transfers have a
// target.
func seedPaperWithStock(t *testing.T, tenantDB *sql.DB, s *store.Store, branch1Qty int) int64 {
	t.Helper()
	ctx := context.Background()
	if err := s.AddPaper(ctx, store.Paper{Kind: "كوشيه", GSM: 300, WidthMM: 700, HeightMM: 1000, PricePerSheet: 600}); err != nil {
		t.Fatalf("AddPaper: %v", err)
	}
	papers, err := s.ListPapers(ctx)
	if err != nil || len(papers) != 1 {
		t.Fatalf("ListPapers = %+v, %v; want exactly one paper", papers, err)
	}
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatalf("create branch 2: %v", err)
	}
	if _, err := tenantDB.Exec(
		"INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (?, 1, ?)",
		papers[0].ID, branch1Qty,
	); err != nil {
		t.Fatalf("seed branch stock: %v", err)
	}
	return papers[0].ID
}

// stockQty reads one branch_stock balance; a missing row reads as 0.
func stockQty(t *testing.T, tenantDB *sql.DB, paperID, branchID int64) int {
	t.Helper()
	var qty int
	err := tenantDB.QueryRow(
		"SELECT qty FROM branch_stock WHERE paper_id = ? AND branch_id = ?",
		paperID, branchID,
	).Scan(&qty)
	if err == sql.ErrNoRows {
		return 0
	}
	if err != nil {
		t.Fatalf("read stock paper %d branch %d: %v", paperID, branchID, err)
	}
	return qty
}

// TestTransferStockMovesQtyAtomically: a successful transfer debits the
// source and credits the target (creating its row) by exactly qty.
func TestTransferStockMovesQtyAtomically(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)
	paperID := seedPaperWithStock(t, tenantDB, s, 100)

	if err := s.TransferStock(ctx, paperID, 1, 2, 30); err != nil {
		t.Fatalf("TransferStock: %v", err)
	}
	if got := stockQty(t, tenantDB, paperID, 1); got != 70 {
		t.Fatalf("branch 1 qty = %d, want 70", got)
	}
	if got := stockQty(t, tenantDB, paperID, 2); got != 30 {
		t.Fatalf("branch 2 qty = %d, want 30", got)
	}

	// A second transfer accumulates on the existing target row.
	if err := s.TransferStock(ctx, paperID, 1, 2, 70); err != nil {
		t.Fatalf("TransferStock (drain source): %v", err)
	}
	if got := stockQty(t, tenantDB, paperID, 1); got != 0 {
		t.Fatalf("branch 1 qty = %d, want 0", got)
	}
	if got := stockQty(t, tenantDB, paperID, 2); got != 100 {
		t.Fatalf("branch 2 qty = %d, want 100", got)
	}
}

// TestTransferStockRefusesInsufficient pins the refusal: transferring
// more than the source holds errors and neither balance changes.
func TestTransferStockRefusesInsufficient(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)
	paperID := seedPaperWithStock(t, tenantDB, s, 10)

	if err := s.TransferStock(ctx, paperID, 1, 2, 11); err == nil {
		t.Fatal("transfer above source balance accepted")
	}
	if got := stockQty(t, tenantDB, paperID, 1); got != 10 {
		t.Fatalf("branch 1 qty = %d, want unchanged 10", got)
	}
	if got := stockQty(t, tenantDB, paperID, 2); got != 0 {
		t.Fatalf("branch 2 qty = %d, want unchanged 0", got)
	}

	// A source branch with no stock row at all is also insufficient.
	if err := s.TransferStock(ctx, paperID, 2, 1, 3); err == nil || !strings.Contains(err.Error(), "لتحويل 3 ورقات") {
		t.Fatalf("transfer from empty branch err = %v, want Arabic count form «3 ورقات»", err)
	}
	if got := stockQty(t, tenantDB, paperID, 1); got != 10 {
		t.Fatalf("branch 1 qty = %d, want unchanged 10", got)
	}
}

// TestCatalogSeeds pins the migration seeds: the 4 audit machines (only
// SM102 priced at the audit-verified 12000/11000 piasters, the rest 0 —
// no invented prices) and the two audit-verified finishing services.
func TestCatalogSeeds(t *testing.T) {
	tenantDB := openTenantDB(t)

	wantMachines := map[string][2]int64{
		"GTO 52":  {0, 0},
		"Kord 64": {0, 0},
		"SM74":    {0, 0},
		"SM102":   {12000, 11000},
	}
	rows, err := tenantDB.Query("SELECT name, plate_price, impression_price FROM machines")
	if err != nil {
		t.Fatalf("query machines: %v", err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var name string
		var plate, impression int64
		if err := rows.Scan(&name, &plate, &impression); err != nil {
			t.Fatal(err)
		}
		want, ok := wantMachines[name]
		if !ok {
			t.Fatalf("unexpected seeded machine %q", name)
		}
		if plate != want[0] || impression != want[1] {
			t.Fatalf("machine %s prices = %d/%d, want %d/%d", name, plate, impression, want[0], want[1])
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen != len(wantMachines) {
		t.Fatalf("seeded machines = %d, want %d", seen, len(wantMachines))
	}

	wantFinishing := map[string]struct {
		basis string
		rate  int64
	}{
		"قص":     {"per_piece", 5},
		"سولفان": {"per_face", 300},
	}
	frows, err := tenantDB.Query("SELECT label, basis, rate FROM finishing_services")
	if err != nil {
		t.Fatalf("query finishing_services: %v", err)
	}
	defer frows.Close()
	seen = 0
	for frows.Next() {
		var label, basis string
		var rate int64
		if err := frows.Scan(&label, &basis, &rate); err != nil {
			t.Fatal(err)
		}
		want, ok := wantFinishing[label]
		if !ok {
			t.Fatalf("unexpected seeded finishing service %q", label)
		}
		if basis != want.basis || rate != want.rate {
			t.Fatalf("finishing %s = %s/%d, want %s/%d", label, basis, rate, want.basis, want.rate)
		}
		seen++
	}
	if err := frows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen != len(wantFinishing) {
		t.Fatalf("seeded finishing services = %d, want %d", seen, len(wantFinishing))
	}
}

// Fix 1: the catalog page's edit form needs a store update for
// price/stock by public_id, and a duplicate AddPaper must classify as
// ErrPaperDuplicate so the handler can show its Arabic message.
func TestUpdatePaperPriceStockAndDuplicateSentinel(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)
	paper := store.Paper{Kind: "كوشيه", GSM: 150, WidthMM: 700, HeightMM: 1000, PricePerSheet: 600}
	if err := s.AddPaper(ctx, paper); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPaper(ctx, paper); !errors.Is(err, store.ErrPaperDuplicate) {
		t.Fatalf("duplicate AddPaper err = %v, want ErrPaperDuplicate", err)
	}
	papers, err := s.ListPapers(ctx)
	if err != nil || len(papers) != 1 {
		t.Fatalf("ListPapers = %+v, %v; want one paper", papers, err)
	}
	if err := s.UpdatePaper(ctx, papers[0].PublicID, 650, 200, 1); err != nil {
		t.Fatalf("UpdatePaper: %v", err)
	}
	papers, err = s.ListPapers(ctx)
	if err != nil || len(papers) != 1 || papers[0].PricePerSheet != 650 || papers[0].StockSheets != 200 {
		t.Fatalf("after update papers = %+v, %v; want 650 piasters / 200 sheets", papers, err)
	}
	if err := s.UpdatePaper(ctx, "ffffffffffffffffffffffff", 650, 200, 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("UpdatePaper unknown err = %v, want sql.ErrNoRows", err)
	}
	if err := s.UpdatePaper(ctx, papers[0].PublicID, -1, 0, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("UpdatePaper negative price err = %v, want ErrValidation", err)
	}
	// The edit set the branch's real balance, not just the total.
	if qty := stockQty(t, tenantDB, papers[0].ID, 1); qty != 200 {
		t.Fatalf("branch_stock = %d, want 200", qty)
	}
	// Create-with-stock seeds the branch balance in the same write.
	if err := s.AddPaperWithBranchStock(ctx, store.Paper{
		Kind: "دوبلكس", GSM: 350, WidthMM: 700, HeightMM: 1000,
		PricePerSheet: 875, StockSheets: 50,
	}, 1); err != nil {
		t.Fatalf("AddPaperWithBranchStock: %v", err)
	}
	papers, err = s.ListPapers(ctx)
	if err != nil || len(papers) != 2 {
		t.Fatalf("ListPapers = %+v, %v; want two papers", papers, err)
	}
	if qty := stockQty(t, tenantDB, papers[1].ID, 1); qty != 50 || papers[1].StockSheets != 50 {
		t.Fatalf("seeded stock branch/total = %d/%d, want 50/50", qty, papers[1].StockSheets)
	}
}
