package handler_test

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/store"
	"printflow-go/internal/tenant"
)

// newStorefrontServer wires the storefront + portal + proofs routes
// the way cmd/server/main.go does, behind RequireCSRF.
func newStorefrontServer(t *testing.T, sqldb *sql.DB) (*httptest.Server, *handler.Server) {
	t.Helper()
	srv := handler.New(sqldb)
	srv.UploadsDir = t.TempDir()
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("GET /shop/{slug}", srv.ShopPage)
	mux.HandleFunc("POST /shop/{slug}/request", srv.ShopRequestCreate)
	mux.HandleFunc("GET /storefront-requests", srv.StorefrontInbox)
	mux.HandleFunc("POST /storefront-requests/{publicID}/price", srv.StorefrontPrice)
	mux.HandleFunc("POST /storefront-requests/{publicID}/reject", srv.StorefrontReject)
	mux.HandleFunc("POST /storefront-requests/{publicID}/convert", srv.StorefrontConvert)
	mux.HandleFunc("GET /storefront-requests/{publicID}/file", srv.StorefrontFileDownload)
	mux.HandleFunc("GET /r/{token}", srv.StorefrontRequestPage)
	mux.HandleFunc("POST /r/{token}/approve-price", srv.StorefrontScopedApprovePrice)
	mux.HandleFunc("GET /r/{token}/proofs/{publicID}", srv.StorefrontScopedProofDownload)
	mux.HandleFunc("POST /r/{token}/proofs/{publicID}/decide", srv.StorefrontScopedProofDecide)
	mux.HandleFunc("GET /p/{token}", srv.PortalPage)
	mux.HandleFunc("POST /p/{token}/storefront/{publicID}/approve-price", srv.PortalStorefrontApprovePrice)
	mux.HandleFunc("POST /p/{token}/proofs/{publicID}/decide", srv.PortalProofDecide)
	mux.HandleFunc("GET /work-orders/{publicID}/proofs", srv.ProofsPage)
	mux.HandleFunc("POST /work-orders/{publicID}/proofs", srv.ProofUpload)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts, srv
}

func getWithCookies(t *testing.T, ts *httptest.Server, path string, cookies ...*http.Cookie) (int, string, []*http.Cookie) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Cookies()
}

