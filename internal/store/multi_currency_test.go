package store_test

import (
	"context"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// Multi-currency: USD at 50.25 EGP/USD. Invoice 100.00 USD + 14% VAT
// = 114.00 USD = 5,728.50 EGP base. Paying the exact 114.00 USD
// closes it (invoice rate snapshot), payment stores base amount for
// treasury/reports, monthly summary reports base grand.
func TestMultiCurrencyInvoiceAndPayment(t *testing.T) {
	// Conversion math example + half-up.
	if got := money.ConvertMinor(money.Piaster(11400), 50250000); got != 572850 {
		t.Fatalf("ConvertMinor 114.00 USD @50.25 = %d, want 572850", got)
	}
	if got := money.ConvertMinor(money.Piaster(1), 500000); got != 1 {
		t.Fatalf("ConvertMinor half-up 0.01 @0.5 = %d, want 1", got)
	}
	if got := money.ConvertMinor(money.Piaster(10000), money.RateMicroUnit); got != 10000 {
		t.Fatalf("ConvertMinor identity = %d", got)
	}

	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	if err := s.UpsertCurrency(ctx, store.Currency{Code: "USD", Symbol: "$", RateMicro: 50250000}, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertCurrency(ctx, store.Currency{Code: "EGP", Symbol: "جنيه", RateMicro: 1000000}, 1); err == nil {
		t.Fatal("base currency redefined as foreign")
	}
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetInvoiceCurrency(ctx, inv.ID, "USD", 1); err != nil {
		t.Fatal(err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "تصميم", Qty: 1, UnitPrice: 10000}); err != nil {
		t.Fatal(err)
	}
	det, err := s.InvoiceTotalsDetailed(ctx, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if det.Grand != 11400 {
		t.Fatalf("invoice-currency grand = %d, want 11400", det.Grand)
	}
	got, err := s.InvoiceByPublicID(ctx, inv.PublicID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CurrencyCode != "USD" || got.ExchangeRateMicro != 50250000 {
		t.Fatalf("invoice currency snapshot = %q %d", got.CurrencyCode, got.ExchangeRateMicro)
	}
	if _, err := s.Finalise(ctx, inv.ID, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetInvoiceCurrency(ctx, inv.ID, "", 1); err == nil {
		t.Fatal("currency changed after finalise")
	}
	// Unknown payment currency refused, nothing stored.
	if _, _, err := s.RecordPaymentWith(ctx, store.RecordPaymentInput{
		InvoiceID: inv.ID, Amount: 100, CurrencyCode: "EUR",
	}); err == nil {
		t.Fatal("unknown payment currency accepted")
	}
	pay, balance, err := s.RecordPaymentWith(ctx, store.RecordPaymentInput{
		InvoiceID: inv.ID, Amount: 11400, CurrencyCode: "USD", Method: store.PaymentMethodCash,
	})
	if err != nil {
		t.Fatal(err)
	}
	if balance != 0 || pay.Amount != 572850 || pay.AmountCurrency != 11400 || pay.CurrencyCode != "USD" {
		t.Fatalf("payment = %+v balance %d, want base 572850 / USD 11400 / 0", pay, balance)
	}
	now := time.Now()
	sum, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1, CrossBranch: true},
		now.AddDate(0, -1, 0).Format("2006-01-02"), now.AddDate(0, 1, 0).Format("2006-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	if sum.SalesGrand != 572850 {
		t.Fatalf("report SalesGrand (base) = %d, want 572850", sum.SalesGrand)
	}
}
