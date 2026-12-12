package handler_test

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
