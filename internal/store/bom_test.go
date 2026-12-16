package store_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// seedBOMPaper adds a paper at 600 piasters/sheet with branch-1 stock.
func seedBOMPaper(t *testing.T, db *sql.DB, s *store.Store, stock int) store.Paper {
	t.Helper()
	ctx := context.Background()
	if err := s.AddPaper(ctx, store.Paper{Kind: "كوشيه", GSM: 300, WidthMM: 700, HeightMM: 1000, PricePerSheet: 600}); err != nil {
		t.Fatalf("AddPaper: %v", err)
	}
	papers, err := s.ListPapers(ctx)
	if err != nil || len(papers) != 1 {
		t.Fatalf("ListPapers = %+v, %v", papers, err)
	}
	if _, err := db.Exec(`INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (?, 1, ?)`, papers[0].ID, stock); err != nil {
		t.Fatalf("seed stock: %v", err)
	}
	return papers[0]
}

func mustBOM(t *testing.T, s *store.Store, product, paper store.POSProduct, paperPub, basis string, qty float64, waste int) {
	t.Helper()
	_ = paper
	if _, err := s.CreateBOMLine(context.Background(), store.BOMLineInput{
		ProductPublicID: product.PublicID, PaperPublicID: paperPub,
		Basis: basis, Qty: qty, WastePct: waste,
	}, store.BranchScope{BranchID: product.BranchID}, 0); err != nil {
		t.Fatalf("CreateBOMLine %s: %v", basis, err)
	}
}

