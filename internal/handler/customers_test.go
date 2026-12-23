package handler_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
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

// newCustomerServer wires the customer routes the way cmd/server/main.go
// does: exact patterns behind the router-wide RequireCSRF.
func newCustomerServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /customers", srv.CustomersList)
	mux.HandleFunc("POST /customers", srv.CustomerCreate)
	mux.HandleFunc("GET /customers/{publicID}", srv.CustomerProfile)
	mux.HandleFunc("POST /customers/{publicID}/delete", srv.CustomerDelete)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func seedCustomer(t *testing.T, sqldb *sql.DB, name, phone string, balance int64) store.Customer {
	t.Helper()
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3, MaxCustomers: 500})
	c, err := st.AddCustomer(context.Background(), store.Customer{
		Name: name, Phone: phone, Balance: money.Piaster(balance),
	})
	if err != nil {
		t.Fatalf("AddCustomer(%q): %v", name, err)
	}
	return c
}

func getCustomers(t *testing.T, ts *httptest.Server, path string, cookie *http.Cookie) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header.Get("Location")
}

func postCustomerForm(t *testing.T, ts *httptest.Server, path string, form url.Values, cookie *http.Cookie) (int, string, string) {
	t.Helper()
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	resp := postForm(t, ts.URL+path, form, cookies)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header.Get("Location")
}

// TestCustomerProfileUnknownID404 is the brief's acceptance test (audit
// IDOR): an unknown public ID — and a numeric/sequential row ID — is 404
// and the body carries no customer data.
func TestCustomerProfileUnknownID404(t *testing.T) {
	sqldb := openTestDB(t)
	seeded := seedCustomer(t, sqldb, "عميل سري", "01099998888", 12345)
	ts := newCustomerServer(t, sqldb)
	cookie := loginSession(t, ts)

	for _, id := range []string{"does-not-exist", fmt.Sprint(seeded.ID)} {
		status, body, _ := getCustomers(t, ts, "/customers/"+id, cookie)
		if status != http.StatusNotFound {
			t.Fatalf("GET /customers/%s status = %d, want 404; body: %s", id, status, body)
		}
		for _, leak := range []string{seeded.Name, seeded.Phone, "123.45", seeded.PublicID} {
			if strings.Contains(body, leak) {
				t.Fatalf("GET /customers/%s 404 body leaks %q: %s", id, leak, body)
			}
		}
	}
}

// TestCustomersSearchPreservesQueryAndFilters is the audit B2 fix: the
// search term stays in the input (and the URL the form submits), the
// results actually filter, and the total debt sums positive balances
// only (credit balances do not offset it).
func TestCustomersSearchPreservesQueryAndFilters(t *testing.T) {
	sqldb := openTestDB(t)
	seedCustomer(t, sqldb, "كافيه روستري", "01276543210", 15000)
	seedCustomer(t, sqldb, "مطبعة الفجر", "01000000000", -5000)
	seedCustomer(t, sqldb, "كافيه النيل", "01111111111", 2500)
	ts := newCustomerServer(t, sqldb)
	cookie := loginSession(t, ts)

	status, body, _ := getCustomers(t, ts, "/customers?q="+url.QueryEscape("كافيه"), cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /customers?q=كافيه status = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, `name="q" value="كافيه"`) {
		t.Fatalf("search term not preserved in the input; body: %s", body)
	}
	for _, want := range []string{"كافيه روستري", "كافيه النيل", "150.00", "175.00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("list missing %q (175.00 = 150.00+25.00 positive balances only); body: %s", want, body)
		}
	}
	if strings.Contains(body, "مطبعة الفجر") {
		t.Fatalf("search did not filter out مطبعة الفجر; body: %s", body)
	}
}

