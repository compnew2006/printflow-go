// Tests for proof approval endpoints (Stage 10, Task F2):
// management/designer proofs page + upload (designer.view + CSRF +
// branch scope, existing upload allowlist/SVG rules), portal
// approve/reject via the F1 token (own only, generic 404 foreign,
// double-submit CSRF), portal proof download, and the work-ticket
// hard block. Registry mode (proof files live in the tenant uploads
// dir). TDD: written before the implementation.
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
	"strings"
	"testing"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/limits"
	"printflow-go/internal/store"
	"printflow-go/internal/tenant"
)

const (
	proofOrderID   = "proof0000000000000000001"
	proofPassword  = "proof-secret-123"
	proofCustomer  = "proofcust0000000000000a1"
	proofCustomer2 = "proofcust0000000000000a2"
)

type proofEnv struct {
	tenantDB *sql.DB
	ts       *httptest.Server
	sessions map[string]*http.Cookie
	csrf     map[string]string
	token    string // portal token, customer 1, branch 1
	token2   string // portal token, customer 2, branch 1
}

func newProofEnv(t *testing.T) *proofEnv {
	t.Helper()
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "owner-a", proofPassword); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	tenantDB, err := reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenantDB.Exec("UPDATE users SET must_change = 0"); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword(proofPassword)
	if err != nil {
		t.Fatal(err)
	}
	seed := []string{
		`INSERT INTO branches (public_id, name) VALUES ('000000000000000000000002', 'الفرع الثاني')`,
		`INSERT INTO users (public_id, login, password_hash, name, role, must_change, branch_id)
		 VALUES ('pu000000000000000000001', 'des1', '` + hash + `', 'des1', 'designer', 0, 1)`,
		`INSERT INTO users (public_id, login, password_hash, name, role, must_change, branch_id)
		 VALUES ('pu000000000000000000002', 'des2', '` + hash + `', 'des2', 'designer', 0, 2)`,
		`INSERT INTO users (public_id, login, password_hash, name, role, must_change, branch_id)
		 VALUES ('pu000000000000000000003', 'mgr1', '` + hash + `', 'mgr1', 'management', 0, 1)`,
		`INSERT INTO users (public_id, login, password_hash, name, role, must_change, branch_id)
		 VALUES ('pu000000000000000000004', 'ws1', '` + hash + `', 'ws1', 'workshop', 0, 1)`,
		`INSERT INTO users (public_id, login, password_hash, name, role, must_change, branch_id)
		 VALUES ('pu000000000000000000005', 'emp1', '` + hash + `', 'emp1', 'employee', 0, 1)`,
		`INSERT INTO customers (public_id, name) VALUES ('` + proofCustomer + `', 'عميل البروفة')`,
		`INSERT INTO customers (public_id, name) VALUES ('` + proofCustomer2 + `', 'عميل تاني')`,
		`INSERT INTO invoices (public_id, number, status, created_by, branch_id, customer_id)
		 VALUES ('pinv0000000000000000001', '21', 'finalised', 1, 1, 1)`,
		`INSERT INTO orders (public_id, invoice_id, stage_id, branch_id, due_date)
		 SELECT '` + proofOrderID + `', 1, id, 1, '2026-12-20' FROM stages WHERE name = 'تصميم'`,
	}
	for _, stmt := range seed {
		if _, err := tenantDB.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}

	srv := handler.NewWithRegistry(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders", srv.TrackingList)
	mux.HandleFunc("GET /work-orders/{publicID}/proofs", srv.ProofsPage)
	mux.HandleFunc("POST /work-orders/{publicID}/proofs", srv.ProofUpload)
	mux.HandleFunc("GET /proofs/{publicID}", srv.ProofDownload)
	mux.HandleFunc("GET /work-orders/{publicID}/ticket", srv.WorkTicketPage)
	mux.HandleFunc("GET /p/{token}", srv.PortalPage)
	mux.HandleFunc("GET /p/{token}/proofs/{publicID}", srv.PortalProofDownload)
	mux.HandleFunc("POST /p/{token}/proofs/{publicID}/decide", srv.PortalProofDecide)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	env := &proofEnv{tenantDB: tenantDB, ts: ts, sessions: map[string]*http.Cookie{}, csrf: map[string]string{}}
	for _, login := range []string{"des1", "des2", "mgr1", "ws1", "emp1"} {
		env.sessions[login] = loginSessionSlug(t, ts, "aa", login, proofPassword)
		// Per-session CSRF token straight from the sessions row (the
		// tracking page renders no stage form for a branch with no
		// visible orders, e.g. des2).
		var csrf string
		if err := tenantDB.QueryRow(
			`SELECT s.csrf_token FROM sessions s JOIN users u ON u.id = s.user_id
			  WHERE u.login = ? ORDER BY s.id DESC LIMIT 1`, login,
		).Scan(&csrf); err != nil {
			t.Fatal(err)
		}
		env.csrf[login] = csrf
	}
	st := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxCustomers: 500})
	raw, _, err := st.IssuePortalToken(context.Background(), 1, 1, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	env.token = raw
	raw2, _, err := st.IssuePortalToken(context.Background(), 2, 1, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	env.token2 = raw2
	return env
}

func (e *proofEnv) uploadProof(t *testing.T, login, filename string, data []byte, fields map[string]string) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if csrf, ok := fields["csrf_token"]; ok {
		_ = mw.WriteField("csrf_token", csrf)
	} else if login != "" {
		_ = mw.WriteField("csrf_token", e.csrf[login])
	}
	for k, v := range fields {
		if k != "csrf_token" {
			_ = mw.WriteField(k, v)
		}
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+"/work-orders/"+proofOrderID+"/proofs", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if login != "" {
		req.AddCookie(e.sessions[login])
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func (e *proofEnv) proofCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.tenantDB.QueryRow("SELECT COUNT(*) FROM proofs").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *proofEnv) latestProofPublicID(t *testing.T) string {
	t.Helper()
	var id string
	if err := e.tenantDB.QueryRow(
		"SELECT public_id FROM proofs ORDER BY version DESC LIMIT 1",
	).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// portalDecide GETs the portal page (collecting the double-submit
// CSRF cookie + token) then POSTs the decision like a browser.
func (e *proofEnv) portalDecide(t *testing.T, token, proofID, decision, note string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/p/"+token, nil)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET portal = %d; body: %s", resp.StatusCode, body)
	}
	var cookies []*http.Cookie
	csrf := ""
	for _, c := range resp.Cookies() {
		if c.Name == auth.CSRFCookieName {
			cookies = append(cookies, c)
			csrf = c.Value // double-submit: cookie value == form token
		}
	}
	if len(cookies) == 0 {
		t.Fatal("portal page set no CSRF cookie")
	}
	if strings.Contains(string(body), `name="csrf_token"`) {
		csrf = extractCSRFToken(t, string(body))
	}
	form := url.Values{"csrf_token": {csrf}, "decision": {decision}, "note": {note}}
	r2 := postForm(t, e.ts.URL+"/p/"+token+"/proofs/"+proofID+"/decide", form, cookies)
	defer r2.Body.Close()
	b2, _ := io.ReadAll(r2.Body)
	return r2.StatusCode, string(b2)
}

func TestProofUploadPermissionBranchAndSVG(t *testing.T) {
	env := newProofEnv(t)

	// Employee and workshop hold no designer.view: 403, nothing stored.
	for _, login := range []string{"emp1", "ws1"} {
		if status, body := env.uploadProof(t, login, "p.svg", cleanSVG, nil); status != http.StatusForbidden {
			t.Fatalf("%s upload = %d, want 403; body: %s", login, status, body)
		}
		if status, _, _ := getCustomers(t, env.ts, "/work-orders/"+proofOrderID+"/proofs", env.sessions[login]); status != http.StatusForbidden {
			t.Fatalf("%s proofs page = %d, want 403", login, status)
		}
	}
	// Designer of another branch: order is invisible (404).
	if status, _ := env.uploadProof(t, "des2", "p.svg", cleanSVG, nil); status != http.StatusNotFound {
		t.Fatalf("des2 upload = %d, want 404", status)
	}
	if status, _, _ := getCustomers(t, env.ts, "/work-orders/"+proofOrderID+"/proofs", env.sessions["des2"]); status != http.StatusNotFound {
		t.Fatalf("des2 proofs page = %d, want 404", status)
	}
	// No CSRF: router-wide RequireCSRF refuses before the handler.
	if status, _ := env.uploadProof(t, "des1", "p.svg", cleanSVG, map[string]string{"csrf_token": ""}); status != http.StatusForbidden {
		t.Fatalf("no-csrf upload = %d, want 403", status)
	}
	// Script SVG and disallowed type: existing upload rules, 422.
	if status, body := env.uploadProof(t, "des1", "p.svg", scriptSVG, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("script svg = %d, want 422; body: %s", status, body)
	}
	if status, _ := env.uploadProof(t, "des1", "p.php", []byte("<?php echo 1;"), nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("php upload = %d, want 422", status)
	}
	if n := env.proofCount(t); n != 0 {
		t.Fatalf("proofs = %d after refusals, want 0", n)
	}
	// Designer uploads v1 with turnaround; management can view.
	status, body := env.uploadProof(t, "des1", "proof.svg", cleanSVG, map[string]string{"turnaround_days": "2"})
	if status != http.StatusSeeOther {
		t.Fatalf("des1 upload = %d, want 303; body: %s", status, body)
	}
	if n := env.proofCount(t); n != 1 {
		t.Fatalf("proofs = %d, want 1", n)
	}
	status, body, _ = getCustomers(t, env.ts, "/work-orders/"+proofOrderID+"/proofs", env.sessions["mgr1"])
	if status != http.StatusOK || !strings.Contains(body, "إصدار 1") {
		t.Fatalf("mgr proofs page = %d; body: %s", status, body)
	}
	// Management download is an attachment; workshop gets generic 404.
	proofID := env.latestProofPublicID(t)
	req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/proofs/"+proofID, nil)
	req.AddCookie(env.sessions["mgr1"])
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("mgr download = %d disp=%q", resp.StatusCode, resp.Header.Get("Content-Disposition"))
	}
	if status, _, _ := getCustomers(t, env.ts, "/proofs/"+proofID, env.sessions["ws1"]); status != http.StatusNotFound {
		t.Fatalf("ws download = %d, want generic 404", status)
	}
	if status, _, _ := getCustomers(t, env.ts, "/proofs/"+proofID, env.sessions["des2"]); status != http.StatusNotFound {
		t.Fatalf("des2 download = %d, want generic 404", status)
	}
}

