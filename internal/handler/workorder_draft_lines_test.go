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
	var draftPublicID string
	if err := sqldb.QueryRow(
		`SELECT l.id, i.public_id FROM invoice_lines l
		   JOIN invoices i ON i.id = l.invoice_id
		  WHERE l.label = 'سطر هيتحذف'`).Scan(&lineID, &draftPublicID); err != nil {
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
	// Exactly one invoice.line_delete activity row, on this draft.
	var activityRows int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM activity_log
		  WHERE action = 'invoice.line_delete' AND entity = 'invoice'
		    AND entity_public_id = ?`, draftPublicID).Scan(&activityRows); err != nil {
		t.Fatal(err)
	}
	if activityRows != 1 {
		t.Fatalf("invoice.line_delete activity rows = %d, want 1", activityRows)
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
	// The refused re-delete wrote no second activity row.
	if err := sqldb.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'invoice.line_delete'",
	).Scan(&activityRows); err != nil {
		t.Fatal(err)
	}
	if activityRows != 1 {
		t.Fatalf("invoice.line_delete rows after re-delete = %d, want 1", activityRows)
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
	// A real line on ANOTHER user's still-open draft: deleting it
	// through admin's current draft must refuse and keep it (the
	// guarded delete is scoped to the session draft, not just to
	// "some draft somewhere").
	seedRoleUser(t, sqldb, "0123456789abcdef01234510", "other1", "admin")
	var otherID int64
	if err := sqldb.QueryRow(
		"SELECT id FROM users WHERE login = 'other1'").Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	res, err := sqldb.Exec(
		`INSERT INTO invoices (public_id, status, created_by, branch_id)
		 VALUES ('foreigndraft000000000001', 'draft', ?, 1)`, otherID)
	if err != nil {
		t.Fatal(err)
	}
	foreignInvoiceID, _ := res.LastInsertId()
	res, err = sqldb.Exec(
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (?, 'سطر مسودة تانية', 1, 1000, 1000, '{"tab":"services"}', 1)`, foreignInvoiceID)
	if err != nil {
		t.Fatal(err)
	}
	foreignLineID, _ := res.LastInsertId()
	resp3 := postForm(t, ts.URL+"/work-orders/new/lines/"+itoa(foreignLineID)+"/delete",
		url.Values{"csrf_token": {extractCSRFToken(t, page)}}, []*http.Cookie{cookie})
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusUnprocessableEntity {
		b, _ := io.ReadAll(resp3.Body)
		t.Fatalf("delete foreign draft line status = %d, want 422; body: %s", resp3.StatusCode, b)
	}
	var kept int
	if err := sqldb.QueryRow(
		"SELECT COUNT(*) FROM invoice_lines WHERE id = ?", foreignLineID).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 1 {
		t.Fatalf("foreign draft line kept = %d, want 1", kept)
	}
}

func TestWorkOrderDraftLineDeleteRefusesStorefrontLockedDraft(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newDraftLineServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	addServicesLine(t, ts, cookie, "سطر عرض متجر")
	var lineID, invoiceID int64
	if err := sqldb.QueryRow("SELECT id, invoice_id FROM invoice_lines").Scan(&lineID, &invoiceID); err != nil {
		t.Fatal(err)
	}
	// Link the draft to an unconverted storefront request: the
	// approved-quote lock must refuse the delete like AddLine does.
	// (Status 'new': the schema CHECK only allows 'priced' with a
	// quotation+order too; the guard counts any status != converted.)
	res, err := sqldb.Exec(
		"INSERT INTO customers (public_id, name) VALUES ('sfdeletecustomer00000001', 'عميل متجر')")
	if err != nil {
		t.Fatal(err)
	}
	customerID, _ := res.LastInsertId()
	if _, err := sqldb.Exec(
		`INSERT INTO storefront_requests
		   (public_id, customer_id, branch_id, work_type, description, qty, needed_by, status, invoice_id)
		 VALUES ('sfdeleterequest000000001', ?, 1, 'كروت', 'طلب', 1, '2099-01-10', 'new', ?)`,
		customerID, invoiceID); err != nil {
		t.Fatal(err)
	}
	_, page := getWorkOrder(t, ts, cookie)
	resp := postForm(t, ts.URL+"/work-orders/new/lines/"+itoa(lineID)+"/delete",
		url.Values{"csrf_token": {extractCSRFToken(t, page)}}, []*http.Cookie{cookie})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("delete storefront-locked line status = %d, want 422; body: %s", resp.StatusCode, b)
	}
	if n := draftLineCount(t, sqldb); n != 1 {
		t.Fatalf("storefront-locked line count = %d, want 1 (kept)", n)
	}
	var activityRows int
	if err := sqldb.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'invoice.line_delete'",
	).Scan(&activityRows); err != nil {
		t.Fatal(err)
	}
	if activityRows != 0 {
		t.Fatalf("invoice.line_delete rows for refused delete = %d, want 0", activityRows)
	}
}

func TestWorkOrderPageExplainsStockDeductionAndEnterGuard(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newDraftLineServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	_, body := getWorkOrder(t, ts, cookie)
	for _, want := range []string{
		// When stock IS deducted (BOM-linked lines only, once) —
		// including a sized-pricing line linked to a BOM catalog
		// product, which the blanket "pricing lines never deduct"
		// wording used to hide.
		"وصفة خامات",
		"جاهز للتسليم",
		"سطر «تسعير بالمقاس» لو اخترت له منتج كتالوج له وصفة خامات (BOM) بيخصم مرة واحدة",
		// Pricing lines WITHOUT a catalog product do NOT deduct;
		// sheets are costing/warning only.
		"سطور التسعير من غير منتج كتالوج (أوفست/ديجيتال وغيرها) ما بتخصمش من مخزون الورق تلقائيًا",
		// Manual issue is only for what was not auto-deducted.
		"الصرف اليدوي من صفحة «الخامات والمخزون» للي ما اتخصمش تلقائيًا بس",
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
	// Beside the finalise button the same qualification repeats:
	// BOM-linked sized lines deduct, unlinked pricing lines don't,
	// manual issue only for the rest.
	addServicesLine(t, ts, cookie, "سطر للقفل")
	_, body = getWorkOrder(t, ts, cookie)
	for _, want := range []string{
		"احفظ واقفل الفاتورة",
		"ومنها سطر «تسعير بالمقاس» لو اخترت له منتج كده",
		"سطور التسعير من غير منتج كتالوج (أوفست/ديجيتال) ما بتخصمش تلقائيًا",
		"الصرف اليدوي من «الخامات والمخزون» للي ما اتخصمش بس",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("finalise stock note missing %q", want)
		}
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
