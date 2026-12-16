package templates

import (
	"strings"
	"testing"

	"printflow-go/static"
)

// UI polish Group D (2026-12-16, final): invoice print identity +
// print/back toolbar + meta grid + bidi pay code, duplicate back
// links removed where the shell already renders one, work ticket
// wider, shipments short order code, dashboard KPI/checklist,
// sidebar/sub-bar density, quotations/expenses/customers/employees
// form tidy, settings progress in the primary colour, reports
// index cards, store grid/chips, auto-width scan/POS buttons,
// balanced invoice customer picker. Presentation only.
func TestUIPolishGroupD(t *testing.T) {
	css := static.StyleCSS

	// 16. Invoice print: org header, print+back toolbar hidden on
	// paper, meta grid, bidi pay code, wider totals box.
	for _, want := range []string{
		`class="print-toolbar"`,
		`href="/invoices/{{.PublicID}}"`,
		`data-print-button`,
		`<div class="meta-grid">`,
		`<bdi class="pay-code-value" dir="ltr">{{.PayCode}}</bdi>`,
		`<script src="/static/live.js" defer></script>`,
	} {
		if !strings.Contains(InvoicePrintHTML, want) {
			t.Errorf("invoice_print.html missing %q", want)
		}
	}
	if !strings.Contains(InvoiceHTML, `<div class="meta-grid">`) ||
		!strings.Contains(InvoiceHTML, `<bdi class="pay-code-value" dir="ltr">{{.PayCode}}</bdi>`) {
		t.Error("invoice.html missing meta-grid / bidi pay code")
	}
	for _, want := range []string{
		".print-toolbar {",
		"@media print { .print-toolbar { display: none; } }",
		".meta-grid {",
		"body.invoice-print-page .totals { max-width: 34rem; }",
		"body.invoice-page .totals { max-width: 34rem; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing invoice rule %q", want)
		}
	}

	// 17. No duplicate back link where the shell renders one.
	for name, html := range map[string]string{
		"customer_profile":      CustomerProfileHTML,
		"diecut":                DieCutHTML,
		"proofs":                ProofsHTML,
		"shipments":             ShipmentsHTML,
		"purchase_order":        PurchaseOrderHTML,
		"report_detail":         ReportDetailHTML,
		"installation_calendar": InstallationCalendarHTML,
		"obligations":           ObligationsHTML,
	} {
		if strings.Contains(html, `class="back-row"`) {
			t.Errorf("%s.html still has a back-row duplicating the shell back link", name)
		}
	}
	if strings.Contains(OrgSettingsHTML, `href="/">رجوع للوحة التحكم</a>`) {
		t.Error("org_settings.html still duplicates the shell dashboard back link")
	}
	if strings.Contains(SettingsCenterHTML, `href="/">رجوع للوحة التحكم</a>`) {
		t.Error("settings_center.html still duplicates the shell dashboard back link")
	}
	// Work ticket is shell-excluded: its nav stays, but only once
	// per state (blocked state keeps the error actions only).
	if !strings.Contains(WorkTicketHTML, `{{if not .Blocked}}<p class="back-row ticket-nav">`) {
		t.Error("work_ticket.html ticket-nav not gated on not-blocked")
	}
	if !strings.Contains(css, "body.work-ticket-page main { max-width: 56rem; }") {
		t.Error("style.css work ticket card not widened")
	}
	// Shipments: short order code, full code in title + bdi.
	if !strings.Contains(ShipmentsHTML, `<bdi class="order-code" title="{{.OrderPublicID}}">{{.OrderShortID}}</bdi>`) {
		t.Error("shipments.html missing short bdi order code with title")
	}

	// Dashboard KPI balanced + checklist compact/done-muted.
	if !strings.Contains(DashboardHTML, `<li{{if .Done}} class="is-done"{{end}}>`) {
		t.Error("dashboard.html checklist done rows carry no is-done class")
	}
	for _, want := range []string{
		".kpi-card { align-items: center; text-align: center; justify-content: center; }",
		".checklist li.is-done { color: var(--color-text-muted); }",
		".checklist a { min-height: 2.5rem; }",
		".setup-table td { padding-block: var(--space-2); }",
		".setup-table tr.is-done { color: var(--color-text-muted); }",
		".form-grid label.check { grid-column: auto; }",
		".shell-nav-link { min-height: 2.5rem; }",
		".shell-subbar:has(> :only-child) { background: transparent; border-bottom: none; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing polish rule %q", want)
		}
	}
	if !strings.Contains(SettingsCenterHTML, `<table class="setup-table">`) ||
		!strings.Contains(SettingsCenterHTML, `<tr{{if .Done}} class="is-done"{{end}}>`) {
		t.Error("settings_center.html setup rows missing setup-table/is-done")
	}

	// Quotations: short total label + hint, labelled line rows,
	// legend not a floating pill.
	if strings.Contains(QuotationsHTML, "سيبه فاضي لو هتكتب بنود تحت، الإجمالي هيتحسب من البنود\n<input") {
		t.Error("quotations.html total label still the long sentence")
	}
	if !strings.Contains(QuotationsHTML, `<p class="quote-line-title">بند {{$i}}</p>`) {
		t.Error("quotations.html line rows have no row title")
	}
	if !strings.Contains(css, "body.quotations-page .quote-lines legend {") {
		t.Error("style.css quote legend still floats as a pill")
	}

	// Expenses: short VAT label; customers: اختياري once.
	if strings.Contains(ExpensesHTML, "ضريبة القيمة المضافة اللي في المبلغ بالجنيه (اختياري") {
		t.Error("expenses.html VAT label still wraps the row")
	}
	if n := strings.Count(CustomersHTML, "(اختياري)"); n != 0 {
		t.Errorf("customers.html repeats (اختياري) %d times, want a single section note", n)
	}
	if !strings.Contains(CustomersHTML, "باقي الخانات اختيارية") {
		t.Error("customers.html missing the single optional-fields note")
	}
	// Form labels bottom-align their fields so wrapped labels
	// never misalign the inputs in a grid row.
	if !strings.Contains(css, ".form-grid label { display: flex; flex-direction: column; }") {
		t.Error("style.css form-grid labels do not bottom-align fields")
	}

	// Settings progress in the primary colour, not browser blue.
	for _, want := range []string{
		"progress { accent-color: var(--color-accent);",
		"progress::-webkit-progress-value { background: var(--color-accent); }",
		"progress::-moz-progress-bar { background: var(--color-accent); }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing progress rule %q", want)
		}
	}

	// Reports index as cards/grid.
	if !strings.Contains(ReportsHTML, `class="report-index-grid"`) ||
		!strings.Contains(ReportsHTML, `class="report-index-card"`) {
		t.Error("reports.html index is still a plain list")
	}
	if !strings.Contains(css, ".report-index-grid {") {
		t.Error("style.css missing report index grid")
	}

	// Store: wider product grid, active state on الكل + work types.
	if !strings.Contains(css, "body.shop-page .products-grid { grid-template-columns: repeat(auto-fill, minmax(min(100%, 16rem), 1fr)); }") {
		t.Error("style.css store product cards still narrow")
	}
	if !strings.Contains(ShopHTML, `<a class="btn btn-secondary{{if not .SelectedCategory}} badge--info{{end}}" href="/shop/{{.Slug}}">الكل</a>`) {
		t.Error("shop.html الكل chip has no active state")
	}
	if !strings.Contains(ShopHTML, `{{if eq . $.FormWorkType}} badge--info{{end}}`) {
		t.Error("shop.html work-type chips have no active state")
	}

	// Auto-width scan / POS buttons; balanced customer picker.
	for _, want := range []string{
		"body.scan-page .scan-form button { width: auto; min-width: 12rem; }",
		"body.pos-page .pos-big-btn { width: auto; }",
		"body.invoice-page .inline-form label { flex: 1 1 min(100%, 16rem); max-width: 24rem; }",
		"body.invoice-page .inline-form button { min-width: 9rem; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing button rule %q", want)
		}
	}
	if strings.Contains(InvoiceHTML, ">سجل العميل</button>") {
		t.Error("invoice.html customer button still duplicates the label text")
	}
}
