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

// newTreasuryServer wires the Task 25 routes (plus expenses, for the
// wallet picker) the way cmd/server/main.go does.
func newTreasuryServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /treasury", srv.TreasuryList)
	mux.HandleFunc("POST /treasury/wallets", srv.TreasuryWalletCreate)
	mux.HandleFunc("POST /treasury/movements", srv.TreasuryMovementCreate)
	mux.HandleFunc("GET /expenses", srv.ExpensesList)
	mux.HandleFunc("POST /expenses", srv.ExpenseCreate)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// TestTreasuryAnonymousRedirects: anonymous GET /treasury -> 302 login.
func TestTreasuryAnonymousRedirects(t *testing.T) {
	ts := newTreasuryServer(t, openTestDB(t))
	status, _, location := getCustomers(t, ts, "/treasury", nil)
	if status != http.StatusFound || !strings.Contains(location, "/login") {
		t.Fatalf("anonymous GET /treasury = %d -> %q, want 302 /login", status, location)
	}
}

// TestTreasuryCreateWalletAndMovement: create a wallet (opening balance
// parsed strictly EGP->piasters) and movements via POST; the page shows
// the computed balance and total; invalid amounts/kinds are 422 Arabic
// and store nothing.
func TestTreasuryCreateWalletAndMovement(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTreasuryServer(t, sqldb)
	cookie := loginSession(t, ts)

	status, body, _ := getCustomers(t, ts, "/treasury", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /treasury status = %d, want 200; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)

	status, body, location := postCustomerForm(t, ts, "/treasury/wallets", url.Values{
		"csrf_token":      {csrf},
		"name":            {"الخزنة الرئيسية"},
		"kind":            {"cash"},
		"opening_balance": {"1000.50"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/treasury?msg=created" {
		t.Fatalf("create wallet = %d/%q, want 303 /treasury; body: %s", status, location, body)
	}
	var opening int64
	var walletPublicID string
	if err := sqldb.QueryRow(
		"SELECT opening_balance, public_id FROM wallets WHERE name = 'الخزنة الرئيسية'",
	).Scan(&opening, &walletPublicID); err != nil {
		t.Fatal(err)
	}
	if opening != 100050 {
		t.Fatalf("opening_balance = %d piasters, want 100050", opening)
	}

	for _, form := range []url.Values{
		{"csrf_token": {csrf}, "wallet": {walletPublicID}, "kind": {"in"}, "amount": {"500"}, "label": {"تحصيل"}},
		{"csrf_token": {csrf}, "wallet": {walletPublicID}, "kind": {"out"}, "amount": {"200.25"}, "label": {"مصروف"}},
	} {
		status, body, location = postCustomerForm(t, ts, "/treasury/movements", form, cookie)
		if status != http.StatusSeeOther || location != "/treasury" {
			t.Fatalf("create movement %v = %d/%q, want 303 /treasury; body: %s", form, status, location, body)
		}
	}

	status, body, _ = getCustomers(t, ts, "/treasury", cookie)
	// 1000.50 + 500 - 200.25 = 1300.25 computed, shown as wallet balance
	// and as the total.
	if status != http.StatusOK || !strings.Contains(body, "الخزنة الرئيسية") ||
		!strings.Contains(body, "1300.25") || !strings.Contains(body, "تحصيل") {
		t.Fatalf("GET /treasury status = %d, want 200 with wallet + computed 1300.25; body: %s", status, body)
	}

	for _, form := range []url.Values{
		{"csrf_token": {csrf}, "wallet": {walletPublicID}, "kind": {"in"}, "amount": {"abc"}, "label": {"تحصيل"}},
		{"csrf_token": {csrf}, "wallet": {walletPublicID}, "kind": {"in"}, "amount": {"-5"}, "label": {"تحصيل"}},
		{"csrf_token": {csrf}, "wallet": {walletPublicID}, "kind": {"in"}, "amount": {"0"}, "label": {"تحصيل"}},
		{"csrf_token": {csrf}, "wallet": {walletPublicID}, "kind": {"sideways"}, "amount": {"5"}, "label": {"تحصيل"}},
		{"csrf_token": {csrf}, "wallet": {"does-not-exist"}, "kind": {"in"}, "amount": {"5"}, "label": {"تحصيل"}},
		{"csrf_token": {csrf}, "name": {"  "}, "kind": {"cash"}, "opening_balance": {"10"}},
	} {
		path := "/treasury/movements"
		if form.Has("name") {
			path = "/treasury/wallets"
		}
		status, body, _ = postCustomerForm(t, ts, path, form, cookie)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("invalid POST %s %v status = %d, want 422; body: %s", path, form, status, body)
		}
	}
	var movements, wallets int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM movements").Scan(&movements); err != nil {
		t.Fatal(err)
	}
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM wallets").Scan(&wallets); err != nil {
		t.Fatal(err)
	}
	if movements != 2 || wallets != 1 {
		t.Fatalf("movements=%d wallets=%d, want 2/1 (invalid creates stored nothing)", movements, wallets)
	}
}

// TestExpenseFormWalletPicker: the expense form offers the wallets; an
// expense paid from a wallet drops its computed balance, and an
// over-balance expense is 422 Arabic storing nothing.
func TestExpenseFormWalletPicker(t *testing.T) {
	sqldb := openTestDB(t)
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	w, err := st.AddWallet(context.Background(), store.Wallet{
		Name: "الخزنة", Kind: "cash", OpeningBalance: money.Piaster(10000), BranchID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := newTreasuryServer(t, sqldb)
	cookie := loginSession(t, ts)

	status, body, _ := getCustomers(t, ts, "/expenses", cookie)
	if status != http.StatusOK || !strings.Contains(body, "الخزنة") ||
		!strings.Contains(body, `value="`+w.PublicID+`"`) {
		t.Fatalf("GET /expenses status = %d, want 200 with wallet picker; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)

	status, body, location := postCustomerForm(t, ts, "/expenses", url.Values{
		"csrf_token": {csrf}, "label": {"حبر"}, "amount": {"40"}, "wallet": {w.PublicID},
	}, cookie)
	if status != http.StatusSeeOther || location != "/expenses" {
		t.Fatalf("expense with wallet = %d/%q, want 303 /expenses; body: %s", status, location, body)
	}
	if balance, err := st.WalletBalance(context.Background(), w.ID); err != nil || balance != 6000 {
		t.Fatalf("balance = %d err=%v, want 6000 (10000 - 4000)", balance, err)
	}

	status, body, _ = postCustomerForm(t, ts, "/expenses", url.Values{
		"csrf_token": {csrf}, "label": {"إيجار"}, "amount": {"100"}, "wallet": {w.PublicID},
	}, cookie)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "رصيد") {
		t.Fatalf("over-balance expense status = %d, want 422 Arabic; body: %s", status, body)
	}
	var expenses, movements int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM expenses").Scan(&expenses); err != nil {
		t.Fatal(err)
	}
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM movements").Scan(&movements); err != nil {
		t.Fatal(err)
	}
	if expenses != 1 || movements != 1 {
		t.Fatalf("expenses=%d movements=%d, want 1/1 (refused expense stored nothing)", expenses, movements)
	}
}