// TestCustomersListPaginatesPreservingQuery: page 2 keeps q in its URL
// and shows the remaining rows.
func TestCustomersListPaginatesPreservingQuery(t *testing.T) {
	sqldb := openTestDB(t)
	for i := 1; i <= 21; i++ {
		seedCustomer(t, sqldb, fmt.Sprintf("عميل بحث %02d", i), "", 0)
	}
	ts := newCustomerServer(t, sqldb)
	cookie := loginSession(t, ts)

	_, body, _ := getCustomers(t, ts, "/customers?q="+url.QueryEscape("بحث"), cookie)
	if !strings.Contains(body, "page=2") || !strings.Contains(body, "q=%D8%A8%D8%AD%D8%AB") {
		t.Fatalf("pagination link does not preserve q; body: %s", body)
	}
	status, body, _ := getCustomers(t, ts, "/customers?q="+url.QueryEscape("بحث")+"&page=2", cookie)
	if status != http.StatusOK || !strings.Contains(body, "عميل بحث 21") {
		t.Fatalf("page 2 status = %d, want 200 with the 21st customer; body: %s", status, body)
	}
	if strings.Contains(body, "عميل بحث 01") {
		t.Fatalf("page 2 repeats page 1 rows; body: %s", body)
	}
}

// TestCustomerCreateHappyPathAndBlankName422: create redirects to the
// list (PRG), a blank name is 422 Arabic, and an opening balance posted
// in the form is never bound — the UI-created customer starts at 0.
func TestCustomerCreateHappyPathAndBlankName422(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newCustomerServer(t, sqldb)
	cookie := loginSession(t, ts)

	_, body, _ := getCustomers(t, ts, "/customers", cookie)
	csrf := extractCSRFToken(t, body)

	status, body, location := postCustomerForm(t, ts, "/customers", url.Values{
		"csrf_token":      {csrf},
		"name":            {"عميل جديد"},
		"phone":           {"01012345678"},
		"balance":         {"999999"},
		"opening_balance": {"999999"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/customers?msg=created" {
		t.Fatalf("create status/location = %d/%q, want 303 /customers; body: %s", status, location, body)
	}
	var balance int64
	if err := sqldb.QueryRow(
		"SELECT balance FROM customers WHERE name = 'عميل جديد'",
	).Scan(&balance); err != nil {
		t.Fatal(err)
	}
	if balance != 0 {
		t.Fatalf("UI-created customer balance = %d piasters, want 0 (form balance must not bind)", balance)
	}

	status, body, _ = postCustomerForm(t, ts, "/customers", url.Values{
		"csrf_token": {csrf},
		"name":       {"   "},
		"phone":      {"01012345678"},
	}, cookie)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "اسم العميل مطلوب") {
		t.Fatalf("blank-name create status = %d, want 422 Arabic; body: %s", status, body)
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM customers").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("customers = %d, want 1 (blank-name create stored nothing)", n)
	}
}

// TestCustomerProfilePermissionAndInvoices: a user without
// customers.view gets 403 with no customer data; the admin sees the
// profile with the customer's invoices listed by customer_id, and an
// honest empty state when there are none.
func TestCustomerProfilePermissionAndInvoices(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234521", "staff-c", "staff")
	cust := seedCustomer(t, sqldb, "عميل له فواتير", "01055554444", 7000)
	empty := seedCustomer(t, sqldb, "عميل بلا فواتير", "", 0)
	if _, err := sqldb.Exec(
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by)
		 VALUES ('inv00000000000000000001', '42', ?, 'finalised', 1)`, cust.ID,
	); err != nil {
		t.Fatal(err)
	}
	ts := newCustomerServer(t, sqldb)

	staff := loginAs(t, ts, "staff-c")
	status, body, _ := getCustomers(t, ts, "/customers/"+cust.PublicID, staff)
	if status != http.StatusForbidden {
		t.Fatalf("staff profile status = %d, want 403; body: %s", status, body)
	}
	for _, leak := range []string{cust.Name, cust.Phone, "70.00"} {
		if strings.Contains(body, leak) {
			t.Fatalf("staff 403 body leaks %q: %s", leak, body)
		}
	}

	admin := loginSession(t, ts)
	status, body, _ = getCustomers(t, ts, "/customers/"+cust.PublicID, admin)
	if status != http.StatusOK {
		t.Fatalf("admin profile status = %d, want 200; body: %s", status, body)
	}
	for _, want := range []string{cust.Name, cust.Phone, "70.00", "42"} {
		if !strings.Contains(body, want) {
			t.Fatalf("profile missing %q; body: %s", want, body)
		}
	}

	status, body, _ = getCustomers(t, ts, "/customers/"+empty.PublicID, admin)
	if status != http.StatusOK || !strings.Contains(body, "مفيش فواتير") {
		t.Fatalf("empty profile status = %d, want 200 with empty state; body: %s", status, body)
	}
}

// TestCustomerDeleteGuardedByInvoicesAndPayments: delete refuses (422
// Arabic) a customer with invoices — and one whose invoice carries a
// payment (Task F4, migration 033) — and deletes a clean customer,
// writing one activity_log entry. No confirmation field, no delete.
func TestCustomerDeleteGuardedByInvoicesAndPayments(t *testing.T) {
	sqldb := openTestDB(t)
	withInvoice := seedCustomer(t, sqldb, "عميل بفاتورة", "", 0)
	withPayment := seedCustomer(t, sqldb, "عميل بدفعة", "", 0)
	clean := seedCustomer(t, sqldb, "عميل نظيف", "", 0)
	if _, err := sqldb.Exec(
		`INSERT INTO invoices (public_id, customer_id, status, created_by)
		 VALUES ('inv00000000000000000002', ?, 'draft', 1)`, withInvoice.ID,
	); err != nil {
		t.Fatal(err)
	}
	// A finalised invoice with a payment against it (the real
	// migration-033 shape, linked via invoice_id).
	res, err := sqldb.Exec(
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by)
		 VALUES ('inv00000000000000000003', '3', ?, 'finalised', 1)`, withPayment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	payInvID, _ := res.LastInsertId()
	if _, err := sqldb.Exec(
		`INSERT INTO payments (public_id, invoice_id, amount, method)
		 VALUES ('pay000000000000000000001', ?, 100, 'cash')`, payInvID,
	); err != nil {
		t.Fatal(err)
	}
	ts := newCustomerServer(t, sqldb)
	cookie := loginSession(t, ts)

	_, body, _ := getCustomers(t, ts, "/customers/"+clean.PublicID, cookie)
	csrf := extractCSRFToken(t, body)

	for _, cust := range []store.Customer{withInvoice, withPayment} {
		status, body, _ := postCustomerForm(t, ts, "/customers/"+cust.PublicID+"/delete", url.Values{
			"csrf_token": {csrf}, "confirm": {"1"},
		}, cookie)
		if status != http.StatusUnprocessableEntity || !strings.Contains(body, "ماينفعش يتمسح") {
			t.Fatalf("delete %q status = %d, want 422 Arabic refusal; body: %s", cust.Name, status, body)
		}
	}

	// Missing confirmation refuses even a clean customer.
	status, body, _ := postCustomerForm(t, ts, "/customers/"+clean.PublicID+"/delete", url.Values{
		"csrf_token": {csrf},
	}, cookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("unconfirmed delete status = %d, want 422; body: %s", status, body)
	}

	status, body, location := postCustomerForm(t, ts, "/customers/"+clean.PublicID+"/delete", url.Values{
		"csrf_token": {csrf}, "confirm": {"1"},
	}, cookie)
	if status != http.StatusSeeOther || location != "/customers" {
		t.Fatalf("delete status/location = %d/%q, want 303 /customers; body: %s", status, location, body)
	}

	var remaining, logRows int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM customers").Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 2 {
		t.Fatalf("customers remaining = %d, want 2 (only the clean one deleted)", remaining)
	}
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM activity_log
		 WHERE action = 'customer.delete' AND entity = 'customer' AND entity_public_id = ?`,
		clean.PublicID,
	).Scan(&logRows); err != nil {
		t.Fatal(err)
	}
	if logRows != 1 {
		t.Fatalf("activity_log customer.delete rows = %d, want 1", logRows)
	}
}

// TestCustomersAnonymousAndCSRF: anonymous visitors are redirected to
// /login, and POSTs without a CSRF token are refused.
func TestCustomersAnonymousAndCSRF(t *testing.T) {
	sqldb := openTestDB(t)
	cust := seedCustomer(t, sqldb, "عميل", "", 0)
	ts := newCustomerServer(t, sqldb)

	for _, path := range []string{"/customers", "/customers/" + cust.PublicID} {
		status, _, location := getCustomers(t, ts, path, nil)
		if status != http.StatusFound || location != "/login" {
			t.Fatalf("anonymous GET %s status/location = %d/%q, want 302 /login", path, status, location)
		}
	}

	cookie := loginSession(t, ts)
	status, body, _ := postCustomerForm(t, ts, "/customers", url.Values{
		"name": {"من غير توكن"},
	}, cookie)
	if status != http.StatusForbidden {
		t.Fatalf("create without CSRF status = %d, want 403; body: %s", status, body)
	}
	status, body, _ = postCustomerForm(t, ts, "/customers/"+cust.PublicID+"/delete", url.Values{
		"confirm": {"1"},
	}, cookie)
	if status != http.StatusForbidden {
		t.Fatalf("delete without CSRF status = %d, want 403; body: %s", status, body)
	}
}

// TestCustomerCreateAtLimitIs422: legacy limits cap customers at 500,
// so the 501st create is refused with the Arabic limit message at 422
// (not the generic 500) and stores nothing — same class as
// FIX-EMP-LIMIT.
func TestCustomerCreateAtLimitIs422(t *testing.T) {
	sqldb := openTestDB(t)
	tx, err := sqldb.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		if _, err := tx.Exec(
			"INSERT INTO customers (public_id, name) VALUES (?, ?)",
			fmt.Sprintf("custlimit%017d", i), fmt.Sprintf("عميل %d", i),
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	ts := newCustomerServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	_, body, _ := getCustomers(t, ts, "/customers", cookie)
	csrf := extractCSRFToken(t, body)

	status, body, _ := postCustomerForm(t, ts, "/customers", url.Values{
		"csrf_token": {csrf},
		"name":       {"العميل الزيادة"},
		"phone":      {"01012345678"},
	}, cookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("501st customer status = %d, want 422; body: %s", status, body)
	}
	if !strings.Contains(body, "وصلت للحد الأقصى لعدد العملاء (500)") {
		t.Fatalf("501st customer body missing Arabic limit message; body: %s", body)
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM customers").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 500 {
		t.Fatalf("customers = %d, want 500 (limit-refused create stored nothing)", n)
	}
}

// TestCustomersListBalanceReconciledBranchScope: list balances are
// NOT the opening balance alone — each row is opening + finalised
// invoices (grand, VAT included) − payments in the viewer's branch
// scope (the profile-header formula — profile reconciled in
// PR #95), drafts excluded, and the total debt is the sum of
// POSITIVE reconciled balances in scope (a reconciled-credit
// customer never offsets another's debt). A branch viewer sees
// their branch's invoices/payments plus the full tenant opening
// (it has no branch attribution); a cross-branch viewer sees
// tenant totals.
func TestCustomersListBalanceReconciledBranchScope(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234523", "emp-listbal", "employee") // branch 1, no branches.cross
	if _, err := sqldb.Exec(
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
	); err != nil {
		t.Fatal(err)
	}
	cust := seedCustomer(t, sqldb, "عميل القايمة", "", 7000)  // opening 70.00
	credit := seedCustomer(t, sqldb, "عميل دائن", "", -20000) // opening credit 200.00
	seedCustomer(t, sqldb, "عميل افتتاحي بس", "", 2500)       // opening 25.00, no invoices
	seedInvoice := func(publicID, number, status string, customerID, branchID, subtotal int64) int64 {
		t.Helper()
		res, err := sqldb.Exec(
			`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
			 VALUES (?, ?, ?, ?, 1, ?)`, publicID, number, customerID, status, branchID,
		)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		if _, err := sqldb.Exec(
			`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
			 VALUES (?, 'شغل', 1, ?, ?, ?)`, id, subtotal, subtotal, branchID,
		); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// Branch 1: subtotal 1000.00 -> grand 1140.00, paid 140.00, so
	// reconciled = 70.00 + 1140.00 - 140.00 = 1070.00.
	inv1 := seedInvoice("invlistbalbranch10000001", "201", "finalised", cust.ID, 1, 100000)
	if _, err := sqldb.Exec(
		`INSERT INTO payments (public_id, invoice_id, amount, method, branch_id)
		 VALUES ('paylistbal00000000000001', ?, 14000, 'cash', 1)`, inv1,
	); err != nil {
		t.Fatal(err)
	}
	// A draft in branch 1 never counts.
	seedInvoice("invlistbaldraft000000001", "", "draft", cust.ID, 1, 99900)
	// Branch 2: subtotal 500.00 -> grand 570.00 unpaid; only a
	// cross-branch viewer counts it: 1070.00 + 570.00 = 1640.00.
	seedInvoice("invlistbalbranch20000001", "202", "finalised", cust.ID, 2, 50000)
	// Credit customer: -200.00 + grand 114.00 (subtotal 100.00) =
	// -86.00 reconciled — excluded from the total, never offsetting.
	seedInvoice("invlistbalcredit00000001", "203", "finalised", credit.ID, 1, 10000)
	ts := newCustomerServer(t, sqldb)

	emp := loginAs(t, ts, "emp-listbal")
	status, body, _ := getCustomers(t, ts, "/customers", emp)
	if status != http.StatusOK {
		t.Fatalf("branch-scoped list status = %d, want 200; body: %s", status, body)
	}
	// Total debt branch scope: 1070.00 + 25.00 = 1095.00.
	for _, want := range []string{"1070.00", "1095.00", "-86.00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("branch-scoped list missing %q (reconciled row/total); body: %s", want, body)
		}
	}
	for _, leak := range []string{"1640.00", "1665.00"} {
		if strings.Contains(body, leak) {
			t.Fatalf("branch-scoped list leaks cross-branch figure %q; body: %s", leak, body)
		}
	}

	admin := loginSession(t, ts) // admin holds branches.cross by default
	status, body, _ = getCustomers(t, ts, "/customers", admin)
	if status != http.StatusOK {
		t.Fatalf("cross-branch list status = %d, want 200; body: %s", status, body)
	}
	// Total debt tenant-wide: 1640.00 + 25.00 = 1665.00.
	for _, want := range []string{"1640.00", "1665.00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("cross-branch list missing %q (tenant reconciled row/total); body: %s", want, body)
		}
	}
}

// TestCustomerProfileHeaderBalanceReconciled: the profile header is
// NOT the opening balance alone (customers.balance, never updated by
// invoices/payments) — it is opening + finalised invoices − payments
// in the viewer's branch scope, i.e. opening + the statement's final
// running balance (the statement itself starts from 0 and excludes
// the opening balance). A branch-scoped viewer sees only their
// branch's portion; a cross-branch viewer sees every branch; an
// empty statement leaves the header at the opening balance.
func TestCustomerProfileHeaderBalanceReconciled(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234522", "emp-bal", "employee") // branch 1, no branches.cross
	if _, err := sqldb.Exec(
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
	); err != nil {
		t.Fatal(err)
	}
	// Opening 70.00.
	cust := seedCustomer(t, sqldb, "عميل الرصيد", "", 7000)
	empty := seedCustomer(t, sqldb, "عميل افتتاحي بس", "", 2500)
	seedFinalised := func(publicID, number string, branchID, subtotal int64) int64 {
		t.Helper()
		res, err := sqldb.Exec(
			`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
			 VALUES (?, ?, ?, 'finalised', 1, ?)`, publicID, number, cust.ID, branchID,
		)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		if _, err := sqldb.Exec(
			`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
			 VALUES (?, 'شغل', 1, ?, ?, ?)`, id, subtotal, subtotal, branchID,
		); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// Branch 1: subtotal 1000.00 -> grand 1140.00 (14% tax), paid 140.00
	// -> statement running 1000.00 -> header 70.00 + 1000.00 = 1070.00.
	inv1 := seedFinalised("invbalbranch100000000001", "101", 1, 100000)
	if _, err := sqldb.Exec(
		`INSERT INTO payments (public_id, invoice_id, amount, method, branch_id)
		 VALUES ('paybal000000000000000001', ?, 14000, 'cash', 1)`, inv1,
	); err != nil {
		t.Fatal(err)
	}
	// Branch 2: subtotal 500.00 -> grand 570.00, unpaid. Only a
	// cross-branch viewer counts it: 1070.00 + 570.00 = 1640.00.
	seedFinalised("invbalbranch200000000001", "102", 2, 50000)
	ts := newCustomerServer(t, sqldb)

	emp := loginAs(t, ts, "emp-bal")
	status, body, _ := getCustomers(t, ts, "/customers/"+cust.PublicID, emp)
	if status != http.StatusOK {
		t.Fatalf("branch-scoped profile status = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, "الرصيد: <strong>1070.00 جنيه</strong>") {
		t.Fatalf("branch-scoped header missing reconciled 1070.00 (70 opening + 1140 invoice - 140 payment); body: %s", body)
	}
	if !strings.Contains(body, "فرعك") {
		t.Fatalf("branch-scoped header does not say it is branch-scoped; body: %s", body)
	}
	if strings.Contains(body, "1640.00") {
		t.Fatalf("branch-scoped profile leaks the cross-branch total 1640.00; body: %s", body)
	}

	admin := loginSession(t, ts) // admin holds branches.cross by default
	status, body, _ = getCustomers(t, ts, "/customers/"+cust.PublicID, admin)
	if status != http.StatusOK {
		t.Fatalf("cross-branch profile status = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, "الرصيد: <strong>1640.00 جنيه</strong>") {
		t.Fatalf("cross-branch header missing reconciled 1640.00 (1070 branch-1 + 570 branch-2); body: %s", body)
	}
	if !strings.Contains(body, "كل الفروع") {
		t.Fatalf("cross-branch header does not say it covers every branch; body: %s", body)
	}

	// Empty statement: header stays at the opening balance.
	status, body, _ = getCustomers(t, ts, "/customers/"+empty.PublicID, admin)
	if status != http.StatusOK || !strings.Contains(body, "الرصيد: <strong>25.00 جنيه</strong>") {
		t.Fatalf("empty-statement profile status = %d, want 200 with opening 25.00 header; body: %s", status, body)
	}
}

// TestCustomerProfileInvoicesBranchScope: the profile invoice list
// follows the viewer's branch scope like the header balance and
// statement already do — a branch viewer sees only their branch's
// invoice numbers/links for the (tenant-shared) customer, while a
// cross-branch viewer sees every branch's.
func TestCustomerProfileInvoicesBranchScope(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234525", "emp-profinv", "employee") // branch 1, no branches.cross
	if _, err := sqldb.Exec(
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
	); err != nil {
		t.Fatal(err)
	}
	cust := seedCustomer(t, sqldb, "عميل فواتير الفروع", "", 0)
	for _, inv := range []struct {
		publicID, number string
		branchID         int64
	}{
		{"invprofinvbranch10000001", "301", 1},
		{"invprofinvbranch20000001", "302", 2},
	} {
		if _, err := sqldb.Exec(
			`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
			 VALUES (?, ?, ?, 'finalised', 1, ?)`, inv.publicID, inv.number, cust.ID, inv.branchID,
		); err != nil {
			t.Fatal(err)
		}
	}
	ts := newCustomerServer(t, sqldb)

	emp := loginAs(t, ts, "emp-profinv")
	status, body, _ := getCustomers(t, ts, "/customers/"+cust.PublicID, emp)
	if status != http.StatusOK {
		t.Fatalf("branch-scoped profile status = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, "/invoices/invprofinvbranch10000001") {
		t.Fatalf("branch-scoped profile missing own-branch invoice link; body: %s", body)
	}
	for _, leak := range []string{"/invoices/invprofinvbranch20000001", ">302<"} {
		if strings.Contains(body, leak) {
			t.Fatalf("branch-scoped profile leaks other-branch invoice %q; body: %s", leak, body)
		}
	}

	admin := loginSession(t, ts) // admin holds branches.cross by default
	status, body, _ = getCustomers(t, ts, "/customers/"+cust.PublicID, admin)
	if status != http.StatusOK {
		t.Fatalf("cross-branch profile status = %d, want 200; body: %s", status, body)
	}
	for _, want := range []string{"/invoices/invprofinvbranch10000001", "/invoices/invprofinvbranch20000001"} {
		if !strings.Contains(body, want) {
			t.Fatalf("cross-branch profile missing invoice link %q; body: %s", want, body)
		}
	}
}