func TestPortalProofDecideAndTicketBlock(t *testing.T) {
	env := newProofEnv(t)
	if status, body := env.uploadProof(t, "des1", "proof.svg", cleanSVG, map[string]string{"turnaround_days": "2"}); status != http.StatusSeeOther {
		t.Fatalf("upload v1 = %d; body: %s", status, body)
	}
	v1 := env.latestProofPublicID(t)

	// Ticket hard-blocked before approval (workshop may ask).
	status, body, _ := getCustomers(t, env.ts, "/work-orders/"+proofOrderID+"/ticket", env.sessions["ws1"])
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "محظورة") {
		t.Fatalf("ticket before approval = %d; body: %s", status, body)
	}
	// Blocked ticket is a styled page inside the app shell, not a bare
	// text line on a black/blank screen: stylesheet, Arabic RTL, and
	// a way forward (proofs page) and back (tracking).
	for _, want := range []string{
		`lang="ar" dir="rtl"`, `href="/static/style.css"`,
		`href="/work-orders/` + proofOrderID + `/proofs"`,
		`href="/work-orders"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("blocked ticket body missing %q; body: %s", want, body)
		}
	}
	if strings.Contains(body, "JOB-") {
		t.Errorf("blocked ticket leaked ticket content; body: %s", body)
	}

	// Portal page lists the proof with a decide form.
	status, body, _ = getCustomers(t, env.ts, "/p/"+env.token, nil)
	if status != http.StatusOK || !strings.Contains(body, "إصدار 1") || !strings.Contains(body, "/decide") {
		t.Fatalf("portal page = %d; body: %s", status, body)
	}
	// Foreign customer deciding: generic 404, identical to unknown.
	foreignStatus, foreignBody := env.portalDecide(t, env.token2, v1, "approve", "")
	unknownStatus, unknownBody := env.portalDecide(t, env.token, "000000000000000000000000", "approve", "")
	if foreignStatus != http.StatusNotFound || unknownStatus != http.StatusNotFound || foreignBody != unknownBody {
		t.Fatalf("foreign=%d unknown=%d identical=%v", foreignStatus, unknownStatus, foreignBody == unknownBody)
	}
	// Foreign download: generic 404; own download: attachment.
	if status, _, _ := getCustomers(t, env.ts, "/p/"+env.token2+"/proofs/"+v1, nil); status != http.StatusNotFound {
		t.Fatalf("foreign portal download = %d, want 404", status)
	}
	req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/p/"+env.token+"/proofs/"+v1, nil)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("own portal download = %d disp=%q", resp.StatusCode, resp.Header.Get("Content-Disposition"))
	}
	// Decide without CSRF cookie/token: 403 from RequireCSRF.
	r := postForm(t, env.ts.URL+"/p/"+env.token+"/proofs/"+v1+"/decide",
		url.Values{"decision": {"approve"}}, nil)
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("decide without csrf = %d, want 403", r.StatusCode)
	}
	// Reject without a note: 422, still pending, stage unchanged.
	if status, _ := env.portalDecide(t, env.token, v1, "reject", ""); status != http.StatusUnprocessableEntity {
		t.Fatalf("reject without note = %d, want 422", status)
	}
	// Reject with a note: 303, stage stays تصميم.
	if status, body := env.portalDecide(t, env.token, v1, "reject", "غيّر اللون"); status != http.StatusSeeOther {
		t.Fatalf("reject = %d; body: %s", status, body)
	}
	var stage, due string
	if err := env.tenantDB.QueryRow(
		`SELECT st.name, o.due_date FROM orders o JOIN stages st ON st.id = o.stage_id
		  WHERE o.public_id = ?`, proofOrderID,
	).Scan(&stage, &due); err != nil {
		t.Fatal(err)
	}
	if stage != "تصميم" || due != "2026-12-20" {
		t.Fatalf("after reject stage/due = %q/%q, want تصميم/2026-12-20", stage, due)
	}

	// v2 approved: stage طباعة, due = today + 2 turnaround days,
	// ticket now renders with version 2.
	if status, body := env.uploadProof(t, "mgr1", "proof2.svg", cleanSVG, nil); status != http.StatusSeeOther {
		t.Fatalf("upload v2 = %d; body: %s", status, body)
	}
	v2 := env.latestProofPublicID(t)
	if status, body := env.portalDecide(t, env.token, v2, "approve", ""); status != http.StatusSeeOther {
		t.Fatalf("approve v2 = %d; body: %s", status, body)
	}
	if err := env.tenantDB.QueryRow(
		`SELECT st.name, o.due_date FROM orders o JOIN stages st ON st.id = o.stage_id
		  WHERE o.public_id = ?`, proofOrderID,
	).Scan(&stage, &due); err != nil {
		t.Fatal(err)
	}
	wantDue := time.Now().AddDate(0, 0, 2).Format("2006-01-02")
	if stage != "طباعة" || due != wantDue {
		t.Fatalf("after approve stage/due = %q/%q, want طباعة/%s", stage, due, wantDue)
	}
	status, body, _ = getCustomers(t, env.ts, "/work-orders/"+proofOrderID+"/ticket", env.sessions["ws1"])
	if status != http.StatusOK || !strings.Contains(body, "إصدار 2") {
		t.Fatalf("ticket after approval = %d; body: %s", status, body)
	}
	// Approved ticket renders inside the app shell too: stylesheet
	// plus back/proofs navigation (it is not a dead-end page).
	for _, want := range []string{
		`href="/static/style.css"`, `href="/work-orders"`,
		`href="/work-orders/` + proofOrderID + `/proofs"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("approved ticket body missing %q; body: %s", want, body)
		}
	}
	// Re-deciding the approved proof: 409.
	if status, _ := env.portalDecide(t, env.token, v2, "approve", ""); status != http.StatusConflict {
		t.Fatalf("re-decide = %d, want 409", status)
	}
	var n int
	if err := env.tenantDB.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action LIKE 'proof.%'",
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 4 { // submit, reject, submit, approve
		t.Fatalf("proof activity rows = %d, want 4", n)
	}
}

