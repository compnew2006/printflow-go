// Tests for Task F6 backup/restore + business export endpoints in
// registry (multi-tenant) mode: own-tenant ZIP backup from a
// consistent snapshot, foreign/corrupt restore rejected with live
// data untouched, restore swaps DB + uploads and clears sessions,
// and the export gates (management yes, employee no).
package handler_test

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/tenant"
)

type backupHarness struct {
	ts      *httptest.Server
	reg     *tenant.Registry
	dataDir string
}

func newBackupHarness(t *testing.T) *backupHarness {
	t.Helper()
	dataDir := t.TempDir()
	sysdb, err := db.OpenSystem(filepath.Join(dataDir, "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	for _, slug := range []string{"aa", "bb"} {
		if _, err := tenant.Provision(sysdb, dataDir, "Tenant "+slug, slug, "default", "admin-"+slug, testPassword); err != nil {
			t.Fatal(err)
		}
	}
	reg := tenant.NewRegistry(sysdb, dataDir)
	// Provisioned owners must change password at first login; clear
	// the flag so the harness can use the protected endpoints.
	for _, slug := range []string{"aa", "bb"} {
		tdb, err := reg.DB(slug)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tdb.Exec("UPDATE users SET must_change = 0"); err != nil {
			t.Fatal(err)
		}
	}
	srv := handler.NewWithRegistry(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /admin/backup", srv.AdminBackup)
	mux.HandleFunc("POST /admin/restore", srv.AdminRestore)
	mux.HandleFunc("GET /export/customers.csv", srv.ExportCustomersCSV)
	mux.HandleFunc("GET /export/invoices.csv", srv.ExportInvoicesCSV)
	mux.HandleFunc("GET /export/all.json", srv.ExportAllJSON)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return &backupHarness{ts: ts, reg: reg, dataDir: dataDir}
}

func (h *backupHarness) loginTenant(t *testing.T, slug, login string) *http.Cookie {
	t.Helper()
	csrfCookie, token := getLoginCSRF(t, h.ts)
	form := url.Values{
		"slug": {slug}, "login": {login}, "password": {testPassword}, "csrf_token": {token},
	}
	resp := postForm(t, h.ts.URL+"/login", form, []*http.Cookie{csrfCookie})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("login %s/%s = %d; body: %s", slug, login, resp.StatusCode, body)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			return c
		}
	}
	t.Fatal("login set no pf_session cookie")
	return nil
}

func (h *backupHarness) get(t *testing.T, path string, cookie *http.Cookie) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, h.ts.URL+path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

// restore posts a multipart restore form. csrf "" omits the token.
func (h *backupHarness) restore(t *testing.T, cookie *http.Cookie, csrf string, confirm bool, zipBytes []byte) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if csrf != "" {
		if err := mw.WriteField("csrf_token", csrf); err != nil {
			t.Fatal(err)
		}
	}
	if confirm {
		if err := mw.WriteField("confirm", "1"); err != nil {
			t.Fatal(err)
		}
	}
	part, err := mw.CreateFormFile("file", "backup.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(zipBytes); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, h.ts.URL+"/admin/restore", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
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

func zipEntries(t *testing.T, zipBytes []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("response is not a zip: %v", err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name] = data
	}
	return out
}

func seedBackupTenant(t *testing.T, h *backupHarness) *sql.DB {
	t.Helper()
	aaDB, err := h.reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	seedRoleUser(t, aaDB, "0123456789abcdef01234561", "manager-aa", "management")
	seedRoleUser(t, aaDB, "0123456789abcdef01234562", "employee-aa", "employee")
	if _, err := aaDB.Exec(
		`INSERT INTO customers (public_id, name, phone, balance)
		 VALUES ('customerbackup0000000001', 'عميل النسخة', '01000000001', 5000)`); err != nil {
		t.Fatal(err)
	}
	uploads := filepath.Join(h.dataDir, "tenants", "aa", "uploads")
	if err := os.MkdirAll(uploads, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uploads, "file-aa.pdf"), []byte("%PDF-aa"), 0o644); err != nil {
		t.Fatal(err)
	}
	bbUploads := filepath.Join(h.dataDir, "tenants", "bb", "uploads")
	if err := os.MkdirAll(bbUploads, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bbUploads, "file-bb-secret.pdf"), []byte("%PDF-bb"), 0o644); err != nil {
		t.Fatal(err)
	}
	return aaDB
}

