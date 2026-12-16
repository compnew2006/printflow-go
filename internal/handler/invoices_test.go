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

// newInvoiceServer wires the invoice routes the way cmd/server/main.go
// does: exact patterns behind the router-wide RequireCSRF.
func newInvoiceServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("POST /invoices/{publicID}/finalise", srv.InvoiceFinalise)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func userIDByLogin(t *testing.T, sqldb *sql.DB, login string) int64 {
	t.Helper()
	var id int64
	if err := sqldb.QueryRow("SELECT id FROM users WHERE login = ?", login).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// seedInvoiceDraft creates a draft owned by userID in branchID with one
// calculator line stored the Task 16 way: qty=1 × after-profit price,
// the real quantity (1000) and cost in pricing_json.
func seedInvoiceDraft(t *testing.T, sqldb *sql.DB, userID, branchID int64) store.Invoice {
	t.Helper()
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500})
	inv, err := st.CreateDraft(context.Background(), userID, branchID)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if err := st.AddLine(context.Background(), inv.ID, store.LineInput{
		Label: "فلايرز A4", Qty: 1, UnitPrice: 12000,
		PricingJSON: `{"tab":"offset","qty":1000,"cost_piasters":10000,"after_profit_piasters":12000}`,
	}); err != nil {
		t.Fatalf("AddLine: %v", err)
	}
	return inv
}

func getInvoice(t *testing.T, ts *httptest.Server, publicID string, cookie *http.Cookie) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/invoices/"+publicID, nil)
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

func postFinalise(t *testing.T, ts *httptest.Server, publicID, csrf string, cookie *http.Cookie) (int, string, string) {
	t.Helper()
	form := url.Values{}
	if csrf != "" {
		form.Set("csrf_token", csrf)
	}
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	resp := postForm(t, ts.URL+"/invoices/"+publicID+"/finalise", form, cookies)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header.Get("Location")
}

// TestInvoiceViewRequiresOwnership is the brief's acceptance test
// (audit IDOR): user B requesting user A's invoice public ID gets 403;
// user A gets 200 with the real quantity from pricing_json and totals
// recomputed from the stored lines.
func TestInvoiceViewRequiresOwnership(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234511", "owner-a", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234512", "other-b", "employee")
	ts := newInvoiceServer(t, sqldb)
	inv := seedInvoiceDraft(t, sqldb, userIDByLogin(t, sqldb, "owner-a"), 1)

	cookieB := loginAs(t, ts, "other-b")
	status, _ := getInvoice(t, ts, inv.PublicID, cookieB)
	if status != http.StatusForbidden {
		t.Fatalf("other user's GET status = %d, want 403", status)
	}

	cookieA := loginAs(t, ts, "owner-a")
	status, body := getInvoice(t, ts, inv.PublicID, cookieA)
	if status != http.StatusOK {
		t.Fatalf("owner GET status = %d, want 200; body: %s", status, body)
	}
	// Real qty from pricing_json (1000), not the stored qty=1.
	if !strings.Contains(body, ">1000<") {
		t.Fatalf("invoice page does not show real qty 1000 from pricing_json; body: %s", body)
	}
	// Subtotal 120.00, VAT 14% = 16.80, grand 136.80.
	for _, want := range []string{"فلايرز A4", "120.00", "16.80", "136.80"} {
		if !strings.Contains(body, want) {
			t.Fatalf("invoice page missing %q; body: %s", want, body)
		}
	}
}

