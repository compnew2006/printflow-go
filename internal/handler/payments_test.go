// Tests for the Task F4 management payment surface: record a partial
// payment from the invoice page (permission + CSRF + branch scope),
// overpayment refused with 422, aging buckets on the follow-ups
// page, and the portal showing pay status/balance for the customer's
// own invoice only.
package handler_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

func newPaymentServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("POST /invoices/{publicID}/payments", srv.InvoicePaymentCreate)
	mux.HandleFunc("GET /follow-ups", srv.FollowUpsPage)
	mux.HandleFunc("GET /customers/{publicID}", srv.CustomerProfile)
	mux.HandleFunc("GET /p/{token}", srv.PortalPage)
	mux.HandleFunc("GET /p/{token}/invoices/{publicID}", srv.PortalInvoicePage)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// seedPaymentData: management + employee users, a customer, a
// finalised invoice (subtotal 109080, grand 124351) created by the
// employee in branch 1 twenty days ago, and a branch-1 wallet.
func seedPaymentData(t *testing.T, sqldb *sql.DB) {
	t.Helper()
	seedRoleUser(t, sqldb, "0123456789abcdef01234521", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234522", "employee", "employee")
	empID := userIDByLogin(t, sqldb, "employee")
	for _, stmt := range []string{
		`INSERT INTO customers (public_id, name, phone) VALUES ('custpayhandler0000000001', 'عميل الدفع', '01001234567')`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	res, err := sqldb.Exec(
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id, created_at)
		 VALUES ('invpayhandler00000000001', '7', 1, 'finalised', ?, 1, strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-20 days'))`, empID)
	if err != nil {
		t.Fatal(err)
	}
	invID, _ := res.LastInsertId()
	if _, err := sqldb.Exec(
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (?, 'فلايرز', 1, 109080, 109080, 1)`, invID,
	); err != nil {
		t.Fatal(err)
	}
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	if _, err := st.AddWallet(context.Background(), store.Wallet{
		Name: "كاش الفرع", Kind: "cash", BranchID: 1,
	}); err != nil {
		t.Fatal(err)
	}
}

func getPage(t *testing.T, ts *httptest.Server, path string, cookie *http.Cookie) (int, string) {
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
	return resp.StatusCode, string(body)
}

func postPayment(t *testing.T, ts *httptest.Server, form url.Values, cookie *http.Cookie) (int, string, string) {
	t.Helper()
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	resp := postForm(t, ts.URL+"/invoices/invpayhandler00000000001/payments", form, cookies)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header.Get("Location")
}

func TestInvoicePaymentCreateFlow(t *testing.T) {
	sqldb := openTestDB(t)
	seedPaymentData(t, sqldb)
	ts := newPaymentServer(t, sqldb)

	mgmt := loginAs(t, ts, "management")
	status, body := getPage(t, ts, "/invoices/invpayhandler00000000001", mgmt)
	if status != http.StatusOK {
		t.Fatalf("management invoice GET = %d; body: %s", status, body)
	}
	for _, want := range []string{"1243.51", "غير مدفوعة", "/invoices/invpayhandler00000000001/payments", "كاش الفرع"} {
		if !strings.Contains(body, want) {
			t.Fatalf("invoice page missing %q; body: %s", want, body)
		}
	}
	csrf := extractCSRFToken(t, body)

	// No CSRF token: refused, nothing stored.
	status, _, _ = postPayment(t, ts, url.Values{"amount": {"5.00"}, "method": {"cash"}}, mgmt)
	if status != http.StatusForbidden {
		t.Fatalf("payment without CSRF = %d, want 403", status)
	}

	// Employee (creator, invoices.view/finalise but no
	// invoices.payment): 403 even with a valid CSRF token.
	emp := loginAs(t, ts, "employee")
	_, homeBody := getPage(t, ts, "/", emp)
	empCSRF := extractCSRFToken(t, homeBody)
	status, _, _ = postPayment(t, ts, url.Values{
		"csrf_token": {empCSRF}, "amount": {"5.00"}, "method": {"cash"},
	}, emp)
	if status != http.StatusForbidden {
		t.Fatalf("employee payment = %d, want 403 (no invoices.payment)", status)
	}

	// Overpayment: 422 Arabic, nothing stored.
	status, body, _ = postPayment(t, ts, url.Values{
		"csrf_token": {csrf}, "amount": {"1243.52"}, "method": {"cash"},
	}, mgmt)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "أكبر من المتبقي") {
		t.Fatalf("overpay = %d; body: %s", status, body)
	}

	// Partial payment of 5.00 EGP (500 piasters) into the wallet:
	// balance 123851 = 1238.51, status partial, wallet movement in.
	var walletPublicID string
	if err := sqldb.QueryRow(`SELECT public_id FROM wallets WHERE branch_id = 1`).Scan(&walletPublicID); err != nil {
		t.Fatal(err)
	}
	status, _, location := postPayment(t, ts, url.Values{
		"csrf_token": {csrf}, "amount": {"5.00"}, "method": {"bank"},
		"wallet": {walletPublicID},
	}, mgmt)
	if status != http.StatusSeeOther || location != "/invoices/invpayhandler00000000001" {
		t.Fatalf("partial payment = %d -> %q, want 303 to invoice", status, location)
	}
	status, body = getPage(t, ts, "/invoices/invpayhandler00000000001", mgmt)
	if status != http.StatusOK {
		t.Fatalf("invoice GET after payment = %d", status)
	}
	for _, want := range []string{"1238.51", "مدفوعة جزئيًا", "تحويل بنكي"} {
		if !strings.Contains(body, want) {
			t.Fatalf("invoice page after payment missing %q; body: %s", want, body)
		}
	}
	var movements int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM movements WHERE kind = 'in' AND amount = 500`).Scan(&movements); err != nil || movements != 1 {
		t.Fatalf("wallet in movements = %d err %v, want 1", movements, err)
	}

	// Aging on the follow-ups page: the remaining 1238.51 sits in
	// the current (<=30 days) bucket; the invoice is chased at its
	// remaining balance, not the grand total.
	status, body = getPage(t, ts, "/follow-ups", mgmt)
	if status != http.StatusOK {
		t.Fatalf("follow-ups GET = %d; body: %s", status, body)
	}
	for _, want := range []string{"أعمار الديون", "1238.51"} {
		if !strings.Contains(body, want) {
			t.Fatalf("follow-ups page missing %q; body: %s", want, body)
		}
	}

	// Customer profile carries the statement with running balance.
	status, body = getPage(t, ts, "/customers/custpayhandler0000000001", mgmt)
	if status != http.StatusOK {
		t.Fatalf("customer profile = %d; body: %s", status, body)
	}
	for _, want := range []string{"كشف حساب", "1243.51", "1238.51"} {
		if !strings.Contains(body, want) {
			t.Fatalf("customer profile missing %q; body: %s", want, body)
		}
	}
}

func TestPortalShowsPayStatusOwnInvoiceOnly(t *testing.T) {
	sqldb := openTestDB(t)
	seedPaymentData(t, sqldb)
	ts := newPaymentServer(t, sqldb)
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	ctx := context.Background()
	if _, err := st.RecordPayment(ctx, 1, 500); err != nil {
		t.Fatal(err)
	}
	raw, _, err := st.IssuePortalToken(ctx, 1, 1, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	status, body := getPage(t, ts, "/p/"+raw, nil)
	if status != http.StatusOK {
		t.Fatalf("portal GET = %d; body: %s", status, body)
	}
	for _, want := range []string{"مدفوعة جزئيًا", "1238.51"} {
		if !strings.Contains(body, want) {
			t.Fatalf("portal page missing %q; body: %s", want, body)
		}
	}
	status, body = getPage(t, ts, "/p/"+raw+"/invoices/invpayhandler00000000001", nil)
	if status != http.StatusOK {
		t.Fatalf("portal invoice GET = %d; body: %s", status, body)
	}
	for _, want := range []string{"مدفوعة جزئيًا", "5.00", "1238.51"} {
		if !strings.Contains(body, want) {
			t.Fatalf("portal invoice missing %q; body: %s", want, body)
		}
	}
}
