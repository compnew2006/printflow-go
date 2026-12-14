package store_test

import (
	"context"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// Configurable VAT: 15% tenant totals, invoice snapshots the rate at
// creation (later setting changes never rewrite issued invoices),
// finance settings persist, SQL grand expression agrees (payment of
// the exact 15% grand succeeds).
func TestConfigurableVATAndCurrency(t *testing.T) {
	// Pure math: gross 1000.00, no discount, 15% -> VAT 150.00.
	totals := store.TotalsForVAT(money.Piaster(100000), 0, 1500)
	if totals.VAT != 15000 || totals.Grand != 115000 || totals.VATBps != 1500 {
		t.Fatalf("TotalsForVAT 15%% = %+v", totals)
	}
	// Default wrapper stays 14%.
	if got := store.TotalsFor(money.Piaster(100000), 0); got.VAT != 14000 {
		t.Fatalf("TotalsFor default VAT = %d, want 14000", got.VAT)
	}
	// Fractional rate 14.5% half-up: net 100.01 -> 14.50145 -> 14.50.
	if got := store.TotalsForVAT(money.Piaster(10001), 0, 1450); got.VAT != 1450 {
		t.Fatalf("14.5%% VAT = %d, want 1450", got.VAT)
	}

	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	org, err := s.OrgSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if org.VATBps != 1400 || org.BaseCurrency != "EGP" || org.CurrencySymbol != "جنيه" {
		t.Fatalf("finance defaults = %+v", org)
	}
	org.VATBps, org.BaseCurrency, org.CurrencySymbol = 1500, "SAR", "ريال"
	if err := s.SaveOrgSettings(ctx, org, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.OrgSettings(ctx); got.VATBps != 1500 || got.BaseCurrency != "SAR" || got.CurrencySymbol != "ريال" {
		t.Fatalf("finance reload = %+v", got)
	}
	bad := org
	bad.VATBps = 10001
	if err := s.SaveOrgSettings(ctx, bad, 1); err == nil {
		t.Fatal("VAT >100% accepted")
	}
	bad = org
	bad.BaseCurrency = "saudi riyal!"
	if err := s.SaveOrgSettings(ctx, bad, 1); err == nil {
		t.Fatal("bad currency code accepted")
	}

	// New draft snapshots 15%; changing the setting afterwards does
	// not move this invoice.
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if inv.VATBps != 1500 {
		t.Fatalf("draft VATBps = %d, want 1500 snapshot", inv.VATBps)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "فلايرز", Qty: 1, UnitPrice: 100000}); err != nil {
		t.Fatal(err)
	}
	org.VATBps = 500
	if err := s.SaveOrgSettings(ctx, org, 1); err != nil {
		t.Fatal(err)
	}
	det, err := s.InvoiceTotalsDetailed(ctx, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if det.VAT != 15000 || det.Grand != 115000 {
		t.Fatalf("snapshot totals after setting change = %+v, want VAT 15000 grand 115000", det)
	}
	// SQL grand expression: finalise + pay exact grand.
	if _, err := s.Finalise(ctx, inv.ID, 1); err != nil {
		t.Fatal(err)
	}
	balance, err := s.RecordPayment(ctx, inv.ID, 115000)
	if err != nil || balance != 0 {
		t.Fatalf("pay 1150.00 at 15%%: balance %d err %v", balance, err)
	}
}

// Quotation conversion snapshots the tenant VAT rate onto the draft
// it creates, exactly like CreateDraft — a 15% tenant's converted
// invoice must not fall back to the 1400 column default.
func TestQuotationConvertSnapshotsVAT(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	org, err := s.OrgSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	org.VATBps = 1500
	if err := s.SaveOrgSettings(ctx, org, 1); err != nil {
		t.Fatal(err)
	}
	cust, err := s.AddCustomer(ctx, store.Customer{Name: "عميل تحويل الضريبة"})
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.AddQuotationWithLines(ctx, store.Quotation{
		CustomerID: cust.ID, ValidUntil: "2026-12-31", BranchID: 1, CreatedBy: 1,
	}, []store.SizedLineInput{{Label: "فلاير", Mode: "unit", Qty: 10, UnitPrice: 1000}})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := s.ConvertQuotation(ctx, q.PublicID, 7, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := s.InvoiceByPublicID(ctx, conv.InvoicePublicID)
	if err != nil {
		t.Fatal(err)
	}
	if inv.VATBps != 1500 {
		t.Fatalf("converted draft VATBps = %d, want 1500 snapshot from org_settings", inv.VATBps)
	}
}
