package handler_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestDashboardRequiresAuth is Task 9's acceptance test: GET / without
// a session redirects to /login; with a valid session it renders the
// dashboard shell (لوحة التحكم) with the 4 KPI cards, all 15
// navigation tiles (label + href), the external stylesheet link, and
// the logout form carrying the per-session CSRF token.
func TestDashboardRequiresAuth(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	// Anonymous GET / -> 302 Location: /login, no dashboard content.
	resp, err := noRedirectClient().Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("anonymous GET / status = %d, want 302; body: %s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/login" {
		t.Fatalf("anonymous GET / Location = %q, want /login", loc)
	}
	if strings.Contains(string(body), "لوحة التحكم") {
		t.Fatalf("anonymous GET / leaked the dashboard:\n%s", body)
	}

	// Authenticated GET / -> 200 dashboard.
	sessionCookie := loginSession(t, ts)
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(sessionCookie)
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated GET / status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	html := string(body)

	for _, want := range []string{
		`lang="ar" dir="rtl"`,
		"لوحة التحكم",
		`<link rel="stylesheet" href="/static/style.css">`,
		`<form method="post" action="/logout">`,
		"تسجيل الخروج",
		// The 4 KPI cards (Egyptian Arabic labels).
		"مبيعات النهاردة",
		"أوامر شغل الشهر",
		"مستحقات العملاء",
		"تنبيهات نقص المخزون",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboard body lacks %q:\n%s", want, html)
		}
	}
	if n := strings.Count(html, `class="kpi-card"`); n != 4 {
		t.Errorf("dashboard has %d KPI cards, want 4", n)
	}
	// KPI values are honest zeros until their stages land (no faked
	// numbers, no querying tables that do not exist yet).
	if n := strings.Count(html, `class="kpi-value">0<`); n != 4 {
		t.Errorf("dashboard has %d zero KPI values, want 4:\n%s", n, html)
	}

	// All 15 navigation tiles, label + planned module href. The tile
	// targets 404 until their stages build them — expected for this
	// shell, not a regression.
	tiles := []struct{ label, href string }{
		{"لوحة التحكم", "/"},
		{"أمر شغل جديد", "/work-orders/new"},
		{"تتبع أوامر الشغل", "/work-orders"},
		{"عروض الأسعار", "/quotations"},
		{"الخزينة", "/treasury"},
		{"العملاء", "/customers"},
		{"الموردون", "/suppliers"},
		{"المصروفات", "/expenses"},
		{"تكاليف شغل خارجي", "/costs"},
		{"الخامات والمخزون", "/products"},
		{"الأصول الثابتة", "/assets"},
		{"الموظفون والمرتبات", "/employees"},
		{"سجل النشاط", "/activity"},
		{"التقارير", "/reports"},
		{"المستخدمون والصلاحيات", "/users"},
	}
	if n := strings.Count(html, `class="tile"`); n != len(tiles) {
		t.Errorf("dashboard has %d tiles, want %d", n, len(tiles))
	}
	for _, tile := range tiles {
		want := `<a class="tile" href="` + tile.href + `">` + tile.label + `</a>`
		if !strings.Contains(html, want) {
			t.Errorf("dashboard lacks tile %q:\n%s", want, html)
		}
	}

	// The logout form still carries the per-session CSRF token.
	if token := extractCSRFToken(t, html); token == "" {
		t.Error("dashboard logout form has an empty csrf_token")
	}
}
