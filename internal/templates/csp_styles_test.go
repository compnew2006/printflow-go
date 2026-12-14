package templates

import (
	"strings"
	"testing"

	"printflow-go/static"
)

// CSP (default-src 'self', no unsafe-inline) blocks inline <style>
// blocks and style= attributes, so every page's styling must live in
// /static/style.css scoped by a per-page body class (the
// reports/activity pattern). This pins that across every embedded
// template, not just the pages migrated in FIX-CSP-STYLES.
func TestNoInlineStylesInEmbeddedTemplates(t *testing.T) {
	all := map[string]string{
		"login.html":            LoginHTML,
		"admin_tenants.html":    AdminTenantsHTML,
		"change_password.html":  ChangePasswordHTML,
		"workshop.html":         WorkshopHTML,
		"management.html":       ManagementHTML,
		"workorder.html":        WorkOrderHTML,
		"invoice.html":          InvoiceHTML,
		"invoice_print.html":    InvoicePrintHTML,
		"customers.html":        CustomersHTML,
		"customer_profile.html": CustomerProfileHTML,
		"suppliers.html":        SuppliersHTML,
		"expenses.html":         ExpensesHTML,
		"treasury.html":         TreasuryHTML,
		"layout.html":           LayoutHTML,
		"dashboard.html":        DashboardHTML,
		"tracking.html":         TrackingHTML,
		"employees.html":        EmployeesHTML,
		"counters.html":         CountersHTML,
		"quotations.html":       QuotationsHTML,
		"reports.html":          ReportsHTML,
		"activity.html":         ActivityHTML,
		"users.html":            UsersHTML,
		"assets.html":           AssetsHTML,
		"costs.html":            CostsHTML,
		"diecut.html":           DieCutHTML,
		"catalog.html":          CatalogHTML,
		"sheetcut.html":         SheetCutHTML,
	}
	for name, html := range all {
		if strings.Contains(html, "<style") {
			t.Errorf("%s: contains an inline <style> block, which CSP blocks", name)
		}
		if strings.Contains(html, "style=") {
			t.Errorf("%s: contains a style= attribute, which CSP blocks", name)
		}
	}
}

// Each page migrated off its inline <style> block (and the
// assets/costs pages, born external in Task 33) carries its own
// body class, links the external stylesheet, and has scoped rules in
// that stylesheet — otherwise the page renders unstyled.
func TestMigratedPagesHaveBodyClassAndScopedCSS(t *testing.T) {
	pages := []struct {
		name  string
		html  string
		class string
	}{
		{"counters.html", CountersHTML, "counters-page"},
		{"customer_profile.html", CustomerProfileHTML, "customer-profile-page"},
		{"customers.html", CustomersHTML, "customers-page"},
		{"employees.html", EmployeesHTML, "employees-page"},
		{"expenses.html", ExpensesHTML, "expenses-page"},
		{"quotations.html", QuotationsHTML, "quotations-page"},
		{"suppliers.html", SuppliersHTML, "suppliers-page"},
		{"tracking.html", TrackingHTML, "tracking-page"},
		{"treasury.html", TreasuryHTML, "treasury-page"},
		{"users.html", UsersHTML, "users-page"},
		{"workorder.html", WorkOrderHTML, "workorder-page"},
		{"assets.html", AssetsHTML, "assets-page"},
		{"costs.html", CostsHTML, "costs-page"},
		{"invoice_print.html", InvoicePrintHTML, "invoice-print-page"},
		{"diecut.html", DieCutHTML, "diecut-page"},
		{"catalog.html", CatalogHTML, "catalog-page"},
		{"sheetcut.html", SheetCutHTML, "sheetcut-page"},
		{"invoice.html", InvoiceHTML, "invoice-page"},
	}
	for _, p := range pages {
		if !strings.Contains(p.html, `<body class="`+p.class+`">`) {
			t.Errorf("%s: missing <body class=%q>", p.name, p.class)
		}
		if !strings.Contains(p.html, `<link rel="stylesheet" href="/static/style.css">`) {
			t.Errorf("%s: missing external stylesheet link", p.name)
		}
		if !strings.Contains(static.StyleCSS, "body."+p.class+" ") &&
			!strings.Contains(static.StyleCSS, "body."+p.class+" {") {
			t.Errorf("static/style.css: no scoped rules for body.%s (%s)", p.class, p.name)
		}
	}
}
