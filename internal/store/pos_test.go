// Scenario tests for the POS cashier (EgyPrint item 1): terminals,
// shifts with opening float + close reconciliation, product grid over
// the existing catalog + POS products, area (dimension) lines, custom
// lines, payment methods with an optional fee %, and refunds from
// shift orders. A POS sale is a normal finalised invoice + payment
// (reused, never a parallel invoice system); money is int64 piasters.
package store_test

import (
	"context"
	"errors"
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

	// Checkout by card: the surcharge is 2.5% of the VAT-inclusive
	// 14250 = 356 (half-up), stored exactly on the invoice: gross
	// 12500, VAT 1750, fee 356, grand 14606 — the payment, wallet
	// movement and shift total all carry it, and fee_amount is the
	// actual 356 surcharge.
	sale, change, err := s.POSCheckout(ctx, shift.PublicID, sc, card.PublicID, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if sale.Amount != 14606 || sale.FeeAmount != 356 || change != 0 || sale.InvoiceNumber == "" {
		t.Fatalf("card sale = %+v change %d, want amount 14606 fee 356 numbered", sale, change)
	}
	paid, balance, err := s.InvoiceBalance(ctx, sale.InvoiceID)
	if err != nil || paid != 14606 || balance != 0 {
		t.Fatalf("invoice balance = paid %d bal %d err %v, want 14606/0", paid, balance, err)
	}
	if bal, err := s.WalletBalance(ctx, wallet.ID); err != nil || bal != 14606 {
		t.Fatalf("wallet balance = %d err %v, want 14606", bal, err)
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
	// card = 14606, transfer = 0.
	live, err := s.POSShiftTotals(ctx, shift.PublicID, sc)
	if err != nil || live.ExpectedCash != 11000 || live.ExpectedCard != 14606 || live.ExpectedTransfer != 0 {
		t.Fatalf("live totals = %+v err %v, want cash 11000 card 14606 transfer 0", live, err)
	}

	// Close counting 10900 cash: variance -100; card exact.
	closed, err := s.ClosePOSShift(ctx, shift.PublicID, sc, 10900, 14606, 0, 1)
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
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
	}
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

// posReviewSetup opens a branch-1 shift and returns it with the
// seeded cash method, for the PR #120 review regression tests.
func posReviewSetup(t *testing.T) (*store.Store, store.BranchScope, store.POSShift, store.POSPaymentMethod) {
	t.Helper()
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}
	// Checkout refuses unlinked methods: link the seeded cash
	// method's wallet the way first POS use does.
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
	}
	terminals, err := s.ListPOSTerminals(ctx, sc)
	if err != nil || len(terminals) != 1 {
		t.Fatalf("terminals = %+v err %v", terminals, err)
	}
	shift, err := s.OpenPOSShift(ctx, terminals[0].PublicID, sc, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	methods, err := s.ListPOSPaymentMethods(ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range methods {
		if m.Kind == store.POSMethodCash {
			return s, sc, shift, m
		}
	}
	t.Fatal("no seeded cash method")
	return nil, sc, shift, store.POSPaymentMethod{}
}

// posFinaliseCartExternally adds one priced line, then finalises the
// cart invoice through the normal invoice flow (outside POS), the
// way a manager closing the draft from the invoice page would. It
// returns the finalised invoice id.
func posFinaliseCartExternally(t *testing.T, s *store.Store, sc store.BranchScope, shift store.POSShift) int64 {
	t.Helper()
	ctx := context.Background()
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		CustomLabel: "بند اتقفل بره", CustomUnitPrice: 1000, Qty: 1,
	}, 1); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.POSShiftByPublicID(ctx, shift.PublicID, sc)
	if err != nil || fresh.DraftInvoiceID == 0 {
		t.Fatalf("shift after add = %+v err %v, want linked cart", fresh, err)
	}
	if _, err := s.Finalise(ctx, fresh.DraftInvoiceID, 1); err != nil {
		t.Fatal(err)
	}
	return fresh.DraftInvoiceID
}

func posAssertFinalisedCartIntact(t *testing.T, s *store.Store, sc store.BranchScope, shift store.POSShift, invoiceID int64) {
	t.Helper()
	ctx := context.Background()
	totals, err := s.InvoiceTotalsDetailed(ctx, invoiceID)
	if err != nil || totals.Gross != 1000 || totals.Grand != 1140 {
		t.Fatalf("finalised invoice totals = %+v err %v, want gross 1000 grand 1140 (line intact)", totals, err)
	}
	fresh, err := s.POSShiftByPublicID(ctx, shift.PublicID, sc)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.DraftInvoiceID != 0 {
		t.Fatalf("shift still links finalised cart %d, want unlinked", fresh.DraftInvoiceID)
	}
	if fresh.Status != store.POSShiftOpen {
		t.Fatalf("shift status = %q, want still open", fresh.Status)
	}
}

