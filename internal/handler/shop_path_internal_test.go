package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/tenant"
)

// TestShopPathLegacyVsRegistrySlug: "legacy" is substituted only in
// legacy single-DB mode (Reg == nil, where ShopPage serves any
// slug). In registry mode an empty slug (no live session) or the
// reserved "system" slug (super-admin session) has no storefront,
// so shopPath returns "" and the inbox hides the link section
// instead of advertising /shop/legacy or /shop/system, neither of
// which resolves to a tenant there.
func TestShopPathLegacyVsRegistrySlug(t *testing.T) {
	req := func(cookie string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/storefront-requests", nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
		}
		return r
	}

	legacy := &Server{}
	if got := legacy.shopPath(req("")); got != "/shop/legacy" {
		t.Fatalf("legacy shopPath = %q, want /shop/legacy", got)
	}

	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	registry := &Server{Reg: tenant.NewRegistry(sysdb, t.TempDir())}

	if got := registry.shopPath(req("")); got != "" {
		t.Fatalf("registry shopPath without session cookie = %q, want \"\" (section hidden)", got)
	}
	if got := registry.shopPath(req("no-such-session")); got != "" {
		t.Fatalf("registry shopPath with unknown session (empty slug) = %q, want \"\" (section hidden)", got)
	}

	// A live super-admin session resolves to the reserved "system"
	// slug, which is not a tenant storefront.
	if _, err := sysdb.Exec(
		"INSERT INTO super_admins (public_id, login, password_hash, must_change) VALUES (?, ?, ?, 0)",
		"0123456789abcdef01234567", "superadmin", "unused-hash",
	); err != nil {
		t.Fatal(err)
	}
	if _, err := sysdb.Exec(
		`INSERT INTO sessions (user_id, token_hash, csrf_token, tenant_slug, expires_at)
		 VALUES ((SELECT id FROM super_admins WHERE login = 'superadmin'), ?, '', 'system', ?)`,
		auth.HashSessionToken("raw-system-token"),
		time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano),
	); err != nil {
		t.Fatal(err)
	}
	if got := registry.shopPath(req("raw-system-token")); got != "" {
		t.Fatalf("registry shopPath for system session = %q, want \"\" (section hidden)", got)
	}
}
