package handler_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

var scopedLinkRe = regexp.MustCompile(`/r/([0-9a-f]{64})`)

// TestStorefrontAttackerWithVictimPhoneHTTP is the P0 regression over
// HTTP: a public submit naming only the victim's phone yields a
// request-scoped /r/ link — never a /p/ portal link — the scoped page
// shows only that request (no victim quotes/invoices/history), the
// scoped token does not open the portal, and the victim's real portal
// link keeps working untouched.
func TestStorefrontAttackerWithVictimPhoneHTTP(t *testing.T) {
	sqldb := openTestDB(t)
	ts, _ := newStorefrontServer(t, sqldb)
	st := portalStore(sqldb)
	ctx := context.Background()

	victim, err := st.AddCustomer(ctx, store.Customer{Name: "الضحية", Phone: "01012345678"})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := st.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddLine(ctx, inv.ID, store.LineInput{Label: "شغل الضحية القديم", Qty: 1, UnitPrice: money.Piaster(50000)}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetInvoiceCustomer(ctx, inv.ID, victim.ID, 1); err != nil {
		t.Fatal(err)
	}
	finalised, err := st.Finalise(ctx, inv.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	realRaw, _, err := st.IssuePortalToken(ctx, victim.ID, 0, 1, 1)
	if err != nil {
		t.Fatal(err)
	}

	_, body, cookies := getWithCookies(t, ts, "/shop/legacy")
	csrfCookie := cookieNamed(cookies, "pf_csrf")
	fields := shopFields(extractCSRFToken(t, body))
	fields["name"] = "مهاجم"
	fields["description"] = "طلب المهاجم"
	status, body := postMultipart(t, ts, "/shop/legacy/request", fields, "", "", nil, csrfCookie)
	if status != http.StatusOK {
		t.Fatalf("attacker submit = %d; body: %s", status, body)
	}
	if strings.Contains(body, "/p/") {
		t.Fatalf("thanks page issued a portal link: %s", body)
	}
	m := scopedLinkRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("thanks page carries no scoped /r/ link; body: %s", body)
	}
	scopedPath := "/r/" + m[1]

	// Scoped page: own request only, no victim history.
	status, body, _ = getWithCookies(t, ts, scopedPath, csrfCookie)
	if status != http.StatusOK || !strings.Contains(body, "طلب المهاجم") {
		t.Fatalf("scoped page = %d; body: %s", status, body)
	}
	for _, leak := range []string{"شغل الضحية القديم", "عروض الأسعار", "الفواتير", "شغلك قيد الإنتاج", "570.00"} {
		if strings.Contains(body, leak) {
			t.Fatalf("scoped page leaks victim history %q; body: %s", leak, body)
		}
	}
	_ = finalised

	// The scoped token is not a portal token.
	status, _, _ = getWithCookies(t, ts, "/p/"+m[1], csrfCookie)
	if status != http.StatusNotFound {
		t.Fatalf("scoped token on /p/ = %d, want 404", status)
	}
	// The victim's real portal link still works and shows history.
	status, body, _ = getWithCookies(t, ts, "/p/"+realRaw, csrfCookie)
	if status != http.StatusOK || !strings.Contains(body, "570.00") {
		t.Fatalf("victim portal after attacker submit = %d; body: %s", status, body)
	}

	// Staff prices; scoped approve + proof decide work on /r/ only.
	admin := loginAs(t, ts, "admin")
	_, inbox, _ := getWithCookies(t, ts, "/storefront-requests", admin)
	reqID := regexp.MustCompile(`/storefront-requests/([0-9a-f]{24})/price`).FindStringSubmatch(inbox)
	if reqID == nil {
		t.Fatalf("inbox has no price form; body: %s", inbox)
	}
	status, body = postMultipart(t, ts, "/storefront-requests/"+reqID[1]+"/price",
		map[string]string{"csrf_token": extractCSRFToken(t, inbox), "total": "1000",
			"valid_until": "2099-01-01", "branch_id": "1"}, "", "", nil, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("price = %d; body: %s", status, body)
	}
	status, body, _ = getWithCookies(t, ts, scopedPath, csrfCookie)
	if status != http.StatusOK || !strings.Contains(body, "1140.00") || !strings.Contains(body, "اعتمد السعر") {
		t.Fatalf("scoped page after pricing = %d; body: %s", status, body)
	}
	resp := postForm(t, ts.URL+scopedPath+"/approve-price",
		url.Values{"csrf_token": {extractCSRFToken(t, body)}}, []*http.Cookie{csrfCookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("scoped approve price = %d", resp.StatusCode)
	}

	// A proof on the victim's history order cannot be decided or
	// downloaded through the scoped link.
	var victimOrderID int64
	if err := sqldb.QueryRow("SELECT id FROM orders WHERE invoice_id = ?", inv.ID).Scan(&victimOrderID); err != nil {
		t.Fatal(err)
	}
	foreignProof, err := st.SubmitProof(ctx, store.ProofInput{
		OrderID: victimOrderID, FilePath: "f.png", OriginalName: "f.png",
		Ext: ".png", SizeBytes: 10, BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// No form is rendered at this point (price approved, no own
	// proof yet), so carry the double-submit cookie value directly.
	resp = postForm(t, ts.URL+scopedPath+"/proofs/"+foreignProof.PublicID+"/decide",
		url.Values{"csrf_token": {csrfCookie.Value}, "decision": {"approve"}},
		[]*http.Cookie{csrfCookie})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("scoped decide foreign proof = %d, want 404", resp.StatusCode)
	}
	status, _, _ = getWithCookies(t, ts, scopedPath+"/proofs/"+foreignProof.PublicID, csrfCookie)
	if status != http.StatusNotFound {
		t.Fatalf("scoped download foreign proof = %d, want 404", status)
	}
}

// TestStorefrontRateCapsHTTP: tenant-global and per-phone caps answer
// 429, and varying the slug in legacy mode does not bypass the per-IP
// cap (the legacy tenant key is constant).
func TestStorefrontRateCapsHTTP(t *testing.T) {
	// Per-phone cap.
	sqldb := openTestDB(t)
	ts, srv := newStorefrontServer(t, sqldb)
	srv.StorefrontRateLimit = 100
	srv.StorefrontTenantRateLimit = 100
	srv.StorefrontPhoneRateLimit = 1
	_, body, cookies := getWithCookies(t, ts, "/shop/legacy")
	csrfCookie := cookieNamed(cookies, "pf_csrf")
	csrf := extractCSRFToken(t, body)
	status, _ := postMultipart(t, ts, "/shop/legacy/request", shopFields(csrf), "", "", nil, csrfCookie)
	if status != http.StatusOK {
		t.Fatalf("first submit = %d", status)
	}
	status, _ = postMultipart(t, ts, "/shop/legacy/request", shopFields(csrf), "", "", nil, csrfCookie)
	if status != http.StatusTooManyRequests {
		t.Fatalf("second submit same phone = %d, want 429", status)
	}

	// Tenant-global cap (fresh server, distinct phones).
	sqldb2 := openTestDB(t)
	ts2, srv2 := newStorefrontServer(t, sqldb2)
	srv2.StorefrontRateLimit = 100
	srv2.StorefrontTenantRateLimit = 2
	srv2.StorefrontPhoneRateLimit = 100
	_, body, cookies = getWithCookies(t, ts2, "/shop/legacy")
	csrfCookie = cookieNamed(cookies, "pf_csrf")
	csrf = extractCSRFToken(t, body)
	for i := 0; i < 2; i++ {
		fields := shopFields(csrf)
		fields["phone"] = fmt.Sprintf("010%08d", i+1)
		status, _ = postMultipart(t, ts2, "/shop/legacy/request", fields, "", "", nil, csrfCookie)
		if status != http.StatusOK {
			t.Fatalf("tenant-cap submit %d = %d", i, status)
		}
	}
	fields := shopFields(csrf)
	fields["phone"] = "01099999999"
	status, _ = postMultipart(t, ts2, "/shop/legacy/request", fields, "", "", nil, csrfCookie)
	if status != http.StatusTooManyRequests {
		t.Fatalf("tenant-cap third submit = %d, want 429", status)
	}

	// Legacy slug variation does not bypass the per-IP cap.
	sqldb3 := openTestDB(t)
	ts3, srv3 := newStorefrontServer(t, sqldb3)
	srv3.StorefrontRateLimit = 2
	srv3.StorefrontTenantRateLimit = 100
	srv3.StorefrontPhoneRateLimit = 100
	_, body, cookies = getWithCookies(t, ts3, "/shop/aaa")
	csrfCookie = cookieNamed(cookies, "pf_csrf")
	csrf = extractCSRFToken(t, body)
	for i, slug := range []string{"aaa", "bbb"} {
		fields := shopFields(csrf)
		fields["phone"] = fmt.Sprintf("011%08d", i+1)
		status, _ = postMultipart(t, ts3, "/shop/"+slug+"/request", fields, "", "", nil, csrfCookie)
		if status != http.StatusOK {
			t.Fatalf("legacy slug %s submit = %d", slug, status)
		}
	}
	fields = shopFields(csrf)
	fields["phone"] = "01199999999"
	status, _ = postMultipart(t, ts3, "/shop/ccc/request", fields, "", "", nil, csrfCookie)
	if status != http.StatusTooManyRequests {
		t.Fatalf("legacy slug-bypass submit = %d, want 429", status)
	}
}

// TestStorefrontBodyCapHTTP: a multipart body over ~11 MB on /shop/*
// is refused before parsing/storage (403 from the CSRF middleware's
// pre-parse cap), storing nothing.
func TestStorefrontBodyCapHTTP(t *testing.T) {
	sqldb := openTestDB(t)
	ts, _ := newStorefrontServer(t, sqldb)
	_, body, cookies := getWithCookies(t, ts, "/shop/legacy")
	csrfCookie := cookieNamed(cookies, "pf_csrf")
	big := make([]byte, 12<<20)
	copy(big, tinyPNG)
	status, _ := postMultipart(t, ts, "/shop/legacy/request",
		shopFields(extractCSRFToken(t, body)), "file", "design.png", big, csrfCookie)
	if status != http.StatusForbidden {
		t.Fatalf("oversized shop submit = %d, want 403", status)
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM storefront_requests").Scan(&n); err != nil || n != 0 {
		t.Fatalf("requests = %d err = %v, want 0", n, err)
	}
}

// TestStorefrontInboxPaginationHTTP: the staff inbox pages at 50.
func TestStorefrontInboxPaginationHTTP(t *testing.T) {
	sqldb := openTestDB(t)
	ts, _ := newStorefrontServer(t, sqldb)
	// Seed directly: 55 public submits would (correctly) hit the
	// pending-customer cap before reaching a full inbox page.
	for i := 0; i < 55; i++ {
		res, err := sqldb.Exec(
			"INSERT INTO customers (public_id, name, phone) VALUES (?, ?, ?)",
			fmt.Sprintf("%024x", 700000+i), fmt.Sprintf("عميل %d", i), fmt.Sprintf("010%08d", i+1))
		if err != nil {
			t.Fatal(err)
		}
		custID, _ := res.LastInsertId()
		if _, err := sqldb.Exec(
			`INSERT INTO storefront_requests
			   (public_id, customer_id, branch_id, work_type, description, qty, needed_by, status)
			 VALUES (?, ?, 1, ?, 'شغل', 1, '2099-01-10', 'new')`,
			fmt.Sprintf("%024x", 800000+i), custID, store.StorefrontWorkTypes[0]); err != nil {
			t.Fatal(err)
		}
	}
	admin := loginAs(t, ts, "admin")
	status, body, _ := getWithCookies(t, ts, "/storefront-requests", admin)
	if status != http.StatusOK {
		t.Fatalf("inbox = %d", status)
	}
	if got := strings.Count(body, "/price\""); got != 50 {
		t.Fatalf("inbox page 1 price forms = %d, want 50", got)
	}
	if !strings.Contains(body, "page=2") {
		t.Fatalf("inbox page 1 has no next-page link; body tail: %s", body[len(body)/2:])
	}
	status, body, _ = getWithCookies(t, ts, "/storefront-requests?page=2", admin)
	if status != http.StatusOK || strings.Count(body, "/price\"") != 5 {
		t.Fatalf("inbox page 2 = %d forms = %d, want 200/5", status, strings.Count(body, "/price\""))
	}
	_ = io.Discard
}

// TestStorefrontScopedProofReadinessHTTP (P2): the request-scoped
// /r/ page shows the proof's warning-only print-readiness summary,
// exactly like the portal proof list — the customer approving the
// proof there must see the same «جاهزية الطباعة» warning.
func TestStorefrontScopedProofReadinessHTTP(t *testing.T) {
	sqldb := openTestDB(t)
	ts, _ := newStorefrontServer(t, sqldb)
	st := portalStore(sqldb)
	ctx := context.Background()

	req, _, raw, err := st.CreateStorefrontRequest(ctx, store.StorefrontInput{
		Name: "سارة العميلة", Phone: "01012345678", BranchID: 1,
		WorkType: store.StorefrontWorkTypes[0], Description: "فلاير",
		Qty: 100, NeededBy: "2099-01-10",
	})
	if err != nil {
		t.Fatal(err)
	}
	priced, err := st.PriceStorefrontRequest(ctx, req.PublicID,
		store.BranchScope{BranchID: 1}, 1, 1, money.Piaster(100000), "2099-01-01")
	if err != nil {
		t.Fatal(err)
	}
	const readiness = "جاهزية طباعة: تحذير تجريبي — ألوان RGB"
	if _, err := st.SubmitProof(ctx, store.ProofInput{
		OrderID: priced.OrderID, FilePath: "p.pdf", OriginalName: "p.pdf",
		Ext: ".pdf", SizeBytes: 10, Readiness: readiness, BranchID: 1, CreatedBy: 1,
	}); err != nil {
		t.Fatal(err)
	}

	status, body, _ := getWithCookies(t, ts, "/r/"+raw)
	if status != http.StatusOK {
		t.Fatalf("scoped page = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "جاهزية الطباعة") || !strings.Contains(body, readiness) {
		t.Fatalf("scoped page hides proof readiness warning; body: %s", body)
	}
}
