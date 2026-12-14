package handler_test

import (
	"bytes"
	"database/sql"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

func newOrgSettingsServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /settings", srv.OrgSettingsPage)
	mux.HandleFunc("POST /settings", srv.OrgSettingsUpdate)
	mux.HandleFunc("GET /settings/logo", srv.OrgLogoImage)
	mux.HandleFunc("GET /shop/{slug}", srv.ShopPage)
	mux.HandleFunc("GET /shop/{slug}/logo", srv.ShopLogoImage)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// Settings page: management saves identity, it persists and renders on
// the public storefront; employee is refused; no-CSRF POST refused;
// logo upload (PNG) serves back inline.
func TestOrgSettingsPagePersistRenderAndGates(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234561", "mgr-org", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234562", "emp-org", "employee")
	ts := newOrgSettingsServer(t, sqldb)

	emp := loginAs(t, ts, "emp-org")
	if status, _, _ := getCustomers(t, ts, "/settings", emp); status != http.StatusForbidden {
		t.Fatalf("employee GET /settings = %d, want 403", status)
	}

	mgr := loginAs(t, ts, "mgr-org")
	status, body, _ := getCustomers(t, ts, "/settings", mgr)
	if status != http.StatusOK {
		t.Fatalf("GET /settings = %d; body: %s", status, body)
	}
	assertNoInline(t, body)
	csrf := extractCSRFToken(t, body)

	if status, _, _ := postCustomerForm(t, ts, "/settings", url.Values{
		"name": {"مطبعة الأركان"},
	}, mgr); status != http.StatusForbidden {
		t.Fatalf("no-CSRF POST = %d, want 403", status)
	}

	status, body, location := postCustomerForm(t, ts, "/settings", url.Values{
		"csrf_token": {csrf},
		"name":       {"مطبعة الأركان"},
		"tax_number": {"123-456-789"},
		"phone":      {"0223456789"},
		"mobile":     {"01012345678"},
		"address":    {"شارع الجمهورية، قنا"},
	}, mgr)
	if status != http.StatusSeeOther || location != "/settings?saved=1" {
		t.Fatalf("save = %d -> %q; body: %s", status, location, body)
	}
	status, body, _ = getCustomers(t, ts, "/settings", mgr)
	for _, want := range []string{"مطبعة الأركان", "123-456-789", "01012345678", "شارع الجمهورية"} {
		if !strings.Contains(body, want) {
			t.Fatalf("settings page missing %q; body: %s", want, body)
		}
	}
	// Storefront shows org identity (legacy mode slug is free-form).
	status, body, _ = getCustomers(t, ts, "/shop/test", nil)
	if status != http.StatusOK || !strings.Contains(body, "مطبعة الأركان") || !strings.Contains(body, "01012345678") {
		t.Fatalf("shop identity missing: %d; body: %s", status, body)
	}

	// Logo upload via multipart, then inline serve.
	png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{0}, 32)...)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("csrf_token", csrf)
	_ = mw.WriteField("name", "مطبعة الأركان")
	fw, _ := mw.CreateFormFile("logo", "logo.png")
	_, _ = fw.Write(png)
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/settings", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(mgr)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("logo POST = %d, want 303", resp.StatusCode)
	}
	status, body, _ = getCustomers(t, ts, "/shop/test/logo", nil)
	if status != http.StatusOK || !strings.HasPrefix(body, "\x89PNG") {
		t.Fatalf("shop logo = %d body %q", status, body[:min(8, len(body))])
	}
	_, body, _ = getCustomers(t, ts, "/shop/test", nil)
	if !strings.Contains(body, "/shop/test/logo") {
		t.Fatalf("shop page lacks logo img; body: %s", body)
	}
}
