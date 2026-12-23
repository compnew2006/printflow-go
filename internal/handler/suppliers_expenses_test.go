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

// newSuppliersExpensesServer wires the Task 24 routes the way
// cmd/server/main.go does: exact patterns behind RequireCSRF.
func newSuppliersExpensesServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /suppliers", srv.SuppliersList)
	mux.HandleFunc("POST /suppliers", srv.SupplierCreate)
	mux.HandleFunc("GET /expenses", srv.ExpensesList)
	mux.HandleFunc("POST /expenses", srv.ExpenseCreate)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// TestSuppliersListAndCreate: the list shows suppliers and the total
// owed (positive balances only); create redirects (PRG) and never binds
// an opening balance from the form; a blank name is 422 Arabic.
func TestSuppliersListAndCreate(t *testing.T) {
	sqldb := openTestDB(t)
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	if _, err := st.AddSupplier(context.Background(), store.Supplier{
		Name: "مورد ورق", Phone: "01000000001", Balance: money.Piaster(3350000),
	}); err != nil {
		t.Fatal(err)
	}
	ts := newSuppliersExpensesServer(t, sqldb)
	cookie := loginSession(t, ts)

	status, body, _ := getCustomers(t, ts, "/suppliers", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /suppliers status = %d, want 200; body: %s", status, body)
	}
	for _, want := range []string{"مورد ورق", "33500.00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("suppliers list missing %q; body: %s", want, body)
		}
	}
	csrf := extractCSRFToken(t, body)

	status, body, location := postCustomerForm(t, ts, "/suppliers", url.Values{
		"csrf_token": {csrf},
		"name":       {"مورد جديد"},
		"phone":      {"01012345678"},
		"balance":    {"999999"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/suppliers?msg=created" {
		t.Fatalf("create status/location = %d/%q, want 303 /suppliers; body: %s", status, location, body)
	}
	var balance int64
	if err := sqldb.QueryRow(
		"SELECT balance FROM suppliers WHERE name = 'مورد جديد'",
	).Scan(&balance); err != nil {
		t.Fatal(err)
	}
	if balance != 0 {
		t.Fatalf("UI-created supplier balance = %d piasters, want 0 (form balance must not bind)", balance)
	}

	status, body, _ = postCustomerForm(t, ts, "/suppliers", url.Values{
		"csrf_token": {csrf},
		"name":       {"   "},
	}, cookie)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "اسم المورد مطلوب") {
		t.Fatalf("blank-name create status = %d, want 422 Arabic; body: %s", status, body)
	}
	// Create path announces exactly once, on the top summary
	// (PR #270 B2: no in-form alert exists on this path).
	if n := strings.Count(body, `role="alert"`); n != 1 ||
		!strings.Contains(body, `<p class="error" role="alert">اسم المورد مطلوب`) {
		t.Fatalf("blank-name create role=alert count = %d, want 1 on top summary; body: %s", n, body)
	}
}

