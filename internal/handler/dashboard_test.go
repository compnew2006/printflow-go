package handler_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestDashboardRequiresAuth is Task 9's acceptance test: GET / without
// a session renders the public landing page (2026-12-24; the
// dashboard itself never leaks); with a valid session it renders the
// dashboard shell (لوحة التحكم) with the 4 KPI cards, all 16
// navigation tiles (label + href), the external stylesheet link, and
// the logout form carrying the per-session CSRF token.
func TestDashboardRequiresAuth(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newTestServer(t, sqldb)
	defer ts.Close()

	// Anonymous GET / -> 200 landing page, no dashboard content.
	resp, err := noRedirectClient().Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("anonymous GET / status = %d, want 200 landing; body: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "landing-page") {
		t.Fatalf("anonymous GET / is not the landing page:\n%s", body)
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
	// the money cards read 0.00 جنيه (configured symbol) and the count cards read 0.
	if n := strings.Count(html, `class="kpi-value">0.00 جنيه<`); n != 2 {
		t.Errorf("dashboard has %d zero money KPI values, want 2:\n%s", n, html)
	}
	if n := strings.Count(html, `class="kpi-value">0<`); n != 2 {
		t.Errorf("dashboard has %d zero count KPI values, want 2:\n%s", n, html)
	}

	// All 23 navigation tiles (15 audit modules + المتابعات, Task F3,
	// + أوامر الشراء, Task F5, + نقطة البيع, EgyPrint item 1,
	// + طلبات المتجر, EgyPrint item 2, + حاسبة تقطيع الفرخ,
	// EgyPrint item 5), label + module href. Every target is a
	// real route; الخامات والمخزون points at the paper catalog
	// (/catalog/papers) — it used to link /products, a 404.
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
		{"الخامات والمخزون", "/catalog/papers"},
		{"الأصول الثابتة", "/assets"},
		{"الموظفون والمرتبات", "/employees"},
		{"سجل النشاط", "/activity"},
		{"التقارير", "/reports"},
		{"المستخدمون والصلاحيات", "/users"},
		{"المتابعات", "/follow-ups"},
		{"أوامر الشراء", "/purchase-orders"},
		{"نقطة البيع", "/pos"},
		{"طلبات المتجر", "/storefront-requests"},
		{"حاسبة تقطيع الفرخ", "/sheet-cut-calculator"},
		{"تقويم التركيب", "/installation-calendar"},
		{"الالتزامات المتكررة", "/obligations"},
		{"إعدادات المنظمة", "/settings"},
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
		`class="kpi-value">1243.51 جنيه<`, // مبيعات النهاردة (finalised only)
		`class="kpi-value">1<`,            // أوامر شغل الشهر / تنبيهات نقص المخزون
		`class="kpi-value">1500.00 جنيه<`, // مستحقات العملاء (positive only)
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboard lacks KPI %q:\n%s", want, html)
		}
	}
	if n := strings.Count(html, `class="kpi-value">1<`); n != 2 {
		t.Errorf("dashboard has %d KPI values of 1, want 2 (orders + stock alerts):\n%s", n, html)
	}
}

// TestDashboardReceivablesReconciledTenantWide: مستحقات العملاء is
// the reconciled debt (opening + finalised grands − payments, sum
// of positive per-customer balances), tenant-wide by design — a
// branch-scoped management viewer (pricing visible, no
// branches.cross) still sees the cross-branch total, exactly the
// customers-list total debt for a cross-branch viewer. Drafts and
// reconciled-credit customers do not count.
func TestDashboardReceivablesReconciledTenantWide(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234524", "mgr-recv", "management") // branch 1, no branches.cross
	seed := []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
		// Customer A: opening 70.00 + branch-2 grand 570.00
		// (subtotal 500.00) − payment 140.00 = 500.00 reconciled.
		`INSERT INTO customers (id, public_id, name, balance) VALUES (1, 'recvcus00000000000000001', 'مدين', 7000)`,
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, branch_id)
		 VALUES (1, 'recvinv00000000000000001', '301', 1, 'finalised', 1, 2)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (1, 'شغل فرع تاني', 1, 50000, 50000, 2)`,
		`INSERT INTO payments (public_id, invoice_id, amount, method, branch_id)
		 VALUES ('recvpay00000000000000001', 1, 14000, 'cash', 2)`,
		// A draft never counts.
		`INSERT INTO invoices (id, public_id, customer_id, status, created_by, branch_id)
		 VALUES (2, 'recvinv00000000000000002', 1, 'draft', 1, 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (2, 'مسودة', 1, 99900, 99900, 1)`,
		// Customer B: opening credit only — excluded, no offset.
		`INSERT INTO customers (id, public_id, name, balance) VALUES (2, 'recvcus00000000000000002', 'دائن', -5000)`,
		// Customer C: opening 25.00, no invoices.
		`INSERT INTO customers (id, public_id, name, balance) VALUES (3, 'recvcus00000000000000003', 'افتتاحي', 2500)`,
	}
	for _, q := range seed {
		if _, err := sqldb.Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	ts := newTestServer(t, sqldb)
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.AddCookie(loginAs(t, ts, "mgr-recv"))
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	// Receivables = 500.00 + 25.00 = 525.00 (tenant-wide, reconciled).
	if !strings.Contains(string(body), `class="kpi-value">525.00 جنيه<`) {
		t.Fatalf("dashboard receivables missing reconciled tenant-wide 525.00; body: %s", body)
	}
}

// TestSuperAdminDashboardIsPlatformOverview: the platform owner's
// dashboard shows shop counts and tenant management only — never
// tenant sales/orders/receivables KPIs or tenant section tiles
// (owner reports 2026-12-14).
func TestSuperAdminDashboardIsPlatformOverview(t *testing.T) {
	env := newTenantEnv(t)
	cookie := loginSuperAdmin(t, env.ts)
	req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/", nil)
	req.AddCookie(cookie)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("super-admin GET / status=%d body=%s", resp.StatusCode, html)
	}
	for _, want := range []string{"حساب الإدارة العامة", "المطابع كلها", "مطابع شغالة", "مطابع موقوفة", `href="/admin/tenants"`} {
		if !strings.Contains(html, want) {
			t.Errorf("platform dashboard lacks %q", want)
		}
	}
	for _, banned := range []string{"مبيعات النهاردة", "أوامر شغل الشهر", "مستحقات العملاء", `href="/pos"`, `href="/customers"`, `href="/work-orders"`} {
		if strings.Contains(html, banned) {
			t.Errorf("platform dashboard must not contain %q", banned)
		}
	}
}
