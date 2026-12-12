package handler

import (
	"html/template"
	"net/http"

	"printflow-go/internal/templates"
)

// dashboardTemplate is the dashboard shell: layout.html (header,
// greeting, logout form, stylesheet) rendering dashboard.html's
// "content" (KPI cards + navigation tiles). Parsed once at startup;
// a malformed embedded template is a build-time bug, hence Must.
var dashboardTemplate = template.Must(
	template.New("dashboard").Parse(templates.LayoutHTML + templates.DashboardHTML),
)

// kpiCard is one dashboard KPI card. Value is pre-formatted for
// display (money cards will format piasters when their stage lands).
type kpiCard struct {
	Label string
	Value string
}

// dashboardTile is one navigation tile: an Arabic label linking to
// the module's planned path. The targets 404 until their stages
// build them — that is expected for this shell, not a regression.
type dashboardTile struct {
	Label string
	Href  string
}

// dashboardTiles are the 15 navigation tiles, one per module from
// the audit sitemap, in sitemap order.
var dashboardTiles = []dashboardTile{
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

// dashboardKPIs returns the 4 KPI cards. Data honesty rule: the
// underlying tables do not exist in the tenant schema yet, so every
// card renders an honest 0 and NO query is issued — querying a
// nonexistent table would 500 the dashboard, and inventing a number
// would fake data. Each stage that creates the table replaces its
// card's 0 with a real aggregate computed from the tenant DB:
//
//   - مبيعات النهاردة (today's sales): Stage 3 (work orders/invoices)
//     populates this from the invoices table.
//   - أوامر شغل الشهر (this month's work orders): Stage 3 populates
//     this from the work-orders table.
//   - مستحقات العملاء (customers' outstanding balances): Stage 5
//     (customers/treasury) populates this from customer balances.
//   - تنبيهات نقص المخزون (low-stock alerts): Stage 3 Task 14
//     (papers/branch_stock) populates this from branch stock.
func dashboardKPIs() []kpiCard {
	return []kpiCard{
		{Label: "مبيعات النهاردة", Value: "0"},     // Stage 3: invoices
		{Label: "أوامر شغل الشهر", Value: "0"},     // Stage 3: work orders
		{Label: "مستحقات العملاء", Value: "0"},     // Stage 5: customer balances
		{Label: "تنبيهات نقص المخزون", Value: "0"}, // Stage 3 Task 14: branch stock
	}
}

// renderDashboard renders the dashboard shell for userName with the
// per-session CSRF token in the layout's logout form.
func renderDashboard(w http.ResponseWriter, userName, csrfToken string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = dashboardTemplate.ExecuteTemplate(w, "layout", struct {
		Title     string
		Name      string
		CSRFToken string
		KPIs      []kpiCard
		Tiles     []dashboardTile
	}{
		Title:     "لوحة التحكم",
		Name:      userName,
		CSRFToken: csrfToken,
		KPIs:      dashboardKPIs(),
		Tiles:     dashboardTiles,
	})
}
