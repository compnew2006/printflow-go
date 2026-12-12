package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// TestWalletBalanceComputed is the brief's acceptance test: balance is
// opening + in - out, computed from movement rows, never stored.
func TestWalletBalanceComputed(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	w, err := s.AddWallet(ctx, store.Wallet{
		Name: "الخزنة الرئيسية", Kind: "cash", OpeningBalance: money.Piaster(100000), BranchID: 1,
	})
	if err != nil {
		t.Fatalf("AddWallet: %v", err)
	}
	if w.ID == 0 || w.PublicID == "" || w.CreatedAt == "" {
		t.Fatalf("AddWallet returned incomplete row: %+v", w)
	}
	if _, err := s.AddMovement(ctx, w.ID, store.Movement{
		Kind: "in", Amount: money.Piaster(50000), Label: "تحصيل", CreatedBy: 7,
	}); err != nil {
		t.Fatalf("AddMovement in: %v", err)
	}
	if _, err := s.AddMovement(ctx, w.ID, store.Movement{
		Kind: "out", Amount: money.Piaster(20000), Label: "مصروف", CreatedBy: 7,
	}); err != nil {
		t.Fatalf("AddMovement out: %v", err)
	}
	balance, err := s.WalletBalance(ctx, w.ID)
	if err != nil {
		t.Fatalf("WalletBalance: %v", err)
	}
	if balance != 130000 {
		t.Fatalf("balance = %d, want 130000 (100000 + 50000 - 20000)", balance)
	}
	wallets, total, err := s.ListWallets(ctx, store.BranchScope{BranchID: 1})
	if err != nil || len(wallets) != 1 {
		t.Fatalf("ListWallets: len=%d err=%v", len(wallets), err)
	}
	if wallets[0].Balance != 130000 || total != 130000 {
		t.Fatalf("listed balance/total = %d/%d, want 130000/130000", wallets[0].Balance, total)
	}
	if _, err := s.WalletBalance(ctx, 999999); !errors.Is(err, store.ErrWalletNotFound) {
		t.Fatalf("WalletBalance(unknown) err = %v, want ErrWalletNotFound", err)
	}
}

