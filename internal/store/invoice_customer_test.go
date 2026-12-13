package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// The customer picker writer: set / change / clear on a draft, a
// foreign (nonexistent) customer refused with the stored value
// untouched, finalised locked, walk-in (no customer) finalises, and
// the activity entry written in the same transaction on change.
func TestSetInvoiceCustomer(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{
		MaxBranches: 3, MaxCustomers: 500,
		MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500,
	})
	custA, err := s.AddCustomer(ctx, store.Customer{Name: "عميل ألفا"})
	if err != nil {
		t.Fatal(err)
	}
	custB, err := s.AddCustomer(ctx, store.Customer{Name: "عميل بيتا"})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	stored := func() sql.NullInt64 {
		t.Helper()
		var v sql.NullInt64
		if err := tenantDB.QueryRow("SELECT customer_id FROM invoices WHERE id = ?", inv.ID).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if stored().Valid {
		t.Fatal("new draft already has a customer")
	}
	// Set, then change, then clear (walk-in again).
	if err := s.SetInvoiceCustomer(ctx, inv.ID, custA.ID, 1); err != nil {
		t.Fatalf("set A: %v", err)
	}
	if got := stored(); !got.Valid || got.Int64 != custA.ID {
		t.Fatalf("after set A customer_id = %+v, want %d", got, custA.ID)
	}
	if err := s.SetInvoiceCustomer(ctx, inv.ID, custB.ID, 1); err != nil {
		t.Fatalf("change to B: %v", err)
	}
	if got := stored(); !got.Valid || got.Int64 != custB.ID {
		t.Fatalf("after change customer_id = %+v, want %d", got, custB.ID)
	}
	// Foreign / nonexistent id: refused, stored value untouched.
	if err := s.SetInvoiceCustomer(ctx, inv.ID, 999999, 1); !errors.Is(err, store.ErrInvoiceCustomerNotFound) {
		t.Fatalf("foreign customer err = %v, want ErrInvoiceCustomerNotFound", err)
	}
	if got := stored(); !got.Valid || got.Int64 != custB.ID {
		t.Fatalf("foreign attempt changed customer_id to %+v, want %d", got, custB.ID)
	}
	if err := s.SetInvoiceCustomer(ctx, inv.ID, -3, 1); !errors.Is(err, store.ErrInvoiceCustomerNotFound) {
		t.Fatalf("negative customer err = %v, want ErrInvoiceCustomerNotFound", err)
	}
	// Unknown invoice.
	if err := s.SetInvoiceCustomer(ctx, 999999, custA.ID, 1); !errors.Is(err, store.ErrInvoiceNotFound) {
		t.Fatalf("unknown invoice err = %v, want ErrInvoiceNotFound", err)
	}
	// Activity: one entry per actual change (set A, change B) — the
	// refused attempts wrote none.
	var logs int
	if err := tenantDB.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'invoice.customer' AND entity_public_id = ?",
		inv.PublicID).Scan(&logs); err != nil {
		t.Fatal(err)
	}
	if logs != 2 {
		t.Fatalf("invoice.customer activity rows = %d, want 2", logs)
	}
	// Clear back to walk-in; clearing again is a no-op (no new log).
	if err := s.SetInvoiceCustomer(ctx, inv.ID, 0, 1); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if stored().Valid {
		t.Fatal("clear left a customer_id")
	}
	if err := s.SetInvoiceCustomer(ctx, inv.ID, 0, 1); err != nil {
		t.Fatalf("clear again: %v", err)
	}
	if err := tenantDB.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'invoice.customer' AND entity_public_id = ?",
		inv.PublicID).Scan(&logs); err != nil {
		t.Fatal(err)
	}
	if logs != 3 {
		t.Fatalf("invoice.customer activity rows after clear = %d, want 3", logs)
	}
	// Walk-in finalises with no customer.
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "شغل", Qty: 1, UnitPrice: 10000}); err != nil {
		t.Fatal(err)
	}
	finalised, err := s.Finalise(ctx, inv.ID, 1)
	if err != nil {
		t.Fatalf("walk-in finalise: %v", err)
	}
	if finalised.CustomerID != 0 {
		t.Fatalf("walk-in finalised CustomerID = %d, want 0", finalised.CustomerID)
	}
	// Locked after finalise: set and clear both refused, value kept.
	if err := s.SetInvoiceCustomer(ctx, inv.ID, custA.ID, 1); !errors.Is(err, store.ErrInvoiceCustomerLocked) {
		t.Fatalf("set after finalise err = %v, want ErrInvoiceCustomerLocked", err)
	}
	if stored().Valid {
		t.Fatal("locked attempt changed customer_id")
	}
}
