// POS cart customer linking: the picker writes invoices.customer_id
// on the shift's cart draft (creating it on first link, like the
// work-order picker), so the linked customer's price level drives
// line pricing and the finalised invoice carries the customer.
package store_test

import (
	"context"
	"errors"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

func TestPOSCartCustomerLinking(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}

	terminals, err := s.ListPOSTerminals(ctx, sc)
	if err != nil || len(terminals) != 1 {
		t.Fatalf("terminals = %+v err %v", terminals, err)
	}
	shift, err := s.OpenPOSShift(ctx, terminals[0].PublicID, sc, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	trade := money.Piaster(4000)
	wholesale := money.Piaster(3000)
	prod, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "فينيل", Kind: store.POSProductUnit, Price: 5000,
		PriceTrade: &trade, PriceWholesale: &wholesale, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	cust, err := s.AddCustomer(ctx, store.Customer{Name: "تاجر", PriceLevel: store.PriceLevelTrade})
	if err != nil {
		t.Fatal(err)
	}

	invoiceCount := func() int {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM invoices`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Walk-in pick on an empty cart is a no-op: no draft burned.
	if err := s.POSSetCartCustomer(ctx, shift.PublicID, sc, 0, 1); err != nil {
		t.Fatalf("walk-in on empty cart: %v", err)
	}
	if n := invoiceCount(); n != 0 {
		t.Fatalf("walk-in pick created %d invoices, want 0", n)
	}
	// Unknown customer refused before any draft creation.
	if err := s.POSSetCartCustomer(ctx, shift.PublicID, sc, 99999, 1); !errors.Is(err, store.ErrInvoiceCustomerNotFound) {
		t.Fatalf("unknown customer err = %v, want ErrInvoiceCustomerNotFound", err)
	}
	if n := invoiceCount(); n != 0 {
		t.Fatalf("unknown customer created %d invoices, want 0", n)
	}
	// Another branch's scope cannot link on this shift.
	if err := s.POSSetCartCustomer(ctx, shift.PublicID, store.BranchScope{BranchID: 2}, cust.ID, 1); err == nil {
		t.Fatal("branch-2 scope linked a customer on a branch-1 shift")
	}

	// Link before any line: draft created + customer stored.
	if err := s.POSSetCartCustomer(ctx, shift.PublicID, sc, cust.ID, 1); err != nil {
		t.Fatalf("link customer: %v", err)
	}
	got, err := s.POSCartCustomer(ctx, shift.PublicID, sc)
	if err != nil || got.ID != cust.ID || got.Name != "تاجر" || got.PriceLevel != store.PriceLevelTrade {
		t.Fatalf("cart customer = %+v err %v, want trade customer %d", got, err, cust.ID)
	}

	// A line added with a different posted level prices at the
	// customer's level (cart customer overrides the picker).
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		Source: store.POSSourceProduct, ProductPublicID: prod.PublicID,
		Qty: 1, PriceLevel: store.PriceLevelWholesale,
	}, 1); err != nil {
		t.Fatal(err)
	}
	lines, _, err := s.POSCart(ctx, shift.PublicID, sc)
	if err != nil || len(lines) != 1 || lines[0].UnitPrice != trade {
		t.Fatalf("cart lines = %+v err %v, want one line at trade %d", lines, err, trade)
	}

	// Clearing returns to walk-in; the stored line keeps its price.
	if err := s.POSSetCartCustomer(ctx, shift.PublicID, sc, 0, 1); err != nil {
		t.Fatalf("clear customer: %v", err)
	}
	got, err = s.POSCartCustomer(ctx, shift.PublicID, sc)
	if err != nil || got.ID != 0 {
		t.Fatalf("cart customer after clear = %+v err %v, want walk-in", got, err)
	}
	lines, _, err = s.POSCart(ctx, shift.PublicID, sc)
	if err != nil || len(lines) != 1 || lines[0].UnitPrice != trade {
		t.Fatalf("cart lines after clear = %+v err %v, want stored trade price kept", lines, err)
	}
}
