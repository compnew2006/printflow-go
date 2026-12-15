package handler_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// EgyPrint gaps over HTTP: stock movement + ledger on the catalog
// page, supplier payment/adjustment, wallet transfer, expense
// categories + filter.

func newInventoryTreasuryServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	srv.UploadsDir = t.TempDir()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /catalog/papers", srv.CatalogPapersPage)
	mux.HandleFunc("POST /catalog/papers", srv.CatalogPaperCreate)
	mux.HandleFunc("POST /catalog/papers/{publicID}/edit", srv.CatalogPaperUpdate)
	mux.HandleFunc("POST /catalog/papers/{publicID}/stock-movement", srv.CatalogStockMovementCreate)
	mux.HandleFunc("GET /suppliers", srv.SuppliersList)
	mux.HandleFunc("POST /suppliers", srv.SupplierCreate)
	mux.HandleFunc("POST /suppliers/{publicID}/payment", srv.SupplierPaymentCreate)
	mux.HandleFunc("POST /suppliers/{publicID}/adjustment", srv.SupplierAdjustmentCreate)
	mux.HandleFunc("GET /treasury", srv.TreasuryList)
	mux.HandleFunc("POST /treasury/wallets", srv.TreasuryWalletCreate)
	mux.HandleFunc("POST /treasury/movements", srv.TreasuryMovementCreate)
	mux.HandleFunc("POST /treasury/transfer", srv.TreasuryTransferCreate)
	mux.HandleFunc("GET /expenses", srv.ExpensesList)
	mux.HandleFunc("POST /expenses", srv.ExpenseCreate)
	mux.HandleFunc("POST /expenses/categories", srv.ExpenseCategoryCreate)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func TestInventoryTreasuryGapsHTTP(t *testing.T) {
	ctx := context.Background()
	sqldb := openTestDB(t)
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	ts := newInventoryTreasuryServer(t, sqldb)
	cookie := loginSession(t, ts)

	// --- Catalog: create with unit/min_stock, stock movement, ledger.
	status, body, _ := getCustomers(t, ts, "/catalog/papers", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET catalog = %d; %s", status, body)
	}
	csrf := extractCSRFToken(t, body)
	status, body, location := postCustomerForm(t, ts, "/catalog/papers", url.Values{
		"csrf_token": {csrf}, "kind": {"كوشيه"}, "gsm": {"150"},
		"width_cm": {"70"}, "height_cm": {"100"}, "price_per_sheet": {"6.00"},
		"stock_sheets": {"100"}, "unit": {"ream"}, "min_stock": {"10"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/catalog/papers" {
		t.Fatalf("create paper = %d/%q; %s", status, location, body)
	}
	papers, err := st.ListPapers(ctx)
	if err != nil || len(papers) != 1 || papers[0].Unit != "ream" || papers[0].MinStock != 10 {
		t.Fatalf("papers = %+v err=%v", papers, err)
	}
	paper := papers[0]
	status, body, _ = postCustomerForm(t, ts, "/catalog/papers/"+paper.PublicID+"/stock-movement", url.Values{
		"csrf_token": {csrf}, "kind": {"out"}, "qty": {"30"}, "reason": {"تالف"},
	}, cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("stock out = %d; %s", status, body)
	}
	// Over-out is 422 and changes nothing.
	status, body, _ = postCustomerForm(t, ts, "/catalog/papers/"+paper.PublicID+"/stock-movement", url.Values{
		"csrf_token": {csrf}, "kind": {"out"}, "qty": {"71"}, "reason": {"زيادة"},
	}, cookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("over-out = %d, want 422; %s", status, body)
	}
	status, body, _ = getCustomers(t, ts, "/catalog/papers", cookie)
	if status != http.StatusOK || !strings.Contains(body, "حركات المخزون") ||
		!strings.Contains(body, "تالف") || !strings.Contains(body, "رزمة") {
		t.Fatalf("catalog ledger missing; %s", body)
	}

	// --- Wallets + transfer.
	w1, err := st.AddWallet(ctx, store.Wallet{Name: "خزنة", Kind: "cash", OpeningBalance: 100000, BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	w2, err := st.AddWallet(ctx, store.Wallet{Name: "بنك", Kind: "bank", OpeningBalance: 0, BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ = getCustomers(t, ts, "/treasury", cookie)
	csrf = extractCSRFToken(t, body)
	if !strings.Contains(body, `action="/treasury/transfer"`) {
		t.Fatalf("treasury transfer form missing; %s", body)
	}
	status, body, location = postCustomerForm(t, ts, "/treasury/transfer", url.Values{
		"csrf_token": {csrf}, "from_wallet": {w1.PublicID}, "to_wallet": {w2.PublicID},
		"amount": {"250.00"}, "label": {"إيداع"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/treasury" {
		t.Fatalf("transfer = %d/%q; %s", status, location, body)
	}
	if bal, _ := st.WalletBalance(ctx, w2.ID); bal != 25000 {
		t.Fatalf("bank balance = %d, want 25000", bal)
	}
	// Over-balance transfer 422, nothing moves.
	status, _, _ = postCustomerForm(t, ts, "/treasury/transfer", url.Values{
		"csrf_token": {csrf}, "from_wallet": {w1.PublicID}, "to_wallet": {w2.PublicID},
		"amount": {"9999.00"},
	}, cookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("over transfer = %d, want 422", status)
	}
	if bal, _ := st.WalletBalance(ctx, w1.ID); bal != 75000 {
		t.Fatalf("cash balance = %d, want 75000 unchanged", bal)
	}
	// Same-wallet transfer: blocked with the Arabic error, no
	// movements written, balance unchanged; the form warns upfront.
	_, body, _ = getCustomers(t, ts, "/treasury", cookie)
	if !strings.Contains(body, "ما ينفعش التحويل لنفس المحفظة") {
		t.Fatalf("transfer form missing same-wallet hint; %s", body)
	}
	var movementsBefore int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM movements`).Scan(&movementsBefore); err != nil {
		t.Fatal(err)
	}
	status, body, _ = postCustomerForm(t, ts, "/treasury/transfer", url.Values{
		"csrf_token": {csrf}, "from_wallet": {w1.PublicID}, "to_wallet": {w1.PublicID},
		"amount": {"10.00"},
	}, cookie)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "ما ينفعش تحوّل لنفس المحفظة") {
		t.Fatalf("same-wallet transfer = %d, want 422 Arabic error; %s", status, body)
	}
	var movementsAfter int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM movements`).Scan(&movementsAfter); err != nil {
		t.Fatal(err)
	}
	if movementsAfter != movementsBefore {
		t.Fatalf("same-wallet transfer wrote movements: %d -> %d", movementsBefore, movementsAfter)
	}
	if bal, _ := st.WalletBalance(ctx, w1.ID); bal != 75000 {
		t.Fatalf("cash balance after same-wallet refusal = %d, want 75000", bal)
	}

	// --- Supplier payment + adjustment note.
	sup, err := st.AddSupplier(ctx, store.Supplier{Name: "مورد الورق", Balance: money.Piaster(50000)})
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ = getCustomers(t, ts, "/suppliers", cookie)
	csrf = extractCSRFToken(t, body)
	if !strings.Contains(body, "/suppliers/"+sup.PublicID+"/payment") {
		t.Fatalf("supplier payment form missing; %s", body)
	}
	status, body, location = postCustomerForm(t, ts, "/suppliers/"+sup.PublicID+"/payment", url.Values{
		"csrf_token": {csrf}, "amount": {"200.00"}, "wallet": {w1.PublicID},
		"payment_method": {"cash"}, "reference": {"REC-1"}, "note": {"دفعة"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/suppliers" {
		t.Fatalf("supplier payment = %d/%q; %s", status, location, body)
	}
	status, body, _ = postCustomerForm(t, ts, "/suppliers/"+sup.PublicID+"/adjustment", url.Values{
		"csrf_token": {csrf}, "kind": {"credit_note"}, "amount": {"50.00"}, "note": {"مرتجع"},
	}, cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("adjustment = %d; %s", status, body)
	}
	got, err := st.SupplierByPublicID(ctx, sup.PublicID)
	if err != nil || got.Balance != 25000 {
		t.Fatalf("supplier balance = %d err=%v, want 25000", got.Balance, err)
	}
	if bal, _ := st.WalletBalance(ctx, w1.ID); bal != 55000 {
		t.Fatalf("cash after supplier payment = %d, want 55000", bal)
	}
	status, body, _ = getCustomers(t, ts, "/suppliers", cookie)
	if !strings.Contains(body, "CN-") || !strings.Contains(body, "مرتجع") {
		t.Fatalf("suppliers transactions missing; %s", body)
	}
	// Adjustment without note is 422.
	status, _, _ = postCustomerForm(t, ts, "/suppliers/"+sup.PublicID+"/adjustment", url.Values{
		"csrf_token": {csrf}, "kind": {"debit_note"}, "amount": {"10.00"}, "note": {""},
	}, cookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("blank-note adjustment = %d, want 422", status)
	}

	// --- Expense categories + filter.
	status, body, _ = getCustomers(t, ts, "/expenses", cookie)
	csrf = extractCSRFToken(t, body)
	if !strings.Contains(body, "إيجار") || !strings.Contains(body, `name="category"`) {
		t.Fatalf("expense categories missing; %s", body)
	}
	status, body, location = postCustomerForm(t, ts, "/expenses/categories", url.Values{
		"csrf_token": {csrf}, "name": {"ضيافة"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/expenses" {
		t.Fatalf("create category = %d/%q; %s", status, location, body)
	}
	cats, err := st.ListExpenseCategories(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var hospitality store.ExpenseCategory
	for _, c := range cats {
		if c.Name == "ضيافة" {
			hospitality = c
		}
	}
	if hospitality.ID == 0 {
		t.Fatal("ضيافة category not created")
	}
	status, body, _ = postCustomerForm(t, ts, "/expenses", url.Values{
		"csrf_token": {csrf}, "label": {"شاي وقهوة"}, "amount": {"80.00"},
		"wallet": {w1.PublicID}, "category": {hospitality.PublicID},
	}, cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("categorized expense = %d; %s", status, body)
	}
	status, body, _ = postCustomerForm(t, ts, "/expenses", url.Values{
		"csrf_token": {csrf}, "label": {"أدوات مكتبية"}, "amount": {"20.00"},
		"wallet": {w1.PublicID},
	}, cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("uncategorized expense = %d; %s", status, body)
	}
	status, body, _ = getCustomers(t, ts, "/expenses?category="+hospitality.PublicID, cookie)
	if status != http.StatusOK || !strings.Contains(body, "شاي وقهوة") ||
		strings.Contains(body, "أدوات مكتبية") || !strings.Contains(body, "80.00") {
		t.Fatalf("category filter wrong; %s", body)
	}
	status, body, _ = getCustomers(t, ts, "/expenses?category=none", cookie)
	if status != http.StatusOK || !strings.Contains(body, "أدوات مكتبية") ||
		strings.Contains(body, "شاي وقهوة") {
		t.Fatalf("uncategorized filter wrong; %s", body)
	}
}
