package templates

import (
	"strings"
	"testing"

	"printflow-go/static"
)

// Instinct evaluation 2026-12-14 (polish #160/#161): on mobile the
// customers table header vanished while scrolling because the table
// itself was the horizontal scroll container (display:block +
// overflow-x:auto), so the sticky thead had no vertical scrollport.
// List tables sit in a .table-wrap that scrolls both axes, keeping
// the sticky header pinned inside it.
//
// Design Group 3 (2026-12-14) widened that to every data table
// outside the print copies and the POS/storefront surfaces: the
// wrapper is the table card (border/radius/shadow, internal
// scroll, sticky header + totals foot) and is keyboard-focusable.
func TestListTablesWrappedForStickyHeader(t *testing.T) {
	pages := map[string]struct {
		html  string
		wraps int
	}{
		"customers.html":             {CustomersHTML, 1},
		"suppliers.html":             {SuppliersHTML, 2}, // suppliers + payments/adjustments ledger (053)
		"catalog.html":               {CatalogHTML, 2},   // papers + stock-movements ledger (053)
		"treasury.html":              {TreasuryHTML, 2},
		"users.html":                 {UsersHTML, 1},
		"invoices.html":              {InvoicesHTML, 1},
		"customer_profile.html":      {CustomerProfileHTML, 5},
		"quotations.html":            {QuotationsHTML, 1},
		"tracking.html":              {TrackingHTML, 1},
		"employees.html":             {EmployeesHTML, 1},
		"expenses.html":              {ExpensesHTML, 1},
		"activity.html":              {ActivityHTML, 1},
		"reports.html":               {ReportsHTML, 8},
		"obligations.html":           {ObligationsHTML, 1},
		"purchase_orders.html":       {PurchaseOrdersHTML, 1},
		"catalog_products.html":      {CatalogProductsHTML, 1},
		"installation_calendar.html": {InstallationCalendarHTML, 2},
		"org_settings.html":          {OrgSettingsHTML, 1},
		"settings_center.html":       {SettingsCenterHTML, 2},
	}
	for name, p := range pages {
		if got := strings.Count(p.html, `<div class="table-wrap" tabindex="0">`); got != p.wraps {
			t.Errorf("%s: %d .table-wrap wrappers, want %d", name, got, p.wraps)
		}
		if tables := strings.Count(p.html, "<table"); tables != p.wraps {
			t.Errorf("%s: %d tables but %d wrappers — every table must sit in its card", name, tables, p.wraps)
		}
	}
	for _, rule := range []string{
		".table-wrap {",
		"overflow: auto;",
		"max-height: 65dvh;",
		".table-wrap table {",
		"min-width: 100%;",
		".table-wrap thead th {",
		"position: sticky;",
		".tabs a.active, .tabs a.active:visited, .tabs a.active:hover {",
		".filter-bar {",
		".pagination {",
		".form-grid--3 {",
		".form-section {",
		"dialog:modal {",
		"dialog::backdrop {",
	} {
		if !strings.Contains(static.StyleCSS, rule) {
			t.Errorf("static/style.css: missing %q (Group 3 tables+forms)", rule)
		}
	}
	// Invoices joined the shared language: pill tabs, filter-bar
	// search, pagination nav instead of bare links.
	for _, want := range []string{
		`<form class="filter-bar" method="get" action="/invoices">`,
		`<nav class="pagination" aria-label="صفحات القائمة">`,
	} {
		if !strings.Contains(InvoicesHTML, want) {
			t.Errorf("invoices.html: missing %q", want)
		}
	}
	// Create forms collapse 3 -> 2 -> 1 inside a section card.
	for name, html := range map[string]string{
		"customers.html": CustomersHTML,
		"expenses.html":  ExpensesHTML,
		"users.html":     UsersHTML,
	} {
		if !strings.Contains(html, `class="form-grid form-grid--3 form-section"`) {
			t.Errorf("%s: create form is not a collapsing section grid", name)
		}
	}
}

// PR #213 review P3: in-cell controls were 36px (--control-height-sm)
// and a lone pagination next link sat at the inline start instead of
// the end. In-cell controls now keep the standard 40px height —
// .btn-sm/.input-sm named explicitly, since their class specificity
// would otherwise keep in-cell small buttons/fields at 36px — and
// prev/next carry classes so next pins to the inline end (auto
// inline-start margin) whether or not prev renders; on mobile a
// single link keeps its half instead of stretching full width.
func TestInCellControlsAndPaginationAlignment(t *testing.T) {
	for _, rule := range []string{
		"td input, td select, td textarea {\n  min-height: var(--control-height);",
		"td .btn, td button, td .btn-sm, td .input-sm {\n  min-height: var(--control-height);",
		".pagination-next { margin-inline-start: auto; }",
		".pagination a:only-child { flex: 0 1 calc(50% - var(--space-1)); }",
	} {
		if !strings.Contains(static.StyleCSS, rule) {
			t.Errorf("static/style.css: missing %q (PR #213 review P3)", rule)
		}
	}
	if strings.Contains(static.StyleCSS, "td .btn, td button { min-height: var(--control-height-sm); }") {
		t.Error("static/style.css: in-cell controls still at 36px")
	}
	// Every pagination template classes its prev/next links so the
	// single-link alignment rule can tell them apart.
	for name, html := range map[string]string{
		"activity.html":            ActivityHTML,
		"customers.html":           CustomersHTML,
		"expenses.html":            ExpensesHTML,
		"invoices.html":            InvoicesHTML,
		"suppliers.html":           SuppliersHTML,
		"treasury.html":            TreasuryHTML,
		"storefront_requests.html": StorefrontRequestsHTML,
	} {
		for _, class := range []string{`class="pagination-prev"`, `class="pagination-next"`} {
			if !strings.Contains(html, class) {
				t.Errorf("%s: missing %s", name, class)
			}
		}
	}
}
