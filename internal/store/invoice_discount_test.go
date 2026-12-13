package store_test

import (
	"context"
	"errors"
	"testing"

	"printflow-go/internal/store"
)

// D5 audit variant, end to end at store level: cost 1010.00 + 20%
// profit = 1212.00 gross line, discount 10% = 121.20, VAT 14% on the
// discounted net 1090.80 = 152.71, grand 1243.51. The discount percent
// is persisted on the invoice; every derived total (InvoiceTotals,
// payment balance/overpayment guard) must agree on 124351 piasters.
func TestInvoiceDiscountAuditVariant(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	// Stored line is after-profit, exactly as the work-order page
	// stores it: qty=1 x 121200 piasters.
	if err := s.AddLine(ctx, inv.ID, store.LineInput{
		Label: "شغلانة التدقيق", Qty: 1, UnitPrice: 121200,
		PricingJSON: `{"tab":"services","qty":1,"cost_piasters":101000,"profit_pct":20,"after_profit_piasters":121200}`,
	}); err != nil {
		t.Fatalf("AddLine: %v", err)
	}
	if err := s.SetInvoiceDiscount(ctx, inv.ID, 10, 1); err != nil {
		t.Fatalf("SetInvoiceDiscount(10): %v", err)
	}

	totals, err := s.InvoiceTotalsDetailed(ctx, inv.ID)
	if err != nil {
		t.Fatalf("InvoiceTotalsDetailed: %v", err)
	}
	if totals.Gross != 121200 || totals.DiscountPct != 10 || totals.Discount != 12120 ||
		totals.Net != 109080 || totals.VAT != 15271 || totals.Grand != 124351 {
		t.Fatalf("totals = %+v, want gross 121200 pct 10 discount 12120 net 109080 vat 15271 grand 124351", totals)
	}
	// Legacy triple: subtotal is the taxable net after discount, so
	// subtotal + VAT == grand still holds for every existing caller.
	subtotal, vat, grand, err := s.InvoiceTotals(ctx, inv.ID)
	if err != nil {
		t.Fatalf("InvoiceTotals: %v", err)
	}
	if subtotal != 109080 || vat != 15271 || grand != 124351 {
		t.Fatalf("InvoiceTotals = %d/%d/%d, want 109080/15271/124351", subtotal, vat, grand)
	}
	// Persisted on the row and read back on the Invoice struct.
	var storedPct int
	if err := tenantDB.QueryRow("SELECT discount_pct FROM invoices WHERE id = ?", inv.ID).Scan(&storedPct); err != nil {
		t.Fatal(err)
	}
	if storedPct != 10 {
		t.Fatalf("stored discount_pct = %d, want 10", storedPct)
	}
	byPublic, err := s.InvoiceByPublicID(ctx, inv.PublicID)
	if err != nil {
		t.Fatalf("InvoiceByPublicID: %v", err)
	}
	if byPublic.DiscountPct != 10 {
		t.Fatalf("Invoice.DiscountPct = %d, want 10", byPublic.DiscountPct)
	}

	// Finalised: balance and the overpayment guard use the discounted
	// grand, and the discount itself is locked.
	if _, err := s.Finalise(ctx, inv.ID, 1); err != nil {
		t.Fatalf("Finalise: %v", err)
	}
	paid, balance, err := s.InvoiceBalance(ctx, inv.ID)
	if err != nil || paid != 0 || balance != 124351 {
		t.Fatalf("InvoiceBalance = paid %d balance %d err %v, want 0/124351", paid, balance, err)
	}
	if _, err := s.RecordPayment(ctx, inv.ID, 124352); !errors.Is(err, store.ErrOverpayment) {
		t.Fatalf("overpay discounted grand err = %v, want ErrOverpayment", err)
	}
	if bal, err := s.RecordPayment(ctx, inv.ID, 124351); err != nil || bal != 0 {
		t.Fatalf("pay discounted grand: balance %d err %v, want 0", bal, err)
	}
	if err := s.SetInvoiceDiscount(ctx, inv.ID, 5, 1); err == nil {
		t.Fatal("discount change on finalised invoice accepted")
	}
	if totals, err := s.InvoiceTotalsDetailed(ctx, inv.ID); err != nil || totals.DiscountPct != 10 || totals.Grand != 124351 {
		t.Fatalf("totals after refused change = %+v err %v, want pct 10 grand 124351", totals, err)
	}
}

