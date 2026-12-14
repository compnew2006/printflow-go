package store_test

import (
	"context"
	"errors"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// EgyPrint gaps: inventory unit + stock ledger on papers/branch_stock,
// supplier payments/adjustments, wallet transfer, expense categories.

func TestPaperUnitAndStockMovementLedger(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	if err := s.AddPaperWithBranchStock(ctx, store.Paper{
		Kind: "كوشيه", GSM: 150, WidthMM: 700, HeightMM: 1000,
		PricePerSheet: 600, StockSheets: 100, Unit: "ream",
	}, 1); err != nil {
		t.Fatalf("AddPaperWithBranchStock: %v", err)
	}
	papers, err := s.ListPapers(ctx)
	if err != nil || len(papers) != 1 || papers[0].Unit != "ream" {
		t.Fatalf("papers = %+v, %v; want unit ream", papers, err)
	}
	// Opening stock is ledgered.
	moves, total, err := s.ListStockMovements(ctx, store.BranchScope{BranchID: 1}, 50, 0)
	if err != nil || total != 1 || len(moves) != 1 || moves[0].Kind != store.StockOpening || moves[0].Delta != 100 || moves[0].BalanceAfter != 100 {
		t.Fatalf("opening ledger = %+v total=%d err=%v", moves, total, err)
	}
	// Manual out + adjustment.
	if _, err := s.RecordStockMovement(ctx, store.StockMovement{
		PaperID: papers[0].ID, BranchID: 1, Kind: store.StockOut, Delta: -30, Reason: "تالف", CreatedBy: 7,
	}); err != nil {
		t.Fatalf("stock out: %v", err)
	}
	if _, err := s.RecordStockMovement(ctx, store.StockMovement{
		PaperID: papers[0].ID, BranchID: 1, Kind: store.StockAdjustment, Delta: 5, Reason: "جرد", CreatedBy: 7,
	}); err != nil {
		t.Fatalf("stock adjustment: %v", err)
	}
	if got := stockQty(t, db, papers[0].ID, 1); got != 75 {
		t.Fatalf("branch_stock = %d, want 75", got)
	}
	papers, _ = s.ListPapers(ctx)
	if papers[0].StockSheets != 75 {
		t.Fatalf("display total = %d, want 75", papers[0].StockSheets)
	}
	// Over-out refused atomically: no ledger row, balance unchanged.
	if _, err := s.RecordStockMovement(ctx, store.StockMovement{
		PaperID: papers[0].ID, BranchID: 1, Kind: store.StockOut, Delta: -76, Reason: "زيادة",
	}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("over-out err = %v, want ErrValidation", err)
	}
	if got := stockQty(t, db, papers[0].ID, 1); got != 75 {
		t.Fatalf("after refused out stock = %d, want 75", got)
	}
	// Sign/kind mismatch and blank reason refused.
	for _, m := range []store.StockMovement{
		{PaperID: papers[0].ID, BranchID: 1, Kind: store.StockIn, Delta: -1, Reason: "x"},
		{PaperID: papers[0].ID, BranchID: 1, Kind: store.StockAdjustment, Delta: 0, Reason: "x"},
		{PaperID: papers[0].ID, BranchID: 1, Kind: store.StockIn, Delta: 1, Reason: " "},
		{PaperID: papers[0].ID, BranchID: 1, Kind: "bogus", Delta: 1, Reason: "x"},
	} {
		if _, err := s.RecordStockMovement(ctx, m); !errors.Is(err, store.ErrValidation) {
			t.Fatalf("movement %+v err = %v, want ErrValidation", m, err)
		}
	}
	// Bad unit refused; empty unit defaults to sheet.
	if err := s.AddPaper(ctx, store.Paper{Kind: "دوبلكس", GSM: 350, WidthMM: 700, HeightMM: 1000, Unit: "parsec"}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("bad unit err = %v, want ErrValidation", err)
	}
	// TransferStock writes paired ledger rows.
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatal(err)
	}
	if err := s.TransferStock(ctx, papers[0].ID, 1, 2, 25); err != nil {
		t.Fatalf("TransferStock: %v", err)
	}
	moves, total, err = s.ListStockMovements(ctx, store.BranchScope{CrossBranch: true}, 50, 0)
	if err != nil || total != 5 {
		t.Fatalf("ledger total = %d err=%v, want 5 (opening,out,adj,transfer x2)", total, err)
	}
	var out, in int
	for _, m := range moves {
		if m.Kind == store.StockTransferOut && m.Delta == -25 && m.BranchID == 1 && m.BalanceAfter == 50 {
			out++
		}
		if m.Kind == store.StockTransferIn && m.Delta == 25 && m.BranchID == 2 && m.BalanceAfter == 25 {
			in++
		}
	}
	if out != 1 || in != 1 {
		t.Fatalf("transfer ledger out/in = %d/%d in %+v", out, in, moves)
	}
	// Branch scope hides other branch rows.
	_, total, err = s.ListStockMovements(ctx, store.BranchScope{BranchID: 2}, 50, 0)
	if err != nil || total != 1 {
		t.Fatalf("branch2 ledger total = %d err=%v, want 1", total, err)
	}
}