// TestPOSExternallyFinalisedCartSurvivesClearCheckoutCloseAdd is the
// CRITICAL regression: a cart finalised outside POS must never lose
// its lines to clear/checkout/close/add-line; each path unlinks it
// and refuses with a validation message instead.
func TestPOSExternallyFinalisedCartSurvivesClearCheckoutCloseAdd(t *testing.T) {
	ctx := context.Background()

	t.Run("clear", func(t *testing.T) {
		s, sc, shift, _ := posReviewSetup(t)
		invID := posFinaliseCartExternally(t, s, sc, shift)
		err := s.POSClearCart(ctx, shift.PublicID, sc, 1)
		if !errors.Is(err, store.ErrValidation) {
			t.Fatalf("clear finalised cart err = %v, want validation refusal", err)
		}
		posAssertFinalisedCartIntact(t, s, sc, shift, invID)
		// The shift sells again on a fresh cart.
		if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
			CustomLabel: "جديد", CustomUnitPrice: 100, Qty: 1,
		}, 1); err != nil {
			t.Fatalf("add after unlink: %v", err)
		}
		if err := s.POSClearCart(ctx, shift.PublicID, sc, 1); err != nil {
			t.Fatalf("clear fresh draft cart: %v", err)
		}
	})

	t.Run("checkout", func(t *testing.T) {
		s, sc, shift, cash := posReviewSetup(t)
		invID := posFinaliseCartExternally(t, s, sc, shift)
		_, _, err := s.POSCheckout(ctx, shift.PublicID, sc, cash.PublicID, 0, 1)
		if !errors.Is(err, store.ErrValidation) {
			t.Fatalf("checkout finalised cart err = %v, want validation refusal", err)
		}
		posAssertFinalisedCartIntact(t, s, sc, shift, invID)
		sales, err := s.ListPOSSales(ctx, shift.PublicID, sc)
		if err != nil || len(sales) != 0 {
			t.Fatalf("sales = %+v err %v, want none recorded", sales, err)
		}
	})

	t.Run("close", func(t *testing.T) {
		s, sc, shift, _ := posReviewSetup(t)
		invID := posFinaliseCartExternally(t, s, sc, shift)
		_, err := s.ClosePOSShift(ctx, shift.PublicID, sc, 0, 0, 0, 1)
		if !errors.Is(err, store.ErrValidation) {
			t.Fatalf("close with finalised cart err = %v, want validation refusal", err)
		}
		posAssertFinalisedCartIntact(t, s, sc, shift, invID)
		if _, err := s.ClosePOSShift(ctx, shift.PublicID, sc, 0, 0, 0, 1); err != nil {
			t.Fatalf("close after unlink: %v", err)
		}
	})

	t.Run("add line", func(t *testing.T) {
		s, sc, shift, _ := posReviewSetup(t)
		invID := posFinaliseCartExternally(t, s, sc, shift)
		err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
			CustomLabel: "زيادة", CustomUnitPrice: 100, Qty: 1,
		}, 1)
		if !errors.Is(err, store.ErrValidation) {
			t.Fatalf("add to finalised cart err = %v, want clean validation refusal", err)
		}
		posAssertFinalisedCartIntact(t, s, sc, shift, invID)
	})
}