// Server validation: percent outside [0,100] is rejected and leaves
// the stored value untouched; 0 and 100 are the accepted boundaries
// (100% => net, VAT and grand all zero). Unknown invoice is
// ErrInvoiceNotFound.
func TestSetInvoiceDiscountValidation(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "شغل", Qty: 1, UnitPrice: 10000}); err != nil {
		t.Fatalf("AddLine: %v", err)
	}
	for _, pct := range []int{-1, 101, 1000} {
		if err := s.SetInvoiceDiscount(ctx, inv.ID, pct, 1); err == nil {
			t.Fatalf("SetInvoiceDiscount(%d) accepted, want validation error", pct)
		}
	}
	if totals, err := s.InvoiceTotalsDetailed(ctx, inv.ID); err != nil || totals.DiscountPct != 0 || totals.Grand != 11400 {
		t.Fatalf("totals after refused percents = %+v err %v, want pct 0 grand 11400", totals, err)
	}
	if err := s.SetInvoiceDiscount(ctx, 99999, 10, 1); !errors.Is(err, store.ErrInvoiceNotFound) {
		t.Fatalf("unknown invoice err = %v, want ErrInvoiceNotFound", err)
	}
	if err := s.SetInvoiceDiscount(ctx, inv.ID, 100, 1); err != nil {
		t.Fatalf("SetInvoiceDiscount(100): %v", err)
	}
	if totals, err := s.InvoiceTotalsDetailed(ctx, inv.ID); err != nil ||
		totals.Discount != 10000 || totals.Net != 0 || totals.VAT != 0 || totals.Grand != 0 {
		t.Fatalf("100%% totals = %+v err %v, want discount 10000 net/vat/grand 0", totals, err)
	}
	if err := s.SetInvoiceDiscount(ctx, inv.ID, 0, 1); err != nil {
		t.Fatalf("SetInvoiceDiscount(0): %v", err)
	}
	// Re-submitting the same percent is a no-op success, not
	// "locked": the guarded UPDATE matches the draft row.
	if err := s.SetInvoiceDiscount(ctx, inv.ID, 0, 1); err != nil {
		t.Fatalf("SetInvoiceDiscount(0) again: %v", err)
	}
	if totals, err := s.InvoiceTotalsDetailed(ctx, inv.ID); err != nil || totals.Grand != 11400 {
		t.Fatalf("back-to-0 totals = %+v err %v, want grand 11400", totals, err)
	}
}

// Discount amount rounds half up to the piaster (same rule as profit
// and VAT): gross 105, 10% = 10.5 -> 11, net 94, VAT 14% = 13.16 -> 13,
// grand 107.
func TestInvoiceDiscountRoundingHalfUp(t *testing.T) {
	totals := store.TotalsFor(105, 10)
	if totals.Gross != 105 || totals.Discount != 11 || totals.Net != 94 || totals.VAT != 13 || totals.Grand != 107 {
		t.Fatalf("TotalsFor(105, 10) = %+v, want gross 105 discount 11 net 94 vat 13 grand 107", totals)
	}
	// No discount is the pre-D5 pipeline, unchanged.
	if totals := store.TotalsFor(121200, 0); totals.Discount != 0 || totals.Net != 121200 || totals.VAT != 16968 || totals.Grand != 138168 {
		t.Fatalf("TotalsFor(121200, 0) = %+v, want discount 0 net 121200 vat 16968 grand 138168", totals)
	}
}
