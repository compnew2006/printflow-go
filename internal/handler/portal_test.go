package handler_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/portal"
	"printflow-go/internal/store"
	"printflow-go/internal/tenant"
	"printflow-go/static"
)

// newPortalServer wires the portal + customer routes the way
// cmd/server/main.go does, behind the router-wide RequireCSRF.
func newPortalServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /customers/{publicID}", srv.CustomerProfile)
	mux.HandleFunc("GET /p/{token}", srv.PortalPage)
	mux.HandleFunc("GET /p/{token}/invoices/{publicID}", srv.PortalInvoicePage)
	// Live portal status (Task F10): token-scoped SSE on the shared
	// /events endpoint, the token-scoped status fragment the client
	// re-reads, and the real stage-transition endpoint that publishes.
	mux.HandleFunc("GET /events", srv.Events)
	mux.HandleFunc("GET /p/{token}/orders/{publicID}/status-fragment", srv.PortalOrderStatusFragment)
	mux.HandleFunc("POST /work-orders/{publicID}/stage", srv.WorkOrderStageTransition)
	mux.HandleFunc("POST /customers/{publicID}/portal-token", srv.PortalTokenIssue)
	mux.HandleFunc("POST /customers/{publicID}/portal-token/{tokenPublicID}/revoke", srv.PortalTokenRevoke)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func portalStore(sqldb *sql.DB) *store.Store {
	return store.NewStore(sqldb, limits.Limits{
		MaxUsers: 5, MaxCustomers: 500, MaxWorkOrdersMonth: 500,
		MaxInvoicesMonth: 500, MaxBranches: 3, MaxEmployees: 10,
	})
}

type portalSeed struct {
	customer store.Customer
	quote    store.Quotation
	invoice  store.Invoice // finalised, linked, order created by finalise
}

