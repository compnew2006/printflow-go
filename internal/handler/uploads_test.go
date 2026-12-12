// Tests for die-cut + product-photo upload endpoints (Stage 8,
// Task 35): POST /work-orders/{publicID}/die-cut, POST
// /catalog/papers/{publicID}/photo, GET /uploads/{publicID} (attachment
// serving by upload public_id only), POST /uploads/{publicID}/delete,
// plus the two minimal pages (die-cut files page, catalog papers page).
//
// Registry mode throughout: uploads live in
// data/tenants/<slug>/uploads/ beside the tenant DB and the tenant
// limits resolve through limits.For, so legacy single-DB mode cannot
// prove the wiring. TDD: written before the implementation (RED first).
package handler_test

import (
	"bytes"
	"database/sql"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/tenant"
)

const (
	uploadOrderBranch1 = "dddddddddddddddddddddddd"
	uploadOrderBranch2 = "eeeeeeeeeeeeeeeeeeeeeeee"
	uploadPaperID      = "paper0000000000000000001"
	uploadPassword     = "upload-secret-123"
)

var cleanSVG = []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="50"><rect x="0" y="0" width="100" height="50" fill="none" stroke="black"/></svg>`)
var scriptSVG = []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>alert(2)</script></svg>`)
var externalRefSVG = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="https://evil.example/track.png"/></svg>`)
var tinyPNG = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 0}

// uploadEnv is a registry-mode server with tenant "aa" (owner +
// employee branch 1 + employee branch 2 + workshop + management) and
// tenant "bb" (owner only, for the cross-tenant download check).
type uploadEnv struct {
	sysdb     *sql.DB
	dir       string
	tenantDB  *sql.DB
	uploadsAA string
	ts        *httptest.Server
	sessions  map[string]*http.Cookie
	csrf      map[string]string
}

func newUploadEnv(t *testing.T) *uploadEnv {
	t.Helper()
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "owner-a", uploadPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dir, "Tenant B", "bb", "default", "owner-b", uploadPassword); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	tenantDB, err := reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	tenantDBb, err := reg.DB("bb")
	if err != nil {
		t.Fatal(err)
	}
	// Provision forces a password change; the upload tests are about
	// uploads, so clear it for both owners.
	for _, d := range []*sql.DB{tenantDB, tenantDBb} {
		if _, err := d.Exec("UPDATE users SET must_change = 0"); err != nil {
			t.Fatal(err)
		}
	}
	hash, err := auth.HashPassword(uploadPassword)
	if err != nil {
		t.Fatal(err)
	}
	seed := []string{
		`INSERT INTO branches (public_id, name) VALUES ('000000000000000000000002', 'الفرع الثاني')`,
		`INSERT INTO users (public_id, login, password_hash, name, role, must_change, branch_id)
		 VALUES ('u00000000000000000000001', 'emp1', '` + hash + `', 'emp1', 'employee', 0, 1)`,
		`INSERT INTO users (public_id, login, password_hash, name, role, must_change, branch_id)
		 VALUES ('u00000000000000000000002', 'emp2', '` + hash + `', 'emp2', 'employee', 0, 2)`,
		`INSERT INTO users (public_id, login, password_hash, name, role, must_change, branch_id)
		 VALUES ('u00000000000000000000003', 'ws1', '` + hash + `', 'ws1', 'workshop', 0, 1)`,
		`INSERT INTO users (public_id, login, password_hash, name, role, must_change, branch_id)
		 VALUES ('u00000000000000000000004', 'mgr1', '` + hash + `', 'mgr1', 'management', 0, 1)`,
		`INSERT INTO invoices (public_id, number, status, created_by, branch_id)
		 VALUES ('inv0000000000000000000u1', '11', 'finalised', 1, 1)`,
		`INSERT INTO orders (public_id, invoice_id, stage_id, branch_id)
		 SELECT '` + uploadOrderBranch1 + `', 1, id, 1 FROM stages WHERE name = 'تصميم'`,
		`INSERT INTO orders (public_id, stage_id, branch_id)
		 SELECT '` + uploadOrderBranch2 + `', id, 2 FROM stages WHERE name = 'تصميم'`,
		`INSERT INTO papers (public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets)
		 VALUES ('` + uploadPaperID + `', 'كوشيه', 300, 700, 1000, 500, 10)`,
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
	mux.HandleFunc("GET /work-orders/{publicID}/die-cut", srv.DieCutFilesPage)
	mux.HandleFunc("POST /work-orders/{publicID}/die-cut", srv.DieCutUpload)
	mux.HandleFunc("GET /catalog/papers", srv.CatalogPapersPage)
	mux.HandleFunc("POST /catalog/papers/{publicID}/photo", srv.PaperPhotoUpload)
	mux.HandleFunc("GET /uploads/{publicID}", srv.UploadDownload)
	mux.HandleFunc("POST /uploads/{publicID}/delete", srv.UploadDelete)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	env := &uploadEnv{
		sysdb: sysdb, dir: dir, tenantDB: tenantDB,
		uploadsAA: filepath.Join(dir, "tenants", "aa", "uploads"),
		ts:        ts, sessions: map[string]*http.Cookie{}, csrf: map[string]string{},
	}
	for login, slug := range map[string]string{
		"owner-a": "aa", "emp1": "aa", "emp2": "aa", "ws1": "aa", "mgr1": "aa", "owner-b": "bb",
	} {
		env.sessions[login] = loginSessionSlug(t, ts, slug, login, uploadPassword)
		// The tracking page carries the per-session CSRF token in its
		// stage forms; every seeded role holds tracking.view.
		status, body, _ := getCustomers(t, ts, "/work-orders", env.sessions[login])
		if status != http.StatusOK {
			t.Fatalf("%s GET /work-orders = %d, want 200; body: %s", login, status, body)
		}
		env.csrf[login] = extractCSRFToken(t, body)
	}
	return env
}

// postUpload posts one multipart file field plus the CSRF token (empty
// csrf omits the field entirely, for the CSRF-missing check).
func (e *uploadEnv) postUpload(t *testing.T, login, path, filename string, data []byte, csrf string) (int, string, http.Header) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if csrf != "" {
		if err := mw.WriteField("csrf_token", csrf); err != nil {
			t.Fatal(err)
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
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+path, &buf)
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
	return resp.StatusCode, string(body), resp.Header
}

func (e *uploadEnv) uploadDieCut(t *testing.T, login, orderID, filename string, data []byte) (int, string, http.Header) {
	t.Helper()
	return e.postUpload(t, login, "/work-orders/"+orderID+"/die-cut", filename, data, e.csrf[login])
}

func (e *uploadEnv) get(t *testing.T, login, path string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+path, nil)
	if login != "" {
		req.AddCookie(e.sessions[login])
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

func (e *uploadEnv) postForm(t *testing.T, login, path string, form url.Values) (int, string, http.Header) {
	t.Helper()
	resp := postForm(t, e.ts.URL+path, form, []*http.Cookie{e.sessions[login]})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

func (e *uploadEnv) uploadRows(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.tenantDB.QueryRow("SELECT COUNT(*) FROM uploads").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *uploadEnv) storedFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(e.uploadsAA)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var names []string
	for _, en := range entries {
		names = append(names, en.Name())
	}
	return names
}

// latestUpload returns the newest uploads row's public_id, stored_name
// and original_name.
func (e *uploadEnv) latestUpload(t *testing.T) (publicID, storedName, originalName string) {
	t.Helper()
	err := e.tenantDB.QueryRow(
		"SELECT public_id, stored_name, original_name FROM uploads ORDER BY id DESC LIMIT 1",
	).Scan(&publicID, &storedName, &originalName)
	if err != nil {
		t.Fatal(err)
	}
	return publicID, storedName, originalName
}

func (e *uploadEnv) setLimit(t *testing.T, key string, value int64) {
	t.Helper()
	var tenantID int64
	if err := e.sysdb.QueryRow("SELECT id FROM tenants WHERE slug = 'aa'").Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.sysdb.Exec(
		`INSERT INTO tenant_limits (tenant_id, "key", value) VALUES (?, ?, ?)
		 ON CONFLICT(tenant_id, "key") DO UPDATE SET value = excluded.value`,
		tenantID, key, value,
	); err != nil {
		t.Fatal(err)
	}
}

// TestUploadPHPRejected: an authenticated multipart POST with a .php
// file is 422 Arabic, and nothing lands on disk or in the uploads table.
func TestUploadPHPRejected(t *testing.T) {
	env := newUploadEnv(t)
	status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "evil.php", []byte("<?php system($_GET['c']);"))
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("php upload = %d, want 422; body: %s", status, body)
	}
	if !strings.Contains(body, "مش مسموح") {
		t.Fatalf("php upload body missing Arabic refusal: %s", body)
	}
	if got := env.storedFiles(t); len(got) != 0 {
		t.Fatalf("files on disk after php rejection = %v, want none", got)
	}
	if got := env.uploadRows(t); got != 0 {
		t.Fatalf("upload rows after php rejection = %d, want 0", got)
	}
}

// TestUploadScriptSVGRejected: a die-cut SVG carrying a script /
// onload handler is 422 and stores nothing.
func TestUploadScriptSVGRejected(t *testing.T) {
	env := newUploadEnv(t)
	status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "cut.svg", scriptSVG)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("script svg upload = %d, want 422; body: %s", status, body)
	}
	if got := env.storedFiles(t); len(got) != 0 {
		t.Fatalf("files on disk after script-svg rejection = %v, want none", got)
	}
	if got := env.uploadRows(t); got != 0 {
		t.Fatalf("upload rows after script-svg rejection = %d, want 0", got)
	}
}

// TestUploadExternalRefSVGRejected: a die-cut SVG referencing an
// external image is 422 with the embed-the-images Arabic message and
// stores nothing — the pipeline order (Validate → SanitizeSVG →
// Store) means the refusal lands before anything is written, even
// though the download itself is an attachment with nosniff (a
// downloaded file opened in a viewer/editor would still fetch it).
func TestUploadExternalRefSVGRejected(t *testing.T) {
	env := newUploadEnv(t)
	status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "cut.svg", externalRefSVG)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("external-ref svg upload = %d, want 422; body: %s", status, body)
	}
	if !strings.Contains(body, "ضمّن") {
		t.Fatalf("external-ref svg body missing embed-the-images message: %s", body)
	}
	if got := env.storedFiles(t); len(got) != 0 {
		t.Fatalf("files on disk after external-ref rejection = %v, want none", got)
	}
	if got := env.uploadRows(t); got != 0 {
		t.Fatalf("upload rows after external-ref rejection = %d, want 0", got)
	}
}

// TestDieCutUploadDownloadRoundTrip: a clean SVG die-cut is stored
// under a random name with a link row (order + invoice + branch), the
// download returns byte-identical content as an attachment with
// nosniff, and the activity log records the upload.
func TestDieCutUploadDownloadRoundTrip(t *testing.T) {
	env := newUploadEnv(t)
	status, body, header := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "die-cut.svg", cleanSVG)
	if status != http.StatusSeeOther {
		t.Fatalf("clean svg upload = %d, want 303; body: %s", status, body)
	}
	if loc := header.Get("Location"); loc != "/work-orders/"+uploadOrderBranch1+"/die-cut" {
		t.Fatalf("upload redirect = %q, want the die-cut files page", loc)
	}
	publicID, storedName, originalName := env.latestUpload(t)
	if storedName == "die-cut.svg" || !strings.HasSuffix(storedName, ".svg") {
		t.Fatalf("stored_name = %q, want a random .svg name", storedName)
	}
	if originalName != "die-cut.svg" {
		t.Fatalf("original_name = %q, want die-cut.svg", originalName)
	}
	var kind, ext string
	var orderID, invoiceID, branchID, size int64
	err := env.tenantDB.QueryRow(
		"SELECT kind, ext, order_id, invoice_id, branch_id, size_bytes FROM uploads WHERE public_id = ?",
		publicID,
	).Scan(&kind, &ext, &orderID, &invoiceID, &branchID, &size)
	if err != nil {
		t.Fatal(err)
	}
	if kind != "die_cut" || ext != ".svg" || orderID == 0 || invoiceID == 0 || branchID != 1 || size != int64(len(cleanSVG)) {
		t.Fatalf("upload row = kind %q ext %q order %d invoice %d branch %d size %d", kind, ext, orderID, invoiceID, branchID, size)
	}
	onDisk, err := os.ReadFile(filepath.Join(env.uploadsAA, storedName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onDisk, cleanSVG) {
		t.Fatal("stored bytes differ from uploaded bytes")
	}

	status, body, header = env.get(t, "emp1", "/uploads/"+publicID)
	if status != http.StatusOK {
		t.Fatalf("download = %d, want 200; body: %s", status, body)
	}
	if body != string(cleanSVG) {
		t.Fatal("downloaded bytes differ from uploaded bytes")
	}
	if cd := header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Fatalf("Content-Disposition = %q, want attachment", cd)
	}
	if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := header.Get("Content-Type"); got != "image/svg+xml" {
		t.Fatalf("Content-Type = %q, want image/svg+xml", got)
	}
	if got := header.Get("Content-Length"); got != strconv.Itoa(len(cleanSVG)) {
		t.Fatalf("Content-Length = %q, want %d", got, len(cleanSVG))
	}

	var actions int
	if err := env.tenantDB.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'upload.create' AND entity = 'uploads' AND entity_public_id = ?",
		publicID,
	).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if actions != 1 {
		t.Fatalf("activity upload.create rows = %d, want 1", actions)
	}
}

// TestUploadAuthAndPermissionGates: anonymous download/upload redirect
// to /login (302); a workshop user (no invoices.create) gets 403 on
// die-cut upload; a missing CSRF token is 403; nothing is stored by
// any of them.
func TestUploadAuthAndPermissionGates(t *testing.T) {
	env := newUploadEnv(t)

	if status, _, header := env.get(t, "", "/uploads/whatever0000000000000000"); status != http.StatusFound ||
		!strings.Contains(header.Get("Location"), "/login") {
		t.Fatalf("anon download = %d loc %q, want 302 to /login", status, header.Get("Location"))
	}
	// Anonymous POST carrying a valid double-submit CSRF pair passes
	// the router CSRF and must then hit RequireAuth's 302.
	cookie, token := getLoginCSRF(t, env.ts)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("csrf_token", token)
	fw, _ := mw.CreateFormFile("file", "cut.svg")
	_, _ = fw.Write(cleanSVG)
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/work-orders/"+uploadOrderBranch1+"/die-cut", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || !strings.Contains(resp.Header.Get("Location"), "/login") {
		t.Fatalf("anon upload = %d loc %q, want 302 to /login", resp.StatusCode, resp.Header.Get("Location"))
	}

	if status, body, _ := env.uploadDieCut(t, "ws1", uploadOrderBranch1, "cut.svg", cleanSVG); status != http.StatusForbidden {
		t.Fatalf("workshop die-cut upload = %d, want 403; body: %s", status, body)
	}
	if status, _, _ := env.postUpload(t, "emp1", "/work-orders/"+uploadOrderBranch1+"/die-cut", "cut.svg", cleanSVG, ""); status != http.StatusForbidden {
		t.Fatalf("upload without CSRF = %d, want 403", status)
	}
	if got := env.storedFiles(t); len(got) != 0 {
		t.Fatalf("files stored by gated requests = %v, want none", got)
	}
	if got := env.uploadRows(t); got != 0 {
		t.Fatalf("rows stored by gated requests = %d, want 0", got)
	}
}

// TestUploadOtherBranchOrderBlocked: uploading to another branch's
// order (no branches.cross) is the same 404 as an unknown order, and
// stores nothing.
func TestUploadOtherBranchOrderBlocked(t *testing.T) {
	env := newUploadEnv(t)
	statusOther, bodyOther, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch2, "cut.svg", cleanSVG)
	statusUnknown, bodyUnknown, _ := env.uploadDieCut(t, "emp1", "ffffffffffffffffffffffff", "cut.svg", cleanSVG)
	if statusOther != http.StatusNotFound || statusUnknown != http.StatusNotFound {
		t.Fatalf("other-branch = %d, unknown = %d, want both 404", statusOther, statusUnknown)
	}
	if bodyOther != bodyUnknown {
		t.Fatalf("other-branch body %q differs from unknown body %q (existence leak)", bodyOther, bodyUnknown)
	}
	if got := env.storedFiles(t); len(got) != 0 {
		t.Fatalf("files stored = %v, want none", got)
	}
}

// TestUploadOversizeTenantFileLimit: with a small tenant max_file_bytes
// override, a file over it is 422 Arabic naming the limit; raising the
// override lets the same file through (the endpoint cap is
// min(10MB plan cap, tenant limit)).
func TestUploadOversizeTenantFileLimit(t *testing.T) {
	env := newUploadEnv(t)
	env.setLimit(t, "max_file_bytes", 100)
	status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "cut.svg", cleanSVG)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("oversize upload = %d, want 422; body: %s", status, body)
	}
	if !strings.Contains(body, "الحد الأقصى") {
		t.Fatalf("oversize body missing Arabic limit message: %s", body)
	}
	if got := env.storedFiles(t); len(got) != 0 {
		t.Fatalf("files stored = %v, want none", got)
	}
	env.setLimit(t, "max_file_bytes", 20<<20)
	if status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "cut.svg", cleanSVG); status != http.StatusSeeOther {
		t.Fatalf("upload after raising limit = %d, want 303; body: %s", status, body)
	}
}

// TestUploadStorageLimitDeleteDecreases: fill the tenant storage quota
// (real bytes on disk) so the next upload is 422, delete one file, and
// the same upload succeeds — delete frees quota because usage is
// measured from disk, never a counter.
func TestUploadStorageLimitDeleteDecreases(t *testing.T) {
	env := newUploadEnv(t)
	// Room for exactly one cleanSVG.
	env.setLimit(t, "max_storage_bytes", int64(len(cleanSVG)))
	if status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "a.svg", cleanSVG); status != http.StatusSeeOther {
		t.Fatalf("first upload = %d, want 303; body: %s", status, body)
	}
	firstID, _, _ := env.latestUpload(t)
	status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "b.svg", cleanSVG)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("over-quota upload = %d, want 422; body: %s", status, body)
	}
	if !strings.Contains(body, "وصلت للحد الأقصى لمساحة التخزين") {
		t.Fatalf("over-quota body missing Arabic limit message: %s", body)
	}
	if got := env.uploadRows(t); got != 1 {
		t.Fatalf("rows after over-quota rejection = %d, want 1", got)
	}
	// Delete without confirm is refused and frees nothing.
	form := url.Values{"csrf_token": {env.csrf["emp1"]}}
	if status, _, _ := env.postForm(t, "emp1", "/uploads/"+firstID+"/delete", form); status != http.StatusUnprocessableEntity {
		t.Fatalf("delete without confirm = %d, want 422", status)
	}
	form.Set("confirm", "1")
	if status, body, _ := env.postForm(t, "emp1", "/uploads/"+firstID+"/delete", form); status != http.StatusSeeOther {
		t.Fatalf("delete = %d, want 303; body: %s", status, body)
	}
	if got := env.storedFiles(t); len(got) != 0 {
		t.Fatalf("files after delete = %v, want none", got)
	}
	if status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "b.svg", cleanSVG); status != http.StatusSeeOther {
		t.Fatalf("upload after delete freed quota = %d, want 303; body: %s", status, body)
	}
	var actions int
	if err := env.tenantDB.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'upload.delete' AND entity_public_id = ?", firstID,
	).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if actions != 1 {
		t.Fatalf("activity upload.delete rows = %d, want 1", actions)
	}
}

// TestUploadDownloadScoping: download by public_id only — unknown,
// other-branch, other-tenant and stored-filename guesses all return
// the identical generic 404; the owner branch downloads fine.
func TestUploadDownloadScoping(t *testing.T) {
	env := newUploadEnv(t)
	if status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "cut.svg", cleanSVG); status != http.StatusSeeOther {
		t.Fatalf("upload = %d, want 303; body: %s", status, body)
	}
	publicID, storedName, _ := env.latestUpload(t)

	if status, _, _ := env.get(t, "emp1", "/uploads/"+publicID); status != http.StatusOK {
		t.Fatalf("same-branch download = %d, want 200", status)
	}
	cases := []struct{ login, path string }{
		{"emp1", "/uploads/ffffffffffffffffffffffff"}, // unknown
		{"emp2", "/uploads/" + publicID},              // other branch, no branches.cross
		{"owner-b", "/uploads/" + publicID},           // other tenant
		{"emp1", "/uploads/" + storedName},            // stored filename is not an address
		{"emp1", "/uploads/..%2F..%2Fapp.db"},         // traversal guess
	}
	var firstBody string
	for i, c := range cases {
		status, body, _ := env.get(t, c.login, c.path)
		if status != http.StatusNotFound {
			t.Fatalf("case %d (%s %s) = %d, want 404; body: %s", i, c.login, c.path, status, body)
		}
		if i == 0 {
			firstBody = body
		} else if body != firstBody {
			t.Fatalf("case %d body %q differs from unknown body %q (existence leak)", i, body, firstBody)
		}
		if strings.Contains(body, storedName) {
			t.Fatalf("case %d body leaks stored_name", i)
		}
	}
	// Other-branch delete is the same 404 and removes nothing.
	form := url.Values{"csrf_token": {env.csrf["emp2"]}, "confirm": {"1"}}
	if status, _, _ := env.postForm(t, "emp2", "/uploads/"+publicID+"/delete", form); status != http.StatusNotFound {
		t.Fatalf("other-branch delete = %d, want 404", status)
	}
	if got := env.uploadRows(t); got != 1 {
		t.Fatalf("rows after other-branch delete = %d, want 1", got)
	}
}

// TestUploadTraversalFilenameSanitised: a forged path-traversal
// filename is stored under a random name inside the tenant uploads
// dir, and the display original_name carries no path separators.
func TestUploadTraversalFilenameSanitised(t *testing.T) {
	env := newUploadEnv(t)
	for _, name := range []string{"../../evil.svg", `..\..\evil2.svg`} {
		status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, name, cleanSVG)
		if status != http.StatusSeeOther {
			t.Fatalf("upload %q = %d, want 303; body: %s", name, status, body)
		}
		_, storedName, originalName := env.latestUpload(t)
		if strings.ContainsAny(storedName, `/\`) || strings.Contains(storedName, "..") {
			t.Fatalf("stored_name %q is not a plain random name", storedName)
		}
		if strings.ContainsAny(originalName, `/\`) {
			t.Fatalf("original_name %q still carries path separators", originalName)
		}
		if _, err := os.Stat(filepath.Join(env.uploadsAA, storedName)); err != nil {
			t.Fatalf("stored file not inside uploads dir: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(env.dir, "evil.svg")); !os.IsNotExist(err) {
		t.Fatal("traversal filename wrote outside the uploads dir")
	}
}

// TestPaperPhotoUpload: catalog paper photo accepts images only
// (png/jpg), rejects svg/pdf with 422, requires inventory.view
// (employee 403, management 303), and downloads as attachment.
func TestPaperPhotoUpload(t *testing.T) {
	env := newUploadEnv(t)
	photoPath := "/catalog/papers/" + uploadPaperID + "/photo"

	if status, body, _ := env.postUpload(t, "emp1", photoPath, "paper.png", tinyPNG, env.csrf["emp1"]); status != http.StatusForbidden {
		t.Fatalf("employee photo upload = %d, want 403; body: %s", status, body)
	}
	for _, bad := range []struct {
		name string
		data []byte
	}{
		{"paper.svg", cleanSVG},
		{"paper.pdf", []byte("%PDF-1.4 fake")},
		{"paper.php", []byte("<?php echo 1;")},
	} {
		status, body, _ := env.postUpload(t, "mgr1", photoPath, bad.name, bad.data, env.csrf["mgr1"])
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("photo %s = %d, want 422; body: %s", bad.name, status, body)
		}
	}
	if got := env.uploadRows(t); got != 0 {
		t.Fatalf("rows after rejected photos = %d, want 0", got)
	}
	status, body, header := env.postUpload(t, "mgr1", photoPath, "paper.png", tinyPNG, env.csrf["mgr1"])
	if status != http.StatusSeeOther {
		t.Fatalf("png photo upload = %d, want 303; body: %s", status, body)
	}
	if loc := header.Get("Location"); loc != "/catalog/papers" {
		t.Fatalf("photo upload redirect = %q, want /catalog/papers", loc)
	}
	publicID, _, _ := env.latestUpload(t)
	var kind string
	var paperID sql.NullInt64
	if err := env.tenantDB.QueryRow(
		"SELECT kind, paper_id FROM uploads WHERE public_id = ?", publicID,
	).Scan(&kind, &paperID); err != nil {
		t.Fatal(err)
	}
	if kind != "photo" || !paperID.Valid {
		t.Fatalf("photo row kind=%q paper_id valid=%v", kind, paperID.Valid)
	}
	status, body, header = env.get(t, "mgr1", "/uploads/"+publicID)
	if status != http.StatusOK || body != string(tinyPNG) {
		t.Fatalf("photo download = %d, want 200 with identical bytes", status)
	}
	if cd := header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Fatalf("photo Content-Disposition = %q, want attachment", cd)
	}
	if got := header.Get("Content-Type"); got != "image/png" {
		t.Fatalf("photo Content-Type = %q, want image/png", got)
	}
	// Unknown paper is 404 and stores nothing.
	if status, _, _ := env.postUpload(t, "mgr1", "/catalog/papers/ffffffffffffffffffffffff/photo", "p.png", tinyPNG, env.csrf["mgr1"]); status != http.StatusNotFound {
		t.Fatalf("photo for unknown paper = %d, want 404", status)
	}
}

// TestUploadPagesRender: the die-cut files page lists the order's
// files with download/delete and an upload form; the catalog page
// lists papers with photo forms (inventory.view only).
func TestUploadPagesRender(t *testing.T) {
	env := newUploadEnv(t)
	if status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "cut.svg", cleanSVG); status != http.StatusSeeOther {
		t.Fatalf("upload = %d, want 303; body: %s", status, body)
	}
	publicID, storedName, _ := env.latestUpload(t)

	status, body, _ := env.get(t, "emp1", "/work-orders/"+uploadOrderBranch1+"/die-cut")
	if status != http.StatusOK {
		t.Fatalf("die-cut page = %d, want 200; body: %s", status, body)
	}
	for _, want := range []string{
		`enctype="multipart/form-data"`,
		`action="/work-orders/` + uploadOrderBranch1 + `/die-cut"`,
		"cut.svg",
		`href="/uploads/` + publicID + `"`,
		`action="/uploads/` + publicID + `/delete"`,
		`name="confirm"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("die-cut page missing %q; body: %s", want, body)
		}
	}
	if strings.Contains(body, storedName) {
		t.Fatal("die-cut page leaks stored_name")
	}
	// Other branch's files page is the generic 404.
	if status, _, _ := env.get(t, "emp2", "/work-orders/"+uploadOrderBranch1+"/die-cut"); status != http.StatusNotFound {
		t.Fatalf("other-branch die-cut page = %d, want 404", status)
	}

	if status, _, _ := env.get(t, "emp1", "/catalog/papers"); status != http.StatusForbidden {
		t.Fatalf("employee catalog page = %d, want 403 (no inventory.view)", status)
	}
	status, body, _ = env.get(t, "mgr1", "/catalog/papers")
	if status != http.StatusOK {
		t.Fatalf("catalog page = %d, want 200; body: %s", status, body)
	}
	for _, want := range []string{
		"كوشيه",
		`enctype="multipart/form-data"`,
		`action="/catalog/papers/` + uploadPaperID + `/photo"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("catalog page missing %q; body: %s", want, body)
		}
	}
}

// TestUploadLargeFileRoundTripAndCSRFRejectCleansTemp (Task 35 fix
// round): a file larger than RequireCSRF's 1 MB multipart maxMemory
// spills to a temp file in the middleware and must still upload and
// download byte-identical through the production wiring (middleware
// parses, handler consumes, cleanup only after the handler returns).
// A CSRF-rejected large multipart is 403, stores nothing, and leaves
// no temp file behind.
func TestUploadLargeFileRoundTripAndCSRFRejectCleansTemp(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)
	countTemp := func() int {
		matches, err := filepath.Glob(filepath.Join(tmpDir, "multipart-*"))
		if err != nil {
			t.Fatal(err)
		}
		return len(matches)
	}
	env := newUploadEnv(t)

	big := append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte("x"), 2<<20)...)
	status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "big.pdf", big)
	if status != http.StatusSeeOther {
		t.Fatalf("large upload = %d, want 303; body: %s", status, body)
	}
	publicID, _, _ := env.latestUpload(t)
	status, body, _ = env.get(t, "emp1", "/uploads/"+publicID)
	if status != http.StatusOK {
		t.Fatalf("large download = %d, want 200", status)
	}
	if body != string(big) {
		t.Fatalf("downloaded %d bytes, want the uploaded %d bytes identical", len(body), len(big))
	}
	if n := countTemp(); n != 0 {
		t.Fatalf("temp files after large upload = %d, want 0", n)
	}

	rows := env.uploadRows(t)
	status, _, _ = env.postUpload(t, "emp1", "/work-orders/"+uploadOrderBranch1+"/die-cut",
		"big.pdf", big, "attacker-token")
	if status != http.StatusForbidden {
		t.Fatalf("CSRF-rejected large upload = %d, want 403", status)
	}
	if got := env.uploadRows(t); got != rows {
		t.Fatalf("rows after CSRF rejection = %d, want %d", got, rows)
	}
	if n := countTemp(); n != 0 {
		t.Fatalf("temp files after CSRF rejection = %d, want 0", n)
	}
}

// TestUploadDeleteReturnToValidation (Task 35 fix round): the delete
// form's return_to is validated against the two pages that render
// delete forms with a tight charset — CR/LF, spaces, controls or any
// other junk in the middle segment fall back to "/" instead of being
// echoed into the Location header.
func TestUploadDeleteReturnToValidation(t *testing.T) {
	env := newUploadEnv(t)
	cases := []struct{ returnTo, wantLoc string }{
		{"/work-orders/" + uploadOrderBranch1 + "/die-cut", "/work-orders/" + uploadOrderBranch1 + "/die-cut"},
		{"/catalog/papers", "/catalog/papers"},
		{"/work-orders/abc\r\nX-Injected: 1/die-cut", "/"},
		{"/work-orders/a b/die-cut", "/"},
		{"/work-orders/a\x00b/die-cut", "/"},
		{"https://evil.example/die-cut", "/"},
	}
	for i, c := range cases {
		if status, body, _ := env.uploadDieCut(t, "emp1", uploadOrderBranch1, "cut.svg", cleanSVG); status != http.StatusSeeOther {
			t.Fatalf("case %d upload = %d, want 303; body: %s", i, status, body)
		}
		publicID, _, _ := env.latestUpload(t)
		form := url.Values{
			"csrf_token": {env.csrf["emp1"]}, "confirm": {"1"}, "return_to": {c.returnTo},
		}
		status, body, header := env.postForm(t, "emp1", "/uploads/"+publicID+"/delete", form)
		if status != http.StatusSeeOther {
			t.Fatalf("case %d delete = %d, want 303; body: %s", i, status, body)
		}
		if loc := header.Get("Location"); loc != c.wantLoc {
			t.Fatalf("case %d return_to %q: Location = %q, want %q", i, c.returnTo, loc, c.wantLoc)
		}
	}
}
