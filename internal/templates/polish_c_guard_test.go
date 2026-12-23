package templates

import (
	"regexp"
	"strings"
	"testing"

	"printflow-go/static"
)

// UI polish Group C (2026-12-16): nav active (handler guard),
// danger delete buttons, bidi isolation, native date/file Arabic
// hints, paper-select width, example placeholders, form measure,
// dark-mode contrast/borders/scrollbar/checkbox. Presentation
// only — logic, permissions and pricing untouched.
func TestUIPolishGroupC(t *testing.T) {
	css := static.StyleCSS

	// 9. No bare (green primary) delete button anywhere: every
	// حذف/احذف submit carries a danger class.
	bareDelete := regexp.MustCompile(`<button type="submit">[^<]*(حذف|احذف)`)
	for name, html := range map[string]string{
		"settings_center": SettingsCenterHTML,
		"pos":             POSHTML,
		"catalog":         CatalogHTML,
		"catalog_product": CatalogProductHTML,
		"store_admin":     StoreAdminHTML,
		"quotations":      QuotationsHTML,
		"obligations":     ObligationsHTML,
	} {
		if m := bareDelete.FindString(html); m != "" {
			t.Errorf("%s.html has bare delete button %q, want btn-danger/btn-reject", name, m)
		}
	}
	if n := strings.Count(SettingsCenterHTML, `class="btn-danger" type="submit">حذف`); n != 2 {
		t.Errorf("settings_center.html danger delete buttons = %d, want 2", n)
	}

	// 10. Bidi utilities + tabular/decimal alignment, and the
	// rendered values wrapped: dates, percents, money, codes.
	for _, want := range []string{
		".bidi-ltr { direction: ltr; unicode-bidi: isolate; display: inline-block; }",
		".money { direction: ltr; unicode-bidi: isolate; display: inline-block; font-variant-numeric: tabular-nums; }",
		"td.num, th.num { text-align: end; direction: ltr; unicode-bidi: isolate; font-variant-numeric: tabular-nums; }",
		".pct { direction: ltr; unicode-bidi: isolate; display: inline-block; font-variant-numeric: tabular-nums; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing bidi rule %q", want)
		}
	}
	for name, pair := range map[string][2]string{
		"treasury date":     {TreasuryHTML, `<td class="num"><bdi>{{.CreatedAt}}</bdi></td>`},
		"treasury balance":  {TreasuryHTML, `<td class="num">{{.Balance}}</td>`},
		"expenses date":     {ExpensesHTML, `<td class="num"><bdi>{{.SpentAt}}</bdi></td>`},
		"invoices date":     {InvoicesHTML, `<td class="num" data-label="التاريخ"><bdi>{{.IssuedAt}}</bdi></td>`},
		"settings percent":  {SettingsCenterHTML, `<span class="pct">{{.SetupPercent}}%</span>`},
		"numbering preview": {SettingsCenterHTML, `<strong class="bidi-ltr">{{.InvoicePreview}}</strong>`},
		"workorder vat":     {WorkOrderHTML, `<span class="pct">14%</span>`},
		"invoice discount":  {InvoiceHTML, `<span class="pct">{{.DiscountPct}}%</span>`},
	} {
		if !strings.Contains(pair[0], pair[1]) {
			t.Errorf("%s missing bidi wrap %q", name, pair[1])
		}
	}
	// Numbering prefix placeholders are codes, not Arabic text:
	// LTR + example style, so "-INV" never renders reversed.
	for _, want := range []string{
		`placeholder="مثال: INV-" dir="ltr"`,
		`placeholder="مثال: Q-" dir="ltr"`,
	} {
		if !strings.Contains(SettingsCenterHTML, want) {
			t.Errorf("settings_center.html missing %q", want)
		}
	}

	// 11. Native date/file/month/time inputs: Arabic hint text
	// (the picker itself follows the browser language and cannot
	// be localized) + styled file button / calendar indicator.
	for _, want := range []string{
		`input[type="file"]::file-selector-button {`,
		`input[type="date"], input[type="month"], input[type="time"] { direction: ltr; text-align: end; font-variant-numeric: tabular-nums; }`,
		".native-input-hint {",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing native-input rule %q", want)
		}
	}
	if !strings.Contains(OrgSettingsHTML, "native-input-hint") {
		t.Error("org_settings.html logo file input has no Arabic hint")
	}
	if !strings.Contains(ReportsHTML, "native-input-hint") {
		t.Error("reports.html date inputs have no Arabic hint")
	}

	// 12. Paper select spans two grid columns like machine_id and
	// options carry title= with the full label.
	if !strings.Contains(css, `label:has(> select[name="paper_id"])`) {
		t.Error("style.css does not widen the paper select")
	}
	if !strings.Contains(WorkOrderHTML, `<option value="{{.ID}}" title="{{.Kind}}`) {
		t.Error("workorder.html paper options missing title= full label")
	}

	// 13. Placeholders read as examples (مثال:/زي), org fields
	// gain placeholders instead of bare empty boxes.
	for _, bad := range []string{
		`placeholder="كوشيه"`, `placeholder="150"`, `placeholder="70"`,
		`placeholder="100"`, `placeholder="6.00"`, `placeholder="بانر"`,
		`placeholder="50.00"`, `placeholder="USD"`, `placeholder="50.25"`,
	} {
		for name, html := range map[string]string{
			"catalog": CatalogHTML, "catalog_products": CatalogProductsHTML,
			"org_settings": OrgSettingsHTML,
		} {
			if strings.Contains(html, bad) {
				t.Errorf("%s.html placeholder %s looks like a real value, want مثال: prefix", name, bad)
			}
		}
	}
	for _, want := range []string{
		`placeholder="مثال: مطبعة الأركان"`,
		`placeholder="مثال: 14"`,
		`placeholder="مثال: EGP"`,
	} {
		if !strings.Contains(OrgSettingsHTML, want) {
			t.Errorf("org_settings.html missing placeholder %q", want)
		}
	}

	// 14. Single-column forms constrained / two-column grids:
	// plain stacked forms cap at a readable measure, the named
	// pages (treasury/catalog/store-admin/appearance/products)
	// use form-grid or a capped measure, appearance presets fill.
	for _, want := range []string{
		"main form:not(.form-grid):not(.inline-form):not(.filter-bar):not(.row-form):not(.upload-form):not(.delete-form) { max-width: 56rem; }",
		"body.treasury-page form:not(.filter-bar) { max-width: 56rem; }",
		".form-grid { max-width: 64rem; }",
		"body.settings-page .primary-presets { grid-column: 1 / -1; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing form-measure rule %q", want)
		}
	}
	if n := strings.Count(TreasuryHTML, `class="form-grid"`); n < 3 {
		t.Errorf("treasury.html form-grid forms = %d, want >= 3 (wallet/movement/transfer)", n)
	}

	// 15. Dark: stronger borders, themed scrollbar, visible
	// checked checkbox, sidebar link colour pinned ≥ text token.
	for _, want := range []string{
		".app-shell.theme-dark {\n  color-scheme: dark;",
		"--color-border: #46584c;",
		"html:has(.app-shell.theme-dark) { scrollbar-color: #5f7566 #121713; }",
		".app-shell.theme-dark input[type=\"checkbox\"]:checked { background: var(--color-accent); border-color: var(--color-accent); }",
		".app-shell.theme-dark .shell-nav-link { color: var(--color-text); }",
		".app-shell.theme-dark .card, .app-shell.theme-dark .table-wrap { border-color: var(--color-border-strong); }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing dark rule %q", want)
		}
	}
}