// Exact scenario: area product 3 x (200x100cm) @5000/m2 = 30000 gross.
// BOM: per_m2 0.5 sheet/m2 +10% waste over 6m2 -> ceil(3.3)=4 sheets;
// fixed 2 sheets. Material = 6 sheets x 600 = 3600.
// Other line 10000 with cost_piasters 7000 of which paper 2000 ->
// other cost 5000 (consumed material 3600 >= paper 2000, so the
// paper part was actually replaced and is not double-counted).
// Gross 40000, discount 10% -> revenue (net, ex-VAT) 36000.
// Profit = 36000 - 3600 - 5000 = 27400.
// Finalise deducts branch-1 stock 1000 -> 994 (branch 2 untouched);
// reaching جاهز للتسليم, going back and forward again deducts nothing more.
func TestBOMFinaliseDeductsAndProfitabilityExact(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	paper := seedBOMPaper(t, db, s, 1000)
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (?, 2, 7)`, paper.ID); err != nil {
		t.Fatal(err)
	}
	product, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "بانر", Kind: store.POSProductArea, Price: 5000, BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	mustBOM(t, s, product, store.POSProduct{}, paper.PublicID, store.BOMBasisPerM2, 0.5, 10)
	mustBOM(t, s, product, store.POSProduct{}, paper.PublicID, store.BOMBasisFixed, 2, 0)

	draft, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSizedLine(ctx, draft.ID, store.SizedLineInput{
		Qty: 3, Mode: store.SizedModeArea, LengthCm: 200, WidthCm: 100,
		ProductSource: store.POSSourceProduct, ProductPublicID: product.PublicID,
	}); err != nil {
		t.Fatalf("AddSizedLine: %v", err)
	}
	if err := s.AddLine(ctx, draft.ID, store.LineInput{
		Label: "طباعة خارجية", Qty: 1, UnitPrice: 10000,
		PricingJSON: `{"cost_piasters":7000,"paper_cost_piasters":2000}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInvoiceDiscount(ctx, draft.ID, 10, 0); err != nil {
		t.Fatal(err)
	}
	if got := stockQty(t, db, paper.ID, 1); got != 1000 {
		t.Fatalf("stock before finalise = %d, want 1000 (no deduction on draft)", got)
	}
	inv, err := s.Finalise(ctx, draft.ID, 1)
	if err != nil {
		t.Fatalf("Finalise: %v", err)
	}
	if got := stockQty(t, db, paper.ID, 1); got != 994 {
		t.Fatalf("branch1 stock = %d, want 994 (1000-4-2)", got)
	}
	if got := stockQty(t, db, paper.ID, 2); got != 7 {
		t.Fatalf("branch2 stock = %d, want 7 untouched", got)
	}
	// Second finalise refuses and deducts nothing.
	if _, err := s.Finalise(ctx, draft.ID, 1); !errors.Is(err, store.ErrInvoiceAlreadyFinalised) {
		t.Fatalf("second Finalise err = %v, want already-finalised", err)
	}
	// Produced: walk to ready, back for rework, forward again.
	var orderPub string
	if err := db.QueryRow(`SELECT public_id FROM orders WHERE invoice_id = ?`, inv.ID).Scan(&orderPub); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"تصميم", "طباعة", "تشطيب", "جاهز للتسليم", "تشطيب", "جاهز للتسليم", "تم التسليم"} {
		if err := s.SetStage(ctx, orderPub, stage, 1); err != nil {
			t.Fatalf("SetStage %s: %v", stage, err)
		}
	}
	if got := stockQty(t, db, paper.ID, 1); got != 994 {
		t.Fatalf("stock after produced/rework = %d, want 994 (idempotent)", got)
	}
	var ledgerRows, ledgerSheets int
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(qty_sheets),0) FROM stock_consumptions WHERE invoice_id = ?`, inv.ID).Scan(&ledgerRows, &ledgerSheets); err != nil {
		t.Fatal(err)
	}
	if ledgerRows != 2 || ledgerSheets != 6 {
		t.Fatalf("ledger rows/sheets = %d/%d, want 2/6", ledgerRows, ledgerSheets)
	}

	today := time.Now().Format("2006-01-02")
	jobs, totals, err := s.JobProfitability(ctx, store.BranchScope{BranchID: 1}, today, today)
	if err != nil {
		t.Fatalf("JobProfitability: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v, want 1", jobs)
	}
	j := jobs[0]
	if j.Revenue != 36000 || j.MaterialCost != 3600 || j.OtherCost != 5000 || j.Profit != 27400 || j.ConsumedSheets != 6 {
		t.Fatalf("job = %+v, want revenue 36000 material 3600 other 5000 profit 27400 sheets 6", j)
	}
	if totals.Revenue != 36000 || totals.MaterialCost != 3600 || totals.OtherCost != 5000 || totals.Profit != 27400 || totals.Jobs != 1 {
		t.Fatalf("totals = %+v", totals)
	}
	// Branch 2 sees nothing.
	jobs2, _, err := s.JobProfitability(ctx, store.BranchScope{BranchID: 2}, today, today)
	if err != nil || len(jobs2) != 0 {
		t.Fatalf("branch2 jobs = %+v, %v; want none", jobs2, err)
	}
}

// Offset-only job: the offset calculator line carries paper_cost in
// its cost record but consumes no BOM stock (no product link), so
// nothing replaced its paper — the full cost incl. paper stays in
// OtherCost. Revenue 20000, material 0, other 7000, profit 13000.
// (Unconditional paper subtraction overstated profit by 2000.)
func TestJobProfitabilityOffsetOnlyRetainsPaperCost(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})

	draft, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddLine(ctx, draft.ID, store.LineInput{
		Label: "أوفست", Qty: 1, UnitPrice: 20000,
		PricingJSON: `{"tab":"offset","cost_piasters":7000,"paper_cost_piasters":2000,"print_cost_piasters":5000}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalise(ctx, draft.ID, 1); err != nil {
		t.Fatalf("Finalise: %v", err)
	}
	today := time.Now().Format("2006-01-02")
	jobs, totals, err := s.JobProfitability(ctx, store.BranchScope{BranchID: 1}, today, today)
	if err != nil {
		t.Fatalf("JobProfitability: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v, want 1", jobs)
	}
	j := jobs[0]
	if j.Revenue != 20000 || j.MaterialCost != 0 || j.OtherCost != 7000 || j.Profit != 13000 || j.ConsumedSheets != 0 {
		t.Fatalf("job = %+v, want revenue 20000 material 0 other 7000 (paper retained) profit 13000 sheets 0", j)
	}
	if totals.OtherCost != 7000 || totals.Profit != 13000 || totals.Jobs != 1 {
		t.Fatalf("totals = %+v", totals)
	}
}