// seedPortalCustomer creates one customer with one quote and one
// finalised invoice (one line: qty 2 × unitPrice) in branchID. The
// invoice→customer link is set directly here for seeding brevity
// (the production writer is the work-order customer picker,
// store.SetInvoiceCustomer), and the portal reads it exactly like
// the customer profile does.
func seedPortalCustomer(t *testing.T, sqldb *sql.DB, name, lineLabel string, branchID, quoteTotal, unitPrice int64) portalSeed {
	t.Helper()
	ctx := context.Background()
	st := portalStore(sqldb)
	cust, err := st.AddCustomer(ctx, store.Customer{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	quote, err := st.AddQuotation(ctx, store.Quotation{
		CustomerID: cust.ID, Total: money.Piaster(quoteTotal),
		ValidUntil: "2099-01-01", BranchID: branchID, CreatedBy: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := st.CreateDraft(ctx, 1, branchID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddLine(ctx, inv.ID, store.LineInput{
		Label: lineLabel, Qty: 2, UnitPrice: money.Piaster(unitPrice),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec("UPDATE invoices SET customer_id = ? WHERE id = ?", cust.ID, inv.ID); err != nil {
		t.Fatal(err)
	}
	inv, err = st.Finalise(ctx, inv.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	return portalSeed{customer: cust, quote: quote, invoice: inv}
}

var portalLinkRe = regexp.MustCompile(`/p/([0-9a-f]{64})`)

// issuePortalToken drives the real management endpoint: profile page
// (CSRF) → POST issue → raw token parsed from the one-time link page.
func issuePortalToken(t *testing.T, ts *httptest.Server, cookie *http.Cookie, customerPublicID string) string {
	t.Helper()
	status, body, _ := getCustomers(t, ts, "/customers/"+customerPublicID, cookie)
	if status != http.StatusOK {
		t.Fatalf("GET profile status = %d; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)
	status, body, _ = postCustomerForm(t, ts, "/customers/"+customerPublicID+"/portal-token",
		url.Values{"csrf_token": {csrf}}, cookie)
	if status != http.StatusOK {
		t.Fatalf("POST portal-token status = %d; body: %s", status, body)
	}
	m := portalLinkRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("issue page carries no /p/<token> link; body: %s", body)
	}
	return m[1]
}

func getPortal(t *testing.T, ts *httptest.Server, path string) (int, string, http.Header) {
	t.Helper()
	resp, err := noRedirectClient().Get(ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

// tamperedPortalToken deterministically flips the token's last hex
// char, so the result always differs from the original. (The old
// token[:63]+"0" form was a no-op whenever the random token already
// ended in '0' — a 1-in-16 flake.)
func tamperedPortalToken(token string) string {
	last := byte('0')
	if token[len(token)-1] == '0' {
		last = '1'
	}
	return token[:len(token)-1] + string(last)
}

func TestTamperedPortalTokenAlwaysDiffers(t *testing.T) {
	for _, token := range []string{
		strings.Repeat("a", 63) + "0",
		strings.Repeat("a", 63) + "f",
		strings.Repeat("0", 64),
	} {
		got := tamperedPortalToken(token)
		if got == token || len(got) != len(token) || got[:63] != token[:63] {
			t.Fatalf("tamperedPortalToken(%q) = %q, want same length/prefix, different last char", token, got)
		}
	}
}

func portalTokenCount(t *testing.T, sqldb *sql.DB) int {
	t.Helper()
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM portal_tokens").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPortalRendersOnlyOwnCustomer is the F1 acceptance test: A's
// no-login link renders A's quotes/invoices/jobs only; A's token
// asking for B's invoice is the generic 404, byte-identical to a
// tampered token's 404.
func TestPortalRendersOnlyOwnCustomer(t *testing.T) {
	sqldb := openTestDB(t)
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند ألفا السري", 1, 111100, 50000)
	b := seedPortalCustomer(t, sqldb, "عميل بيتا", "بند بيتا السري", 1, 222200, 70000)
	// A draft invoice for A must never reach the portal.
	st := portalStore(sqldb)
	draft, err := st.CreateDraft(context.Background(), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddLine(context.Background(), draft.ID, store.LineInput{
		Label: "مسودة ألفا الداخلية", Qty: 1, UnitPrice: 99900,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec("UPDATE invoices SET customer_id = ? WHERE id = ?", a.customer.ID, draft.ID); err != nil {
		t.Fatal(err)
	}

	ts := newPortalServer(t, sqldb)
	admin := loginSession(t, ts)
	token := issuePortalToken(t, ts, admin, a.customer.PublicID)

	status, body, header := getPortal(t, ts, "/p/"+token)
	if status != http.StatusOK {
		t.Fatalf("GET /p/<A token> status = %d; body: %s", status, body)
	}
	if !strings.Contains(header.Get("Cache-Control"), "no-store") {
		t.Fatalf("portal Cache-Control = %q, want no-store", header.Get("Cache-Control"))
	}
	for _, want := range []string{
		`dir="rtl"`, "عميل ألفا", "1111.00", // A's quote total
		"1140.00",  // A invoice grand: 2×500.00 + 14% VAT
		"جديد",     // A's job stage (order from finalise)
		"البروفات", // proofs placeholder (F2 absent — nothing invented)
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("portal page missing %q; body: %s", want, body)
		}
	}
	for _, leak := range []string{
		"عميل بيتا", "2222.00", "1596.00", "بند بيتا السري",
		"مسودة ألفا الداخلية", "999.00",
		"csrf_token", "/customers", "/users", b.customer.PublicID,
	} {
		if strings.Contains(body, leak) {
			t.Fatalf("portal page leaks %q; body: %s", leak, body)
		}
	}

	// Own invoice detail renders its lines.
	status, body, _ = getPortal(t, ts, "/p/"+token+"/invoices/"+a.invoice.PublicID)
	if status != http.StatusOK || !strings.Contains(body, "بند ألفا السري") || !strings.Contains(body, "1140.00") {
		t.Fatalf("own invoice detail status = %d; body: %s", status, body)
	}

	// Foreign invoice, own draft, tampered and malformed tokens: one
	// generic 404, byte-identical, no data.
	_, genericBody, genericHeader := getPortal(t, ts, "/p/"+strings.Repeat("0", 64))
	for _, path := range []string{
		"/p/" + token + "/invoices/" + b.invoice.PublicID,
		"/p/" + token + "/invoices/" + draft.PublicID,
		"/p/" + token + "/invoices/does-not-exist",
		"/p/not-a-token",
		"/p/" + tamperedPortalToken(token),
	} {
		status, body, header := getPortal(t, ts, path)
		if status != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404; body: %s", path, status, body)
		}
		if body != genericBody {
			t.Fatalf("GET %s 404 body differs from generic 404:\n%q\nvs\n%q", path, body, genericBody)
		}
		if header.Get("Content-Type") != genericHeader.Get("Content-Type") {
			t.Fatalf("GET %s Content-Type differs from generic 404", path)
		}
		for _, leak := range []string{"عميل", "بند", "1111.00", "2222.00"} {
			if strings.Contains(body, leak) {
				t.Fatalf("GET %s 404 leaks %q", path, leak)
			}
		}
	}

	// The link is reusable until expiry/revoke (single-purpose, not
	// single-use): a second visit still renders, and use is recorded.
	status, _, _ = getPortal(t, ts, "/p/"+token)
	if status != http.StatusOK {
		t.Fatalf("second portal visit status = %d, want 200", status)
	}
	var lastUsed sql.NullString
	if err := sqldb.QueryRow("SELECT last_used_at FROM portal_tokens").Scan(&lastUsed); err != nil {
		t.Fatal(err)
	}
	if !lastUsed.Valid || lastUsed.String == "" {
		t.Fatal("last_used_at not recorded after portal visits")
	}
}

// TestPortalDeadTokensGeneric404: expired, revoked and superseded
// (re-issued) tokens all get the same generic 404 bytes.
func TestPortalDeadTokensGeneric404(t *testing.T) {
	sqldb := openTestDB(t)
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند ألفا", 1, 111100, 50000)
	ts := newPortalServer(t, sqldb)
	admin := loginSession(t, ts)

	_, genericBody, _ := getPortal(t, ts, "/p/"+strings.Repeat("1", 64))
	assertDead := func(name, token string) {
		t.Helper()
		status, body, _ := getPortal(t, ts, "/p/"+token)
		if status != http.StatusNotFound || body != genericBody {
			t.Fatalf("%s token: status = %d, body identical = %v; body: %s",
				name, status, body == genericBody, body)
		}
	}

	// Superseded: issuing again (same scope) kills the first link.
	first := issuePortalToken(t, ts, admin, a.customer.PublicID)
	second := issuePortalToken(t, ts, admin, a.customer.PublicID)
	if first == second {
		t.Fatal("re-issue returned the same token")
	}
	assertDead("superseded", first)
	if status, _, _ := getPortal(t, ts, "/p/"+second); status != http.StatusOK {
		t.Fatalf("re-issued token status = %d, want 200", status)
	}

	// Expired.
	if _, err := sqldb.Exec(
		"UPDATE portal_tokens SET expires_at = ? WHERE token_hash = ?",
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano), portal.HashToken(second),
	); err != nil {
		t.Fatal(err)
	}
	assertDead("expired", second)

	// Revoked through the management endpoint.
	third := issuePortalToken(t, ts, admin, a.customer.PublicID)
	var tokenPublicID string
	if err := sqldb.QueryRow(
		"SELECT public_id FROM portal_tokens WHERE token_hash = ?", portal.HashToken(third),
	).Scan(&tokenPublicID); err != nil {
		t.Fatal(err)
	}
	_, profile, _ := getCustomers(t, ts, "/customers/"+a.customer.PublicID, admin)
	csrf := extractCSRFToken(t, profile)
	status, body, location := postCustomerForm(t, ts,
		"/customers/"+a.customer.PublicID+"/portal-token/"+tokenPublicID+"/revoke",
		url.Values{"csrf_token": {csrf}}, admin)
	if status != http.StatusSeeOther || location != "/customers/"+a.customer.PublicID {
		t.Fatalf("revoke status/location = %d/%q, want 303 to profile; body: %s", status, location, body)
	}
	assertDead("revoked", third)

	// Deleting a customer who has a live link but no invoices kills
	// the link (FK cascade) instead of failing the delete.
	plain := seedCustomer(t, sqldb, "عميل بلا فواتير", "", 0)
	plainToken := issuePortalToken(t, ts, admin, plain.PublicID)
	if err := portalStore(sqldb).DeleteCustomer(context.Background(), plain.PublicID, 1, 1); err != nil {
		t.Fatalf("DeleteCustomer with live portal token: %v", err)
	}
	assertDead("customer deleted", plainToken)
}

// TestPortalTokenHashedAtRest: only the SHA-256 hash is stored, with
// purpose 'portal' and a ~30-day expiry; the raw token appears in no
// stored column and no activity-log row.
func TestPortalTokenHashedAtRest(t *testing.T) {
	sqldb := openTestDB(t)
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند ألفا", 1, 111100, 50000)
	ts := newPortalServer(t, sqldb)
	admin := loginSession(t, ts)
	before := time.Now().UTC()
	token := issuePortalToken(t, ts, admin, a.customer.PublicID)

	var hash, purpose, expiresAt, allText string
	if err := sqldb.QueryRow(
		`SELECT token_hash, purpose, expires_at,
		        public_id || token_hash || purpose || expires_at ||
		        COALESCE(revoked_at,'') || COALESCE(last_used_at,'') || created_at
		   FROM portal_tokens`,
	).Scan(&hash, &purpose, &expiresAt, &allText); err != nil {
		t.Fatal(err)
	}
	if hash == token || hash != portal.HashToken(token) {
		t.Fatalf("stored token_hash = %q, want SHA-256 of the raw token, never the token", hash)
	}
	if strings.Contains(allText, token) {
		t.Fatal("raw token found in a stored portal_tokens column")
	}
	if purpose != "portal" {
		t.Fatalf("purpose = %q, want portal", purpose)
	}
	exp, err := time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	if exp.Before(before.Add(29*24*time.Hour)) || exp.After(before.Add(31*24*time.Hour)) {
		t.Fatalf("expires_at = %v, want ~30 days after issue (%v)", exp, before)
	}
	var leaked int
	if err := sqldb.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action LIKE 'portal.%' AND (entity_public_id LIKE ? OR action LIKE ?)",
		"%"+token+"%", "%"+hash+"%",
	).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatal("activity log carries the raw token or its hash")
	}
	var logged int
	if err := sqldb.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'portal.issue'",
	).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	if logged != 1 {
		t.Fatalf("portal.issue activity rows = %d, want 1", logged)
	}
}

// TestPortalIssueRequiresPermissionAndCSRF: customers.portal is the
// gate (management holds it by default, employee/workshop do not),
// CSRF is enforced, and a refused issue stores nothing.
func TestPortalIssueRequiresPermissionAndCSRF(t *testing.T) {
	sqldb := openTestDB(t)
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند ألفا", 1, 111100, 50000)
	seedRoleUser(t, sqldb, "0123456789abcdef01234511", "employee1", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234512", "manager1", "management")
	ts := newPortalServer(t, sqldb)
	issuePath := "/customers/" + a.customer.PublicID + "/portal-token"

	// Employee: valid session + valid CSRF, no customers.portal → 403.
	emp := loginAs(t, ts, "employee1")
	empCSRF := getLogoutCSRF(t, ts, emp)
	status, body, _ := postCustomerForm(t, ts, issuePath,
		url.Values{"csrf_token": {empCSRF}}, emp)
	if status != http.StatusForbidden {
		t.Fatalf("employee issue status = %d, want 403; body: %s", status, body)
	}
	if n := portalTokenCount(t, sqldb); n != 0 {
		t.Fatalf("employee issue stored %d tokens, want 0", n)
	}
	// The profile page offers no portal form to the employee.
	_, profile, _ := getCustomers(t, ts, "/customers/"+a.customer.PublicID, emp)
	if strings.Contains(profile, "portal-token") {
		t.Fatal("employee profile renders the portal issue form")
	}

	// Admin without / with wrong CSRF → 403, nothing stored.
	admin := loginSession(t, ts)
	for _, form := range []url.Values{{}, {"csrf_token": {"wrong"}}} {
		status, body, _ = postCustomerForm(t, ts, issuePath, form, admin)
		if status != http.StatusForbidden {
			t.Fatalf("admin issue CSRF %v status = %d, want 403; body: %s", form, status, body)
		}
	}
	if n := portalTokenCount(t, sqldb); n != 0 {
		t.Fatalf("CSRF-refused issue stored %d tokens, want 0", n)
	}

	// No session at all → refused, nothing stored.
	status, _, _ = postCustomerForm(t, ts, issuePath,
		url.Values{"csrf_token": {"x"}}, nil)
	if status != http.StatusForbidden && status != http.StatusFound {
		t.Fatalf("anonymous issue status = %d, want 403/302", status)
	}
	if n := portalTokenCount(t, sqldb); n != 0 {
		t.Fatalf("anonymous issue stored %d tokens, want 0", n)
	}

	// Management holds customers.portal by default → issue works, and
	// the employee still cannot revoke the live token.
	mgr := loginAs(t, ts, "manager1")
	token := issuePortalToken(t, ts, mgr, a.customer.PublicID)
	var tokenPublicID string
	if err := sqldb.QueryRow("SELECT public_id FROM portal_tokens").Scan(&tokenPublicID); err != nil {
		t.Fatal(err)
	}
	status, body, _ = postCustomerForm(t, ts,
		issuePath+"/"+tokenPublicID+"/revoke",
		url.Values{"csrf_token": {empCSRF}}, emp)
	if status != http.StatusForbidden {
		t.Fatalf("employee revoke status = %d, want 403; body: %s", status, body)
	}
	if status, _, _ := getPortal(t, ts, "/p/"+token); status != http.StatusOK {
		t.Fatalf("token after employee revoke attempt status = %d, want 200", status)
	}
}

// TestPortalBranchScope: a branch-scoped issuer's token shows only
// that branch's quotes/invoices/jobs; a branches.cross issuer's token
// shows every branch; a foreign-branch manager cannot revoke either.
func TestPortalBranchScope(t *testing.T) {
	sqldb := openTestDB(t)
	if _, err := sqldb.Exec(
		"INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')",
	); err != nil {
		t.Fatal(err)
	}
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند فرع واحد", 1, 111100, 50000)
	// Same customer, branch-2 quote + finalised invoice.
	ctx := context.Background()
	st := portalStore(sqldb)
	if _, err := st.AddQuotation(ctx, store.Quotation{
		CustomerID: a.customer.ID, Total: 333300, ValidUntil: "2099-01-01",
		BranchID: 2, CreatedBy: 1,
	}); err != nil {
		t.Fatal(err)
	}
	inv2, err := st.CreateDraft(ctx, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddLine(ctx, inv2.ID, store.LineInput{
		Label: "بند فرع اتنين", Qty: 1, UnitPrice: 80000,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec("UPDATE invoices SET customer_id = ? WHERE id = ?", a.customer.ID, inv2.ID); err != nil {
		t.Fatal(err)
	}
	inv2, err = st.Finalise(ctx, inv2.ID, 1)
	if err != nil {
		t.Fatal(err)
	}

	seedRoleUser(t, sqldb, "0123456789abcdef01234521", "mgr-branch1", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234522", "mgr-branch2", "management")
	if _, err := sqldb.Exec("UPDATE users SET branch_id = 2 WHERE login = 'mgr-branch2'"); err != nil {
		t.Fatal(err)
	}
	ts := newPortalServer(t, sqldb)

	// Branch-1 manager (no branches.cross): token scoped to branch 1.
	mgr1 := loginAs(t, ts, "mgr-branch1")
	branchToken := issuePortalToken(t, ts, mgr1, a.customer.PublicID)
	status, body, _ := getPortal(t, ts, "/p/"+branchToken)
	if status != http.StatusOK {
		t.Fatalf("branch token status = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "1111.00") || strings.Contains(body, "3333.00") ||
		strings.Contains(body, "912.00") { // branch-2 invoice grand 800×1.14
		t.Fatalf("branch-1 portal must show branch 1 only; body: %s", body)
	}
	// Profile notice (fix round F1): with only the branch-1 link live,
	// its own manager sees no other-scope notice, while the branch-2
	// manager — who cannot see or revoke that link — is told another
	// live link exists and that revoking it needs branches.cross.
	_, profile, _ := getCustomers(t, ts, "/customers/"+a.customer.PublicID, mgr1)
	if strings.Contains(profile, "رابط بوابة تاني شغال") {
		t.Fatal("branch-1 manager profile shows other-scope notice for their own link")
	}
	mgr2Early := loginAs(t, ts, "mgr-branch2")
	_, profile, _ = getCustomers(t, ts, "/customers/"+a.customer.PublicID, mgr2Early)
	if !strings.Contains(profile, "رابط بوابة تاني شغال") ||
		!strings.Contains(profile, "branches.cross") {
		t.Fatalf("branch-2 manager profile missing other-scope live-link notice; body: %s", profile)
	}
	if strings.Contains(profile, branchToken) || strings.Contains(profile, portal.HashToken(branchToken)) {
		t.Fatal("other-scope notice leaks the raw token or its hash")
	}

	_, genericBody, _ := getPortal(t, ts, "/p/"+strings.Repeat("2", 64))
	status, body, _ = getPortal(t, ts, "/p/"+branchToken+"/invoices/"+inv2.PublicID)
	if status != http.StatusNotFound || body != genericBody {
		t.Fatalf("branch-2 invoice via branch-1 token: status = %d, generic = %v", status, body == genericBody)
	}

	// Admin holds branches.cross: token spans branches, and issuing it
	// does not kill the differently-scoped branch-1 token.
	admin := loginSession(t, ts)
	crossToken := issuePortalToken(t, ts, admin, a.customer.PublicID)
	status, body, _ = getPortal(t, ts, "/p/"+crossToken)
	if status != http.StatusOK || !strings.Contains(body, "1111.00") ||
		!strings.Contains(body, "3333.00") || !strings.Contains(body, "912.00") {
		t.Fatalf("cross-branch portal must show both branches; status = %d; body: %s", status, body)
	}
	if status, _, _ := getPortal(t, ts, "/p/"+branchToken); status != http.StatusOK {
		t.Fatalf("branch token after cross issue status = %d, want 200", status)
	}

	// Branch-2 manager can revoke neither the branch-1 token nor the
	// cross-branch token: generic 404, both stay live.
	mgr2 := loginAs(t, ts, "mgr-branch2")
	mgr2CSRF := getLogoutCSRF(t, ts, mgr2)
	rows, err := sqldb.Query("SELECT public_id FROM portal_tokens WHERE revoked_at IS NULL")
	if err != nil {
		t.Fatal(err)
	}
	var liveIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		liveIDs = append(liveIDs, id)
	}
	rows.Close()
	if len(liveIDs) != 2 {
		t.Fatalf("live tokens = %d, want 2", len(liveIDs))
	}
	for _, id := range liveIDs {
		status, body, _ := postCustomerForm(t, ts,
			"/customers/"+a.customer.PublicID+"/portal-token/"+id+"/revoke",
			url.Values{"csrf_token": {mgr2CSRF}}, mgr2)
		if status != http.StatusNotFound || body != genericBody {
			t.Fatalf("foreign-branch revoke status = %d, generic = %v; body: %s",
				status, body == genericBody, body)
		}
	}
	for _, token := range []string{branchToken, crossToken} {
		if status, _, _ := getPortal(t, ts, "/p/"+token); status != http.StatusOK {
			t.Fatalf("token after foreign revoke attempt status = %d, want 200", status)
		}
	}

	// With both links live, each branch manager sees the other-scope
	// notice (existence only: no token public ids, raw tokens or
	// hashes), while the branches.cross admin — who sees and can
	// revoke both — sees no notice.
	for name, cookie := range map[string]*http.Cookie{"mgr1": mgr1, "mgr2": mgr2} {
		_, profile, _ := getCustomers(t, ts, "/customers/"+a.customer.PublicID, cookie)
		if !strings.Contains(profile, "رابط بوابة تاني شغال") ||
			!strings.Contains(profile, "branches.cross") {
			t.Fatalf("%s profile missing other-scope live-link notice; body: %s", name, profile)
		}
		for _, leak := range append(liveIDs, branchToken, crossToken,
			portal.HashToken(branchToken), portal.HashToken(crossToken)) {
			if name == "mgr2" && strings.Contains(profile, leak) {
				t.Fatalf("mgr2 profile leaks other-scope token detail %q", leak)
			}
		}
	}
	_, profile, _ = getCustomers(t, ts, "/customers/"+a.customer.PublicID, admin)
	if strings.Contains(profile, "رابط بوابة تاني شغال") {
		t.Fatal("branches.cross admin profile shows other-scope notice")
	}
}

// TestPortalRegistryModeResolvesTenant: in production (registry)
// mode the no-login token alone resolves its tenant DB — the same
// scan SessionDB does — and renders only that tenant's customer.
func TestPortalRegistryModeResolvesTenant(t *testing.T) {
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dir, "Tenant B", "bb", "default", "admin-b", "pass-b"); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	dbA, err := reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	dbB, err := reg.DB("bb")
	if err != nil {
		t.Fatal(err)
	}
	a := seedPortalCustomer(t, dbA, "عميل مطبعة ألفا", "بند مطبعة ألفا", 1, 111100, 50000)
	seedPortalCustomer(t, dbB, "عميل مطبعة بيتا", "بند مطبعة بيتا", 1, 222200, 70000)
	raw, _, err := portalStore(dbA).IssuePortalToken(context.Background(), a.customer.ID, 0, 0, 1)
	if err != nil {
		t.Fatal(err)
	}

	srv := handler.NewWithRegistry(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /p/{token}", srv.PortalPage)
	mux.HandleFunc("GET /p/{token}/invoices/{publicID}", srv.PortalInvoicePage)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	status, body, _ := getPortal(t, ts, "/p/"+raw)
	if status != http.StatusOK || !strings.Contains(body, "عميل مطبعة ألفا") ||
		strings.Contains(body, "بيتا") || strings.Contains(body, "2222.00") {
		t.Fatalf("registry portal status = %d; body: %s", status, body)
	}
	_, genericBody, _ := getPortal(t, ts, "/p/"+strings.Repeat("3", 64))
	status, body, _ = getPortal(t, ts, "/p/"+tamperedPortalToken(raw))
	if status != http.StatusNotFound || body != genericBody {
		t.Fatalf("tampered registry token status = %d, generic = %v", status, body == genericBody)
	}
}

// TestPortalOtherScopeNoticeOnlyForLiveLink: the profile notice
// tracks LIVE other-scope links only — an expired or revoked one
// must not claim a link is still out there.
func TestPortalOtherScopeNoticeOnlyForLiveLink(t *testing.T) {
	sqldb := openTestDB(t)
	if _, err := sqldb.Exec(
		"INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')",
	); err != nil {
		t.Fatal(err)
	}
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند ألفا", 1, 111100, 50000)
	seedRoleUser(t, sqldb, "0123456789abcdef01234531", "mgr-branch2", "management")
	if _, err := sqldb.Exec("UPDATE users SET branch_id = 2 WHERE login = 'mgr-branch2'"); err != nil {
		t.Fatal(err)
	}
	ts := newPortalServer(t, sqldb)
	mgr2 := loginAs(t, ts, "mgr-branch2")
	notice := func() bool {
		t.Helper()
		_, profile, _ := getCustomers(t, ts, "/customers/"+a.customer.PublicID, mgr2)
		return strings.Contains(profile, "رابط بوابة تاني شغال")
	}
	ctx := context.Background()
	st := portalStore(sqldb)

	// Expired all-branches link: no notice.
	if _, _, err := st.IssuePortalToken(ctx, a.customer.ID, 0, 0, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec("UPDATE portal_tokens SET expires_at = ?",
		time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if notice() {
		t.Fatal("notice shown for an expired other-scope link")
	}

	// Live branch-1 link: notice, without its public id.
	_, tok, err := st.IssuePortalToken(ctx, a.customer.ID, 1, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, profile, _ := getCustomers(t, ts, "/customers/"+a.customer.PublicID, mgr2)
	if !strings.Contains(profile, "رابط بوابة تاني شغال") {
		t.Fatalf("notice missing for live other-scope link; body: %s", profile)
	}
	if strings.Contains(profile, tok.PublicID) {
		t.Fatal("notice leaks the other-scope token public id")
	}

	// Revoked again: notice gone.
	if _, err := sqldb.Exec("UPDATE portal_tokens SET revoked_at = ? WHERE id = ?",
		time.Now().UTC().Format(time.RFC3339Nano), tok.ID); err != nil {
		t.Fatal(err)
	}
	if notice() {
		t.Fatal("notice shown for a revoked other-scope link")
	}
}

// TestPortalLastUsedTouchThrottled: a portal visit records
// last_used_at at most once an hour — repeat visits inside the hour
// must not rewrite the row (write amplification on an unauthenticated
// endpoint), and a stale stamp is refreshed.
func TestPortalLastUsedTouchThrottled(t *testing.T) {
	sqldb := openTestDB(t)
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند ألفا", 1, 111100, 50000)
	ts := newPortalServer(t, sqldb)
	admin := loginSession(t, ts)
	token := issuePortalToken(t, ts, admin, a.customer.PublicID)

	lastUsed := func() string {
		t.Helper()
		var v sql.NullString
		if err := sqldb.QueryRow("SELECT last_used_at FROM portal_tokens").Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v.String
	}
	setLastUsed := func(ts time.Time) string {
		t.Helper()
		s := ts.UTC().Format(time.RFC3339Nano)
		if _, err := sqldb.Exec("UPDATE portal_tokens SET last_used_at = ?", s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	if status, _, _ := getPortal(t, ts, "/p/"+token); status != http.StatusOK {
		t.Fatalf("first visit status = %d, want 200", status)
	}
	if lastUsed() == "" {
		t.Fatal("last_used_at not recorded on first visit")
	}

	recent := setLastUsed(time.Now().Add(-10 * time.Minute))
	if status, _, _ := getPortal(t, ts, "/p/"+token); status != http.StatusOK {
		t.Fatalf("repeat visit status = %d, want 200", status)
	}
	if got := lastUsed(); got != recent {
		t.Fatalf("last_used_at rewritten inside the hour: %q, want untouched %q", got, recent)
	}

	stale := setLastUsed(time.Now().Add(-2 * time.Hour))
	before := time.Now().UTC().Add(-time.Minute)
	if status, _, _ := getPortal(t, ts, "/p/"+token); status != http.StatusOK {
		t.Fatalf("visit after stale stamp status = %d, want 200", status)
	}
	got := lastUsed()
	if got == stale {
		t.Fatal("stale last_used_at (>1h) not refreshed")
	}
	parsed, err := time.Parse(time.RFC3339Nano, got)
	if err != nil || parsed.Before(before) {
		t.Fatalf("refreshed last_used_at = %q (err %v), want ~now", got, err)
	}
}

// portalOrderPublicID returns the work order created by finalising
// the seed invoice.
func portalOrderPublicID(t *testing.T, sqldb *sql.DB, invoiceID int64) string {
	t.Helper()
	var publicID string
	if err := sqldb.QueryRow(
		"SELECT public_id FROM orders WHERE invoice_id = ?", invoiceID,
	).Scan(&publicID); err != nil {
		t.Fatal(err)
	}
	return publicID
}

// TestPortalLiveReceivesOwnOrderOnly is the F10 acceptance test: the
// portal page carries live job rows, customer A's token subscribes to
// A's order on GET /events with no session, B's real stage transition
// delivers nothing to A, A's transition delivers exactly A's frame
// (stage only — no internal by_user), and the token-scoped fragment
// re-reads the new stage.
func TestPortalLiveReceivesOwnOrderOnly(t *testing.T) {
	sqldb := openTestDB(t)
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند ألفا", 1, 111100, 50000)
	b := seedPortalCustomer(t, sqldb, "عميل بيتا", "بند بيتا", 1, 222200, 70000)
	orderA := portalOrderPublicID(t, sqldb, a.invoice.ID)
	orderB := portalOrderPublicID(t, sqldb, b.invoice.ID)

	ts := newPortalServer(t, sqldb)
	admin := loginSession(t, ts)
	token := issuePortalToken(t, ts, admin, a.customer.PublicID)

	// The portal page's job row is live-wired: data-order-id +
	// identifiable stage cell + the external vanilla client, and it
	// never carries B's order id.
	status, body, _ := getPortal(t, ts, "/p/"+token)
	if status != http.StatusOK {
		t.Fatalf("GET /p/<A token> status = %d; body: %s", status, body)
	}
	for _, want := range []string{
		`data-order-id="` + orderA + `"`, "data-stage-cell",
		`<script src="/static/live.js" defer></script>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("portal page missing live wiring %q; body: %s", want, body)
		}
	}
	if strings.Contains(body, orderB) {
		t.Fatalf("portal page leaks B's order id %s; body: %s", orderB, body)
	}
	if n := strings.Count(body, "<script"); n != 1 {
		t.Fatalf("portal page has %d script tags, want exactly 1 (external live.js)", n)
	}

	// Subscribe with A's token only — no session cookie at all.
	c := openEvents(t, ts, "/events?order="+orderA+"&portal_token="+token, nil)
	if c.resp.StatusCode != http.StatusOK {
		t.Fatalf("portal GET /events = %d, want 200", c.resp.StatusCode)
	}
	if ct := c.resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("portal events Content-Type = %q, want text/event-stream", ct)
	}
	if cc := c.resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("portal events Cache-Control = %q, want no-store (token in URL)", cc)
	}
	if first := c.frame(t); !strings.HasPrefix(first, ":") {
		t.Fatalf("first frame = %q, want the initial comment", first)
	}

	// B transitions first, then A: hub delivery is synchronous into
	// the buffered channel, so the first stage frame A sees is
	// deterministically A's own — B's event never reached this
	// subscription.
	csrf := getLogoutCSRF(t, ts, admin)
	if status := postLiveStage(t, ts, admin, csrf, orderB, "تصميم"); status != http.StatusSeeOther {
		t.Fatalf("transition B جديد→تصميم = %d, want 303", status)
	}
	if status := postLiveStage(t, ts, admin, csrf, orderA, "تصميم"); status != http.StatusSeeOther {
		t.Fatalf("transition A جديد→تصميم = %d, want 303", status)
	}
	payload := c.stageFrame(t)
	if payload["order_public_id"] != orderA || payload["stage"] != "تصميم" {
		t.Fatalf("portal stage payload = %v, want only A's order %s stage تصميم", payload, orderA)
	}
	for key := range payload {
		switch key {
		case "order_public_id", "stage", "at":
		default:
			t.Fatalf("portal stage payload carries unexpected key %q (no by_user/prices to customers): %v", key, payload)
		}
	}

	// The fragment the client re-reads on the event shows the new
	// stage, scoped to the same token.
	status, body, header := getPortal(t, ts, "/p/"+token+"/orders/"+orderA+"/status-fragment")
	if status != http.StatusOK || !strings.Contains(body, "تصميم") {
		t.Fatalf("portal fragment = %d %q, want 200 containing تصميم", status, body)
	}
	if !strings.Contains(header.Get("Cache-Control"), "no-store") {
		t.Fatalf("portal fragment Cache-Control = %q, want no-store", header.Get("Cache-Control"))
	}
	for _, leak := range []string{"1140.00", "جنيه", "عميل بيتا", orderB} {
		if strings.Contains(body, leak) {
			t.Fatalf("portal fragment leaks %q; body: %s", leak, body)
		}
	}
}

// TestPortalLiveForeignTamperedGeneric404: a foreign order under a
// live token, a tampered/malformed token, an unknown order and a
// missing order param all get the one generic portal 404 —
// byte-identical, no stream, no events — on both /events and the
// status fragment.
func TestPortalLiveForeignTamperedGeneric404(t *testing.T) {
	sqldb := openTestDB(t)
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند ألفا", 1, 111100, 50000)
	b := seedPortalCustomer(t, sqldb, "عميل بيتا", "بند بيتا", 1, 222200, 70000)
	orderA := portalOrderPublicID(t, sqldb, a.invoice.ID)
	orderB := portalOrderPublicID(t, sqldb, b.invoice.ID)

	ts := newPortalServer(t, sqldb)
	admin := loginSession(t, ts)
	token := issuePortalToken(t, ts, admin, a.customer.PublicID)

	_, genericBody, _ := getPortal(t, ts, "/p/"+strings.Repeat("0", 64))
	for _, path := range []string{
		"/events?order=" + orderB + "&portal_token=" + token, // foreign order, live token
		"/events?order=" + orderA + "&portal_token=" + tamperedPortalToken(token),
		"/events?order=" + orderA + "&portal_token=not-a-token",
		"/events?order=does-not-exist&portal_token=" + token,
		"/events?portal_token=" + token, // no order: no tenant feed for customers
		"/events?order=" + orderA + "&portal_token=",
		"/p/" + token + "/orders/" + orderB + "/status-fragment",
		"/p/" + tamperedPortalToken(token) + "/orders/" + orderA + "/status-fragment",
		"/p/" + token + "/orders/does-not-exist/status-fragment",
	} {
		status, body, header := getPortal(t, ts, path)
		if status != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want generic 404; body: %s", path, status, body)
		}
		if body != genericBody {
			t.Fatalf("GET %s 404 body differs from generic portal 404:\n%q\nvs\n%q", path, body, genericBody)
		}
		if strings.Contains(header.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("GET %s opened an event stream on a dead/foreign token", path)
		}
	}
}

// TestPortalLiveStreamClosesOnRevoke: an open portal stream must not
// outlive its token — revoking the token closes the stream at the
// next heartbeat instead of streaming stage events forever.
func TestPortalLiveStreamClosesOnRevoke(t *testing.T) {
	sqldb := openTestDB(t)
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند ألفا", 1, 111100, 50000)
	orderA := portalOrderPublicID(t, sqldb, a.invoice.ID)

	srv := handler.New(sqldb)
	srv.EventsHeartbeat = 10 * time.Millisecond
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /customers/{publicID}", srv.CustomerProfile)
	mux.HandleFunc("POST /customers/{publicID}/portal-token", srv.PortalTokenIssue)
	mux.HandleFunc("GET /events", srv.Events)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	admin := loginSession(t, ts)
	token := issuePortalToken(t, ts, admin, a.customer.PublicID)

	c := openEvents(t, ts, "/events?order="+orderA+"&portal_token="+token, nil)
	if c.resp.StatusCode != http.StatusOK {
		t.Fatalf("portal GET /events = %d, want 200", c.resp.StatusCode)
	}
	if first := c.frame(t); !strings.HasPrefix(first, ":") {
		t.Fatalf("first frame = %q, want the initial comment", first)
	}
	if _, err := sqldb.Exec(
		"UPDATE portal_tokens SET revoked_at = ?",
		time.Now().UTC().Format(time.RFC3339Nano),
	); err != nil {
		t.Fatal(err)
	}
	// Heartbeat comments may still arrive; the stream must then close.
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-c.lines:
			if !ok {
				return // stream closed after revoke
			}
		case <-deadline:
			t.Fatal("portal stream still open 5s after token revoke")
		}
	}
}

// TestPortalLiveStreamCapPerToken: one valid portal link cannot hold
// unlimited SSE streams server-side (each stream is a goroutine, a
// ticker, a connection and a heartbeat DB query). The per-token cap
// (16 concurrent streams; the client itself opens at most 4) rejects
// the excess with the same generic portal 404 — no new
// distinguishable response, the client already falls back to polling
// — while earlier streams keep receiving events, a different token
// is unaffected, and closing one stream frees a slot for a new one.
func TestPortalLiveStreamCapPerToken(t *testing.T) {
	const capStreams = 16 // mirrors maxPortalStreamsPerToken in portal.go
	sqldb := openTestDB(t)
	a := seedPortalCustomer(t, sqldb, "عميل ألفا", "بند ألفا", 1, 111100, 50000)
	b := seedPortalCustomer(t, sqldb, "عميل بيتا", "بند بيتا", 1, 222200, 70000)
	orderA := portalOrderPublicID(t, sqldb, a.invoice.ID)
	orderB := portalOrderPublicID(t, sqldb, b.invoice.ID)

	ts := newPortalServer(t, sqldb)
	admin := loginSession(t, ts)
	tokenA := issuePortalToken(t, ts, admin, a.customer.PublicID)
	tokenB := issuePortalToken(t, ts, admin, b.customer.PublicID)
	pathA := "/events?order=" + orderA + "&portal_token=" + tokenA

	streams := make([]*sseClient, 0, capStreams)
	for i := 0; i < capStreams; i++ {
		c := openEvents(t, ts, pathA, nil)
		if c.resp.StatusCode != http.StatusOK {
			t.Fatalf("portal stream %d/%d = %d, want 200", i+1, capStreams, c.resp.StatusCode)
		}
		if first := c.frame(t); !strings.HasPrefix(first, ":") {
			t.Fatalf("portal stream %d first frame = %q, want the initial comment", i+1, first)
		}
		streams = append(streams, c)
	}

	// The excess stream gets the generic portal 404, byte-identical
	// to a dead token's, and no event stream.
	_, genericBody, _ := getPortal(t, ts, "/p/"+strings.Repeat("0", 64))
	// Status first, body second: if the cap is missing this request
	// opens a live stream whose body never ends, and reading it
	// would hang the test instead of failing it.
	excessResp, err := noRedirectClient().Get(ts.URL + pathA)
	if err != nil {
		t.Fatal(err)
	}
	defer excessResp.Body.Close()
	if excessResp.StatusCode != http.StatusNotFound {
		t.Fatalf("excess portal stream = %d, want generic 404", excessResp.StatusCode)
	}
	excessBody, err := io.ReadAll(excessResp.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, header := string(excessBody), excessResp.Header
	if body != genericBody {
		t.Fatalf("excess portal stream 404 body differs from generic portal 404:\n%q\nvs\n%q", body, genericBody)
	}
	if strings.Contains(header.Get("Content-Type"), "text/event-stream") {
		t.Fatal("excess portal stream opened an event stream past the cap")
	}

	// A different token is unaffected by A's cap.
	other := openEvents(t, ts, "/events?order="+orderB+"&portal_token="+tokenB, nil)
	if other.resp.StatusCode != http.StatusOK {
		t.Fatalf("other token's portal stream = %d, want 200 (cap is per token)", other.resp.StatusCode)
	}
	if first := other.frame(t); !strings.HasPrefix(first, ":") {
		t.Fatalf("other token's first frame = %q, want the initial comment", first)
	}

	// Earlier streams still receive events.
	csrf := getLogoutCSRF(t, ts, admin)
	if status := postLiveStage(t, ts, admin, csrf, orderA, "تصميم"); status != http.StatusSeeOther {
		t.Fatalf("transition A جديد→تصميم = %d, want 303", status)
	}
	payload := streams[0].stageFrame(t)
	if payload["order_public_id"] != orderA || payload["stage"] != "تصميم" {
		t.Fatalf("capped token's first stream payload = %v, want A's order %s stage تصميم", payload, orderA)
	}

	// Closing one stream frees its slot: a new stream for the same
	// token succeeds (the server notices the disconnect
	// asynchronously, so poll briefly instead of sleeping fixed).
	streams[0].resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c := openEvents(t, ts, pathA, nil)
		if c.resp.StatusCode == http.StatusOK {
			if first := c.frame(t); !strings.HasPrefix(first, ":") {
				t.Fatalf("replacement stream first frame = %q, want the initial comment", first)
			}
			break
		}
		c.resp.Body.Close()
		if time.Now().After(deadline) {
			t.Fatalf("new portal stream still = %d 5s after closing one of %d (slot not freed)",
				c.resp.StatusCode, capStreams)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestPortalLiveJSClient: the shared vanilla client has a portal
// mode — token from the /p/<token> path, token-scoped EventSource
// streams for the first rows, fragment re-read under
// /p/<token>/orders/…, and the same 15s polling fallback when EventSource is unavailable/errors.
// Concurrent portal streams are capped at the first 4 rows — over
// HTTP/1.1 browsers allow ~6 connections per origin and a stream
// holds one indefinitely, so >=6 per-row streams would starve the
// status-fragment fetches (live refresh and polling alike); rows
// past the cap are polling-only, leaving headroom for fragments.
// The behavioural proof is static/live.test.js (node); this pins
// the cap wiring in the embedded client.
func TestPortalLiveJSClient(t *testing.T) {
	js := static.LiveJS
	for _, want := range []string{
		"portal_token=",
		"/events?order=",
		"/orders/",
		"/status-fragment",
		"15000",
		"setInterval",
		"PORTAL_STREAM_CAP = 4",
		"i < PORTAL_STREAM_CAP",
		"!streamAllowed",
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("live.js missing portal wiring %q:\n%s", want, js)
		}
	}
	// The portal token travels only in the events/fragment URLs the
	// page already is; the client never stores it.
	for _, banned := range []string{"localStorage", "sessionStorage", "document.cookie"} {
		if strings.Contains(js, banned) {
			t.Fatalf("live.js touches %q:\n%s", banned, js)
		}
	}
}