// TestPOSZeroTotalCheckoutRefusedCleanly: a cart whose grand total
// is zero (free line, or 100% discount) is a validation refusal that
// stores nothing — never a 500 from the payments amount CHECK.
func TestPOSZeroTotalCheckoutRefusedCleanly(t *testing.T) {
	ctx := context.Background()

	t.Run("free line", func(t *testing.T) {
		s, sc, shift, cash := posReviewSetup(t)
		if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
			CustomLabel: "هدية", CustomUnitPrice: 0, Qty: 1,
		}, 1); err != nil {
			t.Fatal(err)
		}
		_, _, err := s.POSCheckout(ctx, shift.PublicID, sc, cash.PublicID, 0, 1)
		if !errors.Is(err, store.ErrValidation) {
			t.Fatalf("zero-total checkout err = %v, want validation refusal", err)
		}
		sales, err := s.ListPOSSales(ctx, shift.PublicID, sc)
		if err != nil || len(sales) != 0 {
			t.Fatalf("sales = %+v err %v, want none", sales, err)
		}
		// Cart survives the refusal; adding a priced line sells.
		if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
			CustomLabel: "مدفوع", CustomUnitPrice: 1000, Qty: 1,
		}, 1); err != nil {
			t.Fatal(err)
		}
		sale, _, err := s.POSCheckout(ctx, shift.PublicID, sc, cash.PublicID, 0, 1)
		if err != nil || sale.Amount != 1140 {
			t.Fatalf("checkout after refusal = %+v err %v, want 1140", sale, err)
		}
	})

	t.Run("full discount", func(t *testing.T) {
		s, sc, shift, cash := posReviewSetup(t)
		if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
			CustomLabel: "بند", CustomUnitPrice: 1000, Qty: 1,
		}, 1); err != nil {
			t.Fatal(err)
		}
		fresh, err := s.POSShiftByPublicID(ctx, shift.PublicID, sc)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetInvoiceDiscount(ctx, fresh.DraftInvoiceID, 100, 1); err != nil {
			t.Fatal(err)
		}
		_, _, err = s.POSCheckout(ctx, shift.PublicID, sc, cash.PublicID, 0, 1)
		if !errors.Is(err, store.ErrValidation) {
			t.Fatalf("100%%-discount checkout err = %v, want validation refusal", err)
		}
	})
}