// TestInvoiceViewRespectsBranch is the MT7 delta: an invoice in another
// branch is 403 for a branch-1 user (the session user's branch until
// Task 32), and 200 once the user holds branches.cross (today only an
// admin role holds it, via auth.HasPermission). Ownership still applies
// on top: branches.cross bypasses the branch rule, not ownership.
func TestInvoiceViewRespectsBranch(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234513", "branch-owner", "employee")
	if _, err := sqldb.Exec(
		"INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')",
	); err != nil {
		t.Fatal(err)
	}
	ts := newInvoiceServer(t, sqldb)
	inv := seedInvoiceDraft(t, sqldb, userIDByLogin(t, sqldb, "branch-owner"), 2)

	cookie := loginAs(t, ts, "branch-owner")
	status, _ := getInvoice(t, ts, inv.PublicID, cookie)
	if status != http.StatusForbidden {
		t.Fatalf("other-branch GET status = %d, want 403", status)
	}

	// Grant branches.cross: today that is the admin role (HasPermission
	// reads the stored role at session resolution, so the same session
	// picks it up).
	if _, err := sqldb.Exec("UPDATE users SET role = 'admin' WHERE login = 'branch-owner'"); err != nil {
		t.Fatal(err)
	}
	status, body := getInvoice(t, ts, inv.PublicID, cookie)
	if status != http.StatusOK {
		t.Fatalf("branches.cross GET status = %d, want 200; body: %s", status, body)
	}
}

func TestInvoiceViewUnknownAndAnonymous(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newInvoiceServer(t, sqldb)
	cookie := loginSession(t, ts)
	status, _ := getInvoice(t, ts, "000000000000000000000099", cookie)
	if status != http.StatusNotFound {
		t.Fatalf("unknown public ID status = %d, want 404", status)
	}
	status, _ = getInvoice(t, ts, "000000000000000000000099", nil)
	if status != http.StatusFound {
		t.Fatalf("anonymous GET status = %d, want 302 to login", status)
	}
}

// TestInvoiceFinaliseAssignsNumberLogsAndLocks: finalise assigns the
// next integer number, writes exactly one activity_log entry, locks the
// lines (AddLine refuses afterwards), and a second finalise is refused
// with a clear Arabic error, no double number, no duplicate log entry.
func TestInvoiceFinaliseAssignsNumberLogsAndLocks(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234514", "finaliser", "employee")
	ts := newInvoiceServer(t, sqldb)
	ownerID := userIDByLogin(t, sqldb, "finaliser")
	inv := seedInvoiceDraft(t, sqldb, ownerID, 1)
	cookie := loginAs(t, ts, "finaliser")

	_, body := getInvoice(t, ts, inv.PublicID, cookie)
	status, _, location := postFinalise(t, ts, inv.PublicID, extractCSRFToken(t, body), cookie)
	if status != http.StatusSeeOther || location != "/invoices/"+inv.PublicID {
		t.Fatalf("finalise status/location = %d/%q, want 303 to the invoice page", status, location)
	}

	var dbStatus, number string
	if err := sqldb.QueryRow(
		"SELECT status, COALESCE(number, '') FROM invoices WHERE id = ?", inv.ID,
	).Scan(&dbStatus, &number); err != nil {
		t.Fatal(err)
	}
	if dbStatus != "finalised" || number != "1" {
		t.Fatalf("invoice status/number = %q/%q, want finalised/1", dbStatus, number)
	}

	var logCount int
	var logUser, logBranch int64
	var logAction, logEntity, logEntityID string
	if err := sqldb.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'invoice.finalise'",
	).Scan(&logCount); err != nil {
		t.Fatal(err)
	}
	if logCount != 1 {
		t.Fatalf("activity_log rows = %d, want 1", logCount)
	}
	if err := sqldb.QueryRow(
		"SELECT user_id, action, entity, entity_public_id, branch_id FROM activity_log WHERE action = 'invoice.finalise'",
	).Scan(&logUser, &logAction, &logEntity, &logEntityID, &logBranch); err != nil {
		t.Fatal(err)
	}
	if logUser != ownerID || logAction != "invoice.finalise" || logEntity != "invoice" ||
		logEntityID != inv.PublicID || logBranch != 1 {
		t.Fatalf("activity_log = user %d action %q entity %q/%q branch %d, want %d invoice.finalise invoice/%q branch 1",
			logUser, logAction, logEntity, logEntityID, logBranch, ownerID, inv.PublicID)
	}

	// Lines are locked after finalise (atomic AddLine guard).
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500})
	if err := st.AddLine(context.Background(), inv.ID, store.LineInput{
		Label: "بند متأخر", Qty: 1, UnitPrice: 100,
	}); err == nil {
		t.Fatal("AddLine on a finalised invoice accepted")
	}
	if n := draftLineCount(t, sqldb); n != 1 {
		t.Fatalf("invoice lines = %d, want 1 (refused line must not be stored)", n)
	}

	// The printed view shows the assigned number.
	status, body = getInvoice(t, ts, inv.PublicID, cookie)
	if status != http.StatusOK || !strings.Contains(body, "رقم الفاتورة: <bdi>1</bdi>") {
		t.Fatalf("finalised GET status = %d, want 200 showing رقم الفاتورة: 1; body: %s", status, body)
	}

	// Double-finalise: clear Arabic error, number and log unchanged.
	status, body, _ = postFinalise(t, ts, inv.PublicID, getLogoutCSRF(t, ts, cookie), cookie)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "اتقفلت قبل كده") {
		t.Fatalf("double-finalise status = %d, want 422 with Arabic error; body: %s", status, body)
	}
	if err := sqldb.QueryRow(
		"SELECT COALESCE(number, '') FROM invoices WHERE id = ?", inv.ID,
	).Scan(&number); err != nil {
		t.Fatal(err)
	}
	if number != "1" {
		t.Fatalf("number after double-finalise = %q, want still 1", number)
	}
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM activity_log WHERE action = 'invoice.finalise'").Scan(&logCount); err != nil {
		t.Fatal(err)
	}
	if logCount != 1 {
		t.Fatalf("activity_log rows after double-finalise = %d, want still 1", logCount)
	}
}