func cookieNamed(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func postMultipart(t *testing.T, ts *httptest.Server, path string, fields map[string]string,
	fileField, fileName string, fileBytes []byte, cookies ...*http.Cookie) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if fileField != "" {
		fw, err := mw.CreateFormFile(fileField, fileName)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(fileBytes); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func shopFields(csrf string) map[string]string {
	return map[string]string{
		"csrf_token": csrf, "name": "سارة العميلة", "phone": "01012345678",
		"branch_id": "1", "work_type": store.StorefrontWorkTypes[0],
		"description": "فلاير افتتاح", "dimensions": "A5", "qty": "500",
		"material": "كوشيه 150", "finish": "سولفان مطفي", "needed_by": "2099-01-10",
	}
}

// TestStorefrontHTTPSscenario drives the whole EgyPrint item-2 flow
// over HTTP: public submit with a design file -> request-scoped link
// issued -> staff prices -> customer approves price and proof on the
// scoped page -> staff converts -> invoice + pay-at-shop note there.
func TestStorefrontHTTPSscenario(t *testing.T) {
	sqldb := openTestDB(t)
	ts, _ := newStorefrontServer(t, sqldb)

	status, body, cookies := getWithCookies(t, ts, "/shop/legacy")
	if status != http.StatusOK || !strings.Contains(body, "اطلب شغل طباعة مخصص") {
		t.Fatalf("GET shop = %d; body: %s", status, body)
	}
	csrfCookie := cookieNamed(cookies, "pf_csrf")
	if csrfCookie == nil {
		t.Fatal("shop page set no pf_csrf cookie")
	}
	csrf := extractCSRFToken(t, body)

	status, body = postMultipart(t, ts, "/shop/legacy/request", shopFields(csrf),
		"file", "design.png", tinyPNG, csrfCookie)
	if status != http.StatusOK || !strings.Contains(body, "وصلنا طلبك") {
		t.Fatalf("POST shop request = %d; body: %s", status, body)
	}
	m := scopedLinkRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("thanks page carries no scoped request link; body: %s", body)
	}
	portalPath := "/r/" + m[1]

	status, body, _ = getWithCookies(t, ts, portalPath, csrfCookie)
	if status != http.StatusOK || !strings.Contains(body, "طلبك عند المطبعة") ||
		!strings.Contains(body, "مستني التسعير") {
		t.Fatalf("scoped page after submit = %d; body: %s", status, body)
	}

	admin := loginAs(t, ts, "admin")
	status, body, _ = getWithCookies(t, ts, "/storefront-requests", admin)
	if status != http.StatusOK || !strings.Contains(body, "سارة العميلة") {
		t.Fatalf("inbox = %d; body: %s", status, body)
	}
	reqID := regexp.MustCompile(`/storefront-requests/([0-9a-f]{24})/price`).FindStringSubmatch(body)
	if reqID == nil {
		t.Fatalf("inbox has no price form; body: %s", body)
	}
	adminCSRF := extractCSRFToken(t, body)

	// Staff downloads the customer's design file.
	status, body, _ = getWithCookies(t, ts, "/storefront-requests/"+reqID[1]+"/file", admin)
	if status != http.StatusOK || body != string(tinyPNG) {
		t.Fatalf("staff file download = %d, %d bytes", status, len(body))
	}

	status, body = postMultipart(t, ts, "/storefront-requests/"+reqID[1]+"/price",
		map[string]string{
			"csrf_token": adminCSRF, "total": "1000",
			"valid_until": "2099-01-01", "branch_id": "1",
		}, "", "", nil, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("price = %d; body: %s", status, body)
	}

	// Customer sees the VAT-inclusive price and approves it.
	status, body, _ = getWithCookies(t, ts, portalPath, csrfCookie)
	if status != http.StatusOK || !strings.Contains(body, "1140.00") ||
		!strings.Contains(body, "اعتمد السعر") {
		t.Fatalf("scoped page after pricing = %d; body: %s", status, body)
	}
	portalCSRF := extractCSRFToken(t, body)
	status, body, _ = func() (int, string, []*http.Cookie) {
		resp := postForm(t, ts.URL+portalPath+"/approve-price",
			url.Values{"csrf_token": {portalCSRF}}, []*http.Cookie{csrfCookie})
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), nil
	}()
	if status != http.StatusSeeOther {
		t.Fatalf("approve price = %d; body: %s", status, body)
	}

	// Staff uploads a proof on the priced order.
	_, inbox, _ := getWithCookies(t, ts, "/storefront-requests", admin)
	orderID := regexp.MustCompile(`/work-orders/([0-9a-f]{24})/proofs`).FindStringSubmatch(inbox)
	if orderID == nil {
		t.Fatalf("inbox has no proofs link; body: %s", inbox)
	}
	status, body, _ = getWithCookies(t, ts, "/work-orders/"+orderID[1]+"/proofs", admin)
	if status != http.StatusOK {
		t.Fatalf("proofs page = %d; body: %s", status, body)
	}
	status, body = postMultipart(t, ts, "/work-orders/"+orderID[1]+"/proofs",
		map[string]string{"csrf_token": extractCSRFToken(t, body)},
		"file", "proof.png", tinyPNG, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("proof upload = %d; body: %s", status, body)
	}

	// Customer approves the proof on the scoped page.
	status, body, _ = getWithCookies(t, ts, portalPath, csrfCookie)
	proofID := regexp.MustCompile(`/proofs/([0-9a-f]{24})/decide`).FindStringSubmatch(body)
	if status != http.StatusOK || proofID == nil {
		t.Fatalf("scoped proof decide missing = %d; body: %s", status, body)
	}
	resp := postForm(t, ts.URL+portalPath+"/proofs/"+proofID[1]+"/decide",
		url.Values{"csrf_token": {extractCSRFToken(t, body)}, "decision": {"approve"}},
		[]*http.Cookie{csrfCookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve proof = %d", resp.StatusCode)
	}

	// Staff converts; the scoped page then shows the invoice + pay note.
	_, inbox, _ = getWithCookies(t, ts, "/storefront-requests", admin)
	if !strings.Contains(inbox, "حوّل لفاتورة وأمر شغل") {
		t.Fatalf("inbox offers no convert after approvals; body: %s", inbox)
	}
	resp = postForm(t, ts.URL+"/storefront-requests/"+reqID[1]+"/convert",
		url.Values{"csrf_token": {extractCSRFToken(t, inbox)}}, []*http.Cookie{admin})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("convert = %d", resp.StatusCode)
	}
	status, body, _ = getWithCookies(t, ts, portalPath, csrfCookie)
	if status != http.StatusOK || !strings.Contains(body, "الدفع في المحل أو تحويل بنكي") ||
		!strings.Contains(body, "1140.00") {
		t.Fatalf("scoped page after convert = %d; body: %s", status, body)
	}
	var reqStatus, invStatus string
	if err := sqldb.QueryRow(
		`SELECT r.status, i.status FROM storefront_requests r
		  JOIN invoices i ON i.id = r.invoice_id`).Scan(&reqStatus, &invStatus); err != nil {
		t.Fatal(err)
	}
	if reqStatus != "converted" || invStatus != "finalised" {
		t.Fatalf("request/invoice status = %q/%q", reqStatus, invStatus)
	}
}

