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
	if err := first.QueryRow("SELECT login FROM users WHERE role = 'owner'").Scan(&login); err != nil {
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
	if err := got.QueryRow("SELECT login FROM users WHERE role = 'owner'").Scan(&login); err != nil {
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

// TestSessionDBPreMigrationSessionIsNoLiveSession (MT3 fix round 1,
// finding 1): a session created before migration 005 stores an empty
// tenant_slug. It must resolve to "no live session", never to an error:
// expiry is checked before the slug, and an empty/mismatched slug is
// not a live session. The same shape holds for the system branch.
func TestSessionDBPreMigrationSessionIsNoLiveSession(t *testing.T) {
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
	noLive := func(name, token string) {
		t.Helper()
		gotDB, gotSlug, err := reg.SessionDB(token)
		if err != nil || gotDB != nil || gotSlug != "" {
			t.Fatalf("SessionDB(%s) = (%v, %q, %v), want (nil, \"\", nil)", name, gotDB, gotSlug, err)
		}
	}

	// Live pre-migration tenant session (empty slug).
	token, err := auth.CreateSession(tdb, adminID, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	noLive("live pre-migration tenant session", token)
	// Expired pre-migration tenant session: expiry is checked first,
	// so this is still "no live session", not an error.
	if _, err := tdb.Exec("UPDATE sessions SET expires_at = '2000-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	noLive("expired pre-migration tenant session", token)

	// Live pre-migration system session (empty slug).
	superToken, err := auth.CreateSession(sysdb, superID, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	noLive("live pre-migration system session", superToken)
	// Expired pre-migration system session.
	if _, err := sysdb.Exec("UPDATE sessions SET expires_at = '2000-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	noLive("expired pre-migration system session", superToken)
}

// TestSessionDBSkipsUnopenableTenantDB (MT3 fix round 1, finding 2): a
// tenant whose database cannot be opened must not break session
// resolution for the other tenants — the scan continues past it, and
// only a system DB error fails the lookup.
func TestSessionDBSkipsUnopenableTenantDB(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.Provision(sysdb, dir, "Tenant B", "bb", "default", "admin-b", "pass-b"); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)

	tdb, err := db.Open(filepath.Join(dir, "tenants", "bb", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer tdb.Close()
	var adminID int64
	if err := tdb.QueryRow("SELECT id FROM users WHERE login = 'admin-b'").Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	token, err := auth.CreateSession(tdb, adminID, "bb", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// Break tenant "aa" (sorts before "bb" in the scan) by deleting its
	// database file.
	if err := os.Remove(filepath.Join(dir, "tenants", "aa", "app.db")); err != nil {
		t.Fatal(err)
	}
	gotDB, gotSlug, err := reg.SessionDB(token)
	if err != nil {
		t.Fatalf("SessionDB(bb session, aa DB missing) error: %v", err)
	}
	if gotDB == nil || gotSlug != "bb" {
		t.Fatalf("SessionDB(bb session, aa DB missing) = (%v, %q), want (bb DB, \"bb\")", gotDB, gotSlug)
	}
	var login string
	if err := gotDB.QueryRow("SELECT login FROM users WHERE role = 'owner'").Scan(&login); err != nil {
		t.Fatal(err)
	}
	if login != "admin-b" {
		t.Fatalf("resolved DB admin login = %q, want %q", login, "admin-b")
	}

	// An unknown token with a broken tenant DB is still "no live
	// session", not an error.
	unknown := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if gotDB, gotSlug, err := reg.SessionDB(unknown); err != nil || gotDB != nil || gotSlug != "" {
		t.Fatalf("SessionDB(unknown token, aa DB missing) = (%v, %q, %v), want (nil, \"\", nil)", gotDB, gotSlug, err)
	}
}

// TestRegistryRefusesCachedHandleAfterDeactivation (MT3 fix round 1,
// finding 3): a tenant deactivated after its handle was cached must be
// refused by DB() — the cached handle is revalidated against the
// tenants table on every call, so a fresh login cannot succeed.
func TestRegistryRefusesCachedHandleAfterDeactivation(t *testing.T) {
	sysdb := openTestSystemDB(t)
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "Tenant A", "aa", "default", "admin-a", "pass-a"); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	if _, err := reg.DB("aa"); err != nil {
		t.Fatal(err)
	}
	if _, err := sysdb.Exec("UPDATE tenants SET status = 'inactive' WHERE slug = 'aa'"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.DB("aa"); err == nil {
		t.Fatal("DB(\"aa\") succeeded after deactivation, want error")
	}
	// Reactivating restores access through the same cached handle.
	if _, err := sysdb.Exec("UPDATE tenants SET status = 'active' WHERE slug = 'aa'"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.DB("aa"); err != nil {
		t.Fatalf("DB(\"aa\") after reactivation: %v", err)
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