// TestInvoiceFinaliseRequiresOwnershipAndCSRF: another user cannot
// finalise someone else's draft, and a POST without the CSRF token is
// refused; the invoice stays a draft with no log entry either way.
func TestInvoiceFinaliseRequiresOwnershipAndCSRF(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234515", "draft-owner", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234516", "draft-thief", "employee")
	ts := newInvoiceServer(t, sqldb)
	inv := seedInvoiceDraft(t, sqldb, userIDByLogin(t, sqldb, "draft-owner"), 1)

	thief := loginAs(t, ts, "draft-thief")
	status, _, _ := postFinalise(t, ts, inv.PublicID, getLogoutCSRF(t, ts, thief), thief)
	if status != http.StatusForbidden {
		t.Fatalf("other user's finalise status = %d, want 403", status)
	}

	owner := loginAs(t, ts, "draft-owner")
	status, _, _ = postFinalise(t, ts, inv.PublicID, "", owner)
	if status != http.StatusForbidden {
		t.Fatalf("finalise without CSRF status = %d, want 403", status)
	}

	var dbStatus string
	if err := sqldb.QueryRow("SELECT status FROM invoices WHERE id = ?", inv.ID).Scan(&dbStatus); err != nil {
		t.Fatal(err)
	}
	if dbStatus != "draft" {
		t.Fatalf("invoice status = %q, want draft (refused finalises must not lock it)", dbStatus)
	}
	var logCount int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM activity_log WHERE action = 'invoice.finalise'").Scan(&logCount); err != nil {
		t.Fatal(err)
	}
	if logCount != 0 {
		t.Fatalf("activity_log rows = %d, want 0", logCount)
	}
}

