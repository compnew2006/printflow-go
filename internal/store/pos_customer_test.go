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

// A cart invoice finalised outside POS is no longer the shift's
// cart: the page must not keep showing its customer/level (or its
// lines) until some action unlinks it, and picking a customer must
// apply to a fresh cart in the same request instead of unlinking
// and refusing 422. The finalised invoice and its lines are never
// touched.
func TestPOSFinalisedCartCustomerAndRepick(t *testing.T) {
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
	prod, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "فينيل", Kind: store.POSProductUnit, Price: 5000, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	tradeCust, err := s.AddCustomer(ctx, store.Customer{Name: "تاجر", PriceLevel: store.PriceLevelTrade})
	if err != nil {
		t.Fatal(err)
	}
	wholesaleCust, err := s.AddCustomer(ctx, store.Customer{Name: "جملة", PriceLevel: store.PriceLevelWholesale})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.POSSetCartCustomer(ctx, shift.PublicID, sc, tradeCust.ID, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		Source: store.POSSourceProduct, ProductPublicID: prod.PublicID, Qty: 1,
	}, 1); err != nil {
		t.Fatal(err)
	}
	var oldInvoiceID int64
	if err := db.QueryRow(`SELECT draft_invoice_id FROM pos_shifts WHERE public_id = ?`,
		shift.PublicID).Scan(&oldInvoiceID); err != nil {
		t.Fatal(err)
	}
	// Finalised outside POS (e.g. from the invoice page).
	if _, err := db.Exec(`UPDATE invoices SET status = 'finalised' WHERE id = ?`, oldInvoiceID); err != nil {
		t.Fatal(err)
	}

	// Display reads: no stale customer/level, no stale cart lines.
	got, err := s.POSCartCustomer(ctx, shift.PublicID, sc)
	if err != nil || got.ID != 0 || got.PriceLevel != store.PriceLevelRetail {
		t.Fatalf("cart customer after external finalise = %+v err %v, want walk-in retail", got, err)
	}
	lines, totals, err := s.POSCart(ctx, shift.PublicID, sc)
	if err != nil || len(lines) != 0 || totals.Grand != 0 {
		t.Fatalf("cart after external finalise = %+v totals %+v err %v, want empty", lines, totals, err)
	}

	// Change-customer applies to a fresh cart in the same request.
	if err := s.POSSetCartCustomer(ctx, shift.PublicID, sc, wholesaleCust.ID, 1); err != nil {
		t.Fatalf("repick after external finalise: %v", err)
	}
	got, err = s.POSCartCustomer(ctx, shift.PublicID, sc)
	if err != nil || got.ID != wholesaleCust.ID || got.PriceLevel != store.PriceLevelWholesale {
		t.Fatalf("cart customer after repick = %+v err %v, want wholesale customer", got, err)
	}
	// The finalised invoice keeps its customer and its line.
	var status string
	var custID, lineCount int64
	if err := db.QueryRow(`SELECT status, COALESCE(customer_id, 0) FROM invoices WHERE id = ?`,
		oldInvoiceID).Scan(&status, &custID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM invoice_lines WHERE invoice_id = ?`,
		oldInvoiceID).Scan(&lineCount); err != nil {
		t.Fatal(err)
	}
	if status != "finalised" || custID != tradeCust.ID || lineCount != 1 {
		t.Fatalf("finalised invoice = status %q customer %d lines %d, want untouched", status, custID, lineCount)
	}

	// Walk-in pick on an externally-finalised cart: succeeds and
	// burns no new draft.
	var newInvoiceID int64
	if err := db.QueryRow(`SELECT draft_invoice_id FROM pos_shifts WHERE public_id = ?`,
		shift.PublicID).Scan(&newInvoiceID); err != nil || newInvoiceID == oldInvoiceID {
		t.Fatalf("new cart draft = %d err %v, want a fresh draft != %d", newInvoiceID, err, oldInvoiceID)
	}
	if _, err := db.Exec(`UPDATE invoices SET status = 'finalised' WHERE id = ?`, newInvoiceID); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := db.QueryRow(`SELECT COUNT(*) FROM invoices`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := s.POSSetCartCustomer(ctx, shift.PublicID, sc, 0, 1); err != nil {
		t.Fatalf("walk-in pick after external finalise: %v", err)
	}
	var after int
	if err := db.QueryRow(`SELECT COUNT(*) FROM invoices`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("walk-in pick created %d invoices, want 0", after-before)
	}
	got, err = s.POSCartCustomer(ctx, shift.PublicID, sc)
	if err != nil || got.ID != 0 {
		t.Fatalf("cart customer after walk-in pick = %+v err %v, want walk-in", got, err)
	}
}
