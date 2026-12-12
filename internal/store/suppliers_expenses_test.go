package store_test

import (
	"context"
	"strings"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// TestExpenseRejectsNegativeAmount is the brief's acceptance test: a
// negative (or zero) expense is refused, with an Arabic error, and
// nothing is stored.
func TestExpenseRejectsNegativeAmount(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	for _, amount := range []money.Piaster{-500, 0} {
		_, err := s.AddExpense(ctx, store.Expense{Label: "كهرباء", Amount: amount})
		if err == nil {
			t.Fatalf("expense amount %d accepted", amount)
		}
		if !strings.Contains(err.Error(), "أكبر من صفر") {
			t.Fatalf("error = %q, want Arabic amount error", err)
		}
	}
	_, n, total, err := s.ListExpenses(ctx, store.BranchScope{CrossBranch: true}, 20, 0)
	if err != nil || n != 0 || total != 0 {
		t.Fatalf("after rejects: n=%d total=%d err=%v, want empty", n, total, err)
	}
}

// TestExpenseRejectsBlankLabel: a blank/whitespace label is refused.
func TestExpenseRejectsBlankLabel(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	for _, label := range []string{"", "   "} {
		if _, err := s.AddExpense(ctx, store.Expense{Label: label, Amount: 100}); err == nil {
			t.Fatalf("blank label %q accepted", label)
		}
	}
}

// TestAddAndListExpenses: happy path — expenses list newest first,
// paginated, with the total amount across all rows (not just the page).
func TestAddAndListExpenses(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	for _, e := range []store.Expense{
		{Label: "كهرباء", Amount: 150050, CreatedBy: 7},
		{Label: "إيجار", Amount: 500000, CreatedBy: 7},
		{Label: "حبر", Amount: 25025, CreatedBy: 7},
	} {
		got, err := s.AddExpense(ctx, e)
		if err != nil {
			t.Fatalf("AddExpense(%+v): %v", e, err)
		}
		if got.ID == 0 || got.PublicID == "" || got.CreatedAt == "" || got.SpentAt == "" {
			t.Fatalf("AddExpense returned incomplete row: %+v", got)
		}
		if got.WalletID != 0 {
			t.Fatalf("WalletID = %d, want 0 (no wallet until Task 25)", got.WalletID)
		}
	}
	page1, n, total, err := s.ListExpenses(ctx, store.BranchScope{CrossBranch: true}, 2, 0)
	if err != nil || n != 3 || len(page1) != 2 {
		t.Fatalf("page1: n=%d len=%d err=%v", n, len(page1), err)
	}
	if total != 675075 {
		t.Fatalf("total = %d, want 675075 piasters (all rows)", total)
	}
	if page1[0].Label != "حبر" || page1[1].Label != "إيجار" {
		t.Fatalf("not newest first: %+v", page1)
	}
	page2, _, _, err := s.ListExpenses(ctx, store.BranchScope{CrossBranch: true}, 2, 2)
	if err != nil || len(page2) != 1 || page2[0].Label != "كهرباء" {
		t.Fatalf("page2: %+v err=%v", page2, err)
	}
	// limit <= 0 falls back, never "no limit".
	all, _, _, err := s.ListExpenses(ctx, store.BranchScope{CrossBranch: true}, 0, -1)
	if err != nil || len(all) != 3 {
		t.Fatalf("fallback page: len=%d err=%v", len(all), err)
	}
}

// TestAddSupplierBlankNameRefused mirrors customers.
func TestAddSupplierBlankNameRefused(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	for _, name := range []string{"", "   "} {
		if _, err := s.AddSupplier(ctx, store.Supplier{Name: name}); err == nil {
			t.Fatalf("blank supplier name %q accepted", name)
		}
	}
}

// TestListSuppliersTotalOwed: positive balance = owed TO the supplier;
// total owed sums positive balances only (a prepaid/credit supplier
// does not offset what is owed to others — customers convention).
func TestListSuppliersTotalOwed(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	for _, sup := range []store.Supplier{
		{Name: "مورد ورق", Phone: "01000000001", Balance: 2000000},
		{Name: "مورد أحبار", Balance: 1350000},
		{Name: "مورد مدفوع مقدمًا", Balance: -50000},
	} {
		got, err := s.AddSupplier(ctx, sup)
		if err != nil {
			t.Fatalf("AddSupplier(%+v): %v", sup, err)
		}
		if got.ID == 0 || got.PublicID == "" || got.CreatedAt == "" {
			t.Fatalf("AddSupplier returned incomplete row: %+v", got)
		}
	}
	suppliers, n, owed, err := s.ListSuppliers(ctx, 20, 0)
	if err != nil || n != 3 || len(suppliers) != 3 {
		t.Fatalf("list: n=%d len=%d err=%v", n, len(suppliers), err)
	}
	if owed != 3350000 {
		t.Fatalf("total owed = %d, want 3350000 piasters (33,500 EGP, positives only)", owed)
	}
	page, _, _, err := s.ListSuppliers(ctx, 2, 2)
	if err != nil || len(page) != 1 {
		t.Fatalf("page2: len=%d err=%v", len(page), err)
	}
}

// TestListExpensesBranchScope: visibility follows the wallet's branch;
// a wallet-less expense is tenant-level (cross-branch only). Count and
// total cover the visible set only — the reports rule
// (summaryExpenses), so page and report agree.
func TestListExpensesBranchScope(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	branch2, err := s.CreateBranch(ctx, "فرع تاني")
	if err != nil {
		t.Fatal(err)
	}
	w1, err := s.AddWallet(ctx, store.Wallet{
		Name: "خزنة رئيسية", Kind: "cash", OpeningBalance: 100000, BranchID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	w2, err := s.AddWallet(ctx, store.Wallet{
		Name: "خزنة الفرع التاني", Kind: "cash", OpeningBalance: 100000, BranchID: branch2.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []store.Expense{
		{Label: "فرعي", Amount: 10000, WalletID: w1.ID},
		{Label: "فرع تاني", Amount: 20000, WalletID: w2.ID},
		{Label: "بلا محفظة", Amount: 30000},
	} {
		if _, err := s.AddExpense(ctx, e); err != nil {
			t.Fatalf("AddExpense(%q): %v", e.Label, err)
		}
	}

	own, n, total, err := s.ListExpenses(ctx, store.BranchScope{BranchID: 1}, 20, 0)
	if err != nil || n != 1 || total != 10000 || len(own) != 1 || own[0].Label != "فرعي" {
		t.Fatalf("branch1: n=%d total=%d rows=%+v err=%v, want only فرعي/10000", n, total, own, err)
	}
	other, n, total, err := s.ListExpenses(ctx, store.BranchScope{BranchID: branch2.ID}, 20, 0)
	if err != nil || n != 1 || total != 20000 || len(other) != 1 || other[0].Label != "فرع تاني" {
		t.Fatalf("branch2: n=%d total=%d rows=%+v err=%v, want only فرع تاني/20000", n, total, other, err)
	}
	all, n, total, err := s.ListExpenses(ctx, store.BranchScope{CrossBranch: true}, 20, 0)
	if err != nil || n != 3 || total != 60000 || len(all) != 3 {
		t.Fatalf("cross: n=%d total=%d len=%d err=%v, want 3/60000 incl. wallet-less", n, total, len(all), err)
	}
}
