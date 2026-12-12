package store_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// invoiceStore returns a Store over tenantDB with the given
// invoices/month limit in its limits snapshot (the shared newStore
// harness only sets MaxBranches, which would leave MaxInvoicesMonth at
// 0 and refuse every draft). MaxWorkOrdersMonth is generous so Finalise
// is not refused by the work-orders cap (D2) unless a test sets it.
func invoiceStore(t *testing.T, tenantDB *sql.DB, maxInvoicesMonth int) *store.Store {
	t.Helper()
	return store.NewStore(tenantDB, limits.Limits{
		MaxBranches: 3, MaxInvoicesMonth: maxInvoicesMonth, MaxWorkOrdersMonth: 500,
	})
}

// TestAddLineRejectsZeroQty is the brief's acceptance test (audit B3:
// empty name + qty 0 added a phantom 45.00 line in the demo).
func TestAddLineRejectsZeroQty(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	err = s.AddLine(ctx, inv.ID, store.LineInput{Label: "", Qty: 0, UnitPrice: 4500})
	if err == nil {
		t.Fatal("empty label with qty 0 accepted")
	}
}

// TestAddLineValidationRejectsBadLines pins the B3/B13 server-side
// guards individually: blank label, zero qty, negative qty (the demo
// accepted qty -100), and negative unit price are each rejected, and
// none of the refused lines is stored.
func TestAddLineValidationRejectsBadLines(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	bad := []struct {
		name string
		line store.LineInput
	}{
		{"blank label", store.LineInput{Label: "  ", Qty: 1, UnitPrice: 4500}},
		{"zero qty", store.LineInput{Label: "طباعة", Qty: 0, UnitPrice: 4500}},
		{"negative qty", store.LineInput{Label: "طباعة", Qty: -100, UnitPrice: 4500}},
		{"negative unit price", store.LineInput{Label: "طباعة", Qty: 1, UnitPrice: -1}},
	}
	for _, tc := range bad {
		if err := s.AddLine(ctx, inv.ID, tc.line); err == nil {
			t.Fatalf("%s accepted, want a validation error", tc.name)
		}
	}
	var count int
	if err := tenantDB.QueryRow(
		"SELECT COUNT(*) FROM invoice_lines WHERE invoice_id = ?", inv.ID,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("stored lines = %d, want 0 (refused lines must not be stored)", count)
	}
}

// TestInvoiceTotalsRecomputedFromLines: totals come from the stored
// lines only — line_total is computed server-side (qty × unit_price),
// and even tampering with the stored line_total column afterwards does
// not move the totals, because they are recomputed from qty and
// unit_price. VAT is 14% of the subtotal, rounded half up.
func TestInvoiceTotalsRecomputedFromLines(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)
	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "كروت شخصية", Qty: 2, UnitPrice: 4500}); err != nil {
		t.Fatalf("AddLine 1: %v", err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "فلاير", Qty: 3, UnitPrice: 1000}); err != nil {
		t.Fatalf("AddLine 2: %v", err)
	}

	// line_total was computed by the server, not taken from the caller.
	var storedTotal int64
	if err := tenantDB.QueryRow(
		"SELECT line_total FROM invoice_lines WHERE invoice_id = ? ORDER BY id LIMIT 1", inv.ID,
	).Scan(&storedTotal); err != nil {
		t.Fatal(err)
	}
	if storedTotal != 9000 {
		t.Fatalf("stored line_total = %d, want 9000 (2 × 4500)", storedTotal)
	}

	subtotal, vat, grand, err := s.InvoiceTotals(ctx, inv.ID)
	if err != nil {
		t.Fatalf("InvoiceTotals: %v", err)
	}
	// subtotal 9000+3000=12000, VAT 14% = 1680, grand 13680.
	if subtotal != 12000 || vat != 1680 || grand != 13680 {
		t.Fatalf("totals = %d/%d/%d, want 12000/1680/13680", subtotal, vat, grand)
	}

	// Tamper with the stored line_total: totals must not move.
	if _, err := tenantDB.Exec(
		"UPDATE invoice_lines SET line_total = 1 WHERE invoice_id = ?", inv.ID,
	); err != nil {
		t.Fatal(err)
	}
	subtotal, vat, grand, err = s.InvoiceTotals(ctx, inv.ID)
	if err != nil {
		t.Fatalf("InvoiceTotals after tamper: %v", err)
	}
	if subtotal != 12000 || vat != 1680 || grand != 13680 {
		t.Fatalf("totals after line_total tamper = %d/%d/%d, want unchanged 12000/1680/13680", subtotal, vat, grand)
	}
}