// TestStorefrontPublicAbuseGuards: honeypot drops silently, bad
// phone and a disguised executable are 422 storing nothing, missing
// CSRF is 403, and the per-IP rate limit answers 429.
func TestStorefrontPublicAbuseGuards(t *testing.T) {
	sqldb := openTestDB(t)
	ts, srv := newStorefrontServer(t, sqldb)
	srv.StorefrontRateLimit = 3

	_, body, cookies := getWithCookies(t, ts, "/shop/legacy")
	csrfCookie := cookieNamed(cookies, "pf_csrf")
	csrf := extractCSRFToken(t, body)
	count := func() int {
		var n int
		if err := sqldb.QueryRow("SELECT COUNT(*) FROM storefront_requests").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// No CSRF token at all.
	fields := shopFields("")
	status, _ := postMultipart(t, ts, "/shop/legacy/request", fields, "", "", nil)
	if status != http.StatusForbidden || count() != 0 {
		t.Fatalf("no-CSRF submit = %d, requests = %d", status, count())
	}
	// Honeypot filled: plain thanks, nothing stored.
	fields = shopFields(csrf)
	fields["website"] = "http://spam.example"
	status, body = postMultipart(t, ts, "/shop/legacy/request", fields, "", "", nil, csrfCookie)
	if status != http.StatusOK || count() != 0 {
		t.Fatalf("honeypot submit = %d, requests = %d; body: %s", status, count(), body)
	}
	// Bad phone.
	fields = shopFields(csrf)
	fields["phone"] = "12345"
	status, _ = postMultipart(t, ts, "/shop/legacy/request", fields, "", "", nil, csrfCookie)
	if status != http.StatusUnprocessableEntity || count() != 0 {
		t.Fatalf("bad phone = %d, requests = %d", status, count())
	}
	// Executable disguised as a PNG design file.
	fields = shopFields(csrf)
	status, _ = postMultipart(t, ts, "/shop/legacy/request", fields,
		"file", "design.png", []byte{'M', 'Z', 0x90, 0, 3, 0, 0, 0}, csrfCookie)
	if status != http.StatusUnprocessableEntity || count() != 0 {
		t.Fatalf("disguised exe = %d, requests = %d", status, count())
	}
	// Rate limit: 3 attempts above already counted (honeypot is
	// dropped before the limiter; bad phone + exe counted), so the
	// budget of 3 allows one more attempt, then 429.
	fields = shopFields(csrf)
	fields["phone"] = "12345"
	_, _ = postMultipart(t, ts, "/shop/legacy/request", fields, "", "", nil, csrfCookie)
	status, _ = postMultipart(t, ts, "/shop/legacy/request", shopFields(csrf), "", "", nil, csrfCookie)
	if status != http.StatusTooManyRequests || count() != 0 {
		t.Fatalf("rate-limited submit = %d, requests = %d", status, count())
	}
}

// TestStorefrontRegistryTenantIsolation: the slug names the tenant —
// a request submitted to shop aa lands only in aa's database, and an
// unknown slug is the generic 404.
func TestStorefrontRegistryTenantIsolation(t *testing.T) {
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "مطبعة ألفا", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dir, "مطبعة بيتا", "bb", "default", "admin-b", "pass-b"); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	srv := handler.NewWithRegistry(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("GET /shop/{slug}", srv.ShopPage)
	mux.HandleFunc("POST /shop/{slug}/request", srv.ShopRequestCreate)
	mux.HandleFunc("GET /storefront-requests", srv.StorefrontInbox)
	mux.HandleFunc("GET /r/{token}", srv.StorefrontRequestPage)
	mux.HandleFunc("GET /p/{token}", srv.PortalPage)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	status, body, cookies := getWithCookies(t, ts, "/shop/aa")
	if status != http.StatusOK || !strings.Contains(body, "مطبعة ألفا") {
		t.Fatalf("GET /shop/aa = %d; body: %s", status, body)
	}
	status, _, _ = getWithCookies(t, ts, "/shop/nope")
	if status != http.StatusNotFound {
		t.Fatalf("GET /shop/nope = %d, want 404", status)
	}
	csrfCookie := cookieNamed(cookies, "pf_csrf")
	status, body = postMultipart(t, ts, "/shop/aa/request",
		shopFields(extractCSRFToken(t, body)), "", "", nil, csrfCookie)
	if status != http.StatusOK {
		t.Fatalf("POST /shop/aa/request = %d; body: %s", status, body)
	}
	// The scoped link resolves to tenant aa (token-hash scan), and
	// does not open any portal.
	m := scopedLinkRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("registry thanks page carries no scoped link; body: %s", body)
	}
	status, body, _ = getWithCookies(t, ts, "/r/"+m[1], csrfCookie)
	if status != http.StatusOK || !strings.Contains(body, "طلبك عند المطبعة") {
		t.Fatalf("registry scoped page = %d; body: %s", status, body)
	}
	status, _, _ = getWithCookies(t, ts, "/p/"+m[1], csrfCookie)
	if status != http.StatusNotFound {
		t.Fatalf("registry scoped token on /p/ = %d, want 404", status)
	}
	// Tenant aa's staff inbox advertises aa's own shop link.
	aaDB, err := reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := aaDB.Exec("UPDATE users SET must_change = 0 WHERE login = 'admin-a'"); err != nil {
		t.Fatal(err)
	}
	adminA := loginSessionSlug(t, ts, "aa", "admin-a", "pass-a")
	status, body, _ = getWithCookies(t, ts, "/storefront-requests", adminA)
	if status != http.StatusOK || !strings.Contains(body, `value="/shop/aa"`) ||
		strings.Contains(body, `value="/shop/bb"`) {
		t.Fatalf("tenant aa inbox shop link = %d; body: %s", status, body)
	}
	for slug, want := range map[string]int{"aa": 1, "bb": 0} {
		tenantDB, err := reg.DB(slug)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := tenantDB.QueryRow("SELECT COUNT(*) FROM storefront_requests").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Fatalf("tenant %s requests = %d, want %d", slug, n, want)
		}
	}
}