// TestPOSFeeSemanticsWithDiscount pins the fee contract: the
// surcharge the customer pays on top of the VAT-inclusive sale total
// is the method's % of that total, rounded half-up exactly and
// stored on the invoice, and fee_amount is that actual surcharge —
// the fee is not itself taxed a second time on top.
func TestPOSFeeSemanticsWithDiscount(t *testing.T) {
	ctx := context.Background()
	s, sc, shift, _ := posReviewSetup(t)
	wallet, err := s.AddWallet(ctx, store.Wallet{Name: "بنك", Kind: "bank", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	card, err := s.CreatePOSPaymentMethod(ctx, store.POSPaymentMethod{
		Name: "كارت برسوم", Kind: store.POSMethodCard, FeeBps: 250, BranchID: 1, WalletID: wallet.ID,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Gross 10000, 10% discount -> net 9000, VAT 1260, grand 10260.
	// Surcharge = 2.5% of 10260 = 257 (half-up), stored exactly.
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		CustomLabel: "بند", CustomUnitPrice: 10000, Qty: 1,
	}, 1); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.POSShiftByPublicID(ctx, shift.PublicID, sc)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetInvoiceDiscount(ctx, fresh.DraftInvoiceID, 10, 1); err != nil {
		t.Fatal(err)
	}
	sale, _, err := s.POSCheckout(ctx, shift.PublicID, sc, card.PublicID, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if sale.Amount != 10517 || sale.FeeAmount != 257 {
		t.Fatalf("fee sale = amount %d fee %d, want 10517/257 (10260 + 2.5%% surcharge)", sale.Amount, sale.FeeAmount)
	}
	paid, balance, err := s.InvoiceBalance(ctx, sale.InvoiceID)
	if err != nil || paid != 10517 || balance != 0 {
		t.Fatalf("invoice paid/balance = %d/%d err %v, want 10517/0", paid, balance, err)
	}
}

// TestPOSFeeRoundingHalfUpExact pins the Instinct PR #120 defect:
// a VAT-inclusive total of 115 piasters at a 2.5% method fee owes a
// fee of exactly 3 piasters (115 x 2.5% = 2.875, half-up) and a
// grand total of 118 — not the 2/117 the old grossed-up fee line
// landed on (an integer line through 14% VAT jumps the surcharge
// 2 -> 4, so 3 was unreachable and the tie rounded the customer
// down). The invoice totals and balance must carry the same 118.
func TestPOSFeeRoundingHalfUpExact(t *testing.T) {
	ctx := context.Background()
	s, sc, shift, _ := posReviewSetup(t)
	wallet, err := s.AddWallet(ctx, store.Wallet{Name: "بنك", Kind: "bank", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	card, err := s.CreatePOSPaymentMethod(ctx, store.POSPaymentMethod{
		Name: "كارت برسوم", Kind: store.POSMethodCard, FeeBps: 250, BranchID: 1, WalletID: wallet.ID,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Gross 101 + VAT 14 = grand 115 before the fee.
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		CustomLabel: "بند", CustomUnitPrice: 101, Qty: 1,
	}, 1); err != nil {
		t.Fatal(err)
	}
	_, totals, err := s.POSCart(ctx, shift.PublicID, sc)
	if err != nil || totals.Grand != 115 {
		t.Fatalf("cart totals = %+v err %v, want grand 115 before fee", totals, err)
	}
	sale, _, err := s.POSCheckout(ctx, shift.PublicID, sc, card.PublicID, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if sale.Amount != 118 || sale.FeeAmount != 3 {
		t.Fatalf("fee sale = amount %d fee %d, want 118/3 (115 + 2.5%% half-up)", sale.Amount, sale.FeeAmount)
	}
	paid, balance, err := s.InvoiceBalance(ctx, sale.InvoiceID)
	if err != nil || paid != 118 || balance != 0 {
		t.Fatalf("invoice paid/balance = %d/%d err %v, want 118/0", paid, balance, err)
	}
	invTotals, err := s.InvoiceTotalsDetailed(ctx, sale.InvoiceID)
	if err != nil || invTotals.Grand != 118 || invTotals.Fee != 3 || invTotals.VAT != 14 {
		t.Fatalf("invoice totals = %+v err %v, want grand 118 fee 3 vat 14", invTotals, err)
	}
}

// TestPOSRefundIntoClosedShiftRefused: the refund's open-shift gate
// holds (re-checked inside the transaction), storing nothing.
func TestPOSRefundIntoClosedShiftRefused(t *testing.T) {
	ctx := context.Background()
	s, sc, shift, cash := posReviewSetup(t)
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		CustomLabel: "بند", CustomUnitPrice: 1000, Qty: 1,
	}, 1); err != nil {
		t.Fatal(err)
	}
	sale, _, err := s.POSCheckout(ctx, shift.PublicID, sc, cash.PublicID, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClosePOSShift(ctx, shift.PublicID, sc, 1140, 0, 0, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.POSRefund(ctx, shift.PublicID, sale.PublicID, sc, 100, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("refund into closed shift err = %v, want validation refusal", err)
	}
	sales, err := s.ListPOSSales(ctx, shift.PublicID, sc)
	if err != nil || len(sales) != 1 {
		t.Fatalf("sales = %+v err %v, want just the sale", sales, err)
	}
}

// TestPOSFeeLabelTrim: trailing zeros are trimmed before the %.
func TestPOSFeeLabelTrim(t *testing.T) {
	for bps, want := range map[int]string{0: "0%", 5: "0.05%", 50: "0.5%", 200: "2%", 250: "2.5%", 255: "2.55%", 10000: "100%"} {
		if got := (store.POSPaymentMethod{FeeBps: bps}).FeeLabel(); got != want {
			t.Fatalf("FeeLabel(%d) = %q, want %q", bps, got, want)
		}
	}
}

// TestPOSDuplicateNameVsInternalError: a duplicate name is a
// validation refusal, but a real storage failure is NOT masked as
// one (it must surface as an internal error).
func TestPOSDuplicateNameVsInternalError(t *testing.T) {
	ctx := context.Background()
	s, sc, _, _ := posReviewSetup(t)
	terminals, _ := s.ListPOSTerminals(ctx, sc)
	if _, err := s.CreatePOSTerminal(ctx, terminals[0].Name, 1, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("duplicate terminal err = %v, want validation", err)
	}
	if _, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "منتج", Price: 100, BranchID: 1}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreatePOSProduct(ctx, store.POSProduct{Name: "منتج", Price: 100, BranchID: 1}, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("duplicate product err = %v, want validation", err)
	}

	db := openTenantDB(t)
	broken := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	if _, err := db.Exec(`DROP TABLE pos_products`); err != nil {
		t.Fatal(err)
	}
	_, err := broken.CreatePOSProduct(ctx, store.POSProduct{Name: "منتج", Price: 100, BranchID: 1}, 1)
	if err == nil || errors.Is(err, store.ErrValidation) {
		t.Fatalf("storage failure err = %v, want a non-validation internal error", err)
	}
}

// TestPOSRefundableSalesAcrossShifts: the refund list for a current
// open shift reaches back to sales from earlier (closed) shifts of
// the same branch — searchable by invoice number, fully-refunded
// sales drop out — while another branch's sales never appear, and a
// refund taken from the list is recorded against the current shift.
func TestPOSRefundableSalesAcrossShifts(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}
	if _, err := db.Exec(`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`); err != nil {
		t.Fatal(err)
	}

	sellAndClose := func(branchID int64, label string) store.POSSale {
		t.Helper()
		bsc := store.BranchScope{BranchID: branchID}
		if err := s.EnsurePOSDefaults(ctx, branchID); err != nil {
			t.Fatal(err)
		}
		terminals, err := s.ListPOSTerminals(ctx, bsc)
		if err != nil || len(terminals) != 1 {
			t.Fatalf("branch %d terminals = %+v err %v", branchID, terminals, err)
		}
		methods, err := s.ListPOSPaymentMethods(ctx, bsc)
		if err != nil {
			t.Fatal(err)
		}
		var cash store.POSPaymentMethod
		for _, m := range methods {
			if m.Kind == store.POSMethodCash {
				cash = m
			}
		}
		shift, err := s.OpenPOSShift(ctx, terminals[0].PublicID, bsc, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.POSAddLine(ctx, shift.PublicID, bsc, store.POSLineInput{
			CustomLabel: label, CustomUnitPrice: 1000, Qty: 1,
		}, 1); err != nil {
			t.Fatal(err)
		}
		sale, _, err := s.POSCheckout(ctx, shift.PublicID, bsc, cash.PublicID, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ClosePOSShift(ctx, shift.PublicID, bsc, sale.Amount, 0, 0, 1); err != nil {
			t.Fatal(err)
		}
		return sale
	}

	prior := sellAndClose(1, "بيع وردية فاتت") // 1140, shift closed
	foreign := sellAndClose(2, "بيع فرع تاني") // same shape, branch 2

	// A fresh open shift in branch 1.
	terminals, err := s.ListPOSTerminals(ctx, sc)
	if err != nil || len(terminals) != 1 {
		t.Fatalf("terminals = %+v err %v", terminals, err)
	}
	current, err := s.OpenPOSShift(ctx, terminals[0].PublicID, sc, 0, 1)
	if err != nil {
		t.Fatal(err)
	}

	list, err := s.ListPOSRefundableSales(ctx, current.PublicID, sc, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].PublicID != prior.PublicID || list[0].Refunded != 0 {
		t.Fatalf("refundable = %+v, want just prior-shift sale %s (foreign %s hidden)", list, prior.PublicID, foreign.PublicID)
	}
	// Search by invoice number finds it; the foreign invoice finds nothing.
	list, err = s.ListPOSRefundableSales(ctx, current.PublicID, sc, prior.InvoiceNumber, 50)
	if err != nil || len(list) != 1 || list[0].PublicID != prior.PublicID {
		t.Fatalf("search %q = %+v err %v, want the prior sale", prior.InvoiceNumber, list, err)
	}
	list, err = s.ListPOSRefundableSales(ctx, current.PublicID, sc, foreign.InvoiceNumber, 50)
	if err != nil || len(list) != 0 {
		t.Fatalf("search foreign invoice %q = %+v err %v, want none", foreign.InvoiceNumber, list, err)
	}
	// A branch-2 scope cannot even address the branch-1 shift.
	if _, err := s.ListPOSRefundableSales(ctx, current.PublicID, store.BranchScope{BranchID: 2}, "", 50); err == nil {
		t.Fatal("branch-2 scope listed branch-1 refundable sales")
	}

	// Refunding from the list records against the CURRENT shift and
	// the remainder stays listed; refunding the rest drops it out.
	refund, err := s.POSRefund(ctx, current.PublicID, prior.PublicID, sc, 140, 1)
	if err != nil {
		t.Fatal(err)
	}
	if refund.ShiftID != current.ID {
		t.Fatalf("refund shift = %d, want current shift %d", refund.ShiftID, current.ID)
	}
	list, err = s.ListPOSRefundableSales(ctx, current.PublicID, sc, "", 50)
	if err != nil || len(list) != 1 || list[0].Refunded != 140 {
		t.Fatalf("after partial refund list = %+v err %v, want prior sale refunded 140", list, err)
	}
	if _, err := s.POSRefund(ctx, current.PublicID, prior.PublicID, sc, 0, 1); err != nil {
		t.Fatal(err)
	}
	list, err = s.ListPOSRefundableSales(ctx, current.PublicID, sc, "", 50)
	if err != nil || len(list) != 0 {
		t.Fatalf("after full refund list = %+v err %v, want empty", list, err)
	}
}