func TestBackupRestoreExportFlow(t *testing.T) {
	h := newBackupHarness(t)
	aaDB := seedBackupTenant(t, h)

	// Anonymous backup redirects to login.
	if status, _ := h.get(t, "/admin/backup", nil); status != http.StatusFound {
		t.Fatalf("anon backup = %d, want 302", status)
	}
	// Management may export but may NOT take a full backup (it
	// contains password hashes) — tenant owner/admin only.
	manager := h.loginTenant(t, "aa", "manager-aa")
	if status, body := h.get(t, "/admin/backup", manager); status != http.StatusForbidden {
		t.Fatalf("management backup = %d, want 403; body: %s", status, body)
	}
	status, body := h.get(t, "/export/all.json", manager)
	if status != http.StatusOK {
		t.Fatalf("management all.json = %d; body: %s", status, body)
	}
	if strings.Contains(string(body), `"password_hash":`) || !strings.Contains(string(body), "عميل النسخة") {
		t.Fatalf("all.json wrong content: %s", body)
	}
	// Revoking one screen (employees) blocks the full export,
	// which contains salaries, but not the customers CSV.
	if _, err := aaDB.Exec(
		`INSERT INTO permissions (user_id, screen, operation, allowed)
		 SELECT id, 'employees', 'view', 0 FROM users WHERE login = 'manager-aa'`); err != nil {
		t.Fatal(err)
	}
	if status, _ := h.get(t, "/export/all.json", manager); status != http.StatusForbidden {
		t.Fatalf("manager all.json with employees.view revoked = %d, want 403", status)
	}
	if status, _ := h.get(t, "/export/customers.csv", manager); status != http.StatusOK {
		t.Fatalf("manager customers.csv with employees.view revoked = %d, want 200", status)
	}
	employee := h.loginTenant(t, "aa", "employee-aa")
	if status, _ := h.get(t, "/export/all.json", employee); status != http.StatusForbidden {
		t.Fatalf("employee all.json = %d, want 403", status)
	}

	owner := h.loginTenant(t, "aa", "admin-aa")
	// A row written just before the backup (still only in the WAL)
	// must be in the snapshot: VACUUM INTO, not a raw file copy.
	if _, err := aaDB.Exec(
		`INSERT INTO customers (public_id, name) VALUES ('customerbackup0000000002', 'عميل الوال')`); err != nil {
		t.Fatal(err)
	}
	status, backupZip := h.get(t, "/admin/backup", owner)
	if status != http.StatusOK {
		t.Fatalf("owner backup = %d; body: %s", status, backupZip)
	}
	entries := zipEntries(t, backupZip)
	if _, ok := entries["uploads/file-bb-secret.pdf"]; ok {
		t.Fatal("backup contains another tenant's upload")
	}
	if got := string(entries["uploads/file-aa.pdf"]); got != "%PDF-aa" {
		t.Fatalf("backup upload = %q", got)
	}
	var manifest struct {
		TenantSlug    string   `json:"tenant_slug"`
		SchemaVersion string   `json:"schema_version"`
		Migrations    []string `json:"migrations"`
	}
	if err := json.Unmarshal(entries["manifest.json"], &manifest); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if manifest.TenantSlug != "aa" || manifest.SchemaVersion == "" || len(manifest.Migrations) == 0 {
		t.Fatalf("manifest = %+v", manifest)
	}
	// The snapshot DB stands alone, holds the WAL row, and carries
	// no live sessions.
	snapPath := filepath.Join(t.TempDir(), "app.db")
	if err := os.WriteFile(snapPath, entries["app.db"], 0o644); err != nil {
		t.Fatal(err)
	}
	snapDB, err := db.Open(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	var customers, sessions int
	if err := snapDB.QueryRow("SELECT COUNT(*) FROM customers").Scan(&customers); err != nil {
		t.Fatal(err)
	}
	if err := snapDB.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	snapDB.Close()
	if customers != 2 || sessions != 0 {
		t.Fatalf("snapshot customers=%d sessions=%d, want 2/0", customers, sessions)
	}

	csrf := getLogoutCSRF(t, h.ts, owner)

	// Foreign tenant backup is rejected, live data untouched.
	bbOwner := h.loginTenant(t, "bb", "admin-bb")
	status, bbZip := h.get(t, "/admin/backup", bbOwner)
	if status != http.StatusOK {
		t.Fatalf("bb backup = %d", status)
	}
	if status, body := h.restore(t, owner, csrf, true, bbZip); status != http.StatusUnprocessableEntity {
		t.Fatalf("foreign restore = %d, want 422; body: %s", status, body)
	}
	// Corrupt and path-traversal zips are rejected too.
	if status, _ := h.restore(t, owner, csrf, true, []byte("not a zip")); status != http.StatusUnprocessableEntity {
		t.Fatalf("corrupt restore = %d, want 422", status)
	}
	var evil bytes.Buffer
	zw := zip.NewWriter(&evil)
	w, _ := zw.Create("../evil.txt")
	_, _ = w.Write([]byte("evil"))
	_ = zw.Close()
	if status, _ := h.restore(t, owner, csrf, true, evil.Bytes()); status != http.StatusUnprocessableEntity {
		t.Fatalf("traversal restore = %d, want 422", status)
	}
	// No CSRF -> 403; no confirm -> 422.
	if status, _ := h.restore(t, owner, "", true, backupZip); status != http.StatusForbidden {
		t.Fatalf("restore without CSRF = %d, want 403", status)
	}
	if status, _ := h.restore(t, owner, csrf, false, backupZip); status != http.StatusUnprocessableEntity {
		t.Fatalf("restore without confirm = %d, want 422", status)
	}
	if err := aaDB.QueryRow("SELECT COUNT(*) FROM customers").Scan(&customers); err != nil || customers != 2 {
		t.Fatalf("live customers after rejected restores = %d, err %v; want 2", customers, err)
	}

	// Mutate live tenant, then restore the own backup.
	if _, err := aaDB.Exec("DELETE FROM customers"); err != nil {
		t.Fatal(err)
	}
	uploads := filepath.Join(h.dataDir, "tenants", "aa", "uploads")
	if err := os.Remove(filepath.Join(uploads, "file-aa.pdf")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uploads, "extra.pdf"), []byte("%PDF-extra"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, restoreBody := h.restore(t, owner, csrf, true, backupZip)
	if status != http.StatusOK {
		t.Fatalf("own restore = %d; body: %s", status, restoreBody)
	}
	// Sessions were cleared: the old cookie no longer authenticates.
	if status, _ := h.get(t, "/export/customers.csv", owner); status != http.StatusFound {
		t.Fatalf("old session after restore = %d, want 302 to login", status)
	}
	// Restored data + uploads are live; the extra file is gone.
	freshDB, err := h.reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	if err := freshDB.QueryRow("SELECT COUNT(*) FROM customers").Scan(&customers); err != nil || customers != 2 {
		t.Fatalf("restored customers = %d, err %v; want 2", customers, err)
	}
	if data, err := os.ReadFile(filepath.Join(uploads, "file-aa.pdf")); err != nil || string(data) != "%PDF-aa" {
		t.Fatalf("restored upload = %q, err %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(uploads, "extra.pdf")); !os.IsNotExist(err) {
		t.Fatalf("extra upload survived restore: %v", err)
	}
	// Login still works against the restored DB (users restored),
	// and the CSV exports serve.
	owner2 := h.loginTenant(t, "aa", "admin-aa")
	for _, path := range []string{"/export/customers.csv", "/export/invoices.csv"} {
		status, body := h.get(t, path, owner2)
		if status != http.StatusOK || !strings.Contains(string(body), "الرقم التعريفي") {
			t.Fatalf("GET %s = %d; body: %s", path, status, body)
		}
	}
}