// TestCreateDraftRefusedAtInvoicesMonthLimit pins the MT7 delta:
// CreateDraft checks the tenant-wide invoices/month limit first and
// refuses with the limit's Arabic error when the month is full; the
// refused draft is not inserted.
func TestCreateDraftRefusedAtInvoicesMonthLimit(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 1)
	if _, err := s.CreateDraft(ctx, 1, 1); err != nil {
		t.Fatalf("first CreateDraft: %v", err)
	}
	_, err := s.CreateDraft(ctx, 1, 1)
	if err == nil {
		t.Fatal("second draft created past the invoices/month limit of 1")
	}
	if !strings.Contains(err.Error(), "الفواتير") || !strings.Contains(err.Error(), "(1)") {
		t.Fatalf("limit error %q does not name the invoices limit (1)", err.Error())
	}
	var count int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM invoices").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("invoices = %d, want 1 (the refused draft must not be inserted)", count)
	}
}

// TestCreateDraftShapeAndLineBranch: a draft starts in draft status in
// its creator's branch with a 24-char public id and no number yet, and
// its lines inherit the invoice's branch.
func TestCreateDraftShapeAndLineBranch(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatalf("create branch 2: %v", err)
	}
	inv, err := s.CreateDraft(ctx, 7, 2)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if inv.ID == 0 || len(inv.PublicID) != 24 {
		t.Fatalf("draft id/public_id = %d/%q, want a row id and 24-char public id", inv.ID, inv.PublicID)
	}
	if inv.Status != store.InvoiceStatusDraft {
		t.Fatalf("draft status = %q, want %q", inv.Status, store.InvoiceStatusDraft)
	}
	if inv.BranchID != 2 || inv.CreatedBy != 7 || inv.Number != "" {
		t.Fatalf("draft = %+v, want branch 2, creator 7, no number yet", inv)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "بنر", Qty: 1, UnitPrice: 10000}); err != nil {
		t.Fatalf("AddLine: %v", err)
	}
	var lineBranch int64
	if err := tenantDB.QueryRow(
		"SELECT branch_id FROM invoice_lines WHERE invoice_id = ?", inv.ID,
	).Scan(&lineBranch); err != nil {
		t.Fatal(err)
	}
	if lineBranch != 2 {
		t.Fatalf("line branch_id = %d, want 2 (the invoice's branch)", lineBranch)
	}
}

// TestAddLineUnknownInvoiceRejected: a line cannot be attached to an
// invoice that does not exist.
func TestAddLineUnknownInvoiceRejected(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)
	if err := s.AddLine(ctx, 9999, store.LineInput{Label: "طباعة", Qty: 1, UnitPrice: 4500}); err == nil {
		t.Fatal("line added to nonexistent invoice 9999")
	}
}

// TestFinaliseAssignsSequentialNumbersAndLogs: finalise locks the draft,
// assigns the next integer number per tenant (1, then 2), and writes one
// activity_log entry per finalise, in the same transaction.
func TestFinaliseAssignsSequentialNumbersAndLogs(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)

	first, err := s.CreateDraft(ctx, 7, 1)
	if err != nil {
		t.Fatalf("CreateDraft 1: %v", err)
	}
	second, err := s.CreateDraft(ctx, 7, 1)
	if err != nil {
		t.Fatalf("CreateDraft 2: %v", err)
	}
	for _, inv := range []store.Invoice{first, second} {
		if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "بند", Qty: 1, UnitPrice: 5000}); err != nil {
			t.Fatalf("AddLine: %v", err)
		}
	}

	got, err := s.Finalise(ctx, first.ID, 7)
	if err != nil {
		t.Fatalf("Finalise 1: %v", err)
	}
	if got.Status != store.InvoiceStatusFinalised || got.Number != "1" {
		t.Fatalf("finalised 1 = status %q number %q, want finalised/1", got.Status, got.Number)
	}
	got, err = s.Finalise(ctx, second.ID, 7)
	if err != nil {
		t.Fatalf("Finalise 2: %v", err)
	}
	if got.Number != "2" {
		t.Fatalf("finalised 2 number = %q, want 2", got.Number)
	}

	var logCount int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM activity_log").Scan(&logCount); err != nil {
		t.Fatal(err)
	}
	if logCount != 2 {
		t.Fatalf("activity_log rows = %d, want 2 (one per finalise)", logCount)
	}
}

