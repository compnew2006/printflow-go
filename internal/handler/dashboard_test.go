package handler_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestDashboardRequiresAuth is Task 9's acceptance test: GET / without
// a session redirects to /login; with a valid session it renders the
// dashboard shell (لوحة التحكم) with the 4 KPI cards, all 16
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
	// KPI values are real aggregates (Task 38): on an empty tenant DB
	// the money cards read 0.00 and the count cards read 0.
	if n := strings.Count(html, `class="kpi-value">0.00<`); n != 2 {
		t.Errorf("dashboard has %d zero money KPI values, want 2:\n%s", n, html)
	}
	if n := strings.Count(html, `class="kpi-value">0<`); n != 2 {
		t.Errorf("dashboard has %d zero count KPI values, want 2:\n%s", n, html)
	}

	// All 17 navigation tiles (15 audit modules + المتابعات, Task F3,
	// + أوامر الشراء, Task F5), label + planned module href. The tile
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
		{"المتابعات", "/follow-ups"},
		{"أوامر الشراء", "/purchase-orders"},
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

// TestDashboardKPIsAreReal (Task 38 parked minor): the 4 KPI cards
// read the tenant DB — today's finalised sales, this month's work
// orders, customers' outstanding balances, out-of-stock branch
// papers — instead of the honest zeros from before their tables
// existed. Draft invoices and negative balances do not count.
func TestDashboardKPIsAreReal(t *testing.T) {
	sqldb := openTestDB(t)
	seed := []string{
		`INSERT INTO invoices (id, public_id, number, status, created_by, branch_id)
		 VALUES (1, 'kpiinv000000000000000001', '1', 'finalised', 1, 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (1, 'فلاير', 1, 124351, 124351, 1)`,
		`INSERT INTO invoices (id, public_id, status, created_by, branch_id)
		 VALUES (2, 'kpiinv000000000000000002', 'draft', 1, 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (2, 'مسودة', 1, 99900, 99900, 1)`,
		`INSERT INTO orders (public_id, stage_id, branch_id) VALUES ('kpiord000000000000000001', 1, 1)`,
		`INSERT INTO customers (public_id, name, balance) VALUES ('kpicus000000000000000001', 'مدين', 150000)`,
		`INSERT INTO customers (public_id, name, balance) VALUES ('kpicus000000000000000002', 'دائن', -5000)`,
		`INSERT INTO papers (id, public_id, kind, gsm, width_mm, height_mm, price_per_sheet)
		 VALUES (1, 'kpipap000000000000000001', 'كوشيه', 150, 700, 1000, 600)`,
		`INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (1, 1, 0)`,
	}
	for _, q := range seed {
		if _, err := sqldb.Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	ts := newTestServer(t, sqldb)
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(loginSession(t, ts))
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	for _, want := range []string{
		`class="kpi-value">1243.51<`, // مبيعات النهاردة (finalised only)
		`class="kpi-value">1<`,       // أوامر شغل الشهر / تنبيهات نقص المخزون
		`class="kpi-value">1500.00<`, // مستحقات العملاء (positive only)
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboard lacks KPI %q:\n%s", want, html)
		}
	}
	if n := strings.Count(html, `class="kpi-value">1<`); n != 2 {
		t.Errorf("dashboard has %d KPI values of 1, want 2 (orders + stock alerts):\n%s", n, html)
	}
}
