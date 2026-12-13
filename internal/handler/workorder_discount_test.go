package handler_test

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// D5: the audit variant must be enterable in the work-order UI —
// services line cost 1010.00, profit 20% (gross 1212.00), then a
// discount of 10% in the totals form: discount 121.20, net 1090.80,
// VAT 14% = 152.71, grand 1243.51, persisted across a reload and
// shown identically on the invoice page and its print copy.
func newDiscountServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders/new", srv.WorkOrderNew)
	mux.HandleFunc("POST /work-orders/new/lines", srv.WorkOrderAddLine)
	mux.HandleFunc("POST /work-orders/new/discount", srv.WorkOrderSetDiscount)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("GET /invoices/{publicID}/print", srv.InvoicePrintView)
	mux.HandleFunc("POST /invoices/{publicID}/discount", srv.InvoiceSetDiscount)
	mux.HandleFunc("POST /invoices/{publicID}/finalise", srv.InvoiceFinalise)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func postDiscountForm(t *testing.T, ts *httptest.Server, path, csrf, pct string, cookie *http.Cookie) (int, string) {
	t.Helper()
	form := url.Values{"csrf_token": {csrf}, "discount_pct": {pct}}
	resp := postForm(t, ts.URL+path, form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestWorkOrderDiscountAuditVariant(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newDiscountServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	if !strings.Contains(body, `name="discount_pct"`) {
		t.Fatalf("work-order page has no discount_pct field; body: %s", body)
	}
	// Audit line via the services tab: qty 1 x 1010.00, profit 20%.
	form := url.Values{
		"csrf_token": {extractCSRFToken(t, body)},
		"tab":        {"services"},
		"label":      {"شغلانة التدقيق"},
		"qty":        {"1"},
		"unit_price": {"1010.00"},
		"profit_pct": {"20"},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add audit line status = %d; body: %s", resp.StatusCode, respBody)
	}
	for _, want := range []string{"1010.00", "1212.00"} {
		if !strings.Contains(string(respBody), want) {
			t.Fatalf("after line, page missing %q; body: %s", want, respBody)
		}
	}

	// Discount 10% in the totals form.
	status, body := postDiscountForm(t, ts, "/work-orders/new/discount",
		extractCSRFToken(t, string(respBody)), "10", cookie)
	if status != http.StatusOK {
		t.Fatalf("set discount status = %d; body: %s", status, body)
	}
	for _, want := range []string{"1212.00", "121.20", "1090.80", "152.71", "1243.51"} {
		if !strings.Contains(body, want) {
			t.Fatalf("discounted totals missing %q; body: %s", want, body)
		}
	}
	// Persisted: a fresh GET shows the same totals and the field
	// carries the stored percent.
	status, body = getWorkOrder(t, ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("reload status = %d", status)
	}
	for _, want := range []string{"121.20", "1090.80", "152.71", "1243.51", `value="10"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("reloaded page missing %q; body: %s", want, body)
		}
	}
	var pct int
	var publicID string
	if err := sqldb.QueryRow(
		"SELECT discount_pct, public_id FROM invoices WHERE status = 'draft' ORDER BY id DESC LIMIT 1",
	).Scan(&pct, &publicID); err != nil {
		t.Fatal(err)
	}
	if pct != 10 {
		t.Fatalf("stored discount_pct = %d, want 10", pct)
	}

	// Invoice page and print copy show the same discounted totals.
	for _, path := range []string{"/invoices/" + publicID, "/invoices/" + publicID + "/print"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.AddCookie(cookie)
		resp, err := noRedirectClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		pageBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d; body: %s", path, resp.StatusCode, pageBody)
		}
		for _, want := range []string{"1212.00", "121.20", "1090.80", "152.71", "1243.51"} {
			if !strings.Contains(string(pageBody), want) {
				t.Fatalf("GET %s missing %q; body: %s", path, want, pageBody)
			}
		}
	}
}

// Invalid percents are a 422 mentioning الخصم and leave the stored
// discount untouched; the invoice-page form edits the same draft.
func TestWorkOrderDiscountValidationAndInvoiceForm(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newDiscountServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	form := url.Values{
		"csrf_token": {extractCSRFToken(t, body)},
		"tab":        {"services"},
		"label":      {"شغل"},
		"qty":        {"1"},
		"unit_price": {"100.00"},
		"profit_pct": {"0"},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add line status = %d; body: %s", resp.StatusCode, respBody)
	}
	csrf := extractCSRFToken(t, string(respBody))
	if status, body := postDiscountForm(t, ts, "/work-orders/new/discount", csrf, "10", cookie); status != http.StatusOK {
		t.Fatalf("set 10%% status = %d; body: %s", status, body)
	}
	for _, bad := range []string{"-1", "101", "abc", "10.5"} {
		_, page := getWorkOrder(t, ts, cookie)
		status, body := postDiscountForm(t, ts, "/work-orders/new/discount",
			extractCSRFToken(t, page), bad, cookie)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("discount_pct=%q status = %d, want 422; body: %s", bad, status, body)
		}
		if !strings.Contains(body, "الخصم") {
			t.Fatalf("discount_pct=%q 422 must mention الخصم; body: %s", bad, body)
		}
		var pct int
		if err := sqldb.QueryRow("SELECT discount_pct FROM invoices WHERE status = 'draft'").Scan(&pct); err != nil {
			t.Fatal(err)
		}
		if pct != 10 {
			t.Fatalf("after refused %q stored discount_pct = %d, want unchanged 10", bad, pct)
		}
	}

	// The invoice draft page carries the same form; setting 0 there
	// clears the discount (gross 100.00, VAT 14.00, grand 114.00).
	var publicID string
	if err := sqldb.QueryRow("SELECT public_id FROM invoices WHERE status = 'draft'").Scan(&publicID); err != nil {
		t.Fatal(err)
	}
	status, invBody := getInvoice(t, ts, publicID, cookie)
	if status != http.StatusOK || !strings.Contains(invBody, `name="discount_pct"`) {
		t.Fatalf("invoice draft page status %d, discount field present %v; body: %s",
			status, strings.Contains(invBody, `name="discount_pct"`), invBody)
	}
	status, body = postDiscountForm(t, ts, "/invoices/"+publicID+"/discount",
		extractCSRFToken(t, invBody), "0", cookie)
	if status != http.StatusSeeOther && status != http.StatusOK {
		t.Fatalf("invoice discount 0 status = %d; body: %s", status, body)
	}
	status, invBody = getInvoice(t, ts, publicID, cookie)
	if status != http.StatusOK {
		t.Fatalf("invoice reload status = %d", status)
	}
	for _, want := range []string{"100.00", "14.00", "114.00"} {
		if !strings.Contains(invBody, want) {
			t.Fatalf("cleared-discount invoice missing %q; body: %s", want, invBody)
		}
	}
}

// discountInputTag extracts the rendered discount_pct <input> tag so
// tests can pin its attributes (e.g. no required: clearing the field
// must reach the server, which treats empty as 0).
func discountInputTag(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`<input[^>]*name="discount_pct"[^>]*>`).FindString(body)
	if m == "" {
		t.Fatalf("no discount_pct input in body: %s", body)
	}
	return m
}

func discountActivityActions(t *testing.T, sqldb *sql.DB) []string {
	t.Helper()
	rows, err := sqldb.Query(
		`SELECT action FROM activity_log
		 WHERE entity = 'invoice' AND action LIKE 'invoice.discount%'
		 ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatal(err)
		}
		actions = append(actions, action)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return actions
}

// A successful discount set writes exactly one activity entry per
// change (actor, invoice, old->new percent in the action code —
// activity_log has no details column) on BOTH the work-order and
// invoice paths; invalid and finalised attempts log nothing. The
// discount inputs carry no required attribute, so clearing the field
// (empty = 0 server-side) is reachable in the UI.
func TestDiscountActivityLog(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newDiscountServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	if tag := discountInputTag(t, body); strings.Contains(tag, "required") {
		t.Fatalf("work-order discount input is required, clearing unreachable: %s", tag)
	}
	form := url.Values{
		"csrf_token": {extractCSRFToken(t, body)},
		"tab":        {"services"},
		"label":      {"شغل"},
		"qty":        {"1"},
		"unit_price": {"100.00"},
		"profit_pct": {"0"},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add line status = %d; body: %s", resp.StatusCode, respBody)
	}
	csrf := extractCSRFToken(t, string(respBody))

	// Work-order path: 0 -> 10 logs one entry.
	if status, body := postDiscountForm(t, ts, "/work-orders/new/discount", csrf, "10", cookie); status != http.StatusOK {
		t.Fatalf("set 10%% status = %d; body: %s", status, body)
	}
	var publicID string
	var adminID int64
	if err := sqldb.QueryRow("SELECT public_id FROM invoices WHERE status = 'draft'").Scan(&publicID); err != nil {
		t.Fatal(err)
	}
	if err := sqldb.QueryRow("SELECT id FROM users WHERE login = 'admin'").Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	var userID, branchID int64
	var entityPublicID string
	if err := sqldb.QueryRow(
		`SELECT user_id, entity_public_id, branch_id FROM activity_log
		 WHERE action = 'invoice.discount:0->10'`,
	).Scan(&userID, &entityPublicID, &branchID); err != nil {
		t.Fatalf("discount activity entry missing: %v (actions: %v)", err, discountActivityActions(t, sqldb))
	}
	if userID != adminID || entityPublicID != publicID || branchID != 1 {
		t.Fatalf("activity = user %d entity %q branch %d, want %d %q 1",
			userID, entityPublicID, branchID, adminID, publicID)
	}

	// Invalid percent: 422, no new entry.
	if status, _ := postDiscountForm(t, ts, "/work-orders/new/discount", csrf, "101", cookie); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid discount status = %d, want 422", status)
	}
	if got := discountActivityActions(t, sqldb); len(got) != 1 {
		t.Fatalf("after invalid attempt actions = %v, want 1 entry", got)
	}

	// Invoice path, empty clears: 10 -> 0 logs a second entry.
	status, invBody := getInvoice(t, ts, publicID, cookie)
	if status != http.StatusOK {
		t.Fatalf("invoice page status = %d; body: %s", status, invBody)
	}
	if tag := discountInputTag(t, invBody); strings.Contains(tag, "required") {
		t.Fatalf("invoice discount input is required, clearing unreachable: %s", tag)
	}
	csrf = extractCSRFToken(t, invBody)
	if status, body := postDiscountForm(t, ts, "/invoices/"+publicID+"/discount", csrf, "", cookie); status != http.StatusSeeOther {
		t.Fatalf("clear discount status = %d; body: %s", status, body)
	}
	if got := discountActivityActions(t, sqldb); len(got) != 2 || got[1] != "invoice.discount:10->0" {
		t.Fatalf("actions = %v, want [invoice.discount:0->10 invoice.discount:10->0]", got)
	}

	// Finalised: discount attempt is refused and logs nothing.
	resp = postForm(t, ts.URL+"/invoices/"+publicID+"/finalise",
		url.Values{"csrf_token": {csrf}}, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("finalise status = %d, want 303", resp.StatusCode)
	}
	if status, _ := postDiscountForm(t, ts, "/invoices/"+publicID+"/discount", csrf, "5", cookie); status != http.StatusUnprocessableEntity {
		t.Fatalf("finalised discount status = %d, want 422", status)
	}
	if got := discountActivityActions(t, sqldb); len(got) != 2 {
		t.Fatalf("after finalised attempt actions = %v, want still 2 entries", got)
	}
}

// A draft viewer without invoices.create sees no discount form on
// either page (the POST would 403); the pages themselves still render.
func TestDiscountFormHiddenWithoutInvoicesCreate(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newDiscountServer(t, sqldb)
	cookie := loginSession(t, ts)
	if status, body := getWorkOrder(t, ts, cookie); status != http.StatusOK ||
		!strings.Contains(body, `name="discount_pct"`) {
		t.Fatalf("work-order page before deny: status %d, discount field %v",
			status, strings.Contains(body, `name="discount_pct"`))
	}
	var publicID string
	var adminID int64
	if err := sqldb.QueryRow("SELECT public_id FROM invoices WHERE status = 'draft'").Scan(&publicID); err != nil {
		t.Fatal(err)
	}
	if err := sqldb.QueryRow("SELECT id FROM users WHERE login = 'admin'").Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		`INSERT INTO permissions (user_id, screen, operation, allowed)
		 VALUES (?, 'invoices', 'create', 0)`, adminID); err != nil {
		t.Fatal(err)
	}
	if status, body := getInvoice(t, ts, publicID, cookie); status != http.StatusOK ||
		strings.Contains(body, `name="discount_pct"`) {
		t.Fatalf("invoice page without invoices.create: status %d, discount field present %v; body: %s",
			status, strings.Contains(body, `name="discount_pct"`), body)
	}
	if status, body := getWorkOrder(t, ts, cookie); status != http.StatusOK ||
		strings.Contains(body, `name="discount_pct"`) {
		t.Fatalf("work-order page without invoices.create: status %d, discount field present %v; body: %s",
			status, strings.Contains(body, `name="discount_pct"`), body)
	}
}