// TestFinaliseDoubleRefusedAndLinesLocked: a second finalise is refused
// with ErrInvoiceAlreadyFinalised, keeps the original number, writes no
// duplicate log entry, and AddLine refuses on the finalised invoice.
func TestFinaliseDoubleRefusedAndLinesLocked(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)
	inv, err := s.CreateDraft(ctx, 7, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "بند", Qty: 1, UnitPrice: 5000}); err != nil {
		t.Fatalf("AddLine: %v", err)
	}
	if _, err := s.Finalise(ctx, inv.ID, 7); err != nil {
		t.Fatalf("Finalise: %v", err)
	}
	if _, err := s.Finalise(ctx, inv.ID, 7); !errors.Is(err, store.ErrInvoiceAlreadyFinalised) {
		t.Fatalf("double Finalise err = %v, want ErrInvoiceAlreadyFinalised", err)
	}
	var number string
	var logCount int
	if err := tenantDB.QueryRow(
		"SELECT COALESCE(number, '') FROM invoices WHERE id = ?", inv.ID,
	).Scan(&number); err != nil {
		t.Fatal(err)
	}
	if number != "1" {
		t.Fatalf("number after double finalise = %q, want still 1", number)
	}
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM activity_log").Scan(&logCount); err != nil {
		t.Fatal(err)
	}
	if logCount != 1 {
		t.Fatalf("activity_log rows = %d, want still 1", logCount)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "متأخر", Qty: 1, UnitPrice: 100}); err == nil {
		t.Fatal("AddLine on finalised invoice accepted")
	}
}

// TestInvoiceByPublicID: lookup by public ID round-trips the draft; an
// unknown public ID is ErrInvoiceNotFound (the handler maps it to 404).
func TestInvoiceByPublicID(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)
	inv, err := s.CreateDraft(ctx, 7, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	got, err := s.InvoiceByPublicID(ctx, inv.PublicID)
	if err != nil {
		t.Fatalf("InvoiceByPublicID: %v", err)
	}
	if got.ID != inv.ID || got.CreatedBy != 7 || got.BranchID != 1 || got.Status != store.InvoiceStatusDraft {
		t.Fatalf("InvoiceByPublicID = %+v, want id %d creator 7 branch 1 draft", got, inv.ID)
	}
	if _, err := s.InvoiceByPublicID(ctx, "000000000000000000000099"); !errors.Is(err, store.ErrInvoiceNotFound) {
		t.Fatalf("unknown public ID err = %v, want ErrInvoiceNotFound", err)
	}
}

// TestFinaliseEmptyDraftRefused (Task 17 review, Important 2): the
// store itself refuses to finalise a draft with zero lines —
// ErrInvoiceEmpty, no number burned, no activity_log entry, status
// stays draft. After adding a line the same draft finalises taking
// number 1, proving the refused attempt consumed nothing.
func TestFinaliseEmptyDraftRefused(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := invoiceStore(t, tenantDB, 500)
	inv, err := s.CreateDraft(ctx, 7, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := s.Finalise(ctx, inv.ID, 7); !errors.Is(err, store.ErrInvoiceEmpty) {
		t.Fatalf("empty Finalise err = %v, want ErrInvoiceEmpty", err)
	}
	var status, number string
	if err := tenantDB.QueryRow(
		"SELECT status, COALESCE(number, '') FROM invoices WHERE id = ?", inv.ID,
	).Scan(&status, &number); err != nil {
		t.Fatal(err)
	}
	if status != store.InvoiceStatusDraft || number != "" {
		t.Fatalf("invoice status/number = %q/%q, want draft/''", status, number)
	}
	var logCount int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM activity_log").Scan(&logCount); err != nil {
		t.Fatal(err)
	}
	if logCount != 0 {
		t.Fatalf("activity_log rows = %d, want 0", logCount)
	}

	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "بند", Qty: 1, UnitPrice: 5000}); err != nil {
		t.Fatalf("AddLine: %v", err)
	}
	got, err := s.Finalise(ctx, inv.ID, 7)
	if err != nil {
		t.Fatalf("Finalise after adding a line: %v", err)
	}
	if got.Status != store.InvoiceStatusFinalised || got.Number != "1" {
		t.Fatalf("finalised status/number = %q/%q, want finalised/1", got.Status, got.Number)
	}
}