// TestExpenseWithWalletWritesMovement: an expense paid from a wallet
// writes the 'out' movement in the same transaction and the computed
// balance drops by the expense amount.
func TestExpenseWithWalletWritesMovement(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	w, err := s.AddWallet(ctx, store.Wallet{
		Name: "البنك", Kind: "bank", OpeningBalance: money.Piaster(100000), BranchID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.AddExpense(ctx, store.Expense{
		Label: "إيجار", Amount: money.Piaster(30000), WalletID: w.ID, CreatedBy: 7,
	})
	if err != nil {
		t.Fatalf("AddExpense with wallet: %v", err)
	}
	if e.WalletID != w.ID {
		t.Fatalf("expense WalletID = %d, want %d", e.WalletID, w.ID)
	}
	var kind string
	var amount, branchID int64
	if err := db.QueryRow(
		"SELECT kind, amount, branch_id FROM movements WHERE wallet_id = ?", w.ID,
	).Scan(&kind, &amount, &branchID); err != nil {
		t.Fatalf("movement row: %v", err)
	}
	if kind != "out" || amount != 30000 || branchID != 1 {
		t.Fatalf("movement = %s/%d/branch %d, want out/30000/1", kind, amount, branchID)
	}
	balance, err := s.WalletBalance(ctx, w.ID)
	if err != nil || balance != 70000 {
		t.Fatalf("balance = %d err=%v, want 70000", balance, err)
	}
}

// TestExpenseOverWalletBalanceRefused: insufficient balance and a
// nonexistent wallet are Arabic refusals storing NOTHING — no expense
// row, no movement.
func TestExpenseOverWalletBalanceRefused(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	w, err := s.AddWallet(ctx, store.Wallet{
		Name: "الخزنة", Kind: "cash", OpeningBalance: money.Piaster(10000), BranchID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.AddExpense(ctx, store.Expense{
		Label: "إيجار", Amount: money.Piaster(10001), WalletID: w.ID,
	})
	if !errors.Is(err, store.ErrInsufficientWalletBalance) {
		t.Fatalf("over-balance err = %v, want ErrInsufficientWalletBalance", err)
	}
	if !strings.Contains(err.Error(), "رصيد") {
		t.Fatalf("error = %q, want Arabic balance refusal", err)
	}
	_, err = s.AddExpense(ctx, store.Expense{
		Label: "إيجار", Amount: money.Piaster(100), WalletID: 999999,
	})
	if !errors.Is(err, store.ErrWalletNotFound) {
		t.Fatalf("nonexistent wallet err = %v, want ErrWalletNotFound", err)
	}
	var expenses, movements int
	if err := db.QueryRow("SELECT COUNT(*) FROM expenses").Scan(&expenses); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM movements").Scan(&movements); err != nil {
		t.Fatal(err)
	}
	if expenses != 0 || movements != 0 {
		t.Fatalf("stored expenses=%d movements=%d, want 0/0 after refusals", expenses, movements)
	}
	// Exactly-the-balance expense succeeds and drains the wallet to 0.
	if _, err := s.AddExpense(ctx, store.Expense{
		Label: "إيجار", Amount: money.Piaster(10000), WalletID: w.ID,
	}); err != nil {
		t.Fatalf("exact-balance expense: %v", err)
	}
	if balance, err := s.WalletBalance(ctx, w.ID); err != nil || balance != 0 {
		t.Fatalf("balance = %d err=%v, want 0", balance, err)
	}
}

// TestMovementValidation: amount <= 0, a bad kind, a blank label and a
// nonexistent wallet are refused and store nothing.
func TestMovementValidation(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	w, err := s.AddWallet(ctx, store.Wallet{Name: "الخزنة", Kind: "cash", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []store.Movement{
		{Kind: "in", Amount: 0, Label: "تحصيل"},
		{Kind: "in", Amount: -500, Label: "تحصيل"},
		{Kind: "sideways", Amount: 500, Label: "تحصيل"},
		{Kind: "", Amount: 500, Label: "تحصيل"},
		{Kind: "in", Amount: 500, Label: "   "},
	} {
		if _, err := s.AddMovement(ctx, w.ID, m); err == nil {
			t.Fatalf("movement %+v accepted", m)
		}
	}
	if _, err := s.AddMovement(ctx, 999999, store.Movement{
		Kind: "in", Amount: 500, Label: "تحصيل",
	}); !errors.Is(err, store.ErrWalletNotFound) {
		t.Fatalf("unknown wallet err = %v, want ErrWalletNotFound", err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM movements").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("movements = %d, want 0 after refusals", n)
	}
}

// TestWalletValidation: blank name/kind and a negative opening balance
// are refused.
func TestWalletValidation(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	for _, w := range []store.Wallet{
		{Name: "  ", Kind: "cash"},
		{Name: "الخزنة", Kind: " "},
		{Name: "الخزنة", Kind: "cash", OpeningBalance: -1},
	} {
		if _, err := s.AddWallet(ctx, w); err == nil {
			t.Fatalf("wallet %+v accepted", w)
		}
	}
}

// TestTreasuryBranchScoping: a movement (and wallet) in branch 2 is not
// listed for a branch 1 scope; the cross-branch scope sees both. The
// movement inherits its branch from its wallet.
func TestTreasuryBranchScoping(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	branch2, err := s.CreateBranch(ctx, "فرع تاني")
	if err != nil {
		t.Fatal(err)
	}
	w1, err := s.AddWallet(ctx, store.Wallet{
		Name: "خزنة الفرع الرئيسي", Kind: "cash", OpeningBalance: 1000, BranchID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	w2, err := s.AddWallet(ctx, store.Wallet{
		Name: "خزنة الفرع التاني", Kind: "cash", OpeningBalance: 2000, BranchID: branch2.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMovement(ctx, w1.ID, store.Movement{Kind: "in", Amount: 100, Label: "تحصيل رئيسي"}); err != nil {
		t.Fatal(err)
	}
	m2, err := s.AddMovement(ctx, w2.ID, store.Movement{Kind: "in", Amount: 200, Label: "تحصيل فرع تاني"})
	if err != nil {
		t.Fatal(err)
	}
	if m2.BranchID != branch2.ID {
		t.Fatalf("movement BranchID = %d, want %d (inherited from wallet)", m2.BranchID, branch2.ID)
	}

	movements, n, err := s.ListMovements(ctx, store.BranchScope{BranchID: 1}, 100, 0)
	if err != nil || n != 1 || len(movements) != 1 || movements[0].Label != "تحصيل رئيسي" {
		t.Fatalf("branch1 movements: n=%d %+v err=%v", n, movements, err)
	}
	wallets, total, err := s.ListWallets(ctx, store.BranchScope{BranchID: 1})
	if err != nil || len(wallets) != 1 || wallets[0].ID != w1.ID || total != 1100 {
		t.Fatalf("branch1 wallets: %+v total=%d err=%v", wallets, total, err)
	}

	movements, n, err = s.ListMovements(ctx, store.BranchScope{BranchID: 1, CrossBranch: true}, 100, 0)
	if err != nil || n != 2 || len(movements) != 2 {
		t.Fatalf("cross movements: n=%d len=%d err=%v", n, len(movements), err)
	}
	wallets, total, err = s.ListWallets(ctx, store.BranchScope{BranchID: 1, CrossBranch: true})
	if err != nil || len(wallets) != 2 || total != 3300 {
		t.Fatalf("cross wallets: len=%d total=%d err=%v", len(wallets), total, err)
	}
}

// TestTreasuryValidationErrorsAreTyped (Task 38): validation refusals
// carry store.ErrValidation via errors.Is and keep their exact Arabic
// message — handlers no longer substring-match the message text.
func TestTreasuryValidationErrorsAreTyped(t *testing.T) {
	st := newStore(t, openTenantDB(t))
	_, err := st.AddWallet(context.Background(), store.Wallet{Name: " ", Kind: "cash"})
	if !errors.Is(err, store.ErrValidation) {
		t.Fatalf("AddWallet blank name err = %v, want ErrValidation", err)
	}
	if err.Error() != "اسم المحفظة مطلوب" {
		t.Fatalf("message = %q, want exact Arabic message", err.Error())
	}
	_, err = st.AddExpense(context.Background(), store.Expense{Label: "", Amount: 100, CreatedBy: 1})
	if !errors.Is(err, store.ErrValidation) {
		t.Fatalf("AddExpense blank label err = %v, want ErrValidation", err)
	}
}