// Partial replacement: BOM material actually consumed (1 sheet x 600)
// is less than the recorded paper_cost (2000), so only 600 of paper
// is removed from OtherCost; the remaining 1400 paper stays.
// Revenue 20000, material 600, other 7000-600=6400, profit 13000.
func TestJobProfitabilityPaperSubtractionCappedByMaterial(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	paper := seedBOMPaper(t, db, s, 100)
	product, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "كارت", Kind: store.POSProductUnit, Price: 10000, BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	mustBOM(t, s, product, store.POSProduct{}, paper.PublicID, store.BOMBasisFixed, 1, 0)

	draft, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSizedLine(ctx, draft.ID, store.SizedLineInput{
		Qty: 1, Mode: store.SizedModeUnit,
		ProductSource: store.POSSourceProduct, ProductPublicID: product.PublicID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddLine(ctx, draft.ID, store.LineInput{
		Label: "أوفست", Qty: 1, UnitPrice: 10000,
		PricingJSON: `{"tab":"offset","cost_piasters":7000,"paper_cost_piasters":2000,"print_cost_piasters":5000}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalise(ctx, draft.ID, 1); err != nil {
		t.Fatalf("Finalise: %v", err)
	}
	today := time.Now().Format("2006-01-02")
	jobs, _, err := s.JobProfitability(ctx, store.BranchScope{BranchID: 1}, today, today)
	if err != nil {
		t.Fatalf("JobProfitability: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v, want 1", jobs)
	}
	j := jobs[0]
	if j.Revenue != 20000 || j.MaterialCost != 600 || j.OtherCost != 6400 || j.Profit != 13000 || j.ConsumedSheets != 1 {
		t.Fatalf("job = %+v, want revenue 20000 material 600 other 6400 (paper capped at material) profit 13000 sheets 1", j)
	}
}

// Per-unit: 10 units x 0.25 sheet = 2.5 -> ceil 3 sheets.
// Per-linear: 2 x 3m = 6m x 1.5 sheet/m = 9, +20% waste = 10.8 -> 11.
func TestBOMPerUnitAndPerLinearExact(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	paper := seedBOMPaper(t, db, s, 100)

	unit, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "كارت", Kind: store.POSProductUnit, Price: 1000, BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	mustBOM(t, s, unit, store.POSProduct{}, paper.PublicID, store.BOMBasisPerUnit, 0.25, 0)
	linear, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "شريط", Kind: store.POSProductLinear, Price: 2000, BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	mustBOM(t, s, linear, store.POSProduct{}, paper.PublicID, store.BOMBasisPerLinear, 1.5, 20)

	draft, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSizedLine(ctx, draft.ID, store.SizedLineInput{
		Qty: 10, Mode: store.SizedModeUnit,
		ProductSource: store.POSSourceProduct, ProductPublicID: unit.PublicID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSizedLine(ctx, draft.ID, store.SizedLineInput{
		Qty: 2, Mode: store.SizedModeLinear, LengthCm: 300,
		ProductSource: store.POSSourceProduct, ProductPublicID: linear.PublicID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalise(ctx, draft.ID, 1); err != nil {
		t.Fatalf("Finalise: %v", err)
	}
	if got := stockQty(t, db, paper.ID, 1); got != 86 {
		t.Fatalf("stock = %d, want 86 (100-3-11)", got)
	}
}

// Guard decision: insufficient branch stock BLOCKS finalise atomically —
// invoice stays a numberless draft, no order, no ledger, stock unchanged
// (never negative). Topping up lets the same draft finalise.
func TestBOMInsufficientStockBlocksFinaliseAtomically(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	paper := seedBOMPaper(t, db, s, 5)
	product, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "بوستر", Kind: store.POSProductUnit, Price: 1000, BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	mustBOM(t, s, product, store.POSProduct{}, paper.PublicID, store.BOMBasisPerUnit, 1, 0)
	draft, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSizedLine(ctx, draft.ID, store.SizedLineInput{
		Qty: 6, Mode: store.SizedModeUnit,
		ProductSource: store.POSSourceProduct, ProductPublicID: product.PublicID,
	}); err != nil {
		t.Fatal(err)
	}
	_, err = s.Finalise(ctx, draft.ID, 1)
	if !errors.Is(err, store.ErrValidation) {
		t.Fatalf("Finalise err = %v, want validation (insufficient stock)", err)
	}
	if !strings.Contains(err.Error(), "محتاج 6 أفرخ") {
		t.Fatalf("Finalise err = %v, want Arabic count form «6 أفرخ»", err)
	}
	inv, err := s.InvoiceByPublicID(ctx, draft.PublicID)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Status != store.InvoiceStatusDraft || inv.Number != "" {
		t.Fatalf("invoice after blocked finalise = %+v, want numberless draft", inv)
	}
	if got := stockQty(t, db, paper.ID, 1); got != 5 {
		t.Fatalf("stock = %d, want 5 unchanged", got)
	}
	var orders, ledger int
	_ = db.QueryRow(`SELECT COUNT(*) FROM orders WHERE invoice_id = ?`, draft.ID).Scan(&orders)
	_ = db.QueryRow(`SELECT COUNT(*) FROM stock_consumptions`).Scan(&ledger)
	if orders != 0 || ledger != 0 {
		t.Fatalf("orders/ledger = %d/%d, want 0/0 after rollback", orders, ledger)
	}
	if _, err := db.Exec(`UPDATE branch_stock SET qty = 6 WHERE paper_id = ? AND branch_id = 1`, paper.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalise(ctx, draft.ID, 1); err != nil {
		t.Fatalf("Finalise after top-up: %v", err)
	}
	if got := stockQty(t, db, paper.ID, 1); got != 0 {
		t.Fatalf("stock = %d, want 0", got)
	}
}

func TestBOMValidationAndBranchScope(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	paper := seedBOMPaper(t, db, s, 100)
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatal(err)
	}
	product, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "منتج", Kind: store.POSProductUnit, Price: 100, BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	bad := []store.BOMLineInput{
		{ProductPublicID: product.PublicID, PaperPublicID: paper.PublicID, Basis: "bogus", Qty: 1},
		{ProductPublicID: product.PublicID, PaperPublicID: paper.PublicID, Basis: store.BOMBasisFixed, Qty: 0},
		{ProductPublicID: product.PublicID, PaperPublicID: paper.PublicID, Basis: store.BOMBasisFixed, Qty: -1},
		{ProductPublicID: product.PublicID, PaperPublicID: paper.PublicID, Basis: store.BOMBasisFixed, Qty: 1, WastePct: -1},
		{ProductPublicID: product.PublicID, PaperPublicID: paper.PublicID, Basis: store.BOMBasisFixed, Qty: 1, WastePct: 1001},
		{ProductPublicID: product.PublicID, PaperPublicID: "nope", Basis: store.BOMBasisFixed, Qty: 1},
		{ProductPublicID: "nope", PaperPublicID: paper.PublicID, Basis: store.BOMBasisFixed, Qty: 1},
	}
	for i, in := range bad {
		if _, err := s.CreateBOMLine(ctx, in, store.BranchScope{BranchID: 1}, 0); err == nil {
			t.Fatalf("bad[%d] accepted: %+v", i, in)
		}
	}
	// Branch-2 scope cannot attach a BOM to a branch-1 product.
	if _, err := s.CreateBOMLine(ctx, store.BOMLineInput{
		ProductPublicID: product.PublicID, PaperPublicID: paper.PublicID,
		Basis: store.BOMBasisFixed, Qty: 1,
	}, store.BranchScope{BranchID: 2}, 0); err == nil {
		t.Fatal("cross-branch BOM create accepted")
	}
	line, err := s.CreateBOMLine(ctx, store.BOMLineInput{
		ProductPublicID: product.PublicID, PaperPublicID: paper.PublicID,
		Basis: store.BOMBasisFixed, Qty: 1.5, WastePct: 5,
	}, store.BranchScope{BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if line.QtyX10000 != 15000 || line.BranchID != 1 {
		t.Fatalf("line = %+v, want qty_x10000 15000 branch 1", line)
	}
	// Duplicate (product, paper, basis) refused.
	if _, err := s.CreateBOMLine(ctx, store.BOMLineInput{
		ProductPublicID: product.PublicID, PaperPublicID: paper.PublicID,
		Basis: store.BOMBasisFixed, Qty: 2,
	}, store.BranchScope{BranchID: 1}, 0); err == nil {
		t.Fatal("duplicate BOM line accepted")
	}
	list, err := s.ListBOMLines(ctx, store.BranchScope{BranchID: 2})
	if err != nil || len(list) != 0 {
		t.Fatalf("branch2 list = %+v, %v", list, err)
	}
	if err := s.DeleteBOMLine(ctx, line.PublicID, store.BranchScope{BranchID: 2}, 0); err == nil {
		t.Fatal("cross-branch BOM delete accepted")
	}
	if err := s.DeleteBOMLine(ctx, line.PublicID, store.BranchScope{BranchID: 1}, 0); err != nil {
		t.Fatal(err)
	}
}

// A per-m2 BOM on a line with no dimensions cannot be computed: finalise
// blocks with a validation error instead of silently deducting zero.
func TestBOMMissingDimensionsBlocks(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	paper := seedBOMPaper(t, db, s, 100)
	product, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "وحدة", Kind: store.POSProductUnit, Price: 100, BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	mustBOM(t, s, product, store.POSProduct{}, paper.PublicID, store.BOMBasisPerM2, 1, 0)
	draft, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSizedLine(ctx, draft.ID, store.SizedLineInput{
		Qty: 2, Mode: store.SizedModeUnit,
		ProductSource: store.POSSourceProduct, ProductPublicID: product.PublicID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalise(ctx, draft.ID, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("Finalise err = %v, want validation (missing dimensions)", err)
	}
	if got := stockQty(t, db, paper.ID, 1); got != 100 {
		t.Fatalf("stock = %d, want 100 unchanged", got)
	}
}

// Fixed basis is per invoice LINE, not per job: the same product on
// two lines charges the fixed qty twice; line qty does not multiply it.
func TestBOMFixedBasisPerInvoiceLine(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	paper := seedBOMPaper(t, db, s, 100)
	product, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "كارت", Kind: store.POSProductUnit, Price: 1000, BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	mustBOM(t, s, product, store.POSProduct{}, paper.PublicID, store.BOMBasisFixed, 2, 0)
	if got := store.BOMBasisLabel(store.BOMBasisFixed); got != "ثابت لكل بند فاتورة" {
		t.Fatalf("fixed label = %q, want per-line label", got)
	}
	draft, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, qty := range []int{5, 1} {
		if err := s.AddSizedLine(ctx, draft.ID, store.SizedLineInput{
			Qty: qty, Mode: store.SizedModeUnit,
			ProductSource: store.POSSourceProduct, ProductPublicID: product.PublicID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Finalise(ctx, draft.ID, 1); err != nil {
		t.Fatalf("Finalise: %v", err)
	}
	if got := stockQty(t, db, paper.ID, 1); got != 96 {
		t.Fatalf("stock = %d, want 96 (fixed 2 x 2 lines, qty ignored)", got)
	}
}

// POS refunds deduct from job profitability at their ex-VAT share:
// gross 20000, VAT 14% -> paid 22800, revenue ex-VAT 20000. A half
// refund (11400 paid back) deducts 10000; profit = 20000-10000 = 10000
// (recorded cost 0, so the line is cost-known; an unknown-cost
// line would be excluded from profit entirely). Refunding the rest deducts the
// full revenue exactly, never more.
func TestJobProfitabilityDeductsPOSRefunds(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	draft, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddLine(ctx, draft.ID, store.LineInput{Label: "شغلانة", Qty: 1, UnitPrice: 20000, PricingJSON: `{"cost_piasters":0}`}); err != nil {
		t.Fatal(err)
	}
	inv, err := s.Finalise(ctx, draft.ID, 1)
	if err != nil {
		t.Fatalf("Finalise: %v", err)
	}
	var terminalID int64
	if err := db.QueryRow(`SELECT id FROM pos_terminals WHERE branch_id = 1 LIMIT 1`).Scan(&terminalID); err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec(`INSERT INTO pos_shifts (public_id, terminal_id, branch_id) VALUES ('shift-refund-test', ?, 1)`, terminalID)
	if err != nil {
		t.Fatal(err)
	}
	shiftID, _ := res.LastInsertId()
	res, err = db.Exec(`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, branch_id)
		VALUES ('sale-refund-test', ?, ?, 'cash', 'sale', 22800, 1)`, shiftID, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	saleID, _ := res.LastInsertId()
	if _, err := db.Exec(`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, refund_of_id, branch_id)
		VALUES ('refund-half-test', ?, ?, 'cash', 'refund', 11400, ?, 1)`, shiftID, inv.ID, saleID); err != nil {
		t.Fatal(err)
	}
	today := time.Now().Format("2006-01-02")
	jobs, totals, err := s.JobProfitability(ctx, store.BranchScope{BranchID: 1}, today, today)
	if err != nil {
		t.Fatalf("JobProfitability: %v", err)
	}
	if len(jobs) != 1 || jobs[0].Revenue != 20000 || jobs[0].Refunds != 10000 || jobs[0].Profit != 10000 {
		t.Fatalf("jobs = %+v, want revenue 20000 refunds 10000 profit 10000", jobs)
	}
	if totals.Refunds != 10000 || totals.Profit != 10000 {
		t.Fatalf("totals = %+v, want refunds/profit 10000", totals)
	}
	if _, err := db.Exec(`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, refund_of_id, branch_id)
		VALUES ('refund-rest-test', ?, ?, 'cash', 'refund', 11400, ?, 1)`, shiftID, inv.ID, saleID); err != nil {
		t.Fatal(err)
	}
	jobs, _, err = s.JobProfitability(ctx, store.BranchScope{BranchID: 1}, today, today)
	if err != nil {
		t.Fatal(err)
	}
	if jobs[0].Refunds != 20000 || jobs[0].Profit != 0 {
		t.Fatalf("full refund job = %+v, want refunds 20000 profit 0", jobs[0])
	}
}

// Recipe freeze: the BOM recipe is snapshotted at finalise. A BOM
// line added after finalise does NOT deduct when the job reaches
// ready, and editing a used line changes only future jobs.
func TestBOMRecipeFrozenAtFinalise(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	paper := seedBOMPaper(t, db, s, 100)
	product, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "كارت", Kind: store.POSProductUnit, Price: 1000, BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	mustBOM(t, s, product, store.POSProduct{}, paper.PublicID, store.BOMBasisFixed, 1, 0)
	draft, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSizedLine(ctx, draft.ID, store.SizedLineInput{
		Qty: 2, Mode: store.SizedModeUnit,
		ProductSource: store.POSSourceProduct, ProductPublicID: product.PublicID,
	}); err != nil {
		t.Fatal(err)
	}
	inv, err := s.Finalise(ctx, draft.ID, 1)
	if err != nil {
		t.Fatalf("Finalise: %v", err)
	}
	if got := stockQty(t, db, paper.ID, 1); got != 99 {
		t.Fatalf("stock after finalise = %d, want 99", got)
	}
	// Recipe changes after finalise: new line + edit of the used line.
	mustBOM(t, s, product, store.POSProduct{}, paper.PublicID, store.BOMBasisPerUnit, 5, 0)
	lines, err := s.ListBOMLines(ctx, store.BranchScope{BranchID: 1})
	if err != nil || len(lines) != 2 {
		t.Fatalf("lines = %+v, %v", lines, err)
	}
	var fixedLine store.BOMLine
	for _, l := range lines {
		if l.Basis == store.BOMBasisFixed {
			fixedLine = l
		}
	}
	if _, err := s.UpdateBOMLine(ctx, fixedLine.PublicID, store.BOMLineInput{
		PaperPublicID: paper.PublicID, Basis: store.BOMBasisFixed, Qty: 3, WastePct: 0,
	}, store.BranchScope{BranchID: 1}, 0); err != nil {
		t.Fatalf("UpdateBOMLine used line: %v", err)
	}
	var orderPub string
	if err := db.QueryRow(`SELECT public_id FROM orders WHERE invoice_id = ?`, inv.ID).Scan(&orderPub); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"تصميم", "طباعة", "تشطيب", "جاهز للتسليم", "تم التسليم"} {
		if err := s.SetStage(ctx, orderPub, stage, 1); err != nil {
			t.Fatalf("SetStage %s: %v", stage, err)
		}
	}
	if got := stockQty(t, db, paper.ID, 1); got != 99 {
		t.Fatalf("stock after ready = %d, want 99 (recipe frozen at finalise)", got)
	}
	// Next job uses the edited+added recipe: fixed 3 + per_unit 5x2=10.
	draft2, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSizedLine(ctx, draft2.ID, store.SizedLineInput{
		Qty: 2, Mode: store.SizedModeUnit,
		ProductSource: store.POSSourceProduct, ProductPublicID: product.PublicID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalise(ctx, draft2.ID, 1); err != nil {
		t.Fatalf("Finalise 2: %v", err)
	}
	if got := stockQty(t, db, paper.ID, 1); got != 86 {
		t.Fatalf("stock after second job = %d, want 86 (99-3-10)", got)
	}
}

// Disable/enable a used BOM line: disabled lines are excluded from
// future snapshots; past consumption is untouched; delete of a used
// line stays refused (disable is the way).
func TestBOMDisableUsedLine(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	paper := seedBOMPaper(t, db, s, 100)
	product, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "كارت", Kind: store.POSProductUnit, Price: 1000, BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	line, err := s.CreateBOMLine(ctx, store.BOMLineInput{
		ProductPublicID: product.PublicID, PaperPublicID: paper.PublicID,
		Basis: store.BOMBasisPerUnit, Qty: 1,
	}, store.BranchScope{BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	sell := func() {
		t.Helper()
		draft, err := s.CreateDraft(ctx, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddSizedLine(ctx, draft.ID, store.SizedLineInput{
			Qty: 4, Mode: store.SizedModeUnit,
			ProductSource: store.POSSourceProduct, ProductPublicID: product.PublicID,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Finalise(ctx, draft.ID, 1); err != nil {
			t.Fatalf("Finalise: %v", err)
		}
	}
	sell()
	if got := stockQty(t, db, paper.ID, 1); got != 96 {
		t.Fatalf("stock = %d, want 96", got)
	}
	if err := s.DeleteBOMLine(ctx, line.PublicID, store.BranchScope{BranchID: 1}, 0); err == nil {
		t.Fatal("delete of used BOM line accepted, want refused")
	}
	if err := s.SetBOMLineActive(ctx, line.PublicID, false, store.BranchScope{BranchID: 2}, 0); err == nil {
		t.Fatal("cross-branch disable accepted")
	}
	if err := s.SetBOMLineActive(ctx, line.PublicID, false, store.BranchScope{BranchID: 1}, 0); err != nil {
		t.Fatalf("disable: %v", err)
	}
	list, err := s.ListBOMLines(ctx, store.BranchScope{BranchID: 1})
	if err != nil || len(list) != 1 || list[0].Active {
		t.Fatalf("list after disable = %+v, %v; want one inactive", list, err)
	}
	sell()
	if got := stockQty(t, db, paper.ID, 1); got != 96 {
		t.Fatalf("stock after disabled sale = %d, want 96", got)
	}
	if err := s.SetBOMLineActive(ctx, line.PublicID, true, store.BranchScope{BranchID: 1}, 0); err != nil {
		t.Fatalf("enable: %v", err)
	}
	sell()
	if got := stockQty(t, db, paper.ID, 1); got != 92 {
		t.Fatalf("stock after re-enabled sale = %d, want 92", got)
	}
	// Edit validation: bad qty refused, line unchanged.
	if _, err := s.UpdateBOMLine(ctx, line.PublicID, store.BOMLineInput{
		PaperPublicID: paper.PublicID, Basis: store.BOMBasisPerUnit, Qty: 0,
	}, store.BranchScope{BranchID: 1}, 0); err == nil {
		t.Fatal("edit with qty 0 accepted")
	}
}