// TestInvoicePrintViewHidesCostAndProfit (Task 17 review, Important 1):
// the print view goes to the customer, so the shop's cost and the
// "after profit" wording must not appear — only label, real qty, the
// line total, and subtotal/VAT/grand. The seeded line's cost is
// 100.00 (cost_piasters 10000); its line total is 120.00.
func TestInvoicePrintViewHidesCostAndProfit(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234517", "print-owner", "employee")
	ts := newInvoiceServer(t, sqldb)
	inv := seedInvoiceDraft(t, sqldb, userIDByLogin(t, sqldb, "print-owner"), 1)
	cookie := loginAs(t, ts, "print-owner")

	status, body := getInvoice(t, ts, inv.PublicID, cookie)
	if status != http.StatusOK {
		t.Fatalf("owner GET status = %d, want 200; body: %s", status, body)
	}
	for _, banned := range []string{"التكلفة", "بعد الربح", "100.00"} {
		if strings.Contains(body, banned) {
			t.Fatalf("printed invoice leaks %q to the customer; body: %s", banned, body)
		}
	}
	for _, want := range []string{"فلايرز A4", ">1000<", "120.00", "16.80", "136.80"} {
		if !strings.Contains(body, want) {
			t.Fatalf("printed invoice missing %q; body: %s", want, body)
		}
	}
	// CreatedAt is formatted for print, not the raw stored timestamp.
	if inv.CreatedAt != "" && strings.Contains(body, inv.CreatedAt) {
		t.Fatalf("printed invoice shows raw CreatedAt %q; body: %s", inv.CreatedAt, body)
	}
}

// TestInvoiceFinaliseEmptyDraftRefused (Task 17 review, Important 2):
// finalising a draft with zero lines is refused with a clear Arabic
// error — no number burned, no activity_log entry, status stays draft.
// Adding a line afterwards finalises normally taking number 1.
func TestInvoiceFinaliseEmptyDraftRefused(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234518", "empty-owner", "employee")
	ts := newInvoiceServer(t, sqldb)
	ownerID := userIDByLogin(t, sqldb, "empty-owner")
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500})
	inv, err := st.CreateDraft(context.Background(), ownerID, 1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	cookie := loginAs(t, ts, "empty-owner")

	_, body := getInvoice(t, ts, inv.PublicID, cookie)
	status, body, _ := postFinalise(t, ts, inv.PublicID, extractCSRFToken(t, body), cookie)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "فاضية") {
		t.Fatalf("empty finalise status = %d, want 422 with Arabic empty error; body: %s", status, body)
	}
	var dbStatus, number string
	if err := sqldb.QueryRow(
		"SELECT status, COALESCE(number, '') FROM invoices WHERE id = ?", inv.ID,
	).Scan(&dbStatus, &number); err != nil {
		t.Fatal(err)
	}
	if dbStatus != "draft" || number != "" {
		t.Fatalf("invoice status/number = %q/%q, want draft/'' (no number burned)", dbStatus, number)
	}
	var logCount int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM activity_log WHERE action = 'invoice.finalise'").Scan(&logCount); err != nil {
		t.Fatal(err)
	}
	if logCount != 0 {
		t.Fatalf("activity_log rows = %d, want 0", logCount)
	}

	// Add a line: finalise now succeeds and takes the first number.
	if err := st.AddLine(context.Background(), inv.ID, store.LineInput{
		Label: "بند", Qty: 1, UnitPrice: 5000,
	}); err != nil {
		t.Fatalf("AddLine: %v", err)
	}
	_, body = getInvoice(t, ts, inv.PublicID, cookie)
	status, _, location := postFinalise(t, ts, inv.PublicID, extractCSRFToken(t, body), cookie)
	if status != http.StatusSeeOther || location != "/invoices/"+inv.PublicID {
		t.Fatalf("finalise after adding a line status/location = %d/%q, want 303 to the invoice page", status, location)
	}
	if err := sqldb.QueryRow(
		"SELECT status, COALESCE(number, '') FROM invoices WHERE id = ?", inv.ID,
	).Scan(&dbStatus, &number); err != nil {
		t.Fatal(err)
	}
	if dbStatus != "finalised" || number != "1" {
		t.Fatalf("invoice status/number = %q/%q, want finalised/1", dbStatus, number)
	}
}
