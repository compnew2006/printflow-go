package handler_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/tenant"
)

func newQuotationsServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /quotations", srv.QuotationsList)
	mux.HandleFunc("POST /quotations", srv.QuotationCreate)
	mux.HandleFunc("POST /quotations/{publicID}/convert", srv.QuotationConvert)
	mux.HandleFunc("POST /quotations/{publicID}/delete", srv.QuotationDelete)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func TestQuotationsAnonymousRedirects(t *testing.T) {
	ts := newQuotationsServer(t, openTestDB(t))
	status, _, location := getCustomers(t, ts, "/quotations", nil)
	if status != http.StatusFound || location != "/login" {
		t.Fatalf("anon = %d -> %q, want 302 /login", status, location)
	}
}

func TestQuotationsCreateListConvertDelete(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234531", "staff-q", "employee")
	cust := seedCustomer(t, sqldb, "عميل العروض", "", 0)
	// One expired quote seeded directly: must not inflate open header.
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3, MaxCustomers: 500})
	expired, err := st.AddQuotation(context.Background(), store.Quotation{
		CustomerName: "منتهي قديم", Total: money.Piaster(50000), ValidUntil: "2020-01-01", BranchID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := newQuotationsServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	status, body, _ := getCustomers(t, ts, "/quotations", admin)
	if status != http.StatusOK || !strings.Contains(body, "عميل العروض") {
		t.Fatalf("GET = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "عروض مفتوحة: 0") {
		t.Fatalf("open header must exclude expired; body: %s", body)
	}
	csrf := extractCSRFToken(t, body)
	validUntil := time.Now().AddDate(0, 0, 30).Format("2006-01-02")

	// Invalid total/date -> 422, nothing stored.
	for _, form := range []url.Values{
		{"csrf_token": {csrf}, "customer_id": {strconv.FormatInt(cust.ID, 10)}, "total": {"abc"}, "valid_until": {validUntil}},
		{"csrf_token": {csrf}, "customer_id": {strconv.FormatInt(cust.ID, 10)}, "total": {"-5"}, "valid_until": {validUntil}},
		{"csrf_token": {csrf}, "customer_id": {strconv.FormatInt(cust.ID, 10)}, "total": {"100"}, "valid_until": {"not-a-date"}},
		{"csrf_token": {csrf}, "customer_id": {"99999"}, "total": {"100"}, "valid_until": {validUntil}},
	} {
		status, body, _ = postCustomerForm(t, ts, "/quotations", form, admin)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("invalid create %v = %d, want 422; body: %s", form, status, body)
		}
	}
	// Valid create -> PRG, open count 1.
	status, body, location := postCustomerForm(t, ts, "/quotations", url.Values{
		"csrf_token": {csrf}, "customer_id": {strconv.FormatInt(cust.ID, 10)},
		"total": {"1234.50"}, "valid_until": {validUntil},
	}, admin)
	if status != http.StatusSeeOther || location != "/quotations" {
		t.Fatalf("create = %d/%q; body: %s", status, location, body)
	}
	status, body, _ = getCustomers(t, ts, "/quotations?status=open", admin)
	if status != http.StatusOK || !strings.Contains(body, "عروض مفتوحة: 1") ||
		!strings.Contains(body, "عميل العروض") || strings.Contains(body, "منتهي قديم") {
		t.Fatalf("open filter wrong; body: %s", body)
	}
	// Expired filter shows expired only, labelled منتهي.
	status, body, _ = getCustomers(t, ts, "/quotations?status=expired", admin)
	if !strings.Contains(body, "منتهي قديم") || strings.Contains(body, "<td>"+validUntil+"</td>") {
		t.Fatalf("expired filter wrong; body: %s", body)
	}
	var pub string
	if err := sqldb.QueryRow(`SELECT public_id FROM quotations WHERE customer_name='عميل العروض'`).Scan(&pub); err != nil {
		t.Fatal(err)
	}
	// Validity is required server-side and marked required in the UI.
	if !strings.Contains(body, "صالح لحد تاريخ (مطلوب") ||
		!strings.Contains(body, `name="valid_until" value="" required`) &&
			!strings.Contains(body, `name="valid_until"`) {
		t.Fatalf("valid_until not marked required; body: %s", body)
	}
	// Convert -> PRG to the created draft invoice (convert used to
	// only flip the status and create nothing); second convert -> 422.
	status, _, location = postCustomerForm(t, ts, "/quotations/"+pub+"/convert", url.Values{"csrf_token": {csrf}}, admin)
	if status != http.StatusSeeOther || !strings.HasPrefix(location, "/invoices/") {
		t.Fatalf("convert = %d -> %q, want 303 to the draft invoice", status, location)
	}
	var invStatus string
	var lineSum int64
	invPub := strings.TrimPrefix(location, "/invoices/")
	if err := sqldb.QueryRow(
		`SELECT i.status, COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines
		                             WHERE invoice_id = i.id), 0)
		   FROM invoices i WHERE i.public_id = ?`, invPub).Scan(&invStatus, &lineSum); err != nil {
		t.Fatalf("converted draft lookup: %v", err)
	}
	if invStatus != "draft" || lineSum != 123450 {
		t.Fatalf("converted draft = %s sum %d, want draft/123450", invStatus, lineSum)
	}
	var orderCount int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM orders WHERE invoice_id =
		   (SELECT id FROM invoices WHERE public_id = ?)`, invPub).Scan(&orderCount); err != nil || orderCount != 1 {
		t.Fatalf("work orders for draft = %d, %v; want 1", orderCount, err)
	}
	status, body, _ = postCustomerForm(t, ts, "/quotations/"+pub+"/convert", url.Values{"csrf_token": {csrf}}, admin)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "اتحوّل") {
		t.Fatalf("double convert = %d; body: %s", status, body)
	}
	// Delete by non-manager -> 403, row survives.
	staff := loginAs(t, ts, "staff-q")
	_, staffBody, _ := getCustomers(t, ts, "/quotations", staff)
	staffCSRF := extractCSRFToken(t, staffBody)
	status, _, _ = postCustomerForm(t, ts, "/quotations/"+expired.PublicID+"/delete",
		url.Values{"csrf_token": {staffCSRF}, "confirm": {"1"}}, staff)
	if status != http.StatusForbidden {
		t.Fatalf("staff delete = %d, want 403", status)
	}
	// Manager without confirm -> 422; with confirm -> PRG + activity log.
	status, _, _ = postCustomerForm(t, ts, "/quotations/"+expired.PublicID+"/delete",
		url.Values{"csrf_token": {csrf}}, admin)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("delete no confirm = %d, want 422", status)
	}
	status, _, _ = postCustomerForm(t, ts, "/quotations/"+expired.PublicID+"/delete",
		url.Values{"csrf_token": {csrf}, "confirm": {"1"}}, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("manager delete = %d", status)
	}
	var n, logs int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM quotations").Scan(&n); err != nil || n != 1 {
		t.Fatalf("quotations = %d, %v; want 1", n, err)
	}
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM activity_log WHERE action='quotation.delete'`).Scan(&logs); err != nil || logs != 1 {
		t.Fatalf("delete logs = %d, %v; want 1", logs, err)
	}
}

