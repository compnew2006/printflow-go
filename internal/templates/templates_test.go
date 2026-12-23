package templates_test

import (
	"html/template"
	"strings"
	"testing"

	"printflow-go/internal/templates"
)

// TestAllEmbeddedTemplatesParse pins every embedded template (Task 38
// parked minor): a malformed template fails here at test time, not
// as a Must panic at server startup. The list is explicit so adding
// a template without pinning it is a visible omission.
func TestAllEmbeddedTemplatesParse(t *testing.T) {
	all := map[string]string{
		"LoginHTML":           templates.LoginHTML,
		"AdminTenantsHTML":    templates.AdminTenantsHTML,
		"ChangePasswordHTML":  templates.ChangePasswordHTML,
		"WorkshopHTML":        templates.WorkshopHTML,
		"ManagementHTML":      templates.ManagementHTML,
		"WorkOrderHTML":       templates.WorkOrderHTML,
		"InvoiceHTML":         templates.InvoiceHTML,
		"InvoicePrintHTML":    templates.InvoicePrintHTML,
		"CustomersHTML":       templates.CustomersHTML,
		"CustomerProfileHTML": templates.CustomerProfileHTML,
		"SuppliersHTML":       templates.SuppliersHTML,
		"ExpensesHTML":        templates.ExpensesHTML,
		"TreasuryHTML":        templates.TreasuryHTML,
		"LayoutHTML":          templates.LayoutHTML,
		"DashboardHTML":       templates.DashboardHTML,
		"TrackingHTML":        templates.TrackingHTML,
		"EmployeesHTML":       templates.EmployeesHTML,
		"CountersHTML":        templates.CountersHTML,
		"QuotationsHTML":      templates.QuotationsHTML,
		"ReportsHTML":         templates.ReportsHTML,
		"ActivityHTML":        templates.ActivityHTML,
		"UsersHTML":           templates.UsersHTML,
		"AssetsHTML":          templates.AssetsHTML,
		"CostsHTML":           templates.CostsHTML,
		"DieCutHTML":          templates.DieCutHTML,
		"CatalogHTML":         templates.CatalogHTML,
		"CatalogProductsHTML": templates.CatalogProductsHTML,
		"CatalogProductHTML":  templates.CatalogProductHTML,
		"ErrorHTML":           templates.ErrorHTML,
		"POSHTML":             templates.POSHTML,
		"POSShiftHTML":        templates.POSShiftHTML,
		"POSReportsHTML":      templates.POSReportsHTML,
	}
	for name, src := range all {
		if strings.TrimSpace(src) == "" {
			t.Errorf("%s is empty", name)
			continue
		}
		// piasters is the one handler-registered func; stub it so
		// the pin checks template syntax, not handler wiring.
		tmpl := template.New(name).Funcs(template.FuncMap{
			"piasters": func(v any) string { return "" },
		})
		if _, err := tmpl.Parse(src); err != nil {
			t.Errorf("%s does not parse: %v", name, err)
		}
		// No template may carry an inline style/script (CSP
		// default-src 'self'); the only scripts allowed are the
		// same-origin external clients live/kanban/pos/workorder/validate.js.
		rest := strings.ReplaceAll(src, `<script src="/static/live.js" defer></script>`, "")
		rest = strings.ReplaceAll(rest, `<script src="/static/kanban.js" defer></script>`, "")
		rest = strings.ReplaceAll(rest, `<script src="/static/pos.js" defer></script>`, "")
		rest = strings.ReplaceAll(rest, `<script src="/static/workorder.js" defer></script>`, "")
		rest = strings.ReplaceAll(rest, `<script src="/static/validate.js" defer></script>`, "")
		if strings.Contains(rest, "<script") {
			t.Errorf("%s carries a script other than live/kanban/pos/workorder/validate.js", name)
		}
	}
}