// TestExpensesListAndCreate: the list shows expenses and their total;
// create parses EGP strictly to piasters and redirects (PRG); invalid,
// zero, and negative amounts and a blank label are 422 Arabic and store
// nothing.
func TestExpensesListAndCreate(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newSuppliersExpensesServer(t, sqldb)
	cookie := loginSession(t, ts)

	status, body, _ := getCustomers(t, ts, "/expenses", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /expenses status = %d, want 200; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)

	status, body, location := postCustomerForm(t, ts, "/expenses", url.Values{
		"csrf_token": {csrf},
		"label":      {"كهرباء"},
		"amount":     {"1500.50"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/expenses" {
		t.Fatalf("create status/location = %d/%q, want 303 /expenses; body: %s", status, location, body)
	}
	var amount int64
	var walletID sql.NullInt64
	if err := sqldb.QueryRow(
		"SELECT amount, wallet_id FROM expenses WHERE label = 'كهرباء'",
	).Scan(&amount, &walletID); err != nil {
		t.Fatal(err)
	}
	if amount != 150050 {
		t.Fatalf("expense amount = %d piasters, want 150050", amount)
	}
	if walletID.Valid {
		t.Fatalf("wallet_id = %d, want NULL until Task 25", walletID.Int64)
	}

	status, body, _ = getCustomers(t, ts, "/expenses", cookie)
	if status != http.StatusOK || !strings.Contains(body, "كهرباء") ||
		!strings.Contains(body, "1500.50") {
		t.Fatalf("expenses list status = %d, want 200 with row + total; body: %s", status, body)
	}

	for _, form := range []url.Values{
		{"csrf_token": {csrf}, "label": {"حبر"}, "amount": {"-5"}},
		{"csrf_token": {csrf}, "label": {"حبر"}, "amount": {"0"}},
		{"csrf_token": {csrf}, "label": {"حبر"}, "amount": {"abc"}},
		{"csrf_token": {csrf}, "label": {"حبر"}, "amount": {"1,000"}},
		{"csrf_token": {csrf}, "label": {"حبر"}, "amount": {"10.999"}},
		{"csrf_token": {csrf}, "label": {"   "}, "amount": {"10"}},
	} {
		status, body, _ = postCustomerForm(t, ts, "/expenses", form, cookie)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("invalid expense %v status = %d, want 422; body: %s", form, status, body)
		}
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM expenses").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("expenses = %d, want 1 (invalid creates stored nothing)", n)
	}
}

// TestExpensesBranchScope: an expense inherits its wallet's branch —
// a branch-1 user sees only branch-1 wallet expenses (list, count and
// total over the visible set); a wallet-less expense is tenant-level
// and, like another branch's, shows only with branches.cross. This
// matches the reports expense total (summaryExpenses). Creating
// against another branch's wallet stays refused.
func TestExpensesBranchScope(t *testing.T) {
	sqldb := openTestDB(t)
	ctx := context.Background()
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	if _, err := sqldb.Exec(
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
	); err != nil {
		t.Fatal(err)
	}
	w1, err := st.AddWallet(ctx, store.Wallet{
		Name: "خزنة الفرع الأول", Kind: "cash", OpeningBalance: 100000, BranchID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	w2, err := st.AddWallet(ctx, store.Wallet{
		Name: "خزنة الفرع الثاني", Kind: "cash", OpeningBalance: 100000, BranchID: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []store.Expense{
		{Label: "مصروف فرعي", Amount: 10000, WalletID: w1.ID},
		{Label: "مصروف فرع تاني", Amount: 20000, WalletID: w2.ID},
		{Label: "مصروف بلا محفظة", Amount: 30000},
	} {
		if _, err := st.AddExpense(ctx, e); err != nil {
			t.Fatalf("AddExpense(%q): %v", e.Label, err)
		}
	}
	seedRoleUser(t, sqldb, "0123456789abcdef01234570", "expemp", "employee")
	if _, err := sqldb.Exec("UPDATE users SET branch_id = 1 WHERE login = 'expemp'"); err != nil {
		t.Fatal(err)
	}
	ts := newSuppliersExpensesServer(t, sqldb)
	emp := loginAs(t, ts, "expemp")

	status, body, _ := getCustomers(t, ts, "/expenses", emp)
	if status != http.StatusOK || !strings.Contains(body, "مصروف فرعي") {
		t.Fatalf("branch-1 /expenses = %d, want own expense; body: %s", status, body)
	}
	for _, hidden := range []string{"مصروف فرع تاني", "مصروف بلا محفظة", "600.00", "العدد: 3"} {
		if strings.Contains(body, hidden) {
			t.Fatalf("branch-1 /expenses leaks %q; body: %s", hidden, body)
		}
	}
	if !strings.Contains(body, "إجمالي المصروفات: <strong>100.00 جنيه</strong>") ||
		!strings.Contains(body, "العدد: 1") {
		t.Fatalf("branch-1 totals not over visible set only; body: %s", body)
	}

	// Creating against the other branch's wallet is refused (422)
	// and stores nothing.
	csrf := extractCSRFToken(t, body)
	status, body, _ = postCustomerForm(t, ts, "/expenses", url.Values{
		"csrf_token": {csrf},
		"label":      {"مصروف متسلل"},
		"amount":     {"10"},
		"wallet":     {w2.PublicID},
	}, emp)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("other-branch wallet expense = %d, want 422; body: %s", status, body)
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM expenses").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("expenses = %d, want 3 (refused create stored nothing)", n)
	}

	// A wallet-less expense is tenant-level, so a non-cross user may
	// not create one: it would vanish from their own list while
	// inflating the cross total. Refused 422 Arabic, nothing stored.
	status, body, _ = postCustomerForm(t, ts, "/expenses", url.Values{
		"csrf_token": {csrf},
		"label":      {"مصروف بلا محفظة متسلل"},
		"amount":     {"10"},
	}, emp)
	if status != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "اختار محفظة للمصروف — المصروف من غير محفظة بيظهر للإدارة العامة بس") {
		t.Fatalf("non-cross wallet-less expense = %d, want 422 Arabic; body: %s", status, body)
	}
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM expenses").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("expenses = %d, want 3 (refused wallet-less create stored nothing)", n)
	}

	// The same non-cross user with their own branch's wallet still
	// creates fine.
	status, body, location := postCustomerForm(t, ts, "/expenses", url.Values{
		"csrf_token": {csrf},
		"label":      {"مصروف فرعي جديد"},
		"amount":     {"10"},
		"wallet":     {w1.PublicID},
	}, emp)
	if status != http.StatusSeeOther || location != "/expenses" {
		t.Fatalf("own-wallet expense = %d/%q, want 303 /expenses; body: %s", status, location, body)
	}
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM expenses").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Fatalf("expenses = %d, want 4 (own-wallet create stored)", n)
	}

	// branches.cross sees every branch plus the wallet-less row.
	setPermissionRow(t, sqldb, "expemp", "branches", "cross", 1)
	status, body, _ = getCustomers(t, ts, "/expenses", emp)
	if status != http.StatusOK {
		t.Fatalf("cross /expenses = %d; body: %s", status, body)
	}
	for _, want := range []string{
		"مصروف فرعي", "مصروف فرعي جديد", "مصروف فرع تاني", "مصروف بلا محفظة",
		"إجمالي المصروفات: <strong>610.00 جنيه</strong>", "العدد: 4",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("cross /expenses missing %q; body: %s", want, body)
		}
	}

	// Cross-branch users keep the optional wallet: a wallet-less
	// create still succeeds and stores a NULL wallet.
	csrf = extractCSRFToken(t, body)
	status, body, location = postCustomerForm(t, ts, "/expenses", url.Values{
		"csrf_token": {csrf},
		"label":      {"مصروف إداري بلا محفظة"},
		"amount":     {"10"},
	}, emp)
	if status != http.StatusSeeOther || location != "/expenses" {
		t.Fatalf("cross wallet-less expense = %d/%q, want 303 /expenses; body: %s", status, location, body)
	}
	var crossWalletID sql.NullInt64
	if err := sqldb.QueryRow(
		"SELECT wallet_id FROM expenses WHERE label = 'مصروف إداري بلا محفظة'",
	).Scan(&crossWalletID); err != nil {
		t.Fatal(err)
	}
	if crossWalletID.Valid {
		t.Fatalf("cross wallet-less expense wallet_id = %d, want NULL", crossWalletID.Int64)
	}
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM expenses").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("expenses = %d, want 5 (cross wallet-less create stored)", n)
	}
}
