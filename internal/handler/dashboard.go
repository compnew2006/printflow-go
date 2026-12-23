package handler

import (
	"context"
	"database/sql"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
	"printflow-go/internal/workshop"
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
// the module's path (all modules are built; الخامات والمخزون points
// at the paper catalog, /catalog/papers).
type dashboardTile struct {
	Label string
	Href  string
}

// dashboardTiles are the navigation tiles: the 15 audit-sitemap
// modules in sitemap order, plus المتابعات (Task F3),
// أوامر الشراء (Task F5), نقطة البيع (EgyPrint item 1),
// طلبات المتجر (EgyPrint item 2) and حاسبة تقطيع الفرخ
// (EgyPrint item 5).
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

// advancedTiles are hidden in simple mode (EgyPrint item 6): the
// accounting/admin screens a small shop does not need day to day.
// Hiding is display only — every route keeps its permission gate.
var advancedTiles = map[string]bool{
	"/treasury": true, "/suppliers": true, "/expenses": true,
	"/costs": true, "/assets": true, "/employees": true,
	"/activity": true, "/reports": true, "/users": true,
	"/purchase-orders": true, "/settings": true,
}

// superAdminTiles: the system account manages print shops, it has
// no shop of its own — tenant section links would all dead-end on
// the tenant-only guard (owner report 2026-12-14).
var superAdminTiles = []dashboardTile{
	{"إدارة المطابع", "/admin/tenants"},
	{"لوحة التحكم", "/"},
}

func tilesFor(user *auth.User, simple bool) []dashboardTile {
	if user.Role == "super_admin" {
		return superAdminTiles
	}
	return visibleTiles(simple)
}

func visibleTiles(simple bool) []dashboardTile {
	if !simple {
		return dashboardTiles
	}
	var out []dashboardTile
	for _, t := range dashboardTiles {
		if !advancedTiles[t.Href] {
			out = append(out, t)
		}
	}
	return out
}

// dashboardKPIs returns the 4 KPI cards computed from the tenant DB
// (Task 38: the tables exist now, so the honest zeros are replaced
// by real aggregates):
//
//   - مبيعات النهاردة: today's finalised invoice lines (server-local
//     day), branch-scoped unless branches.cross.
//   - أوامر شغل الشهر: work orders created this server-local month,
//     branch-scoped likewise.
//   - مستحقات العملاء: the reconciled customer debt tenant-wide
//     (store.TotalCustomerDebt cross-branch: opening + finalised
//     grands − payments, sum of positive per-customer balances) —
//     tenant-wide by design, exactly the customers-list total debt
//     a cross-branch viewer sees; a reconciled-credit customer never
//     offsets another's debt.
//   - تنبيهات نقص المخزون: branch_stock rows at qty 0 in scope (no
//     reorder threshold exists in the schema, so "out of stock" is
//     the honest alert; inventing a threshold would fake it).
//
// Pricing cards (sales, outstanding) are masked as "—" for roles
// that may not see pricing (workshop/designer). A query failure —
// e.g. a super-admin session whose system DB has no tenant tables —
// renders "—" for that card, never a faked 0 and never a 500.
// Money cards carry the tenant's configured currency symbol beside
// the amount (owner round 2026-12-23: bare amounts although the
// shop currency is set); count cards stay bare.
func dashboardKPIs(sqldb *sql.DB, user *auth.User, sc store.BranchScope, hideAmounts bool, currencySymbol string) []kpiCard {
	branch := func(col string) (string, []any) {
		if sc.CrossBranch {
			return "", nil
		}
		return " AND " + col + " = ?", []any{sc.BranchID}
	}
	moneyCard := func(label, query string, args ...any) kpiCard {
		if hideAmounts {
			return kpiCard{Label: label, Value: "•••"}
		}
		if !workshop.CanSeePricing(user.Role) {
			return kpiCard{Label: label, Value: "—"}
		}
		var v int64
		if err := sqldb.QueryRow(query, args...).Scan(&v); err != nil {
			log.Printf("dashboard KPI %s: %v", label, err)
			return kpiCard{Label: label, Value: "—"}
		}
		return kpiCard{Label: label, Value: money.Piaster(v).String() + " " + currencySymbol}
	}
	// moneyValueCard is moneyCard for a figure computed by the store
	// (the receivables total shares TotalCustomerDebt's definition
	// instead of duplicating its SQL here).
	moneyValueCard := func(label string, value func() (money.Piaster, error)) kpiCard {
		if hideAmounts {
			return kpiCard{Label: label, Value: "•••"}
		}
		if !workshop.CanSeePricing(user.Role) {
			return kpiCard{Label: label, Value: "—"}
		}
		v, err := value()
		if err != nil {
			log.Printf("dashboard KPI %s: %v", label, err)
			return kpiCard{Label: label, Value: "—"}
		}
		return kpiCard{Label: label, Value: v.String() + " " + currencySymbol}
	}
	countCard := func(label, query string, args ...any) kpiCard {
		var v int64
		if err := sqldb.QueryRow(query, args...).Scan(&v); err != nil {
			log.Printf("dashboard KPI %s: %v", label, err)
			return kpiCard{Label: label, Value: "—"}
		}
		return kpiCard{Label: label, Value: fmt.Sprintf("%d", v)}
	}
	salesWhere, salesArgs := branch("i.branch_id")
	ordersWhere, ordersArgs := branch("branch_id")
	stockWhere, stockArgs := branch("branch_id")
	return []kpiCard{
		// Sales today is net of discount (D5), per invoice like
		// InvoiceTotals: gross - RoundHalfUp(gross*discount_pct,100)
		// plus any stored POS fee, before VAT, converted to base
		// currency per invoice at its snapshot rate (migration 052;
		// the +500000/1000000 mirrors money.ConvertMinor, exact for
		// the non-negative net). salesWhere filters i.branch_id
		// inside.
		moneyCard("مبيعات النهاردة",
			`SELECT COALESCE(SUM(((gross - (gross * discount_pct + 50) / 100 + fee_amount) * exchange_rate_micro + 500000) / 1000000),0) FROM (
			   SELECT SUM(l.qty * l.unit_price) AS gross, i.discount_pct AS discount_pct,
			          i.fee_amount AS fee_amount, i.exchange_rate_micro AS exchange_rate_micro
			   FROM invoice_lines l
			   JOIN invoices i ON i.id = l.invoice_id
			   WHERE i.status = 'finalised'
			     AND date(i.created_at,'localtime') = date('now','localtime')`+salesWhere+`
			   GROUP BY i.id, i.discount_pct, i.fee_amount, i.exchange_rate_micro)`,
			salesArgs...),
		countCard("أوامر شغل الشهر",
			`SELECT COUNT(*) FROM orders
			 WHERE strftime('%Y-%m',created_at,'localtime') = strftime('%Y-%m','now','localtime')`+ordersWhere,
			ordersArgs...),
		moneyValueCard("مستحقات العملاء", func() (money.Piaster, error) {
			// Tenant-wide by design: cross-branch scope regardless
			// of the viewer's own branch scope.
			st := store.NewStore(sqldb, limits.Limits{})
			return st.TotalCustomerDebt(context.Background(), store.BranchScope{CrossBranch: true})
		}),
		countCard("تنبيهات نقص المخزون",
			`SELECT COUNT(*) FROM branch_stock WHERE qty = 0`+stockWhere,
			stockArgs...),
	}
}

// renderDashboard renders the dashboard shell for userName with the
// per-session CSRF token in the layout's logout form. EgyPrint
// item 6 adds: the user's simple-mode/hide-amounts prefs (tiles +
// KPI masking), the derived setup checklist, and the recurring-
// obligations reminder count. A prefs/checklist/obligations query
// failure degrades to defaults/empty, never a 500 — the dashboard
// must always open.
//
// Permission gating (PR #142 review): a checklist step is shown
// only when the user holds the permission that gates its target
// screen (ChecklistItem.Screen/Operation), and in simple mode the
// advanced steps (treasury/users — the same advancedTiles set the
// tiles hide) are suppressed too, so simple mode never re-links an
// advanced screen through the checklist. The obligations banner
// shows only with expenses.view (the permission that gates
// /obligations) and counts only obligations inside the caller's
// branch scope. Permission-check errors fail closed (step/banner
// hidden), matching auth.HasPermission.
func renderDashboard(w http.ResponseWriter, sqldb *sql.DB, user *auth.User, csrfToken string, sc store.BranchScope) {
	ctx := context.Background()
	st := store.NewStore(sqldb, limits.Limits{})
	prefs, err := st.GetUserPrefs(ctx, user.ID)
	if err != nil {
		log.Printf("dashboard prefs: %v", err)
	}
	allChecklist, err := st.SetupChecklist(ctx)
	if err != nil {
		log.Printf("dashboard checklist: %v", err)
	}
	if user.Role == "super_admin" {
		allChecklist = nil
	}
	var checklist []store.ChecklistItem
	checklistDone := 0
	for _, item := range allChecklist {
		if prefs.SimpleMode && advancedTiles[item.Href] {
			continue
		}
		if ok, err := auth.HasPermission(sqldb, user, item.Screen, item.Operation); err != nil || !ok {
			if err != nil {
				log.Printf("dashboard checklist permission %s.%s: %v", item.Screen, item.Operation, err)
			}
			continue
		}
		checklist = append(checklist, item)
		if item.Done {
			checklistDone++
		}
	}
	dueObligations := 0
	if ok, err := auth.HasPermission(sqldb, user, "expenses", "view"); err != nil {
		log.Printf("dashboard obligations permission: %v", err)
	} else if ok {
		if obligations, err := st.ListObligations(ctx, sc, time.Now()); err != nil {
			log.Printf("dashboard obligations: %v", err)
		} else {
			for _, o := range obligations {
				if o.DueSoon || o.Overdue {
					dueObligations++
				}
			}
		}
	}
	// Configured currency symbol for the money KPI cards; a read
	// failure (e.g. super-admin system DB) degrades to the default
	// symbol, display only — same rule as currencySymbolFor.
	currencySymbol := store.DefaultCurrencySymbol
	if o, err := st.OrgSettings(ctx); err == nil && o.CurrencySymbol != "" {
		currencySymbol = o.CurrencySymbol
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = dashboardTemplate.ExecuteTemplate(w, "layout", struct {
		Title          string
		Name           string
		CSRFToken      string
		KPIs           []kpiCard
		Tiles          []dashboardTile
		SimpleMode     bool
		HideAmounts    bool
		Checklist      []store.ChecklistItem
		ChecklistDone  int
		DueObligations int
		IsSuperAdmin   bool
		PlatformKPIs   []kpiCard
		PlatformShops  int
	}{
		Title:          "لوحة التحكم",
		Name:           user.Name,
		CSRFToken:      csrfToken,
		KPIs:           dashboardKPIs(sqldb, user, sc, prefs.HideAmounts, currencySymbol),
		Tiles:          tilesFor(user, prefs.SimpleMode),
		IsSuperAdmin:   user.Role == "super_admin",
		PlatformKPIs:   platformKPIs(sqldb, user),
		PlatformShops:  platformShopCount(sqldb, user),
		SimpleMode:     prefs.SimpleMode,
		HideAmounts:    prefs.HideAmounts,
		Checklist:      checklist,
		ChecklistDone:  checklistDone,
		DueObligations: dueObligations,
	})
}

// platformKPIs is the super-admin overview: shop counts by status
// and plan count from the system DB — never tenant sales/orders/
// receivables (owner report 2026-12-14). Tenant users get nil.
func platformKPIs(sqldb *sql.DB, user *auth.User) []kpiCard {
	if user.Role != "super_admin" {
		return nil
	}
	count := func(q string) string {
		var n int
		if err := sqldb.QueryRow(q).Scan(&n); err != nil {
			log.Printf("platform kpi: %v", err)
			return "—"
		}
		return fmt.Sprintf("%d", n)
	}
	return []kpiCard{
		{"المطابع كلها", count("SELECT COUNT(*) FROM tenants")},
		{"مطابع شغالة", count("SELECT COUNT(*) FROM tenants WHERE status='active'")},
		{"مطابع موقوفة", count("SELECT COUNT(*) FROM tenants WHERE status='suspended'")},
		{"الخطط", count("SELECT COUNT(*) FROM plans")},
	}
}

// platformShopCount is the tenant count behind the zero-tenant
// first-run empty state; -1 (unknown / tenant user) never shows it.
func platformShopCount(sqldb *sql.DB, user *auth.User) int {
	if user.Role != "super_admin" {
		return -1
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM tenants").Scan(&n); err != nil {
		log.Printf("platform shop count: %v", err)
		return -1
	}
	return n
}