// TestQuotationConvertLimitHitReturns422: converting when the tenant
// is at its invoices/month plan limit is a user-facing refusal —
// 422 with the Arabic limit message, never a bare 500 — and the
// refused convert creates nothing (quote stays saved).
func TestQuotationConvertLimitHitReturns422(t *testing.T) {
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "مطبعة ألفا", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	// Cap invoices/month at 1; the one seeded invoice below fills it.
	var tenantID int64
	if err := sysdb.QueryRow("SELECT id FROM tenants WHERE slug = 'aa'").Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := sysdb.Exec(
		`INSERT INTO tenant_limits (tenant_id, "key", value) VALUES (?, 'max_invoices_month', 1)`,
		tenantID); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	aaDB, err := reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := aaDB.Exec("UPDATE users SET must_change = 0 WHERE login = 'admin-a'"); err != nil {
		t.Fatal(err)
	}
	if _, err := aaDB.Exec(
		`INSERT INTO invoices (public_id, status, created_by, branch_id)
		 VALUES ('0123456789abcdef01234599', 'draft', 0, 1)`); err != nil {
		t.Fatal(err)
	}
	st := store.NewStore(aaDB, limits.Limits{
		MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500,
	})
	q, err := st.AddQuotation(context.Background(), store.Quotation{
		CustomerName: "عميل الحد", Total: money.Piaster(10000),
		ValidUntil: "2099-01-01", BranchID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := handler.NewWithRegistry(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("GET /quotations", srv.QuotationsList)
	mux.HandleFunc("POST /quotations/{publicID}/convert", srv.QuotationConvert)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	adminA := loginSessionSlug(t, ts, "aa", "admin-a", "pass-a")
	status, body, _ := getCustomers(t, ts, "/quotations", adminA)
	if status != http.StatusOK {
		t.Fatalf("GET /quotations = %d; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)
	status, body, _ = postCustomerForm(t, ts, "/quotations/"+q.PublicID+"/convert",
		url.Values{"csrf_token": {csrf}}, adminA)
	if status != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "وصلت للحد الأقصى لعدد الفواتير") {
		t.Fatalf("limit-hit convert = %d, want 422 Arabic limit message; body: %s", status, body)
	}
	var invoices int
	var quoteStatus string
	if err := aaDB.QueryRow("SELECT COUNT(*) FROM invoices").Scan(&invoices); err != nil || invoices != 1 {
		t.Fatalf("invoices after refused convert = %d, %v; want 1 (nothing created)", invoices, err)
	}
	if err := aaDB.QueryRow(
		"SELECT status FROM quotations WHERE public_id = ?", q.PublicID).Scan(&quoteStatus); err != nil ||
		quoteStatus != store.QuotationStatusSaved {
		t.Fatalf("quote status after refused convert = %q, %v; want saved", quoteStatus, err)
	}
}

// TestQuotationDeleteConvertedReturns422: a converted quote is
// linked to its draft invoice, so deleting it is refused — 422 with
// the Arabic validation message, never a bare 500 — and the row
// survives.
func TestQuotationDeleteConvertedReturns422(t *testing.T) {
	sqldb := openTestDB(t)
	st := store.NewStore(sqldb, limits.Limits{
		MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500,
	})
	q, err := st.AddQuotation(context.Background(), store.Quotation{
		CustomerName: "عميل اتحوّل", Total: money.Piaster(10000),
		ValidUntil: "2099-01-01", BranchID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConvertQuotation(context.Background(), q.PublicID, 1,
		store.BranchScope{BranchID: 1}); err != nil {
		t.Fatal(err)
	}
	ts := newQuotationsServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	status, body, _ := getCustomers(t, ts, "/quotations", admin)
	if status != http.StatusOK {
		t.Fatalf("GET /quotations = %d; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)
	status, body, _ = postCustomerForm(t, ts, "/quotations/"+q.PublicID+"/delete",
		url.Values{"csrf_token": {csrf}, "confirm": {"1"}}, admin)
	if status != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "ما ينفعش يتمسح") {
		t.Fatalf("delete converted quote = %d, want 422 Arabic refusal; body: %s", status, body)
	}
	var n int
	if err := sqldb.QueryRow(
		"SELECT COUNT(*) FROM quotations WHERE public_id = ?", q.PublicID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("converted quote rows after refused delete = %d, %v; want 1", n, err)
	}
}
