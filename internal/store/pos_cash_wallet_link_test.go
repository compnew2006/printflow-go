package store_test

import (
	"context"
	"errors"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// Instinct v0.6.3 warning on #256: the cash auto-link picked the
// branch's OLDEST wallet regardless of type, so on an existing
// branch whose oldest wallet is a bank account a cash sale landed
// in the bank. Cash auto-links ONLY to a cash-type wallet, and only
// when the choice is unambiguous (exactly one cash wallet); only
// bank wallets or several cash wallets leave it unlinked for an
// explicit owner choice (warning + checkout refusal already exist).
// An existing cash→bank link is flagged and refuses cash sales
// until explicitly re-linked to a cash wallet; old movements are
// never redistributed.

func cashMethod(t *testing.T, s *store.Store, sc store.BranchScope) store.POSPaymentMethod {
	t.Helper()
	methods, err := s.ListPOSPaymentMethods(context.Background(), sc)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range methods {
		if m.Kind == store.POSMethodCash {
			return m
		}
	}
	t.Fatal("no cash method")
	return store.POSPaymentMethod{}
}

func TestPOSCashAutoLinkSkipsOlderBankWallet(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}
	if _, err := db.Exec(`UPDATE pos_payment_methods SET wallet_id = NULL WHERE kind = 'cash'`); err != nil {
		t.Fatal(err)
	}
	// Oldest wallet is the bank; the cash drawer was added later.
	if _, err := s.AddWallet(ctx, store.Wallet{Name: "حساب البنك", Kind: "bank", BranchID: 1}); err != nil {
		t.Fatal(err)
	}
	drawer, err := s.AddWallet(ctx, store.Wallet{Name: "درج الكاشير", Kind: "cash", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := cashMethod(t, s, sc).WalletID; got != drawer.ID {
		t.Fatalf("cash auto-linked to wallet %d, want the cash drawer %d (not the older bank wallet)", got, drawer.ID)
	}
}

func TestPOSCashAutoLinkOnlyBankWalletStaysUnlinked(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}
	if _, err := db.Exec(`UPDATE pos_payment_methods SET wallet_id = NULL WHERE kind = 'cash'`); err != nil {
		t.Fatal(err)
	}
	bank, err := s.AddWallet(ctx, store.Wallet{Name: "حساب البنك", Kind: "bank", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
	}
	cash := cashMethod(t, s, sc)
	if cash.WalletID != 0 {
		t.Fatalf("cash auto-linked to wallet %d with only a bank wallet present, want unlinked for explicit choice", cash.WalletID)
	}
	// Explicitly linking cash to the bank wallet is refused too:
	// cash money must land in a cash drawer.
	if _, err := s.SetPOSPaymentMethodWallet(ctx, cash.PublicID, bank.ID, sc, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("explicit cash→bank link err = %v, want ErrValidation", err)
	}
	// The explicit choice: owner adds a cash wallet and links it.
	drawer, err := s.AddWallet(ctx, store.Wallet{Name: "خزنة المحل", Kind: "cash", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := s.SetPOSPaymentMethodWallet(ctx, cash.PublicID, drawer.ID, sc, 1)
	if err != nil {
		t.Fatalf("explicit cash→cash link: %v", err)
	}
	if updated.WalletID != drawer.ID {
		t.Fatalf("explicit link wallet = %d, want %d", updated.WalletID, drawer.ID)
	}
}

func TestPOSCashAutoLinkMultipleCashWalletsStaysUnlinked(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}
	if _, err := db.Exec(`UPDATE pos_payment_methods SET wallet_id = NULL WHERE kind = 'cash'`); err != nil {
		t.Fatal(err)
	}
	first, err := s.AddWallet(ctx, store.Wallet{Name: "خزنة أولى", Kind: "cash", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.AddWallet(ctx, store.Wallet{Name: "خزنة تانية", Kind: "cash", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
	}
	cash := cashMethod(t, s, sc)
	if cash.WalletID != 0 {
		t.Fatalf("cash auto-linked to wallet %d with two cash wallets present, want unlinked for explicit choice", cash.WalletID)
	}
	updated, err := s.SetPOSPaymentMethodWallet(ctx, cash.PublicID, second.ID, sc, 1)
	if err != nil {
		t.Fatalf("explicit choice of second drawer: %v", err)
	}
	if updated.WalletID != second.ID || updated.WalletID == first.ID {
		t.Fatalf("explicit link wallet = %d, want %d", updated.WalletID, second.ID)
	}
}

// TestPOSCashLinkedToBankRefusesSaleUntilRelinked: a pre-fix tenant
// whose cash method already points at a bank wallet (migration 078 /
// #256) must not silently keep selling into the bank. The sale is
// refused, nothing is stored, old bank movements stay exactly where
// they are, and an explicit re-link to a cash wallet unblocks it.
func TestPOSCashLinkedToBankRefusesSaleUntilRelinked(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}
	bank, err := s.AddWallet(ctx, store.Wallet{Name: "حساب البنك", Kind: "bank", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	drawer, err := s.AddWallet(ctx, store.Wallet{Name: "درج الكاشير", Kind: "cash", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Pre-fix state, written directly: cash → bank, with an old
	// movement already sitting in the bank wallet.
	if _, err := db.Exec(`UPDATE pos_payment_methods SET wallet_id = ? WHERE kind = 'cash'`, bank.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id)
		 VALUES (?, 'in', 12345, 'بيع كاش قديم', 1)`, bank.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
	}
	cash := cashMethod(t, s, sc)
	if cash.WalletID != bank.ID {
		t.Fatalf("EnsurePOSDefaults silently re-linked cash to %d, want the flagged bank link %d kept until explicit re-link", cash.WalletID, bank.ID)
	}
	terminals, err := s.ListPOSTerminals(ctx, sc)
	if err != nil || len(terminals) == 0 {
		t.Fatalf("terminals = %+v err %v", terminals, err)
	}
	shift, err := s.OpenPOSShift(ctx, terminals[0].PublicID, sc, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		CustomLabel: "بيع كاش", CustomUnitPrice: 5000, Qty: 1,
	}, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.POSCheckout(ctx, shift.PublicID, sc, cash.PublicID, 5700, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("cash checkout into bank wallet err = %v, want ErrValidation refusal", err)
	}
	count := func(q string, args ...any) int {
		var n int
		if err := db.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT COUNT(*) FROM pos_sales`); n != 0 {
		t.Fatalf("pos_sales after refusal = %d, want 0", n)
	}
	if n := count(`SELECT COUNT(*) FROM payments`); n != 0 {
		t.Fatalf("payments after refusal = %d, want 0", n)
	}
	if n := count(`SELECT COUNT(*) FROM movements WHERE wallet_id = ?`, bank.ID); n != 1 {
		t.Fatalf("bank movements after refusal = %d, want the 1 old movement untouched", n)
	}
	// Explicit re-link to the cash drawer; retry sells exactly once
	// into the drawer and the old bank movement is NOT redistributed.
	if _, err := s.SetPOSPaymentMethodWallet(ctx, cash.PublicID, drawer.ID, sc, 1); err != nil {
		t.Fatalf("explicit re-link to drawer: %v", err)
	}
	sale, _, err := s.POSCheckout(ctx, shift.PublicID, sc, cash.PublicID, 5700, 1)
	if err != nil {
		t.Fatalf("retry after re-link: %v", err)
	}
	if sale.Amount != 5700 {
		t.Fatalf("sale amount = %d, want 5700", sale.Amount)
	}
	if bal, err := s.WalletBalance(ctx, drawer.ID); err != nil || bal != 5700 {
		t.Fatalf("drawer balance = %d err %v, want 5700", bal, err)
	}
	if bal, err := s.WalletBalance(ctx, bank.ID); err != nil || bal != 12345 {
		t.Fatalf("bank balance = %d err %v, want 12345 (old movement not redistributed)", bal, err)
	}
}

// TestPOSCreateCashMethodWithBankWalletRefused: creating a cash
// method already linked to a bank wallet is refused up front, same
// rule as re-linking.
func TestPOSCreateCashMethodWithBankWalletRefused(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	bank, err := s.AddWallet(ctx, store.Wallet{Name: "حساب البنك", Kind: "bank", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreatePOSPaymentMethod(ctx, store.POSPaymentMethod{
		Name: "نقدي", Kind: store.POSMethodCash, BranchID: 1, WalletID: bank.ID,
	}, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("create cash method on bank wallet err = %v, want ErrValidation", err)
	}
}
