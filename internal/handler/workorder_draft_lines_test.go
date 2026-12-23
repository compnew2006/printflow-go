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

// Draft-line delete + stock-deduction honesty + Enter guard
// (live tour 2026-12-23): draft lines had no visible delete, Enter
// inside a line form submitted the whole line, and nothing on the
// page said when paper stock is (and is not) deducted.

func newDraftLineServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders/new", srv.WorkOrderNew)
	mux.HandleFunc("POST /work-orders/new/lines", srv.WorkOrderAddLine)
	mux.HandleFunc("POST /work-orders/new/lines/{lineID}/delete", srv.WorkOrderDeleteLine)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func addServicesLine(t *testing.T, ts *httptest.Server, cookie *http.Cookie, label string) string {
	t.Helper()
	_, body := getWorkOrder(t, ts, cookie)
	form := url.Values{
		"csrf_token": {extractCSRFToken(t, body)},
		"tab":        {"services"},
		"label":      {label},
		"qty":        {"2"},
		"unit_price": {"10"},
		"profit_pct": {"0"},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add line %q status = %d; body: %s", label, resp.StatusCode, respBody)
	}
	return string(respBody)
}

func TestWorkOrderDraftLineDelete(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newDraftLineServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")

	body := addServicesLine(t, ts, cookie, "سطر هيتحذف")
	addServicesLine(t, ts, cookie, "سطر هيقعد")
	if n := draftLineCount(t, sqldb); n != 2 {
		t.Fatalf("draft lines = %d, want 2", n)
	}
	// The draft table must offer a visible delete per line.
	if !strings.Contains(body, "احذف السطر") || !strings.Contains(body, "/work-orders/new/lines/") {
		t.Fatalf("draft lines render no delete action; body: %s", body)
	}
	var lineID int64
	if err := sqldb.QueryRow(
		"SELECT id FROM invoice_lines WHERE label = 'سطر هيتحذف'").Scan(&lineID); err != nil {
		t.Fatal(err)
	}
	_, page := getWorkOrder(t, ts, cookie)
	resp := postForm(t, ts.URL+"/work-orders/new/lines/"+itoa(lineID)+"/delete",
		url.Values{"csrf_token": {extractCSRFToken(t, page)}}, []*http.Cookie{cookie})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete status = %d, want 200; body: %s", resp.StatusCode, respBody)
	}
	if n := draftLineCount(t, sqldb); n != 1 {
		t.Fatalf("draft lines after delete = %d, want 1", n)
	}
	if strings.Contains(string(respBody), "سطر هيتحذف") || !strings.Contains(string(respBody), "سطر هيقعد") {
		t.Fatalf("page after delete must drop only the deleted line; body: %s", respBody)
	}
	// Totals recompute from the remaining line (2 x 10.00 + 14% VAT).
	if !strings.Contains(string(respBody), "22.80") {
		t.Fatalf("totals after delete must show 22.80; body: %s", respBody)
	}
	// Deleting the same line again is a clear 422, not a silent no-op.
	_, page = getWorkOrder(t, ts, cookie)
	resp2 := postForm(t, ts.URL+"/work-orders/new/lines/"+itoa(lineID)+"/delete",
		url.Values{"csrf_token": {extractCSRFToken(t, page)}}, []*http.Cookie{cookie})
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnprocessableEntity {
		b, _ := io.ReadAll(resp2.Body)
		t.Fatalf("re-delete status = %d, want 422; body: %s", resp2.StatusCode, b)
	}
	if n := draftLineCount(t, sqldb); n != 1 {
		t.Fatalf("draft lines after re-delete = %d, want 1", n)
	}
}

func TestWorkOrderDraftLineDeleteRefusesFinalisedAndForeign(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newDraftLineServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	addServicesLine(t, ts, cookie, "سطر مقفول")
	var lineID, invoiceID int64
	if err := sqldb.QueryRow("SELECT id, invoice_id FROM invoice_lines").Scan(&lineID, &invoiceID); err != nil {
		t.Fatal(err)
	}
	// Finalise behind the handler's back: the line is locked now.
	if _, err := sqldb.Exec(
		"UPDATE invoices SET status = 'finalised', number = 'INV-1' WHERE id = ?", invoiceID); err != nil {
		t.Fatal(err)
	}
	// A fresh draft starts on next GET; deleting the finalised
	// invoice's line through it must refuse and keep the line.
	_, page := getWorkOrder(t, ts, cookie)
	resp := postForm(t, ts.URL+"/work-orders/new/lines/"+itoa(lineID)+"/delete",
		url.Values{"csrf_token": {extractCSRFToken(t, page)}}, []*http.Cookie{cookie})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("delete finalised line status = %d, want 422; body: %s", resp.StatusCode, b)
	}
	if n := draftLineCount(t, sqldb); n != 1 {
		t.Fatalf("finalised line count = %d, want 1 (kept)", n)
	}
	// Unknown line id: same clear refusal.
	resp2 := postForm(t, ts.URL+"/work-orders/new/lines/999999/delete",
		url.Values{"csrf_token": {extractCSRFToken(t, page)}}, []*http.Cookie{cookie})
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnprocessableEntity {
		b, _ := io.ReadAll(resp2.Body)
		t.Fatalf("delete unknown line status = %d, want 422; body: %s", resp2.StatusCode, b)
	}
}

func TestWorkOrderPageExplainsStockDeductionAndEnterGuard(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newDraftLineServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	_, body := getWorkOrder(t, ts, cookie)
	for _, want := range []string{
		// When stock IS deducted (BOM products only, once).
		"وصفة خامات",
		"جاهز للتسليم",
		// Pricing lines do NOT deduct; sheets are costing/warning.
		"ما بتخصمش من مخزون الورق تلقائيًا",
		"صرف يدوي",
		// Enter guard wiring + hint.
		`data-no-enter-submit`,
		`/static/workorder.js`,
		"Enter",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("work-order page missing %q", want)
		}
	}
	// Every pricing line form carries the guard (12 tabs).
	if n := strings.Count(body, `data-no-enter-submit`); n < 12 {
		t.Fatalf("data-no-enter-submit count = %d, want >= 12 (one per line form)", n)
	}
}

func TestWorkOrderDraftLineDeleteRequiresInvoicesCreate(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234509", "workshop1", "workshop")
	ts := newDraftLineServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	addServicesLine(t, ts, admin, "سطر محمي")
	var lineID int64
	if err := sqldb.QueryRow("SELECT id FROM invoice_lines").Scan(&lineID); err != nil {
		t.Fatal(err)
	}
	workshop := loginAs(t, ts, "workshop1")
	// CSRF token from the home page's logout form (workshop cannot
	// open the pricing page at all).
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(workshop)
	homeResp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	homeBody, _ := io.ReadAll(homeResp.Body)
	homeResp.Body.Close()
	resp := postForm(t, ts.URL+"/work-orders/new/lines/"+itoa(lineID)+"/delete",
		url.Values{"csrf_token": {extractCSRFToken(t, string(homeBody))}},
		[]*http.Cookie{workshop})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("workshop delete status = %d, want 403; body: %s", resp.StatusCode, b)
	}
	if n := draftLineCount(t, sqldb); n != 1 {
		t.Fatalf("line count after forbidden delete = %d, want 1", n)
	}
}
