package handler_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Platform polish B (owner live tour 2026-12-23): the tenant-admin
// password field is masked (type=password — verified already true in
// code, pinned here), with a confirm field the server checks, the
// page speaks «مطابع» like the rest of the platform, and the create
// section carries the #create anchor the dashboard CTA links to.
func TestPlatformTenantsFormPolish(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)
	req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/admin/tenants", nil)
	req.AddCookie(cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	for _, want := range []string{
		"إدارة المطابع", `id="create"`,
		`<input type="password" name="admin_password" autocomplete="new-password"`,
		`<input type="password" name="admin_password_confirm" autocomplete="new-password"`,
		`data-slug-suggest`, `data-password-toggle`,
		`<script src="/static/live.js" defer></script>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("tenants page lacks %q", want)
		}
	}
	for _, banned := range []string{"المستأجرين", "المستأجرون", "مستأجر جديد"} {
		if strings.Contains(html, banned) {
			t.Errorf("tenants page still says %q", banned)
		}
	}
	// Mismatched confirm is rejected and creates nothing.
	csrf := adminCSRFToken(t, env.ts, cookie)
	form := url.Values{
		"name": {"Mismatch Shop"}, "slug": {"mm"}, "plan": {"default"},
		"admin_login": {"admin-mm"}, "admin_password": {"pass-mm-123"},
		"admin_password_confirm": {"different-123"}, "csrf_token": {csrf},
	}
	req, _ = http.NewRequest(http.MethodPost, env.ts.URL+"/admin/tenants", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "مش متطابقة") {
		t.Errorf("mismatch status=%d body lacks mismatch error", resp.StatusCode)
	}
	var n int
	if err := env.sysdb.QueryRow("SELECT COUNT(*) FROM tenants WHERE slug='mm'").Scan(&n); err != nil || n != 0 {
		t.Errorf("mismatched confirm created tenant (n=%d err=%v)", n, err)
	}
}
