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

// Monthly summary line aggregates are base currency: TopServices,
// CostUnknownSubtotal and the cost-known subtotal behind
// GrossProfit convert per line at the invoice snapshot rate, while
// pricing_json cost is already base and never converts.
func TestMultiCurrencyMonthlySummaryLineAggregates(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	if err := s.UpsertCurrency(ctx, store.Currency{Code: "USD", Symbol: "$", RateMicro: 50250000}, 1); err != nil {
		t.Fatal(err)
	}
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetInvoiceCurrency(ctx, inv.ID, "USD", 1); err != nil {
		t.Fatal(err)
	}
	// $100.00 cost-known (base cost 2000.00 EGP) + $100.00 unknown.
	if err := s.AddLine(ctx, inv.ID, store.LineInput{
		Label: "تصميم", Qty: 1, UnitPrice: 10000,
		PricingJSON: `{"cost_piasters":200000}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{
		Label: "طباعة", Qty: 2, UnitPrice: 5000, PricingJSON: `{}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalise(ctx, inv.ID, 1); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sum, err := s.MonthlySummary(ctx, store.BranchScope{BranchID: 1, CrossBranch: true},
		now.AddDate(0, -1, 0).Format("2006-01-02"), now.AddDate(0, 1, 0).Format("2006-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	// Grand $228.00 -> 11457.00 EGP base.
	if sum.SalesGrand != 1145700 {
		t.Fatalf("SalesGrand = %d, want 1145700", sum.SalesGrand)
	}
	// Each $100.00 line -> 5025.00 EGP base.
	if sum.CostUnknownLines != 1 || sum.CostUnknownSubtotal != 502500 {
		t.Fatalf("cost-unknown = %d lines %d, want 1 / 502500", sum.CostUnknownLines, sum.CostUnknownSubtotal)
	}
	if len(sum.TopServices) != 2 {
		t.Fatalf("TopServices = %+v, want 2", sum.TopServices)
	}
	for _, svc := range sum.TopServices {
		if svc.Amount != 502500 {
			t.Fatalf("TopService %q amount = %d, want 502500 base", svc.Label, svc.Amount)
		}
	}
	// GrossProfit = known subtotal base 502500 − base cost 200000.
	if sum.CostKnown != 200000 || sum.GrossProfit != 302500 {
		t.Fatalf("CostKnown %d GrossProfit %d, want 200000 / 302500", sum.CostKnown, sum.GrossProfit)
	}
}

// POS is base-currency only: a shift cart draft refuses a currency
// change, and checkout refuses a cart that somehow carries a
// foreign currency (set before linking / direct write), storing
// nothing.
func TestPOSCartCurrencyRefused(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}
	if err := s.UpsertCurrency(ctx, store.Currency{Code: "USD", Symbol: "$", RateMicro: 50250000}, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
	}
	terminals, err := s.ListPOSTerminals(ctx, sc)
	if err != nil || len(terminals) != 1 {
		t.Fatalf("terminals = %+v err %v", terminals, err)
	}
	methods, err := s.ListPOSPaymentMethods(ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	var cash store.POSPaymentMethod
	for _, m := range methods {
		if m.Kind == store.POSMethodCash {
			cash = m
		}
	}
	shift, err := s.OpenPOSShift(ctx, terminals[0].PublicID, sc, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		CustomLabel: "تصوير", CustomUnitPrice: 10000, Qty: 1,
	}, 1); err != nil {
		t.Fatal(err)
	}
	shift, err = s.POSShiftByPublicID(ctx, shift.PublicID, sc)
	if err != nil || shift.DraftInvoiceID == 0 {
		t.Fatalf("shift cart = %+v err %v", shift, err)
	}
	if err := s.SetInvoiceCurrency(ctx, shift.DraftInvoiceID, "USD", 1); err == nil {
		t.Fatal("currency changed on POS cart draft")
	}
	// Foreign currency forced onto the cart: checkout refuses.
	if _, err := db.Exec(`UPDATE invoices SET currency_code = 'USD', exchange_rate_micro = 50250000 WHERE id = ?`,
		shift.DraftInvoiceID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.POSCheckout(ctx, shift.PublicID, sc, cash.PublicID, 0, 1); err == nil {
		t.Fatal("POS checkout accepted foreign-currency cart")
	}
	var sales int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pos_sales`).Scan(&sales); err != nil || sales != 0 {
		t.Fatalf("pos_sales = %d err %v, want 0 after refusal", sales, err)
	}
	// Back to base: the same cart checks out cleanly.
	if _, err := db.Exec(`UPDATE invoices SET currency_code = '', exchange_rate_micro = 1000000 WHERE id = ?`,
		shift.DraftInvoiceID); err != nil {
		t.Fatal(err)
	}
	sale, _, err := s.POSCheckout(ctx, shift.PublicID, sc, cash.PublicID, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if sale.Amount != 11400 {
		t.Fatalf("sale amount = %d, want 11400 base", sale.Amount)
	}
}

// Base currency change: free before any multi-currency data, then
// refused when additional currencies exist or any invoice/payment
// carries a foreign currency code.
func TestBaseCurrencyChangeGuard(t *testing.T) {
	ctx := context.Background()
	// Free while clean, refused once a currency row exists.
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	org, err := s.OrgSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	org.BaseCurrency, org.CurrencySymbol = "SAR", "ريال"
	if err := s.SaveOrgSettings(ctx, org, 1); err != nil {
		t.Fatalf("base change while clean refused: %v", err)
	}
	org.BaseCurrency, org.CurrencySymbol = "EGP", "جنيه"
	if err := s.SaveOrgSettings(ctx, org, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertCurrency(ctx, store.Currency{Code: "USD", Symbol: "$", RateMicro: 50250000}, 1); err != nil {
		t.Fatal(err)
	}
	org.BaseCurrency, org.CurrencySymbol = "SAR", "ريال"
	if err := s.SaveOrgSettings(ctx, org, 1); err == nil {
		t.Fatal("base change accepted with currencies present")
	}
	if got, _ := s.OrgSettings(ctx); got.BaseCurrency != "EGP" {
		t.Fatalf("base currency after refusal = %q, want EGP", got.BaseCurrency)
	}
	// Same-base save (symbol/VAT/identity) still works.
	org.BaseCurrency, org.CurrencySymbol, org.VATBps = "EGP", "ج.م", 1500
	if err := s.SaveOrgSettings(ctx, org, 1); err != nil {
		t.Fatalf("same-base save refused: %v", err)
	}

	// Foreign invoice alone (no currency row) blocks the change.
	db2 := openTenantDB(t)
	s2 := store.NewStore(db2, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	if _, err := db2.Exec(`INSERT INTO invoices (public_id, status, created_by, branch_id, currency_code, exchange_rate_micro)
		VALUES ('baseguardinv00000000001', 'draft', 1, 1, 'USD', 50250000)`); err != nil {
		t.Fatal(err)
	}
	org2, _ := s2.OrgSettings(ctx)
	org2.BaseCurrency = "SAR"
	if err := s2.SaveOrgSettings(ctx, org2, 1); err == nil {
		t.Fatal("base change accepted with foreign invoice")
	}

	// Foreign payment alone blocks the change.
	db3 := openTenantDB(t)
	s3 := store.NewStore(db3, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	if _, err := db3.Exec(`INSERT INTO invoices (id, public_id, status, created_by, branch_id)
		VALUES (1, 'baseguardinv00000000002', 'finalised', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db3.Exec(`INSERT INTO payments (public_id, invoice_id, branch_id, amount, method, currency_code, amount_currency, exchange_rate_micro)
		VALUES ('baseguardpay00000000001', 1, 1, 502500, 'cash', 'USD', 10000, 50250000)`); err != nil {
		t.Fatal(err)
	}
	org3, _ := s3.OrgSettings(ctx)
	org3.BaseCurrency = "SAR"
	if err := s3.SaveOrgSettings(ctx, org3, 1); err == nil {
		t.Fatal("base change accepted with foreign payment")
	}
}
