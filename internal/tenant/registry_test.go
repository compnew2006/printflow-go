package tenant_test

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/tenant"
)

// TestRegistryRefusesUnregisteredSlug is the brief's acceptance test:
// a path-like slug, an unknown slug, the reserved slug, and a malformed
// slug must all fail, and none of them may create a database file.
func TestRegistryRefusesUnregisteredSlug(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	reg := tenant.NewRegistry(sysdb, dir)
	for _, slug := range []string{"../../etc", "no-such-tenant", "system", "", "A"} {
		if _, err := reg.DB(slug); err == nil {
			t.Fatalf("DB(%q) succeeded, want error", slug)
		}
	}
	// No refused slug may have created a file anywhere under dir.
	var files []string
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("refused slugs created files: %v", files)
	}
}

// TestRegistryOpensRegisteredTenant checks the happy path: a registered
// tenant resolves to its database (the admin seeded by Provision is
// readable through it), the handle is cached, and SystemDB returns the
// system database.
func TestRegistryOpensRegisteredTenant(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	first, err := reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	second, err := reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("DB(\"aa\") did not return the cached handle")
	}
	if reg.SystemDB() != sysdb {
		t.Fatal("SystemDB() is not the system DB")
	}
	var login string
	if err := first.QueryRow("SELECT login FROM users WHERE role = 'admin'").Scan(&login); err != nil {
		t.Fatal(err)
	}
	if login != "admin-a" {
		t.Fatalf("admin login via registry handle = %q, want %q", login, "admin-a")
	}
}

// TestTenantDBFromRequest checks the session-only resolution directly:
// a live tenant session resolves to that tenant's DB, and a missing
// cookie, an unknown token, an expired session, or a super-admin
// ("system") session all fail.
func TestTenantDBFromRequest(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("super-secret")
	if err != nil {
		t.Fatal(err)
	}
	res, err := sysdb.Exec(
		"INSERT INTO super_admins (public_id, login, password_hash, must_change) VALUES (?, ?, ?, 0)",
		"0123456789abcdef01234567", "superadmin", hash,
	)
	if err != nil {
		t.Fatal(err)
	}
	superID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)

	tdb, err := db.Open(filepath.Join(dir, "tenants", "aa", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close()
	var adminID int64
	if err := tdb.QueryRow("SELECT id FROM users WHERE login = 'admin-a'").Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	token, err := auth.CreateSession(tdb, adminID, "aa", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	reqWith := func(token string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if token != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		}
		return req
	}

	// Live tenant session -> tenant A's DB (proven by its admin login).
	got, err := tenant.TenantDBFromRequest(reqWith(token), reg)
	if err != nil {
		t.Fatalf("TenantDBFromRequest(live tenant session): %v", err)
	}
	var login string
	if err := got.QueryRow("SELECT login FROM users WHERE role = 'admin'").Scan(&login); err != nil {
		t.Fatal(err)
	}
	if login != "admin-a" {
		t.Fatalf("resolved DB admin login = %q, want %q", login, "admin-a")
	}

	// No cookie -> error.
	if _, err := tenant.TenantDBFromRequest(reqWith(""), reg); err == nil {
		t.Fatal("TenantDBFromRequest(no cookie) succeeded, want error")
	}
	// Unknown token -> error.
	if _, err := tenant.TenantDBFromRequest(reqWith("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"), reg); err == nil {
		t.Fatal("TenantDBFromRequest(unknown token) succeeded, want error")
	}
	// Expired session -> error.
	if _, err := tdb.Exec("UPDATE sessions SET expires_at = '2000-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.TenantDBFromRequest(reqWith(token), reg); err == nil {
		t.Fatal("TenantDBFromRequest(expired session) succeeded, want error")
	}

	// Super-admin session -> error: a "system" session can never obtain
	// a tenant DB handle.
	superToken, err := auth.CreateSession(sysdb, superID, "system", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.TenantDBFromRequest(reqWith(superToken), reg); err == nil {
		t.Fatal("TenantDBFromRequest(system session) succeeded, want error")
	}
}

// TestRegistryRefusesMissingTenantFile: a registry row whose database
// file is gone is an error, not a silently created fresh database.
func TestRegistryRefusesMissingTenantFile(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "tenants", "aa", "app.db")); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	if _, err := reg.DB("aa"); err == nil {
		t.Fatal("DB(\"aa\") succeeded with the tenant database file missing, want error")
	}
}
