package handler_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// Platform polish (owner live tour 2026-12-23): the system account
// must not be offered tenant-only shell links (org settings,
// follow-ups) that dead-end on the tenant guard, the dashboard must
// not repeat the side menu as tiles, and a zero-tenant first run
// must invite creating the first shop.
func TestPlatformDashboardPolish(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)
	get := func() string {
		req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/", nil)
		req.AddCookie(cookie)
		resp, err := noRedirectClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET / status=%d body=%s", resp.StatusCode, body)
		}
		return string(body)
	}
	html := get()
	for _, banned := range []string{`href="/settings"`, `href="/follow-ups"`, `class="tile-grid"`} {
		if strings.Contains(html, banned) {
			t.Errorf("platform dashboard must not contain %q", banned)
		}
	}
	if !strings.Contains(html, `kpi-grid kpi-grid--platform`) {
		t.Errorf("platform KPI grid lacks fixed-column class")
	}
	if strings.Contains(html, "لسه مفيش مطابع") {
		t.Errorf("zero-shop empty state shown while shops exist")
	}
	// Tenant accounts keep their shell links.
	tdb, err := env.reg.DB("aa")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tdb.Exec("UPDATE users SET must_change = 0"); err != nil {
		t.Fatal(err)
	}
	tenantCookie := loginSessionSlug(t, env.ts, "aa", "admin-a", "pass-a")
	req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/", nil)
	req.AddCookie(tenantCookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	tbody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{`href="/settings"`, `href="/follow-ups"`, `class="tile-grid"`} {
		if !strings.Contains(string(tbody), want) {
			t.Errorf("tenant dashboard lost %q", want)
		}
	}
	// Zero tenants: guided empty state with a create CTA.
	if _, err := env.sysdb.Exec("DELETE FROM tenants"); err != nil {
		t.Fatal(err)
	}
	html = get()
	for _, want := range []string{"لسه مفيش مطابع", "إنشاء أول مطبعة", `href="/admin/tenants#create"`} {
		if !strings.Contains(html, want) {
			t.Errorf("zero-tenant dashboard lacks %q", want)
		}
	}
}
