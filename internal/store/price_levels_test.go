package store_test

import (
	"context"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

func levelsStore(t *testing.T) (*store.Store, context.Context) {
	t.Helper()
	return store.NewStore(openTenantDB(t), limits.Limits{
		MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500,
	}), context.Background()
}

// Customer price level defaults to retail, stores trade/wholesale,
// rejects unknown levels.
func TestCustomerPriceLevel(t *testing.T) {
	s, ctx := levelsStore(t)
	c, err := s.AddCustomer(ctx, store.Customer{Name: "تاجر"})
	if err != nil {
		t.Fatal(err)
	}
	if c.PriceLevel != store.PriceLevelRetail {
		t.Fatalf("default level = %q, want retail", c.PriceLevel)
	}
	c2, err := s.AddCustomer(ctx, store.Customer{Name: "جملة", PriceLevel: store.PriceLevelWholesale})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.CustomerByPublicID(ctx, c2.PublicID)
	if err != nil || got.PriceLevel != store.PriceLevelWholesale {
		t.Fatalf("stored level = %q, %v; want wholesale", got.PriceLevel, err)
	}
	if _, err := s.AddCustomer(ctx, store.Customer{Name: "غلط", PriceLevel: "vip"}); err == nil {
		t.Fatal("unknown price level accepted")
	}
	if err := s.SetCustomerPriceLevel(ctx, c.PublicID, store.PriceLevelTrade, 1, 1); err != nil {
		t.Fatal(err)
	}
	got, _ = s.CustomerByPublicID(ctx, c.PublicID)
	if got.PriceLevel != store.PriceLevelTrade {
		t.Fatalf("after set level = %q, want trade", got.PriceLevel)
	}
	if err := s.SetCustomerPriceLevel(ctx, c.PublicID, "vip", 1, 1); err == nil {
		t.Fatal("unknown level set accepted")
	}
}

// Catalog product carries per-level prices; resolving falls back to
// retail when a level price is unset.
func TestResolveLevelPriceFallback(t *testing.T) {
	trade := money.Piaster(4000)
	if got := store.ResolveLevelPrice(5000, &trade, nil, store.PriceLevelTrade); got != 4000 {
		t.Fatalf("trade = %d, want 4000", got)
	}
	if got := store.ResolveLevelPrice(5000, &trade, nil, store.PriceLevelWholesale); got != 5000 {
		t.Fatalf("wholesale unset = %d, want retail 5000", got)
	}
	if got := store.ResolveLevelPrice(5000, &trade, nil, store.PriceLevelRetail); got != 5000 {
		t.Fatalf("retail = %d, want 5000", got)
	}
}

// Quotation with sized lines: total computed server-side from lines.
// Exact example: qty 3, 100x50 cm, unit (per m²) 80 EGP -> 120 EGP.
func TestQuotationSizedLinesTotal(t *testing.T) {
	s, ctx := levelsStore(t)
	q, err := s.AddQuotationWithLines(ctx, store.Quotation{
		CustomerName: "عميل عرض", ValidUntil: "2027-01-01", BranchID: 1, CreatedBy: 1,
		Total: 999999, // caller total must be ignored when lines present
	}, []store.SizedLineInput{{
		Label: "بانر", Qty: 3, Mode: store.SizedModeArea,
		LengthCm: 100, WidthCm: 50, UnitPrice: 8000,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if q.Total != 12000 {
		t.Fatalf("quote total = %d, want 12000", q.Total)
	}
	lines, err := s.ListQuotationLines(ctx, q.ID)
	if err != nil || len(lines) != 1 || lines[0].LineTotal != 12000 {
		t.Fatalf("lines = %+v, %v", lines, err)
	}
	if !strings.Contains(lines[0].PricingJSON, `"mode":"area"`) {
		t.Fatalf("pricing_json missing mode: %s", lines[0].PricingJSON)
	}
}

// Product-priced quotation line: price comes from catalog at the
// customer's level, never from the caller.
func TestQuotationLineUsesCustomerLevelProductPrice(t *testing.T) {
	s, ctx := levelsStore(t)
	trade := money.Piaster(4000)
	prod, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "فينيل", Kind: store.POSProductArea, Price: 5000,
		PriceTrade: &trade, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	cust, err := s.AddCustomer(ctx, store.Customer{Name: "تاجر", PriceLevel: store.PriceLevelTrade})
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.AddQuotationWithLines(ctx, store.Quotation{
		CustomerID: cust.ID, ValidUntil: "2027-01-01", BranchID: 1, CreatedBy: 1,
	}, []store.SizedLineInput{{
		Label: "فينيل", Qty: 2, Mode: store.SizedModeArea,
		LengthCm: 200, WidthCm: 100, UnitPrice: 1, // tampered, must be ignored
		ProductSource: store.POSSourceProduct, ProductPublicID: prod.PublicID,
	}})
	if err != nil {
		t.Fatal(err)
	}
	// 2 qty x 2m² x trade 40 EGP = 160 EGP.
	if q.Total != 16000 {
		t.Fatalf("quote total = %d, want 16000 (trade price)", q.Total)
	}
}

// Invoice draft sized line + TotalsFor VAT: qty2 200x100 @50 = 200
// gross, VAT 14% = 28, grand 228.
func TestInvoiceSizedLineTotalsVAT(t *testing.T) {
	s, ctx := levelsStore(t)
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddSizedLine(ctx, inv.ID, store.SizedLineInput{
		Label: "بانر", Qty: 2, Mode: store.SizedModeArea,
		LengthCm: 200, WidthCm: 100, UnitPrice: 5000,
	}); err != nil {
		t.Fatal(err)
	}
	totals, err := s.InvoiceTotalsDetailed(ctx, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if totals.Gross != 20000 || totals.VAT != 2800 || totals.Grand != 22800 {
		t.Fatalf("totals = %+v, want gross 20000 vat 2800 grand 22800", totals)
	}
}

// Linear line on invoice + min billable area.
func TestInvoiceLinearAndMinArea(t *testing.T) {
	s, ctx := levelsStore(t)
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	// 3 x 2.5 linear-m x 40 = 300 EGP.
	if err := s.AddSizedLine(ctx, inv.ID, store.SizedLineInput{
		Label: "رول", Qty: 3, Mode: store.SizedModeLinear,
		LengthCm: 250, UnitPrice: 4000,
	}); err != nil {
		t.Fatal(err)
	}
	// 0.25 m² billed at min 1 m² x 50 = 50 EGP.
	if err := s.AddSizedLine(ctx, inv.ID, store.SizedLineInput{
		Label: "صغير", Qty: 1, Mode: store.SizedModeArea,
		LengthCm: 50, WidthCm: 50, UnitPrice: 5000, MinAreaM2: 1,
	}); err != nil {
		t.Fatal(err)
	}
	totals, _ := s.InvoiceTotalsDetailed(ctx, inv.ID)
	if totals.Gross != 35000 {
		t.Fatalf("gross = %d, want 35000", totals.Gross)
	}
	// Bad inputs refused, nothing added.
	for _, in := range []store.SizedLineInput{
		{Label: "x", Qty: 0, Mode: store.SizedModeArea, LengthCm: 100, WidthCm: 100, UnitPrice: 100},
		{Label: "x", Qty: 1, Mode: "volume", LengthCm: 100, WidthCm: 100, UnitPrice: 100},
		{Label: "x", Qty: 1, Mode: store.SizedModeArea, LengthCm: 0, WidthCm: 100, UnitPrice: 100},
		{Label: "", Qty: 1, Mode: store.SizedModeLinear, LengthCm: 100, UnitPrice: 100},
	} {
		if err := s.AddSizedLine(ctx, inv.ID, in); err == nil {
			t.Fatalf("bad line accepted: %+v", in)
		}
	}
	totals, _ = s.InvoiceTotalsDetailed(ctx, inv.ID)
	if totals.Gross != 35000 {
		t.Fatalf("gross after rejects = %d, want 35000", totals.Gross)
	}
}

// POS grid: level price applied server-side; linear product kind.
func TestPOSLevelAndLinearProduct(t *testing.T) {
	s, ctx := levelsStore(t)
	wholesale := money.Piaster(3000)
	prod, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "رول DTF", Kind: store.POSProductLinear, Price: 4000,
		PriceWholesale: &wholesale, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
	}
	terminals, err := s.ListPOSTerminals(ctx, store.BranchScope{BranchID: 1})
	if err != nil || len(terminals) == 0 {
		t.Fatalf("terminals %v %v", terminals, err)
	}
	shift, err := s.OpenPOSShift(ctx, terminals[0].PublicID, store.BranchScope{BranchID: 1}, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	// 2 qty x 2 linear-m x wholesale 30 = 120 EGP.
	err = s.POSAddLine(ctx, shift.PublicID, store.BranchScope{BranchID: 1}, store.POSLineInput{
		Source: store.POSSourceProduct, ProductPublicID: prod.PublicID,
		Qty: 2, WidthM: 2, PriceLevel: store.PriceLevelWholesale,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, totals, err := s.POSCart(ctx, shift.PublicID, store.BranchScope{BranchID: 1})
	if err != nil || totals.Gross != 12000 {
		t.Fatalf("cart gross = %d, %v; want 12000", totals.Gross, err)
	}
}

// Product minimum area is a floor: a smaller posted min-area cannot
// undercut it, a larger posted min-area still applies (max of both).
func TestSizedLineProductMinAreaFloor(t *testing.T) {
	s, ctx := levelsStore(t)
	prod, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "بانر بحد أدنى", Kind: store.POSProductArea, Price: 5000,
		MinAreaM2: 2, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		postedMin float64
		wantGross money.Piaster
	}{
		{0.5, 10000}, // posted 0.5 < product 2 -> billed 2 m² x 50
		{0, 10000},   // no posted min -> product 2
		{3, 15000},   // posted 3 > product 2 -> billed 3 m² x 50
	} {
		inv, err := s.CreateDraft(ctx, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddSizedLine(ctx, inv.ID, store.SizedLineInput{
			Label: "صغير", Qty: 1, Mode: store.SizedModeArea,
			LengthCm: 50, WidthCm: 50, MinAreaM2: tc.postedMin,
			ProductSource: store.POSSourceProduct, ProductPublicID: prod.PublicID,
		}); err != nil {
			t.Fatal(err)
		}
		totals, err := s.InvoiceTotalsDetailed(ctx, inv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if totals.Gross != tc.wantGross {
			t.Fatalf("posted min %g: gross = %d, want %d", tc.postedMin, totals.Gross, tc.wantGross)
		}
	}
}