func TestSupplierPaymentAndAdjustmentNotes(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	sup, err := s.AddSupplier(ctx, store.Supplier{Name: "مورد الورق", Balance: 100000})
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.AddWallet(ctx, store.Wallet{Name: "الخزنة", Kind: "cash", OpeningBalance: 60000, BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Payment from wallet: balance owed drops, wallet drops, txn recorded.
	txn, err := s.PaySupplier(ctx, store.SupplierPayment{
		SupplierID: sup.ID, Amount: 40000, WalletID: w.ID, Note: "دفعة أولى", CreatedBy: 7, BranchID: 1,
	})
	if err != nil {
		t.Fatalf("PaySupplier: %v", err)
	}
	if txn.Kind != store.SupplierPaymentKind || txn.BalanceDelta != -40000 {
		t.Fatalf("txn = %+v", txn)
	}
	got, err := s.SupplierByPublicID(ctx, sup.PublicID)
	if err != nil || got.Balance != 60000 {
		t.Fatalf("supplier balance = %d err=%v, want 60000", got.Balance, err)
	}
	if bal, _ := s.WalletBalance(ctx, w.ID); bal != 20000 {
		t.Fatalf("wallet = %d, want 20000", bal)
	}
	// Over-wallet payment refused atomically.
	if _, err := s.PaySupplier(ctx, store.SupplierPayment{SupplierID: sup.ID, Amount: 20001, WalletID: w.ID, BranchID: 1}); !errors.Is(err, store.ErrInsufficientWalletBalance) {
		t.Fatalf("over-wallet err = %v", err)
	}
	got, _ = s.SupplierByPublicID(ctx, sup.PublicID)
	if got.Balance != 60000 {
		t.Fatalf("balance after refused = %d, want 60000", got.Balance)
	}
	// Wallet-less payment allowed (recorded, no movement).
	if _, err := s.PaySupplier(ctx, store.SupplierPayment{SupplierID: sup.ID, Amount: 10000, BranchID: 1}); err != nil {
		t.Fatalf("wallet-less payment: %v", err)
	}
	// Credit note reduces owed; debit note increases; note required.
	if _, err := s.AddSupplierAdjustment(ctx, store.SupplierAdjustment{
		SupplierID: sup.ID, Kind: store.SupplierCreditNote, Amount: 5000, Note: "مرتجع", BranchID: 1,
	}); err != nil {
		t.Fatalf("credit note: %v", err)
	}
	if _, err := s.AddSupplierAdjustment(ctx, store.SupplierAdjustment{
		SupplierID: sup.ID, Kind: store.SupplierDebitNote, Amount: 2000, Note: "فرق سعر", BranchID: 1,
	}); err != nil {
		t.Fatalf("debit note: %v", err)
	}
	if _, err := s.AddSupplierAdjustment(ctx, store.SupplierAdjustment{
		SupplierID: sup.ID, Kind: store.SupplierCreditNote, Amount: 100, Note: " ", BranchID: 1,
	}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("blank-note err = %v, want ErrValidation", err)
	}
	got, _ = s.SupplierByPublicID(ctx, sup.PublicID)
	if got.Balance != 47000 { // 60000-10000-5000+2000
		t.Fatalf("final balance = %d, want 47000", got.Balance)
	}
	txns, err := s.ListSupplierTransactions(ctx, 50)
	if err != nil || len(txns) != 4 {
		t.Fatalf("txns = %d err=%v, want 4", len(txns), err)
	}
	if txns[0].SupplierName != "مورد الورق" {
		t.Fatalf("txn supplier name = %q", txns[0].SupplierName)
	}
	var movements int
	if err := db.QueryRow(`SELECT COUNT(*) FROM movements`).Scan(&movements); err != nil || movements != 1 {
		t.Fatalf("wallet movements = %d err=%v, want 1", movements, err)
	}
	// Unknown supplier / non-positive amount.
	if _, err := s.PaySupplier(ctx, store.SupplierPayment{SupplierID: 999999, Amount: 100, BranchID: 1}); !errors.Is(err, store.ErrSupplierNotFound) {
		t.Fatalf("unknown supplier err = %v", err)
	}
	if _, err := s.PaySupplier(ctx, store.SupplierPayment{SupplierID: sup.ID, Amount: 0, BranchID: 1}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("zero payment err = %v", err)
	}
}

func TestWalletTransferAtomicPairedGuarded(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	a, err := s.AddWallet(ctx, store.Wallet{Name: "خزنة", Kind: "cash", OpeningBalance: 100000, BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.AddWallet(ctx, store.Wallet{Name: "بنك", Kind: "bank", OpeningBalance: 5000, BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	tr, err := s.TransferWallet(ctx, store.WalletTransfer{
		FromWalletID: a.ID, ToWalletID: b.ID, Amount: 30000, Label: "إيداع بنكي", CreatedBy: 7,
	})
	if err != nil {
		t.Fatalf("TransferWallet: %v", err)
	}
	if tr.TransferID == "" || tr.OutMovementID == 0 || tr.InMovementID == 0 || tr.OutMovementID == tr.InMovementID {
		t.Fatalf("transfer = %+v", tr)
	}
	if bal, _ := s.WalletBalance(ctx, a.ID); bal != 70000 {
		t.Fatalf("from balance = %d, want 70000", bal)
	}
	if bal, _ := s.WalletBalance(ctx, b.ID); bal != 35000 {
		t.Fatalf("to balance = %d, want 35000", bal)
	}
	// Paired rows share transfer_id.
	var paired int
	if err := db.QueryRow(`SELECT COUNT(*) FROM movements WHERE transfer_id = ?`, tr.TransferID).Scan(&paired); err != nil || paired != 2 {
		t.Fatalf("paired movements = %d err=%v, want 2", paired, err)
	}
	// Insufficient: nothing written.
	if _, err := s.TransferWallet(ctx, store.WalletTransfer{FromWalletID: a.ID, ToWalletID: b.ID, Amount: 70001}); !errors.Is(err, store.ErrInsufficientWalletBalance) {
		t.Fatalf("insufficient err = %v", err)
	}
	// Same wallet / unknown / zero refused, nothing written.
	for _, tc := range []store.WalletTransfer{
		{FromWalletID: a.ID, ToWalletID: a.ID, Amount: 100},
		{FromWalletID: a.ID, ToWalletID: b.ID, Amount: 0},
	} {
		if _, err := s.TransferWallet(ctx, tc); !errors.Is(err, store.ErrValidation) {
			t.Fatalf("transfer %+v err = %v, want ErrValidation", tc, err)
		}
	}
	if _, err := s.TransferWallet(ctx, store.WalletTransfer{FromWalletID: a.ID, ToWalletID: 999999, Amount: 100}); !errors.Is(err, store.ErrWalletNotFound) {
		t.Fatalf("unknown to err = %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM movements`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("movements = %d err=%v, want exactly the paired 2", n, err)
	}
	if bal, _ := s.WalletBalance(ctx, a.ID); bal != 70000 {
		t.Fatalf("from balance after refusals = %d, want 70000", bal)
	}
}

func TestExpenseCategoriesAndFilter(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	cats, err := s.ListExpenseCategories(ctx)
	if err != nil || len(cats) == 0 {
		t.Fatalf("seeded categories = %+v err=%v, want defaults", cats, err)
	}
	rent, err := s.AddExpenseCategory(ctx, "إيجار إضافي")
	if err != nil {
		t.Fatalf("AddExpenseCategory: %v", err)
	}
	if _, err := s.AddExpenseCategory(ctx, "إيجار إضافي"); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("duplicate category err = %v, want ErrValidation", err)
	}
	if _, err := s.AddExpenseCategory(ctx, "  "); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("blank category err = %v", err)
	}
	w, err := s.AddWallet(ctx, store.Wallet{Name: "خزنة", Kind: "cash", OpeningBalance: 1000000, BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddExpense(ctx, store.Expense{Label: "إيجار المحل", Amount: 50000, WalletID: w.ID, CategoryID: rent.ID}); err != nil {
		t.Fatalf("categorized expense: %v", err)
	}
	if _, err := s.AddExpense(ctx, store.Expense{Label: "أدوات", Amount: money.Piaster(7000), WalletID: w.ID}); err != nil {
		t.Fatalf("uncategorized expense: %v", err)
	}
	if _, err := s.AddExpense(ctx, store.Expense{Label: "x", Amount: 100, WalletID: w.ID, CategoryID: 999999}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("unknown category err = %v, want ErrValidation", err)
	}
	sc := store.BranchScope{BranchID: 1}
	all, total, sum, err := s.ListExpenses(ctx, sc, 20, 0)
	if err != nil || total != 2 || sum != 57000 || len(all) != 2 {
		t.Fatalf("all expenses total=%d sum=%d err=%v", total, sum, err)
	}
	filtered, total, sum, err := s.ListExpensesByCategory(ctx, sc, rent.ID, 20, 0)
	if err != nil || total != 1 || sum != 50000 || len(filtered) != 1 || filtered[0].CategoryName != "إيجار إضافي" || filtered[0].CategoryID != rent.ID {
		t.Fatalf("filtered = %+v total=%d sum=%d err=%v", filtered, total, sum, err)
	}
	// CategoryID 0 in the filter = uncategorized only.
	uncat, total, _, err := s.ListExpensesByCategory(ctx, sc, 0, 20, 0)
	if err != nil || total != 1 || len(uncat) != 1 || uncat[0].Label != "أدوات" {
		t.Fatalf("uncategorized = %+v total=%d err=%v", uncat, total, err)
	}
	byPublic, err := s.ExpenseCategoryByPublicID(ctx, rent.PublicID)
	if err != nil || byPublic.ID != rent.ID {
		t.Fatalf("by public id = %+v err=%v", byPublic, err)
	}
}
