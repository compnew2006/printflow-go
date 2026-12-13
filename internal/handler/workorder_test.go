package handler_test

import (
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/tenant"
)

// newWorkOrderServer wires the work-order routes the way cmd/server/main.go
// does: exact patterns behind the router-wide RequireCSRF.
func newWorkOrderServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders/new", srv.WorkOrderNew)
	mux.HandleFunc("POST /work-orders/new/lines", srv.WorkOrderAddLine)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func getWorkOrder(t *testing.T, ts *httptest.Server, cookie *http.Cookie) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/work-orders/new", nil)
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

// seedReferencePaper inserts the audit reference paper (كوشيه 150g 70×100
// @ 6.00 EGP/sheet) and returns its id plus the seeded SM102 machine id and
// the seeded قص/سولفان finishing ids.
func seedReferenceCatalog(t *testing.T, sqldb *sql.DB) (paperID, machineID, cutID, laminationID string) {
	t.Helper()
	res, err := sqldb.Exec(
		`INSERT INTO papers (public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets)
		 VALUES ('paperref0000000000000001', 'كوشيه', 150, 700, 1000, 600, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	paperID = itoa(id)
	if err := sqldb.QueryRow("SELECT id FROM machines WHERE name = 'SM102'").Scan(&machineID); err != nil {
		t.Fatal(err)
	}
	if err := sqldb.QueryRow("SELECT id FROM finishing_services WHERE label = 'قص'").Scan(&cutID); err != nil {
		t.Fatal(err)
	}
	if err := sqldb.QueryRow("SELECT id FROM finishing_services WHERE label = 'سولفان'").Scan(&laminationID); err != nil {
		t.Fatal(err)
	}
	return paperID, machineID, cutID, laminationID
}

func itoa(id int64) string {
	if id == 0 {
		return "0"
	}
	var digits []byte
	for id > 0 {
		digits = append([]byte{byte('0' + id%10)}, digits...)
		id /= 10
	}
	return string(digits)
}

// offsetReferenceForm is the audit reference job: فلايرز A4, qty 1000,
// كوشيه 150g 70×100 @ 6.00, 8 pcs/sheet, SM102, 1 colour, waste 5,
// finishing قص 0.05/pc + سولفان 3/sheet/face, profit 20%.
func offsetReferenceForm(csrf, paperID, machineID, cutID, laminationID string) url.Values {
	return url.Values{
		"csrf_token":       {csrf},
		"tab":              {"offset"},
		"label":            {"فلايرز A4"},
		"qty":              {"1000"},
		"paper_id":         {paperID},
		"machine_id":       {machineID},
		"colours":          {"1"},
		"pieces_per_sheet": {"8"},
		"waste_sheets":     {"5"},
		"item_w_cm":        {"21"},
		"item_h_cm":        {"29.7"},
		"finishing_id":     {cutID, laminationID},
		"profit_pct":       {"20"},
	}
}

func draftLineCount(t *testing.T, sqldb *sql.DB) int {
	t.Helper()
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM invoice_lines").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestWorkOrderAnonymousRedirectsToLogin(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	status, _ := getWorkOrder(t, ts, nil)
	if status != http.StatusFound {
		t.Fatalf("anonymous GET status = %d, want 302", status)
	}
}

// Task 21 superseded the Stage 3 shell: all 11 tabs are functional, no
// «قريبًا» disabled tabs remain (full tab coverage lives in
// workorder_tabs_test.go).
func TestWorkOrderPageShowsElevenTabsAllFunctional(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	cookie := loginSession(t, ts)
	status, body := getWorkOrder(t, ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("GET status = %d, want 200; body: %s", status, body)
	}
	for _, tab := range []string{"أوفست", "ديجيتال"} {
		if !strings.Contains(body, tab) {
			t.Fatalf("page missing functional tab %q", tab)
		}
	}
	if strings.Contains(body, "قريبًا — تُبنى في المرحلة 4") {
		t.Fatalf("page still has a disabled «قريبًا» tab")
	}
	// Finishing basis renders in Arabic, never the raw catalog code.
	for _, want := range []string{"(للنسخة)", "(للفرخ/وجه)"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page missing Arabic finishing basis %q; body: %s", want, body)
		}
	}
	for _, banned := range []string{"(per_piece)", "(per_face)", "(per_sheet)"} {
		if strings.Contains(body, banned) {
			t.Fatalf("page leaks raw finishing basis %q", banned)
		}
	}
}

func TestWorkOrderRejectsNegativeQty(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	paperID, machineID, cutID, laminationID := seedReferenceCatalog(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	form := offsetReferenceForm(extractCSRFToken(t, body), paperID, machineID, cutID, laminationID)
	form.Set("qty", "-100")
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("POST qty=-100 status = %d, want 422; body: %s", resp.StatusCode, respBody)
	}
	if !strings.Contains(string(respBody), "الكمية") {
		t.Fatalf("422 body must mention الكمية; body: %s", respBody)
	}
	if n := draftLineCount(t, sqldb); n != 0 {
		t.Fatalf("draft lines = %d, want 0 (draft unchanged)", n)
	}
}

func TestWorkOrderRejectsNegativeProfit(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	paperID, machineID, cutID, laminationID := seedReferenceCatalog(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	form := offsetReferenceForm(extractCSRFToken(t, body), paperID, machineID, cutID, laminationID)
	form.Set("profit_pct", "-50")
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("POST profit=-50 status = %d, want 422; body: %s", resp.StatusCode, respBody)
	}
	if !strings.Contains(string(respBody), "الربح") {
		t.Fatalf("422 body must mention الربح; body: %s", respBody)
	}
	if n := draftLineCount(t, sqldb); n != 0 {
		t.Fatalf("draft lines = %d, want 0 (draft unchanged)", n)
	}
}

func TestWorkOrderRejectsEmptyLabel(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	paperID, machineID, cutID, laminationID := seedReferenceCatalog(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	form := offsetReferenceForm(extractCSRFToken(t, body), paperID, machineID, cutID, laminationID)
	form.Set("label", "  ")
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST empty label status = %d, want 422; body: %s", resp.StatusCode, body)
	}
	if n := draftLineCount(t, sqldb); n != 0 {
		t.Fatalf("draft lines = %d, want 0", n)
	}
}

// The audit reference job must price finishing INTO the total (B1 fix):
// cost 1450.00, after 20% profit 1740.00 — never the original's 1010/1212.
// A client-supplied total field must be ignored entirely.
func TestWorkOrderOffsetReferenceFinishingInTotal(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	paperID, machineID, cutID, laminationID := seedReferenceCatalog(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	form := offsetReferenceForm(extractCSRFToken(t, body), paperID, machineID, cutID, laminationID)
	form.Set("total", "1") // tampered client total: must be ignored
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST status = %d, want 200; body: %s", resp.StatusCode, respBody)
	}
	for _, want := range []string{"1450.00", "1740.00", "فلايرز A4"} {
		if !strings.Contains(string(respBody), want) {
			t.Fatalf("response missing %q; body: %s", want, respBody)
		}
	}
	for _, banned := range []string{"1010.00", "1212.00"} {
		if strings.Contains(string(respBody), banned) {
			t.Fatalf("response contains broken original total %q", banned)
		}
	}
	var lineTotal int64
	var pricingJSON string
	if err := sqldb.QueryRow("SELECT line_total, pricing_json FROM invoice_lines").Scan(&lineTotal, &pricingJSON); err != nil {
		t.Fatal(err)
	}
	if lineTotal != 174000 {
		t.Fatalf("stored line_total = %d piasters, want 174000", lineTotal)
	}
	if !strings.Contains(pricingJSON, "145000") || !strings.Contains(pricingJSON, "174000") {
		t.Fatalf("pricing_json must capture cost/after-profit inputs, got %s", pricingJSON)
	}
}

// The draft lives in the DB (ADR-5): a second GET shows the same lines.
func TestWorkOrderDraftSurvivesSecondGET(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	paperID, machineID, cutID, laminationID := seedReferenceCatalog(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	form := offsetReferenceForm(extractCSRFToken(t, body), paperID, machineID, cutID, laminationID)
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST status = %d, want 200", resp.StatusCode)
	}
	status, body := getWorkOrder(t, ts, cookie)
	if status != http.StatusOK {
		t.Fatalf("second GET status = %d, want 200", status)
	}
	for _, want := range []string{"فلايرز A4", "1740.00", "1983.60"} { // line, subtotal, +14% VAT grand
		if !strings.Contains(body, want) {
			t.Fatalf("second GET missing %q (draft not persisted/recomputed); body: %s", want, body)
		}
	}
	var drafts int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM invoices WHERE status = 'draft'").Scan(&drafts); err != nil {
		t.Fatal(err)
	}
	if drafts != 1 {
		t.Fatalf("draft invoices = %d, want exactly 1 (reused, not recreated per GET)", drafts)
	}
}

func TestWorkOrderDigitalLine(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	// 100 cards 9×5cm on 32×45cm paper: imposition 30/sheet → 4 sheets;
	// tier 1–100 @ 25.00 → cost 100.00, +20% profit → 120.00.
	form := url.Values{
		"csrf_token":   {extractCSRFToken(t, body)},
		"tab":          {"digital"},
		"label":        {"كروت شخصية"},
		"qty":          {"100"},
		"item_w_cm":    {"9"},
		"item_h_cm":    {"5"},
		"paper_w_cm":   {"32"},
		"paper_h_cm":   {"45"},
		"tier_min_1":   {"1"},
		"tier_max_1":   {"100"},
		"tier_price_1": {"25.00"},
		"profit_pct":   {"20"},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST digital status = %d, want 200; body: %s", resp.StatusCode, respBody)
	}
	for _, want := range []string{"100.00", "120.00", "كروت شخصية", "التركيب: 30 نسخة في الفرخ، والشغلانة محتاجة 4 أفرخ"} {
		if !strings.Contains(string(respBody), want) {
			t.Fatalf("digital response missing %q; body: %s", want, respBody)
		}
	}
	if n := draftLineCount(t, sqldb); n != 1 {
		t.Fatalf("draft lines = %d, want 1", n)
	}
}

func TestWorkOrderDigitalRejectsBadMoney(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	form := url.Values{
		"csrf_token":   {extractCSRFToken(t, body)},
		"tab":          {"digital"},
		"label":        {"كروت"},
		"qty":          {"100"},
		"item_w_cm":    {"9"},
		"item_h_cm":    {"5"},
		"paper_w_cm":   {"32"},
		"paper_h_cm":   {"45"},
		"tier_min_1":   {"1"},
		"tier_max_1":   {"100"},
		"tier_price_1": {"-25"},
		"profit_pct":   {"20"},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST negative tier price status = %d, want 422; body: %s", resp.StatusCode, body)
	}
	if n := draftLineCount(t, sqldb); n != 0 {
		t.Fatalf("draft lines = %d, want 0", n)
	}
}

// Pieces-per-sheet suggestion + the 1005-sheet trap warning: entering
// 1 pc/sheet for an A4 item on a 70×100 sheet must warn. The raw
// imposition fit is 9 (3×3 straight) — the interim suggestion, equal
// to Task 13's SuggestPieces ruling; shop practice 8 is NOT what the
// code suggests. Both numbers are pinned exactly, not by substring.
func TestWorkOrderSuggestsPiecesAndWarns(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	paperID, machineID, _, _ := seedReferenceCatalog(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	form := offsetReferenceForm(extractCSRFToken(t, body), paperID, machineID, "", "")
	form.Del("finishing_id")
	form.Set("qty", "10")
	form.Set("pieces_per_sheet", "1")
	form.Set("waste_sheets", "0")
	form.Set("profit_pct", "0")
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST status = %d, want 200; body: %s", resp.StatusCode, respBody)
	}
	for _, want := range []string{
		"المقترح لمقاس الشغلانة على الفرخ ده: 9 نسخ في الفرخ",
		"تحذير: كاتب نسخة واحدة في الفرخ، والمقاس يركب 9 نسخ في الفرخ",
	} {
		if !strings.Contains(string(respBody), want) {
			t.Fatalf("response must pin exact suggestion/warning %q; body: %s", want, respBody)
		}
	}
}

// Extreme digital inputs must not wrap int64 in pricing.Total: the caps
// compose (tier price ~1e11 piasters × 10,000,000 sheets × 1000% profit)
// into a wrapped-positive after-profit that would be silently stored.
// The handler must reject the composition with 422 and leave the draft
// unchanged.
func TestWorkOrderDigitalRejectsOverflowComposition(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	cookie := loginSession(t, ts)
	_, body := getWorkOrder(t, ts, cookie)
	form := url.Values{
		"csrf_token":   {extractCSRFToken(t, body)},
		"tab":          {"digital"},
		"label":        {"شغلانة ضخمة"},
		"qty":          {"10000000"},
		"item_w_cm":    {"32"},
		"item_h_cm":    {"45"},
		"paper_w_cm":   {"32"},
		"paper_h_cm":   {"45"},
		"tier_min_1":   {"1"},
		"tier_max_1":   {"10000000"},
		"tier_price_1": {"999999999.99"},
		"profit_pct":   {"1000"},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("POST extreme digital status = %d, want 422; body: %s", resp.StatusCode, respBody)
	}
	if !strings.Contains(string(respBody), "كبيرة") {
		t.Fatalf("422 body must explain the numbers are too large; body: %s", respBody)
	}
	if n := draftLineCount(t, sqldb); n != 0 {
		t.Fatalf("draft lines = %d, want 0 (draft unchanged)", n)
	}
}

func TestWorkOrderPostWithoutCSRFForbidden(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	paperID, machineID, cutID, laminationID := seedReferenceCatalog(t, sqldb)
	cookie := loginSession(t, ts)
	form := offsetReferenceForm("", paperID, machineID, cutID, laminationID)
	form.Del("csrf_token")
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST without CSRF status = %d, want 403", resp.StatusCode)
	}
	if n := draftLineCount(t, sqldb); n != 0 {
		t.Fatalf("draft lines = %d, want 0", n)
	}
}

// Registry mode (production wiring): the store is built for the session's
// tenant, and the reference job prices identically there.
func TestWorkOrderRegistryMode(t *testing.T) {
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	tenantDB, err := reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenantDB.Exec("UPDATE users SET must_change = 0 WHERE login = 'admin-a'"); err != nil {
		t.Fatal(err)
	}
	paperID, machineID, cutID, laminationID := seedReferenceCatalog(t, tenantDB)

	srv := handler.NewWithRegistry(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("GET /work-orders/new", srv.WorkOrderNew)
	mux.HandleFunc("POST /work-orders/new/lines", srv.WorkOrderAddLine)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	csrfCookie, token := getLoginCSRF(t, ts)
	form := url.Values{"slug": {"aa"}, "login": {"admin-a"}, "password": {"pass-a"}, "csrf_token": {token}}
	resp := postForm(t, ts.URL+"/login", form, []*http.Cookie{csrfCookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("tenant login status = %d, want 302", resp.StatusCode)
	}
	var session *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookieName {
			session = c
		}
	}
	if session == nil {
		t.Fatal("no session cookie")
	}
	status, body := getWorkOrder(t, ts, session)
	if status != http.StatusOK {
		t.Fatalf("registry GET status = %d, want 200; body: %s", status, body)
	}
	line := offsetReferenceForm(extractCSRFToken(t, body), paperID, machineID, cutID, laminationID)
	resp = postForm(t, ts.URL+"/work-orders/new/lines", line, []*http.Cookie{session})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), "1740.00") {
		t.Fatalf("registry POST status = %d, want 200 with 1740.00; body: %s", resp.StatusCode, respBody)
	}
	if n := draftLineCount(t, tenantDB); n != 1 {
		t.Fatalf("tenant draft lines = %d, want 1", n)
	}
}

// TestWorkOrderAtInvoiceLimitIs422: legacy limits cap invoices at
// 500/month, so opening the work-order page (which creates the draft)
// at the cap is refused with the Arabic limit message at 422 (not the
// generic 500) and creates no draft — same class as FIX-EMP-LIMIT.
func TestWorkOrderAtInvoiceLimitIs422(t *testing.T) {
	sqldb := openTestDB(t)
	tx, err := sqldb.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		if _, err := tx.Exec(
			"INSERT INTO invoices (public_id, status, created_by) VALUES (?, 'finalised', 999)",
			fmt.Sprintf("invlimit%018d", i),
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	ts := newWorkOrderServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")

	status, body := getWorkOrder(t, ts, cookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("work-order page at invoice limit status = %d, want 422; body: %s", status, body)
	}
	if !strings.Contains(body, "وصلت للحد الأقصى لعدد الفواتير في الشهر (500)") {
		t.Fatalf("work-order page missing Arabic limit message; body: %s", body)
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM invoices").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 500 {
		t.Fatalf("invoices = %d, want 500 (limit-refused draft stored nothing)", n)
	}
}

// TestWorkOrderDraftCarriesCreatorBranch (D3): a branch-2 user's draft
// must be created in branch 2 — not the default branch 1 — so the line
// inherits branch 2, finalise creates the order in branch 2, and the
// order appears in branch-2 tracking while staying invisible to a
// branch-1 session. A branches.cross user assigned to branch 2 likewise
// drafts into their assigned branch (cross opens the view, it does not
// move creation to branch 1 or to "all branches").
func TestWorkOrderDraftCarriesCreatorBranch(t *testing.T) {
	sqldb := openTestDB(t)
	if _, err := sqldb.Exec(
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
	); err != nil {
		t.Fatal(err)
	}
	seedRoleUser(t, sqldb, "0123456789abcdef01234531", "emp-b2", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234532", "emp-b1", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234533", "mgr-b2-cross", "management")
	for _, login := range []string{"emp-b2", "mgr-b2-cross"} {
		if _, err := sqldb.Exec("UPDATE users SET branch_id = 2 WHERE login = ?", login); err != nil {
			t.Fatal(err)
		}
	}
	setPermissionRow(t, sqldb, "mgr-b2-cross", "branches", "cross", 1)

	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders/new", srv.WorkOrderNew)
	mux.HandleFunc("POST /work-orders/new/lines", srv.WorkOrderAddLine)
	mux.HandleFunc("GET /work-orders", srv.TrackingList)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("POST /invoices/{publicID}/finalise", srv.InvoiceFinalise)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	// Branch-2 employee opens the work-order page (creates the draft)
	// and adds a services line.
	cookieB2 := loginAs(t, ts, "emp-b2")
	status, body := getWorkOrder(t, ts, cookieB2)
	if status != http.StatusOK {
		t.Fatalf("branch-2 GET /work-orders/new = %d, want 200; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)
	form := url.Values{
		"csrf_token": {csrf},
		"tab":        {"services"},
		"label":      {"شغلانة فرع اتنين"},
		"qty":        {"10"},
		"unit_price": {"5.00"},
		"profit_pct": {"0"},
	}
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookieB2})
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("branch-2 POST line = %d, want 200; body: %s", resp.StatusCode, respBody)
	}

	var invPublicID string
	var invBranch, lineBranch int64
	if err := sqldb.QueryRow(
		`SELECT i.public_id, i.branch_id, l.branch_id
		   FROM invoices i JOIN invoice_lines l ON l.invoice_id = i.id
		  WHERE i.created_by = (SELECT id FROM users WHERE login = 'emp-b2')`,
	).Scan(&invPublicID, &invBranch, &lineBranch); err != nil {
		t.Fatal(err)
	}
	if invBranch != 2 || lineBranch != 2 {
		t.Fatalf("draft/line branch = %d/%d, want 2/2 (creator's branch, not default 1)", invBranch, lineBranch)
	}

	// Finalise as the creator: the order inherits the invoice branch.
	resp = postForm(t, ts.URL+"/invoices/"+invPublicID+"/finalise",
		url.Values{"csrf_token": {csrf}}, []*http.Cookie{cookieB2})
	respBody, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("branch-2 finalise = %d, want 303; body: %s", resp.StatusCode, respBody)
	}
	var orderPublicID string
	var orderBranch int64
	if err := sqldb.QueryRow(
		`SELECT o.public_id, o.branch_id FROM orders o
		   JOIN invoices i ON i.id = o.invoice_id WHERE i.public_id = ?`,
		invPublicID,
	).Scan(&orderPublicID, &orderBranch); err != nil {
		t.Fatal(err)
	}
	if orderBranch != 2 {
		t.Fatalf("order branch = %d, want 2", orderBranch)
	}

	// Tracking: visible to branch 2, invisible to branch 1.
	status, body, _ = getCustomers(t, ts, "/work-orders", cookieB2)
	if status != http.StatusOK || !strings.Contains(body, orderPublicID) {
		t.Fatalf("branch-2 tracking = %d, want 200 containing order %s; body: %s", status, orderPublicID, body)
	}
	cookieB1 := loginAs(t, ts, "emp-b1")
	status, body, _ = getCustomers(t, ts, "/work-orders", cookieB1)
	if status != http.StatusOK {
		t.Fatalf("branch-1 tracking = %d, want 200; body: %s", status, body)
	}
	if strings.Contains(body, orderPublicID) {
		t.Fatalf("branch-1 tracking shows the branch-2 order %s; body: %s", orderPublicID, body)
	}

	// Cross-branch management assigned to branch 2 drafts into branch 2.
	cookieCross := loginAs(t, ts, "mgr-b2-cross")
	if status, body := getWorkOrder(t, ts, cookieCross); status != http.StatusOK {
		t.Fatalf("cross GET /work-orders/new = %d, want 200; body: %s", status, body)
	}
	var crossDraftBranch int64
	if err := sqldb.QueryRow(
		`SELECT branch_id FROM invoices
		  WHERE created_by = (SELECT id FROM users WHERE login = 'mgr-b2-cross')
		    AND status = 'draft'`,
	).Scan(&crossDraftBranch); err != nil {
		t.Fatal(err)
	}
	if crossDraftBranch != 2 {
		t.Fatalf("cross-branch user's draft branch = %d, want 2 (assigned branch)", crossDraftBranch)
	}
}
