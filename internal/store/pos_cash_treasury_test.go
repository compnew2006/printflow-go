package store_test

import (
	"context"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// TestPOSSeededCashSaleLandsInTreasury is the walkthrough defect:
// a fresh tenant's seeded «كاش» method had no wallet linked, so a
// 57.00 cash sale never reached the treasury and there was no way
// to link it. The seeded cash method must be wallet-linked and the
// sale must write the treasury movement.
func TestPOSSeededCashSaleLandsInTreasury(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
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
	if cash.PublicID == "" {
		t.Fatal("no seeded cash method")
	}
	if cash.WalletID == 0 {
		t.Fatalf("seeded cash method %+v has no wallet linked", cash)
	}
	terminals, err := s.ListPOSTerminals(ctx, sc)
	if err != nil || len(terminals) != 1 {
		t.Fatalf("terminals = %+v err %v", terminals, err)
	}
	shift, err := s.OpenPOSShift(ctx, terminals[0].PublicID, sc, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	// 50.00 + 14% VAT = 57.00, the exact walkthrough amount.
	if err := s.POSAddLine(ctx, shift.PublicID, sc, store.POSLineInput{
		CustomLabel: "بيع كاش", CustomUnitPrice: 5000, Qty: 1,
	}, 1); err != nil {
		t.Fatal(err)
	}
	sale, _, err := s.POSCheckout(ctx, shift.PublicID, sc, cash.PublicID, 5700, 1)
	if err != nil {
		t.Fatal(err)
	}
	if sale.Amount != 5700 {
		t.Fatalf("sale amount = %d, want 5700", sale.Amount)
	}
	if bal, err := s.WalletBalance(ctx, cash.WalletID); err != nil || bal != 5700 {
		t.Fatalf("treasury wallet balance = %d err %v, want 5700", bal, err)
	}
	var movements int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM movements WHERE wallet_id = ? AND kind = 'in' AND amount = 5700`,
		cash.WalletID).Scan(&movements); err != nil || movements != 1 {
		t.Fatalf("treasury movements = %d err %v, want 1", movements, err)
	}
}

// TestPOSMethodWalletRelinkAndEnsureDefaults: an existing tenant
// whose cash method is unlinked gets it linked by EnsurePOSDefaults
// (first POS use), and staff can re-link any method to another
// wallet of the same branch — never across branches.
func TestPOSMethodWalletRelinkAndEnsureDefaults(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	sc := store.BranchScope{BranchID: 1}

	// Simulate the pre-fix tenant: cash method present, unlinked,
	// and a wallet the owner already uses.
	if _, err := db.Exec(`UPDATE pos_payment_methods SET wallet_id = NULL WHERE kind = 'cash'`); err != nil {
		t.Fatal(err)
	}
	owner, err := s.AddWallet(ctx, store.Wallet{Name: "نقدية المحل", Kind: "cash", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsurePOSDefaults(ctx, 1); err != nil {
		t.Fatal(err)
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
	if cash.WalletID == 0 {
		t.Fatalf("cash method still unlinked after EnsurePOSDefaults: %+v", cash)
	}

	// Re-link to the owner's wallet explicitly.
	updated, err := s.SetPOSPaymentMethodWallet(ctx, cash.PublicID, owner.ID, sc, 1)
	if err != nil {
		t.Fatal(err)
	}
	if updated.WalletID != owner.ID {
		t.Fatalf("relinked wallet = %d, want %d", updated.WalletID, owner.ID)
	}

	// A wallet from another branch is refused.
	branch2, err := s.CreateBranch(ctx, "فرع تاني")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.AddWallet(ctx, store.Wallet{Name: "خزنة فرع تاني", Kind: "cash", BranchID: branch2.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetPOSPaymentMethodWallet(ctx, cash.PublicID, other.ID, sc, 1); err == nil {
		t.Fatal("cross-branch wallet link accepted")
	}
	// Unknown method / wallet refused.
	if _, err := s.SetPOSPaymentMethodWallet(ctx, "nope", owner.ID, sc, 1); err == nil {
		t.Fatal("unknown method link accepted")
	}
	if _, err := s.SetPOSPaymentMethodWallet(ctx, cash.PublicID, 999999, sc, 1); err == nil {
		t.Fatal("unknown wallet link accepted")
	}
}