// rgbProofPDF is a hand-made uncompressed PDF: A4 MediaBox, no
// TrimBox/BleedBox, an unembedded font and DeviceRGB colour + image.
// Every readiness warning v1 knows should fire — and none may block.
var rgbProofPDF = []byte("%PDF-1.4\n" +
	"1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n" +
	"2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n" +
	"3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595.28 841.89] " +
	"/Resources << /ColorSpace << /CS1 /DeviceRGB >> >> >>\nendobj\n" +
	"4 0 obj\n<< /Type /Font /Subtype /TrueType /BaseFont /ArialMT >>\nendobj\n" +
	"5 0 obj\n<< /Type /XObject /Subtype /Image /Width 2480 /Height 3508 " +
	"/ColorSpace /DeviceRGB /BitsPerComponent 8 /Length 4 >>\nstream\nxxxx\nendstream\nendobj\n" +
	"trailer << /Root 1 0 R >>\n%%EOF\n")

// TestProofPDFReadinessWarningOnly: the «جاهزية طباعة» summary is
// computed at upload, shown on the staff proofs page and on the
// customer portal BEFORE the approve button, and never blocks
// upload or approval — not even for a corrupt PDF. Branch and
// foreign-customer isolation cover the summary like the proof.
func TestProofPDFReadinessWarningOnly(t *testing.T) {
	env := newProofEnv(t)

	if status, body := env.uploadProof(t, "des1", "art.pdf", rgbProofPDF, nil); status != http.StatusSeeOther {
		t.Fatalf("rgb pdf upload = %d, want 303; body: %s", status, body)
	}
	var readiness string
	if err := env.tenantDB.QueryRow("SELECT readiness FROM proofs").Scan(&readiness); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"جاهزية الطباعة", "تحذير فقط — الاعتماد متاح", "210×297", "TrimBox", "RGB", "يبدو إن الخطوط مش مضمّنة"} {
		if !strings.Contains(readiness, want) {
			t.Fatalf("stored readiness missing %q:\n%s", want, readiness)
		}
	}

	// Staff page shows it; another branch's designer sees nothing.
	status, body, _ := getCustomers(t, env.ts, "/work-orders/"+proofOrderID+"/proofs", env.sessions["mgr1"])
	if status != http.StatusOK || !strings.Contains(body, "جاهزية الطباعة") || !strings.Contains(body, "TrimBox") {
		t.Fatalf("staff proofs page = %d; body: %s", status, body)
	}
	if status, body, _ := getCustomers(t, env.ts, "/work-orders/"+proofOrderID+"/proofs", env.sessions["des2"]); status != http.StatusNotFound || strings.Contains(body, "جاهزية") {
		t.Fatalf("other-branch proofs page = %d, want 404 without readiness", status)
	}

	// Portal: warning renders before the approve button; the foreign
	// customer's portal never sees it.
	status, body, _ = getCustomers(t, env.ts, "/p/"+env.token, nil)
	if status != http.StatusOK {
		t.Fatalf("portal = %d; body: %s", status, body)
	}
	warnAt := strings.Index(body, "تحذير فقط — الاعتماد متاح")
	approveAt := strings.Index(body, "اعتمد البروفة")
	if warnAt < 0 || approveAt < 0 || warnAt > approveAt {
		t.Fatalf("portal warning/approve order: warn=%d approve=%d; body: %s", warnAt, approveAt, body)
	}
	if _, body, _ := getCustomers(t, env.ts, "/p/"+env.token2, nil); strings.Contains(body, "تحذير فقط") || strings.Contains(body, "TrimBox") {
		t.Fatalf("foreign portal leaked readiness; body: %s", body)
	}

	// Approval succeeds despite every warning firing.
	v1 := env.latestProofPublicID(t)
	if status, body := env.portalDecide(t, env.token, v1, "approve", ""); status != http.StatusSeeOther {
		t.Fatalf("approve warned proof = %d, want 303; body: %s", status, body)
	}

	// Corrupt PDF (valid %PDF magic, garbage body, no %%EOF): upload
	// still succeeds, readiness says «تعذّر فحص», approval still works.
	corrupt := []byte("%PDF-1.4\n\x00\x01\x02 not really a pdf body")
	if status, body := env.uploadProof(t, "des1", "broken.pdf", corrupt, nil); status != http.StatusSeeOther {
		t.Fatalf("corrupt pdf upload = %d, want 303; body: %s", status, body)
	}
	if err := env.tenantDB.QueryRow(
		"SELECT readiness FROM proofs ORDER BY version DESC LIMIT 1",
	).Scan(&readiness); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readiness, "تعذّر فحص جاهزية الطباعة") {
		t.Fatalf("corrupt readiness = %q, want تعذّر فحص", readiness)
	}
	v2 := env.latestProofPublicID(t)
	if status, body := env.portalDecide(t, env.token, v2, "approve", ""); status != http.StatusSeeOther {
		t.Fatalf("approve corrupt proof = %d, want 303; body: %s", status, body)
	}

	// Non-PDF proof: no readiness block stored or shown.
	if status, body := env.uploadProof(t, "des1", "proof.svg", cleanSVG, nil); status != http.StatusSeeOther {
		t.Fatalf("svg upload = %d; body: %s", status, body)
	}
	if err := env.tenantDB.QueryRow(
		"SELECT readiness FROM proofs ORDER BY version DESC LIMIT 1",
	).Scan(&readiness); err != nil {
		t.Fatal(err)
	}
	if readiness != "" {
		t.Fatalf("svg readiness = %q, want empty", readiness)
	}
}

// TestProofAIReadiness: .ai proofs are PDF-based, so the same
// warning-only readiness summary is computed and stored for them.
func TestProofAIReadiness(t *testing.T) {
	env := newProofEnv(t)
	if status, body := env.uploadProof(t, "des1", "art.ai", rgbProofPDF, nil); status != http.StatusSeeOther {
		t.Fatalf("ai upload = %d, want 303; body: %s", status, body)
	}
	var ext, readiness string
	if err := env.tenantDB.QueryRow("SELECT ext, readiness FROM proofs").Scan(&ext, &readiness); err != nil {
		t.Fatal(err)
	}
	if ext != ".ai" {
		t.Fatalf("ext = %q, want .ai", ext)
	}
	for _, want := range []string{"جاهزية الطباعة", "تحذير فقط — الاعتماد متاح", "210×297"} {
		if !strings.Contains(readiness, want) {
			t.Fatalf("ai readiness missing %q:\n%s", want, readiness)
		}
	}
}
