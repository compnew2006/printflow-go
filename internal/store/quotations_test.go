package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

func addQuote(t *testing.T, s *store.Store, name string, total int64, validUntil string) store.Quotation {
	t.Helper()
	q, err := s.AddQuotation(context.Background(), store.Quotation{
		CustomerName: name, Total: money.Piaster(total), ValidUntil: validUntil, BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatalf("AddQuotation(%q): %v", name, err)
	}
	return q
}

// B7: expired quotes must not count as open, in count or total.
func TestOpenCountExcludesExpired(t *testing.T) {
	ctx := context.Background()
	s := store.NewStore(openTenantDB(t), limits.Limits{MaxBranches: 3})
	addQuote(t, s, "عميل ساري", 100000, "2026-12-20")
	addQuote(t, s, "عميل منتهي", 50000, "2026-12-01")
	sc := store.BranchScope{BranchID: 1}
	count, err := s.OpenQuotationCount(ctx, sc, "2026-12-10")
	if err != nil || count != 1 {
		t.Fatalf("open count = %d, %v; want 1", count, err)
	}
	total, err := s.OpenQuotationTotal(ctx, sc, "2026-12-10")
	if err != nil || total != 100000 {
		t.Fatalf("open total = %d, %v; want 100000 (expired excluded)", total, err)
	}
	// Valid-until == today is still open.
	count, _ = s.OpenQuotationCount(ctx, sc, "2026-12-20")
	if count != 1 {
		t.Fatalf("open count on valid_until day = %d, want 1", count)
	}
	count, _ = s.OpenQuotationCount(ctx, sc, "2026-12-21")
	if count != 0 {
		t.Fatalf("open count day after = %d, want 0", count)
	}
}

func TestQuotationFiltersAndDisplayStatus(t *testing.T) {
	ctx := context.Background()
	s := store.NewStore(openTenantDB(t), limits.Limits{MaxBranches: 3})
	open := addQuote(t, s, "مفتوح", 1000, "2026-12-20")
	expired := addQuote(t, s, "منتهي", 2000, "2026-12-01")
	conv := addQuote(t, s, "اتحول", 3000, "2026-12-01") // converted wins over expiry
	if err := s.ConvertQuotation(ctx, conv.PublicID, 1, store.BranchScope{BranchID: 1}); err != nil {
		t.Fatal(err)
	}
	sc := store.BranchScope{BranchID: 1}
	cases := map[string]struct {
		wantID      string
		wantDisplay string
	}{
		"open":      {open.PublicID, "مفتوح"},
		"expired":   {expired.PublicID, "منتهي"},
		"converted": {conv.PublicID, "اتحوّل"},
	}
	for filter, want := range cases {
		rows, err := s.ListQuotations(ctx, sc, filter, "2026-12-10")
		if err != nil || len(rows) != 1 || rows[0].PublicID != want.wantID {
			t.Fatalf("filter %s = %+v, %v; want only %s", filter, rows, err, want.wantID)
		}
		if got := rows[0].DisplayStatus("2026-12-10"); got != want.wantDisplay {
			t.Fatalf("filter %s display = %q, want %q", filter, got, want.wantDisplay)
		}
	}
	all, err := s.ListQuotations(ctx, sc, "all", "2026-12-10")
	if err != nil || len(all) != 3 {
		t.Fatalf("all = %d, %v; want 3", len(all), err)
	}
	if _, err := s.ListQuotations(ctx, sc, "bogus", "2026-12-10"); err == nil {
		t.Fatal("bogus filter accepted")
	}
	if !expired.IsExpired("2026-12-10") || open.IsExpired("2026-12-10") {
		t.Fatal("IsExpired wrong")
	}
}

func TestQuotationConvertTwiceAndValidation(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxCustomers: 500})
	q := addQuote(t, s, "عميل", 1000, "2026-12-20")
	sc := store.BranchScope{BranchID: 1}
	if err := s.ConvertQuotation(ctx, q.PublicID, 7, sc); err != nil {
		t.Fatal(err)
	}
	err := s.ConvertQuotation(ctx, q.PublicID, 7, sc)
	if !errors.Is(err, store.ErrQuotationAlreadyConverted) || !strings.Contains(err.Error(), "اتحوّل") {
		t.Fatalf("double convert err = %v, want Arabic already-converted", err)
	}
	if err := s.ConvertQuotation(ctx, "nope", 7, sc); !errors.Is(err, store.ErrQuotationNotFound) {
		t.Fatalf("unknown convert err = %v", err)
	}
	// Activity log written once.
	var logs int
	if err := tenantDB.QueryRow(`SELECT COUNT(*) FROM activity_log WHERE action='quotation.convert'`).Scan(&logs); err != nil || logs != 1 {
		t.Fatalf("convert logs = %d, %v; want 1", logs, err)
	}
	// Validation: negative total, bad/missing date, blank name, unknown customer.
	for _, bad := range []store.Quotation{
		{CustomerName: "x", Total: -1, ValidUntil: "2026-12-20"},
		{CustomerName: "x", Total: 1, ValidUntil: ""},
		{CustomerName: "x", Total: 1, ValidUntil: "20/12/2026"},
		{CustomerName: " ", Total: 1, ValidUntil: "2026-12-20"},
		{CustomerID: 99999, CustomerName: "x", Total: 1, ValidUntil: "2026-12-20"},
	} {
		if _, err := s.AddQuotation(ctx, bad); err == nil {
			t.Fatalf("invalid quotation accepted: %+v", bad)
		}
	}
	var n int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM quotations WHERE status NOT IN ('saved','converted')").Scan(&n); err != nil || n != 0 {
		t.Fatalf("stored non saved/converted = %d, %v", n, err)
	}
	// Customer-linked: name snapshot filled from customer when omitted.
	cust, err := s.AddCustomer(ctx, store.Customer{Name: "عميل مسجل"})
	if err != nil {
		t.Fatal(err)
	}
	linked, err := s.AddQuotation(ctx, store.Quotation{CustomerID: cust.ID, Total: 500, ValidUntil: "2026-12-20"})
	if err != nil || linked.CustomerName != "عميل مسجل" || linked.Number == "" {
		t.Fatalf("linked = %+v, %v", linked, err)
	}
	// Delete + branch scope: other branch sees not-found.
	if err := s.DeleteQuotation(ctx, linked.PublicID, 7, store.BranchScope{BranchID: 2}); !errors.Is(err, store.ErrQuotationNotFound) {
		t.Fatalf("cross-branch delete err = %v, want not found", err)
	}
	if err := s.DeleteQuotation(ctx, linked.PublicID, 7, sc); err != nil {
		t.Fatal(err)
	}
	if err := tenantDB.QueryRow(`SELECT COUNT(*) FROM activity_log WHERE action='quotation.delete'`).Scan(&logs); err != nil || logs != 1 {
		t.Fatalf("delete logs = %d, %v; want 1", logs, err)
	}
}
