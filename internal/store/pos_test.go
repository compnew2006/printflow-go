// Scenario tests for the POS cashier (EgyPrint item 1): terminals,
// shifts with opening float + close reconciliation, product grid over
// the existing catalog + POS products, area (dimension) lines, custom
// lines, payment methods with an optional fee %, and refunds from
// shift orders. A POS sale is a normal finalised invoice + payment
// (reused, never a parallel invoice system); money is int64 piasters.
package store_test

import (
	"context"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// TestPOSSaleShiftCloseRefundScenario is the end-to-end scenario:
// open shift with float -> sell unit + area + custom lines paid by a
// fee-bearing card method -> cash sale -> partial refund -> close with
// expected vs actual per kind and the cash variance.
func TestPOSSaleShiftCloseRefundScenario(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}

	// Seeded defaults: one terminal + cash/card/transfer methods.
	terminals, err := s.ListPOSTerminals(ctx, sc)
	if err != nil || len(terminals) != 1 {
		t.Fatalf("seeded terminals = %+v err %v, want 1", terminals, err)
	}
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
	}
	methods, err := s.ListPOSPaymentMethods(ctx, sc)
	if err != nil || len(methods) != 3 {
		t.Fatalf("seeded methods = %+v err %v, want 3", methods, err)
	}
	var cashMethod store.POSPaymentMethod
	for _, m := range methods {
		if m.Kind == store.POSMethodCash {
			cashMethod = m
		}
	}
	if cashMethod.PublicID == "" {
		t.Fatal("no seeded cash method")
	}

	// Card method with a 2.5% fee landing in a treasury wallet.
	wallet, err := s.AddWallet(ctx, store.Wallet{Name: "بنك", Kind: "bank", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	card, err := s.CreatePOSPaymentMethod(ctx, store.POSPaymentMethod{
		Name: "كارت برسوم", Kind: store.POSMethodCard, FeeBps: 250,
		WalletID: wallet.ID, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}

	// Products: one unit, one area (price per m²), plus a catalog
	// finishing service that must appear in the same grid/search.
	unit, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "تصوير ورقة", Kind: store.POSProductUnit, Price: 1000, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	area, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "بانر", Kind: store.POSProductArea, Price: 5000, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	grid, err := s.ListPOSProducts(ctx, sc, "بانر")
	if err != nil || len(grid) != 1 || grid[0].PublicID != area.PublicID {
		t.Fatalf("search بانر = %+v err %v, want just the banner", grid, err)
	}
	grid, err = s.ListPOSProducts(ctx, sc, "قص")
	if err != nil || len(grid) != 1 || grid[0].Source != store.POSSourceFinishing {
		t.Fatalf("search قص = %+v err %v, want the catalog finishing service", grid, err)
	}

	// Open the shift with a 100.00 EGP float; a second open shift on
	// the same terminal is refused.
	shift, err := s.OpenPOSShift(ctx, terminals[0].PublicID, sc, 10000, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenPOSShift(ctx, terminals[0].PublicID, sc, 0, 1); err == nil {
		t.Fatal("second open shift on same terminal accepted")
	}
	// Another branch's scope cannot see the shift.
	if _, err := s.POSShiftByPublicID(ctx, shift.PublicID, store.BranchScope{BranchID: 2}); err == nil {
		t.Fatal("branch-2 scope saw branch-1 shift")
	}

	// Cart: 2 x unit (2000) + banner 2m x 1m @5000/m² (10000) +
	// custom line 500 = gross 12500, VAT 1750, grand 14250.
	for _, in := range []store.POSLineInput{
		{Source: store.POSSourceProduct, ProductPublicID: unit.PublicID, Qty: 2},
		{Source: store.POSSourceProduct, ProductPublicID: area.PublicID, Qty: 1, WidthM: 2, HeightM: 1},
		{CustomLabel: "شغل خاص", CustomUnitPrice: 500, Qty: 1},
	} {
		if err := s.POSAddLine(ctx, shift.PublicID, sc, in, 1); err != nil {
			t.Fatalf("add line %+v: %v", in, err)
		}
	}
	lines, totals, err := s.POSCart(ctx, shift.PublicID, sc)
	if err != nil || len(lines) != 3 || totals.Gross != 12500 || totals.Grand != 14250 {
		t.Fatalf("cart = %d lines totals %+v err %v, want 3 lines gross 12500 grand 14250", len(lines), totals, err)
	}

	// Checkout by card: fee = 2.5% of 14250 = 356 (half-up), added as
	// an invoice line, so gross 12856, VAT 1800, grand 14656 — the
	// payment, the wallet movement and the shift total all carry it.
	sale, change, err := s.POSCheckout(ctx, shift.PublicID, sc, card.PublicID, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if sale.Amount != 14656 || sale.FeeAmount != 356 || change != 0 || sale.InvoiceNumber == "" {
		t.Fatalf("card sale = %+v change %d, want amount 14656 fee 356 numbered", sale, change)
	}
	paid, balance, err := s.InvoiceBalance(ctx, sale.InvoiceID)
	if err != nil || paid != 14656 || balance != 0 {
		t.Fatalf("invoice balance = paid %d bal %d err %v, want 14656/0", paid, balance, err)
	}
	if bal, err := s.WalletBalance(ctx, wallet.ID); err != nil || bal != 14656 {
		t.Fatalf("wallet balance = %d err %v, want 14656", bal, err)
	}

	// Cash sale 1000 + VAT 140 = 1140, tendered 2000 -> change 860.
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		CustomLabel: "كاش", CustomUnitPrice: 1000, Qty: 1,
	}, 1); err != nil {
		t.Fatal(err)
	}
	cashSale, change, err := s.POSCheckout(ctx, shift.PublicID, sc, cashMethod.PublicID, 2000, 1)
	if err != nil || cashSale.Amount != 1140 || change != 860 {
		t.Fatalf("cash sale = %+v change %d err %v, want 1140/860", cashSale, change, err)
	}

	// Partial refund of 140 from the cash sale; over-refund refused.
	refund, err := s.POSRefund(ctx, shift.PublicID, cashSale.PublicID, sc, 140, 1)
	if err != nil || refund.Amount != 140 || refund.Kind != store.POSSaleRefund {
		t.Fatalf("refund = %+v err %v, want 140 refund", refund, err)
	}
	if _, err := s.POSRefund(ctx, shift.PublicID, cashSale.PublicID, sc, 1001, 1); err == nil {
		t.Fatal("refund beyond the sale remainder accepted")
	}

	// Live expected: cash = float 10000 + 1140 - 140 = 11000,
	// card = 14656, transfer = 0.
	live, err := s.POSShiftTotals(ctx, shift.PublicID, sc)
	if err != nil || live.ExpectedCash != 11000 || live.ExpectedCard != 14656 || live.ExpectedTransfer != 0 {
		t.Fatalf("live totals = %+v err %v, want cash 11000 card 14656 transfer 0", live, err)
	}

	// Close counting 10900 cash: variance -100; card exact.
	closed, err := s.ClosePOSShift(ctx, shift.PublicID, sc, 10900, 14656, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if closed.Status != store.POSShiftClosed || closed.ExpectedCash != 11000 ||
		closed.ActualCash != 10900 || closed.VarianceCash() != -100 || closed.VarianceCard() != 0 {
		t.Fatalf("closed shift = %+v, want expected 11000 actual 10900 variance -100", closed)
	}
	// A closed shift sells nothing and cannot close twice.
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		CustomLabel: "بعد القفل", CustomUnitPrice: 100, Qty: 1,
	}, 1); err == nil {
		t.Fatal("line added to closed shift")
	}
	if _, err := s.ClosePOSShift(ctx, shift.PublicID, sc, 0, 0, 0, 1); err == nil {
		t.Fatal("shift closed twice")
	}
}

// TestPOSInvoiceMonthLimitApplies: the POS cart is a draft invoice,
// so the tenant invoices/month limit refuses a new cart exactly like
// the work-order flow.
func TestPOSInvoiceMonthLimitApplies(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 1, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}
	terminals, err := s.ListPOSTerminals(ctx, sc)
	if err != nil || len(terminals) != 1 {
		t.Fatalf("terminals = %+v err %v", terminals, err)
	}
	shift, err := s.OpenPOSShift(ctx, terminals[0].PublicID, sc, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	line := store.POSLineInput{CustomLabel: "بند", CustomUnitPrice: 100, Qty: 1}
	if err := s.POSAddLine(ctx, shift.PublicID, sc, line, 1); err != nil {
		t.Fatal(err)
	}
	methods, err := s.ListPOSPaymentMethods(ctx, sc)
	if err != nil || len(methods) == 0 {
		t.Fatalf("methods = %+v err %v", methods, err)
	}
	if _, _, err := s.POSCheckout(ctx, shift.PublicID, sc, methods[0].PublicID, 0, 1); err != nil {
		t.Fatal(err)
	}
	// The month's one invoice is used: the next cart is refused with
	// the limit error, not a silent second invoice.
	err = s.POSAddLine(ctx, shift.PublicID, sc, line, 1)
	if err == nil || !limits.IsLimitError(err) {
		t.Fatalf("second cart err = %v, want invoices/month limit error", err)
	}
	if !strings.Contains(err.Error(), "الفواتير") {
		t.Fatalf("limit error %q does not name invoices", err)
	}
}

// TestPOSValidationRefusals: bad method/product/shift inputs store
// nothing.
func TestPOSValidationRefusals(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}
	if _, err := s.CreatePOSPaymentMethod(ctx, store.POSPaymentMethod{
		Name: "شيك", Kind: "cheque", BranchID: 1,
	}, 1); err == nil {
		t.Fatal("unknown method kind accepted")
	}
	if _, err := s.CreatePOSPaymentMethod(ctx, store.POSPaymentMethod{
		Name: "رسوم كبيرة", Kind: store.POSMethodCard, FeeBps: 10001, BranchID: 1,
	}, 1); err == nil {
		t.Fatal("fee over 100% accepted")
	}
	if _, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "سالب", Kind: store.POSProductUnit, Price: -1, BranchID: 1,
	}, 1); err == nil {
		t.Fatal("negative product price accepted")
	}
	terminals, _ := s.ListPOSTerminals(ctx, sc)
	shift, err := s.OpenPOSShift(ctx, terminals[0].PublicID, sc, -5, 1)
	if err == nil {
		t.Fatalf("negative float accepted: %+v", shift)
	}
	shift, err = s.OpenPOSShift(ctx, terminals[0].PublicID, sc, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Area line without dimensions, and checkout of an empty cart.
	area, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "ستيكر", Kind: store.POSProductArea, Price: 1000, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		Source: store.POSSourceProduct, ProductPublicID: area.PublicID, Qty: 1,
	}, 1); err == nil {
		t.Fatal("area line without dimensions accepted")
	}
	methods, _ := s.ListPOSPaymentMethods(ctx, sc)
	if _, _, err := s.POSCheckout(ctx, shift.PublicID, sc, methods[0].PublicID, 0, 1); err == nil {
		t.Fatal("empty-cart checkout accepted")
	}
	// Closing with items still in the cart is refused.
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		CustomLabel: "لسه في السلة", CustomUnitPrice: 100, Qty: 1,
	}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClosePOSShift(ctx, shift.PublicID, sc, 0, 0, 0, 1); err == nil {
		t.Fatal("shift closed with a non-empty cart")
	}
	if err := s.POSClearCart(ctx, shift.PublicID, sc, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClosePOSShift(ctx, shift.PublicID, sc, 0, 0, 0, 1); err != nil {
		t.Fatalf("close after clear: %v", err)
	}
}
