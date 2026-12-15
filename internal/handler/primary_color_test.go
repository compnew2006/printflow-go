package handler_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
	"printflow-go/internal/store"
)

// Primary colour over HTTP: appearance page offers presets + custom
// picker, POST persists (preset, custom, reset), a too-light custom
// colour is a 422 Arabic refusal, the tenant CSS is served for the
// session/shop/portal surfaces, and rendered pages link it.
func newPrimaryColorServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /settings/appearance", srv.SettingsAppearancePage)
	mux.HandleFunc("POST /settings/appearance", srv.SettingsAppearanceUpdate)
	mux.HandleFunc("GET /settings/numbering", srv.SettingsNumberingPage)
	mux.HandleFunc("GET /theme/primary.css", srv.PrimaryColorCSS)
	mux.HandleFunc("GET /shop/{slug}", srv.ShopPage)
	mux.HandleFunc("GET /shop/{slug}/primary.css", srv.ShopPrimaryColorCSS)
	mux.HandleFunc("GET /customers/{publicID}", srv.CustomerProfile)
	mux.HandleFunc("POST /customers/{publicID}/portal-token", srv.PortalTokenIssue)
	mux.HandleFunc("GET /p/{token}", srv.PortalPage)
	mux.HandleFunc("GET /p/{token}/primary.css", srv.PortalPrimaryColorCSS)
	mux.HandleFunc("GET /r/{token}", srv.StorefrontRequestPage)
	mux.HandleFunc("GET /r/{token}/primary.css", srv.StorefrontRequestPrimaryColorCSS)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func TestPrimaryColorAppearanceFlow(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234591", "mgr-color", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234592", "emp-color", "employee")
	ts := newPrimaryColorServer(t, sqldb)

	// Employee cannot save (same gate as appearance).
	emp := loginAs(t, ts, "emp-color")
	if status, _, _ := getCustomers(t, ts, "/settings/appearance", emp); status != http.StatusForbidden {
		t.Fatalf("employee GET appearance = %d, want 403", status)
	}

	mgr := loginAs(t, ts, "mgr-color")
	status, body, _ := getCustomers(t, ts, "/settings/appearance", mgr)
	if status != http.StatusOK {
		t.Fatalf("GET appearance = %d; body: %s", status, body)
	}
	assertNoInline(t, body)
	for _, want := range []string{
		`href="/theme/primary.css"`, // shell head injection
		`name="primary_preset"`, `value="#0b6e4f"`, `value="#1d4ed8"`,
		`value="#c2410c"`, `value="custom"`,
		`type="color"`, `name="primary_custom"`,
		`name="primary_reset"`, `data-primary-preview`,
		`src="/static/live.js"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("appearance page missing %s; body: %s", want, body)
		}
	}
	csrf := extractCSRFToken(t, body)

	// Preset save persists + theme in the same POST still works.
	status, body, location := postCustomerForm(t, ts, "/settings/appearance", url.Values{
		"csrf_token": {csrf}, "theme_default": {"dark"}, "primary_preset": {"#1d4ed8"},
	}, mgr)
	if status != http.StatusSeeOther || location != "/settings/appearance?saved=1" {
		t.Fatalf("preset save = %d -> %q; body: %s", status, location, body)
	}
	_, body, _ = getCustomers(t, ts, "/settings/appearance", mgr)
	if !strings.Contains(body, `value="#1d4ed8" checked`) {
		t.Fatalf("appearance does not show stored blue checked; body: %s", body)
	}
	// Session CSS carries the override vars (light + dark).
	status, css, header := getCustomers(t, ts, "/theme/primary.css", mgr)
	_ = header
	if status != http.StatusOK || !strings.Contains(css, "--color-accent:#1d4ed8") ||
		!strings.Contains(css, ".app-shell.theme-dark") {
		t.Fatalf("GET /theme/primary.css = %d; css: %s", status, css)
	}
	// Another authenticated page links the tenant CSS too.
	_, body, _ = getCustomers(t, ts, "/settings/numbering", mgr)
	if !strings.Contains(body, `href="/theme/primary.css"`) {
		t.Fatalf("numbering page missing primary.css link; body: %s", body)
	}
	// Public shop links its slug-scoped CSS and it serves blue.
	_, shopBody, _ := getWithCookies(t, ts, "/shop/legacy")
	if !strings.Contains(shopBody, `href="/shop/legacy/primary.css"`) {
		t.Fatalf("shop page missing primary.css link; body: %s", shopBody)
	}
	status, css, _ = getPortal(t, ts, "/shop/legacy/primary.css")
	if status != http.StatusOK || !strings.Contains(css, "--color-accent:#1d4ed8") {
		t.Fatalf("GET /shop/legacy/primary.css = %d; css: %s", status, css)
	}

	// Custom colour save.
	status, body, _ = postCustomerForm(t, ts, "/settings/appearance", url.Values{
		"csrf_token": {csrf}, "theme_default": {"light"},
		"primary_preset": {"custom"}, "primary_custom": {"#7C2D12"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("custom save = %d; body: %s", status, body)
	}
	_, css, _ = getCustomers(t, ts, "/theme/primary.css", mgr)
	if !strings.Contains(css, "--color-accent:#7c2d12") {
		t.Fatalf("custom colour not in CSS: %s", css)
	}

	// Light yellow custom is accepted and the on-accent text
	// flips dark automatically (never faded white on yellow).
	status, body, _ = postCustomerForm(t, ts, "/settings/appearance", url.Values{
		"csrf_token": {csrf}, "theme_default": {"light"},
		"primary_preset": {"custom"}, "primary_custom": {"#facc15"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("yellow custom = %d; body: %s", status, body)
	}
	_, css, _ = getCustomers(t, ts, "/theme/primary.css", mgr)
	if !strings.Contains(css, "--color-accent:#facc15") ||
		strings.Contains(css, "--color-on-accent:#ffffff") {
		t.Fatalf("yellow CSS must carry dark on-accent: %s", css)
	}

	// Malformed custom: 422, stored value kept.
	status, body, _ = postCustomerForm(t, ts, "/settings/appearance", url.Values{
		"csrf_token": {csrf}, "theme_default": {"light"},
		"primary_preset": {"custom"}, "primary_custom": {"not-a-color"},
	}, mgr)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("malformed custom = %d; body: %s", status, body)
	}
	_, css, _ = getCustomers(t, ts, "/theme/primary.css", mgr)
	if !strings.Contains(css, "--color-accent:#facc15") {
		t.Fatalf("refused colour replaced stored one: %s", css)
	}

	// Reset back to the default green.
	status, body, _ = postCustomerForm(t, ts, "/settings/appearance", url.Values{
		"csrf_token": {csrf}, "primary_reset": {"1"},
	}, mgr)
	if status != http.StatusSeeOther {
		t.Fatalf("reset = %d; body: %s", status, body)
	}
	_, css, _ = getCustomers(t, ts, "/theme/primary.css", mgr)
	if !strings.Contains(css, "--color-accent:#0b6e4f") {
		t.Fatalf("reset did not restore green: %s", css)
	}

	// Portal surface: page links token-scoped CSS, CSS serves.
	seed := seedPortalCustomer(t, sqldb, "عميل اللون", "كروت", 1, 10000, 5000)
	token := issuePortalToken(t, ts, mgr, seed.customer.PublicID)
	status, body, _ = getPortal(t, ts, "/p/"+token)
	if status != http.StatusOK || !strings.Contains(body, `href="/p/`+token+`/primary.css"`) {
		t.Fatalf("portal page = %d missing primary.css link; body: %s", status, body)
	}
	status, css, _ = getPortal(t, ts, "/p/"+token+"/primary.css")
	if status != http.StatusOK || !strings.Contains(css, "--color-accent:#0b6e4f") {
		t.Fatalf("portal primary.css = %d; css: %s", status, css)
	}
	// Bad token: generic refusal, no CSS leak.
	if status, _, _ := getPortal(t, ts, "/p/"+strings.Repeat("0", 64)+"/primary.css"); status == http.StatusOK {
		t.Fatal("bad portal token served primary.css")
	}

	// Scoped storefront-request surface: page links its
	// token-scoped CSS and the CSS serves; bad token refused.
	_, _, raw, err := portalStore(sqldb).CreateStorefrontRequest(
		context.Background(), store.StorefrontInput{
			Name: "عميل اللون", Phone: "01012345678", BranchID: 1,
			WorkType: store.StorefrontWorkTypes[0], Description: "فلاير",
			Qty: 100, NeededBy: "2099-01-10",
		})
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ = getPortal(t, ts, "/r/"+raw)
	if status != http.StatusOK || !strings.Contains(body, `href="/r/`+raw+`/primary.css"`) {
		t.Fatalf("scoped request page = %d missing primary.css link; body: %s", status, body)
	}
	status, css, _ = getPortal(t, ts, "/r/"+raw+"/primary.css")
	if status != http.StatusOK || !strings.Contains(css, "--color-accent:#0b6e4f") {
		t.Fatalf("scoped request primary.css = %d; css: %s", status, css)
	}
	if status, _, _ := getPortal(t, ts, "/r/"+strings.Repeat("0", 64)+"/primary.css"); status == http.StatusOK {
		t.Fatal("bad request token served primary.css")
	}
}