// TestStorefrontStaffPermissionAndBranchScope: the workshop role
// (no pricing) cannot open the inbox, and a branch-2 manager does
// not see a branch-1 request.
func TestStorefrontStaffPermissionAndBranchScope(t *testing.T) {
	sqldb := openTestDB(t)
	ts, _ := newStorefrontServer(t, sqldb)
	st := portalStore(sqldb)
	if _, _, _, err := st.CreateStorefrontRequest(context.Background(), store.StorefrontInput{
		Name: "عميل فرع واحد", Phone: "01012345678", BranchID: 1,
		WorkType: store.StorefrontWorkTypes[0], Description: "فلاير",
		Qty: 10, NeededBy: "2099-01-10",
	}); err != nil {
		t.Fatal(err)
	}
	seedRoleUser(t, sqldb, "0123456789abcdef01234541", "worker1", "workshop")
	worker := loginAs(t, ts, "worker1")
	status, _, _ := getWithCookies(t, ts, "/storefront-requests", worker)
	if status != http.StatusForbidden {
		t.Fatalf("workshop inbox = %d, want 403", status)
	}
	if _, err := sqldb.Exec(
		"INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')",
	); err != nil {
		t.Fatal(err)
	}
	seedRoleUser(t, sqldb, "0123456789abcdef01234542", "mgr2", "management")
	if _, err := sqldb.Exec("UPDATE users SET branch_id = 2 WHERE login = 'mgr2'"); err != nil {
		t.Fatal(err)
	}
	mgr2 := loginAs(t, ts, "mgr2")
	status, body, _ := getWithCookies(t, ts, "/storefront-requests", mgr2)
	if status != http.StatusOK || strings.Contains(body, "عميل فرع واحد") {
		t.Fatalf("branch-2 inbox leaked branch-1 request = %d; body: %s", status, body)
	}
}

// The staff inbox shows the public shop link copyable (readonly
// input + open link) with the tenant slug, and that link actually
// serves the storefront. Legacy single-DB mode has no slug, so the
// link uses the conventional "legacy" slug ShopPage accepts there.
func TestStorefrontInboxShowsCopyableShopLink(t *testing.T) {
	sqldb := openTestDB(t)
	ts, _ := newStorefrontServer(t, sqldb)
	admin := loginAs(t, ts, "admin")
	status, body, _ := getWithCookies(t, ts, "/storefront-requests", admin)
	if status != http.StatusOK {
		t.Fatalf("inbox = %d; body: %s", status, body)
	}
	for _, want := range []string{
		`value="/shop/legacy"`, "readonly", `href="/shop/legacy"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("inbox missing shop link %q; body: %s", want, body)
		}
	}
	// The advertised link works.
	status, body, _ = getWithCookies(t, ts, "/shop/legacy")
	if status != http.StatusOK || !strings.Contains(body, "اطلب شغل طباعة مخصص") {
		t.Fatalf("GET advertised shop link = %d; body: %s", status, body)
	}
}
