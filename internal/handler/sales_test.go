package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// Sales gaps (EgyPrint audit 2026-12-14): customer profile tabs,
// edit/merge/allocate POSTs (permission + CSRF), invoice list tabs
// + collection KPIs.

func newSalesServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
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
	mux.HandleFunc("POST /customers/{publicID}/edit", srv.CustomerEdit)
	mux.HandleFunc("POST /customers/{publicID}/merge", srv.CustomerMerge)
	mux.HandleFunc("POST /customers/{publicID}/allocate-payment", srv.CustomerAllocatePayment)
	mux.HandleFunc("GET /invoices", srv.InvoicesList)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// seedSalesData: customer A with a finalised invoice (grand 114.00)
// + quote + job card, and duplicate customer B.
func seedSalesData(t *testing.T, sqldb *sql.DB) {
	t.Helper()
	seedRoleUser(t, sqldb, "0123456789abcdef01234531", "employee", "employee")
	stmts := []string{
		`INSERT INTO customers (public_id, name, phone) VALUES ('custsalesa00000000000001', 'عميل المبيعات', '0100')`,
		`INSERT INTO customers (public_id, name, phone) VALUES ('custsalesb00000000000001', 'عميل مكرر', '0111')`,
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id, created_at)
		 VALUES ('invsales0000000000000001', '11', 1, 'finalised', 1, 1, strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-40 days'))`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (1, 'كروت', 1, 10000, 10000, 1)`,
		`INSERT INTO quotations (public_id, number, customer_id, customer_name, total, valid_until, status, branch_id)
		 VALUES ('quotesales00000000000001', '5', 1, 'عميل المبيعات', 7000, '2027-01-01', 'saved', 1)`,
		`INSERT INTO orders (public_id, invoice_id, stage_id, branch_id)
		 VALUES ('ordersales00000000000001', 1, 1, 1)`,
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCustomerProfileTabsAndEdit(t *testing.T) {
	sqldb := openTestDB(t)
	seedSalesData(t, sqldb)
	ts := newSalesServer(t, sqldb)
	admin := loginAs(t, ts, "admin")

	for tab, want := range map[string]string{
		"overview": "كشف حساب العميل",
		"quotes":   "عرض سعر رقم 5",
		"invoices": "فواتير العميل",
		"payments": "دفعات العميل",
		"jobs":     "كروت الشغل",
	} {
		status, body := getPage(t, ts, "/customers/custsalesa00000000000001?tab="+tab, admin)
		if status != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("tab %s status=%d missing %q; body: %s", tab, status, want, body)
		}
		for _, nav := range []string{"?tab=overview", "?tab=quotes", "?tab=invoices", "?tab=payments", "?tab=jobs"} {
			if !strings.Contains(body, nav) {
				t.Fatalf("tab %s missing nav %q", tab, nav)
			}
		}
	}
	// Quotes tab shows the quote; jobs tab shows stage + invoice.
	_, body := getPage(t, ts, "/customers/custsalesa00000000000001?tab=jobs", admin)
	if !strings.Contains(body, "جديد") || !strings.Contains(body, "11") {
		t.Fatalf("jobs tab missing stage/invoice: %s", body)
	}

	// Edit company fields + credit limit (customers.edit + CSRF).
	_, body = getPage(t, ts, "/customers/custsalesa00000000000001", admin)
	csrf := extractCSRFToken(t, body)
	status, body, location := postCustomerForm(t, ts, "/customers/custsalesa00000000000001/edit", url.Values{
		"csrf_token": {csrf}, "name": {"عميل المبيعات"}, "phone": {"0100"},
		"credit_limit": {"5000"}, "tax_number": {"123-456"}, "commercial_reg": {"CR-1"},
		"address": {"القاهرة"}, "email": {"a@b.example"},
	}, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("edit status=%d loc=%q body: %s", status, location, body)
	}
	_, body = getPage(t, ts, "/customers/custsalesa00000000000001", admin)
	for _, want := range []string{"123-456", "CR-1", "5000.00", "a@b.example"} {
		if !strings.Contains(body, want) {
			t.Fatalf("profile after edit missing %q: %s", want, body)
		}
	}
	// No CSRF: 403.
	status, _, _ = postCustomerForm(t, ts, "/customers/custsalesa00000000000001/edit", url.Values{
		"name": {"x"},
	}, admin)
	if status != http.StatusForbidden {
		t.Fatalf("edit without CSRF=%d want 403", status)
	}
}

// TestCustomerProfileTabsDivBalanceShellIntact is the PR #213
// review P1 regression test: the invoices/quotes/jobs table-wrap
// </div> sat OUTSIDE its {{if}} (unlike payments), so on every tab
// the stray closers shut .app-main/.app-shell early and the rest
// of the page rendered outside the shell. Each tab must render
// with balanced divs and the page tail inside the shell.
func TestCustomerProfileTabsDivBalanceShellIntact(t *testing.T) {
	sqldb := openTestDB(t)
	seedSalesData(t, sqldb)
	ts := newSalesServer(t, sqldb)
	admin := loginAs(t, ts, "admin")

	// divDepth scans <div / </div> in order, returning the minimum
	// and final nesting depth.
	divDepth := func(html string) (minDepth, finalDepth int) {
		rest := html
		for {
			open := strings.Index(rest, "<div")
			closed := strings.Index(rest, "</div>")
			if open < 0 && closed < 0 {
				return minDepth, finalDepth
			}
			if closed >= 0 && (open < 0 || closed < open) {
				finalDepth--
				rest = rest[closed+len("</div>"):]
			} else {
				finalDepth++
				rest = rest[open+len("<div"):]
			}
			if finalDepth < minDepth {
				minDepth = finalDepth
			}
		}
	}

	for _, tab := range []string{"overview", "quotes", "invoices", "payments", "jobs"} {
		status, body := getPage(t, ts, "/customers/custsalesa00000000000001?tab="+tab, admin)
		if status != http.StatusOK {
			t.Fatalf("tab %s status=%d; body: %s", tab, status, body)
		}
		if n := strings.Count(body, `class="app-shell theme-`); n != 1 {
			t.Fatalf("tab %s: %d app-shell wrappers, want 1", tab, n)
		}
		// Balanced divs: depth never negative, ends at zero. A stray
		// </div> leaves the shell-close unmatched, so the scan ends
		// (and dips) below zero.
		if minDepth, finalDepth := divDepth(body); minDepth < 0 || finalDepth != 0 {
			t.Fatalf("tab %s: div depth min=%d final=%d, want min>=0 final=0", tab, minDepth, finalDepth)
		}
		// Shell intact: just before the shell-close pair (the two
		// </div> before the live.js script) exactly .app-shell and
		// .app-main must still be open — depth 2. The stray closers
		// shut both early, leaving depth 0 there, with the page tail
		// (delete section + back link) outside the shell.
		script := strings.LastIndex(body, `<script src="/static/live.js"`)
		if script < 0 {
			t.Fatalf("tab %s: shell-close script missing", tab)
		}
		beforeClose := strings.TrimSpace(body[:script])
		if !strings.HasSuffix(beforeClose, "</div>\n</div>") {
			t.Fatalf("tab %s: shell-close pair missing before live.js script", tab)
		}
		beforeClose = strings.TrimSuffix(beforeClose, "</div>\n</div>")
		if _, depth := divDepth(beforeClose); depth != 2 {
			t.Fatalf("tab %s: div depth before shell-close = %d, want 2 (.app-shell + .app-main still open)", tab, depth)
		}
		for _, tail := range []string{"حذف العميل", `href="/customers"`} {
			if i := strings.LastIndex(body, tail); i < 0 || i > script {
				t.Fatalf("tab %s: page tail %q missing before shell-close", tab, tail)
			}
		}
	}
}

func TestCustomerMergeAndAllocatePayment(t *testing.T) {
	sqldb := openTestDB(t)
	seedSalesData(t, sqldb)
	ts := newSalesServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	_, body := getPage(t, ts, "/customers/custsalesb00000000000001", admin)
	csrf := extractCSRFToken(t, body)

	// Merge without confirm: 422, both customers remain.
	status, _, _ := postCustomerForm(t, ts, "/customers/custsalesb00000000000001/merge", url.Values{
		"csrf_token": {csrf}, "target": {"custsalesa00000000000001"},
	}, admin)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("merge without confirm=%d want 422", status)
	}
	// Employee lacks customers.delete: 403 even with confirm+CSRF.
	emp := loginAs(t, ts, "employee")
	_, homeBody := getPage(t, ts, "/", emp)
	empCSRF := extractCSRFToken(t, homeBody)
	status, _, _ = postCustomerForm(t, ts, "/customers/custsalesb00000000000001/merge", url.Values{
		"csrf_token": {empCSRF}, "target": {"custsalesa00000000000001"}, "confirm": {"1"},
	}, emp)
	if status != http.StatusForbidden {
		t.Fatalf("employee merge=%d want 403", status)
	}
	// Confirmed merge: redirect to target, source gone.
	status, body, location := postCustomerForm(t, ts, "/customers/custsalesb00000000000001/merge", url.Values{
		"csrf_token": {csrf}, "target": {"custsalesa00000000000001"}, "confirm": {"1"},
	}, admin)
	if status != http.StatusSeeOther || location != "/customers/custsalesa00000000000001" {
		t.Fatalf("merge status=%d loc=%q body: %s", status, location, body)
	}
	status, _ = getPage(t, ts, "/customers/custsalesb00000000000001", admin)
	if status != http.StatusNotFound {
		t.Fatalf("merged source GET=%d want 404", status)
	}

	// Allocate 50.00 against the open 114.00 invoice.
	_, body = getPage(t, ts, "/customers/custsalesa00000000000001?tab=payments", admin)
	csrf = extractCSRFToken(t, body)
	status, body, location = postCustomerForm(t, ts, "/customers/custsalesa00000000000001/allocate-payment", url.Values{
		"csrf_token": {csrf}, "amount": {"50"}, "method": {"cash"},
	}, admin)
	if status != http.StatusSeeOther || !strings.Contains(location, "tab=payments") {
		t.Fatalf("allocate status=%d loc=%q body: %s", status, location, body)
	}
	var paid int64
	if err := sqldb.QueryRow(`SELECT COALESCE(SUM(amount),0) FROM payments`).Scan(&paid); err != nil || paid != 5000 {
		t.Fatalf("payments sum=%d err=%v want 5000", paid, err)
	}
	// Over-allocation: 422, nothing more stored.
	status, _, _ = postCustomerForm(t, ts, "/customers/custsalesa00000000000001/allocate-payment", url.Values{
		"csrf_token": {csrf}, "amount": {"999"}, "method": {"cash"},
	}, admin)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("over-allocate=%d want 422", status)
	}
	if err := sqldb.QueryRow(`SELECT COALESCE(SUM(amount),0) FROM payments`).Scan(&paid); err != nil || paid != 5000 {
		t.Fatalf("payments sum after refusal=%d err=%v", paid, err)
	}
	// Employee lacks invoices.payment: 403.
	status, _, _ = postCustomerForm(t, ts, "/customers/custsalesa00000000000001/allocate-payment", url.Values{
		"csrf_token": {empCSRF}, "amount": {"1"}, "method": {"cash"},
	}, emp)
	if status != http.StatusForbidden {
		t.Fatalf("employee allocate=%d want 403", status)
	}
}

func TestInvoicesListTabsAndKPIs(t *testing.T) {
	sqldb := openTestDB(t)
	seedSalesData(t, sqldb)
	ts := newSalesServer(t, sqldb)
	admin := loginAs(t, ts, "admin")

	status, body := getPage(t, ts, "/invoices", admin)
	if status != http.StatusOK {
		t.Fatalf("GET /invoices=%d body: %s", status, body)
	}
	// KPIs: receivable 114.00, overdue 114.00 (issued 40 days ago).
	for _, want := range []string{"114.00", "عميل المبيعات", "?tab=open", "?tab=paid", "?tab=draft", "?tab=overdue"} {
		if !strings.Contains(body, want) {
			t.Fatalf("invoice list missing %q: %s", want, body)
		}
	}
	status, body = getPage(t, ts, "/invoices?tab=paid", admin)
	if status != http.StatusOK || strings.Contains(body, "عميل المبيعات") {
		t.Fatalf("paid tab should be empty: %d %s", status, body)
	}
	status, body = getPage(t, ts, "/invoices?tab=overdue", admin)
	if status != http.StatusOK || !strings.Contains(body, "عميل المبيعات") {
		t.Fatalf("overdue tab missing invoice: %d %s", status, body)
	}
}
