package store_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// D2 regression: max_work_orders_month was never enforced —
// limits.CheckWorkOrdersMonth had no caller, so Finalise created the
// invoice's work order even at cap 0. Finalise must refuse with the
// Arabic limit error inside its own transaction, leaving the invoice a
// numberless draft with no order and no activity_log entry.

func workOrderLimitStore(tenantDB *sql.DB, maxWorkOrdersMonth int) *store.Store {
	return store.NewStore(tenantDB, limits.Limits{
		MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: maxWorkOrdersMonth,
	})
}

func draftWithLine(t *testing.T, s *store.Store) store.Invoice {
	t.Helper()
	ctx := context.Background()
	inv, err := s.CreateDraft(ctx, 7, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "بند", Qty: 1, UnitPrice: 5000}); err != nil {
		t.Fatalf("AddLine: %v", err)
	}
	return inv
}

// assertNoFinaliseResidue pins the no-partial-state rule: the invoice is
// still a draft with no number, and the order/activity counts are the
// ones from before the refused finalise.
func assertNoFinaliseResidue(t *testing.T, tenantDB *sql.DB, invoiceID int64, wantOrders, wantLog int) {
	t.Helper()
	var status string
	var number sql.NullString
	if err := tenantDB.QueryRow(
		"SELECT status, number FROM invoices WHERE id = ?", invoiceID,
	).Scan(&status, &number); err != nil {
		t.Fatal(err)
	}
	if status != store.InvoiceStatusDraft || number.Valid {
		t.Fatalf("invoice after refused finalise = status %q number %v, want draft with no number", status, number)
	}
	var orders, logRows int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM orders").Scan(&orders); err != nil {
		t.Fatal(err)
	}
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM activity_log").Scan(&logRows); err != nil {
		t.Fatal(err)
	}
	if orders != wantOrders || logRows != wantLog {
		t.Fatalf("orders/activity_log = %d/%d, want %d/%d (refused finalise must create nothing)",
			orders, logRows, wantOrders, wantLog)
	}
}

func TestFinaliseRefusedAtWorkOrdersMonthLimit(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := workOrderLimitStore(tenantDB, 1)

	// Under the cap the first finalise works and creates its order.
	first := draftWithLine(t, s)
	if _, err := s.Finalise(ctx, first.ID, 7); err != nil {
		t.Fatalf("Finalise under cap: %v", err)
	}

	// The month is now full (1/1): the second finalise is refused with
	// the Arabic work-orders limit error, classified as a limit error.
	second := draftWithLine(t, s)
	_, err := s.Finalise(ctx, second.ID, 7)
	if err == nil {
		t.Fatal("second Finalise created a work order past the work-orders/month limit of 1")
	}
	if !limits.IsLimitError(err) {
		t.Fatalf("refusal %q does not classify as a limit error", err)
	}
	if !strings.Contains(err.Error(), "أوامر الشغل") || !strings.Contains(err.Error(), "(1)") {
		t.Fatalf("limit error %q does not name the work-orders limit (1)", err.Error())
	}
	assertNoFinaliseResidue(t, tenantDB, second.ID, 1, 1)
}

func TestFinaliseRefusedAtZeroWorkOrdersMonthLimit(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := workOrderLimitStore(tenantDB, 0)

	inv := draftWithLine(t, s)
	_, err := s.Finalise(ctx, inv.ID, 7)
	if err == nil {
		t.Fatal("Finalise created a work order at a work-orders/month limit of 0")
	}
	if !limits.IsLimitError(err) || !strings.Contains(err.Error(), "أوامر الشغل") {
		t.Fatalf("refusal = %v, want the Arabic work-orders limit error", err)
	}
	assertNoFinaliseResidue(t, tenantDB, inv.ID, 0, 0)
}

// TestFinaliseWorkOrdersLastMonthNotCounted pins the existing month
// semantics (current calendar month, server local time): an order
// created last month does not consume this month's cap.
func TestFinaliseWorkOrdersLastMonthNotCounted(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := workOrderLimitStore(tenantDB, 1)

	now := time.Now()
	lastMonth := time.Date(now.Year(), now.Month(), 1, 12, 0, 0, 0, now.Location()).
		AddDate(0, 0, -1).UTC().Format("2006-01-02T15:04:05.000Z")
	if _, err := tenantDB.Exec(
		`INSERT INTO orders (public_id, stage_id, branch_id, created_at)
		 VALUES ('lastmonthorder0000000001', 1, 1, ?)`, lastMonth,
	); err != nil {
		t.Fatalf("seed last month's order: %v", err)
	}

	inv := draftWithLine(t, s)
	if _, err := s.Finalise(ctx, inv.ID, 7); err != nil {
		t.Fatalf("Finalise with only last month's order at cap 1: %v", err)
	}
	var orders int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM orders").Scan(&orders); err != nil {
		t.Fatal(err)
	}
	if orders != 2 {
		t.Fatalf("orders = %d, want 2 (last month's + the new one)", orders)
	}
}
