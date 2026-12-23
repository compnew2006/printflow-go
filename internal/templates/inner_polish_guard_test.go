package templates

import (
	"regexp"
	"strings"
	"testing"

	"printflow-go/static"
)

// Owner live round 2026-12-23 (P1): the invoices table overflowed
// sideways and the last column (المتبقي, the inline-end column in
// RTL) was clipped on a wide desktop. Reproduced headless with
// realistic long data (long Arabic customer name, million-scale
// amounts): at 1280 and even 1440 the generic .table-wrap table
// rule (width: max-content; min-width: 100%) made the table wider
// than its card (1168px in a 990px card at 1280), so المتبقي sat
// off-card behind a thin internal scrollbar. Short seed data fits,
// which is why earlier rounds missed it.
//
// The invoices table therefore fits its card at every width:
// fixed layout at width:100%, headers/cells wrap instead of
// forcing min-content, and column shares are pinned. This guard
// pins those rules and bans the counter-values in any rule that
// can style the invoices table (a later cascade rule restoring
// max-content/nowrap would re-clip المتبقي while presence-only
// checks stayed green — the PR #274 lesson).
func TestInvoicesTableFitsItsCard(t *testing.T) {
	if !strings.Contains(InvoicesHTML, `<table class="invoices-table">`) {
		t.Error("invoices.html: table lacks class invoices-table")
	}
	// Currency beside the amounts comes from the configured symbol,
	// never a hardcoded جنيه (KPI cards + the three money headers).
	if strings.Contains(InvoicesHTML, "جنيه") {
		t.Error("invoices.html: hardcoded جنيه instead of {{.CurrencySymbol}}")
	}
	for _, want := range []string{
		"{{.Receivable}} {{.CurrencySymbol}}",
		"الإجمالي ({{.CurrencySymbol}})",
		"المدفوع ({{.CurrencySymbol}})",
		"المتبقي ({{.CurrencySymbol}})",
		// Phone card rows label every field with its header.
		`data-label="رقم الفاتورة"`,
		`data-label="المتبقي ({{$.CurrencySymbol}})"`,
	} {
		if !strings.Contains(InvoicesHTML, want) {
			t.Errorf("invoices.html: missing %q", want)
		}
	}
	for _, v := range invoicesTableViolations(static.StyleCSS) {
		t.Error(v)
	}
}

var (
	invWidthMaxContentRe = regexp.MustCompile(`(?i)(width|inline-size)\s*:\s*(max-content|min-content|fit-content)\b`)
	invMinWidthRe        = regexp.MustCompile(`(?i)min-(width|inline-size)\s*:\s*([^;}]+)`)
	invTableLayoutAutoRe = regexp.MustCompile(`(?i)table-layout\s*:\s*auto\b`)
	invNoWrapRe          = regexp.MustCompile(`(?i)(white-space|text-wrap|text-wrap-mode)\s*:\s*(nowrap|pre)([\s;!}]|$)`)
)

// invoicesTableViolations reports missing fit rules and any
// counter-value in a rule whose selector can style the invoices
// table (mentions invoices-table or invoices-page — a generic
// .table-wrap rule cannot beat the pinned specificity, so it is
// out of scope, as are !important/universal hacks).
func invoicesTableViolations(css string) []string {
	var violations []string
	blocks := append(cssBlocksFor(css, ".invoices-table"), cssBlocksFor(css, "body.invoices-page")...)
	joined := strings.Join(blocks, "\n")
	for _, want := range []string{
		"table-layout: fixed",
		"width: 100%",
		"max-width: 100%",
		"white-space: normal",
		"overflow-wrap: anywhere",
		"content: attr(data-label)",
	} {
		if !strings.Contains(joined, want) {
			violations = append(violations, "invoices table CSS missing "+want)
		}
	}
	for _, block := range blocks {
		if invWidthMaxContentRe.MatchString(block) {
			violations = append(violations, "invoices table rule sizes to content (table outgrows its card, المتبقي clips):\n"+block)
		}
		if m := invMinWidthRe.FindStringSubmatch(block); m != nil {
			if v := strings.TrimSpace(strings.TrimSuffix(m[2], "!important")); v != "0" && v != "0px" {
				violations = append(violations, "invoices table rule sets a non-zero min-width (table outgrows its card):\n"+block)
			}
		}
		if invTableLayoutAutoRe.MatchString(block) {
			violations = append(violations, "invoices table rule restores auto layout (min-content wins, المتبقي clips):\n"+block)
		}
		if invNoWrapRe.MatchString(block) {
			violations = append(violations, "invoices table rule sets nowrap (cells force the table wide):\n"+block)
		}
	}
	return violations
}

func TestInvoicesTableGuardMutations(t *testing.T) {
	bad := map[string]string{
		"max-content width":   "body.invoices-page .table-wrap table{width:max-content}",
		"min-width 100%":      ".invoices-table{min-width:100%}",
		"auto layout":         ".invoices-table{table-layout:auto}",
		"header nowrap":       "body.invoices-page .invoices-table thead th{white-space:nowrap}",
		"num nowrap":          ".invoices-table td.num{white-space:nowrap}",
		"media max-content":   "@media (min-width:60rem){.invoices-table{width:max-content}}",
		"uppercase nowrap":    ".invoices-table TD{WHITE-SPACE:NOWRAP}",
		"text-wrap nowrap":    ".invoices-table td{text-wrap:nowrap}",
		"min-inline-size":     ".invoices-table{min-inline-size:60rem}",
		"fit-content width":   "body.invoices-page table{width:fit-content}",
		"compound table":      "table.invoices-table{width:max-content}",
		"descendant compound": "body.invoices-page .table-wrap table.invoices-table{table-layout:auto}",
	}
	for name, rule := range bad {
		if got := invoicesTableViolations(static.StyleCSS + "\n" + rule); len(got) == 0 {
			t.Errorf("%s: mutation not caught: %s", name, rule)
		}
	}
	good := map[string]string{
		"pre-wrap wraps":    ".invoices-table td{white-space:pre-wrap}",
		"min-width zero":    ".invoices-table{min-width:0}",
		"other page table":  "body.customers-page .table-wrap table{width:max-content}",
		"generic wrap rule": ".table-wrap table{width:max-content}",
	}
	for name, rule := range good {
		if got := invoicesTableViolations(static.StyleCSS + "\n" + rule); len(got) != 0 {
			t.Errorf("%s: false positive %v for %s", name, got, rule)
		}
	}
}
