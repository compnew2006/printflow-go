package templates

import (
	"regexp"
	"strconv"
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
	invOverflowWrapRe    = regexp.MustCompile(`(?i)overflow-wrap\s*:\s*([a-z-]+)`)
	invPhoneMediaRe      = regexp.MustCompile(`(?i)(?:max-width\s*:|width\s*<=)\s*([0-9]*\.?[0-9]+)(rem|px)`)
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
	// Phone card cells (≤40rem) must break anywhere: a long
	// customer name with no spaces is one unbreakable token
	// whose min-content forces the flex card wider than a
	// 390px phone under the desktop break-word rule. The
	// td.num anywhere rule does not cover the customer cell,
	// so presence anywhere in the stylesheet is not enough —
	// pin it inside the phone media block, and ban a later
	// counter-value on the card cells winning the cascade.
	phoneAnywhere := false
	for _, body := range invPhoneMediaBodies(css) {
		for _, block := range invCardTDBlocks(body) {
			for _, m := range invOverflowWrapRe.FindAllStringSubmatch(block, -1) {
				if strings.EqualFold(m[1], "anywhere") {
					phoneAnywhere = true
				}
			}
		}
	}
	if !phoneAnywhere {
		violations = append(violations, "invoices phone card cells missing overflow-wrap: anywhere inside the ≤40rem rule (long unbroken customer name overflows the card at 390px)")
	}
	lastWrap := ""
	for _, block := range invCardTDBlocks(css) {
		for _, m := range invOverflowWrapRe.FindAllStringSubmatch(block, -1) {
			lastWrap = strings.ToLower(m[1])
		}
	}
	if lastWrap != "anywhere" {
		violations = append(violations, "last overflow-wrap on invoices card cells is "+lastWrap+", want anywhere (a later counter-value re-overflows the phone card)")
	}
	return violations
}

// invCardTDBlocks returns, in document order, the rule blocks
// styling the invoices body cells themselves — not the ::before
// label, the .num cells, or the empty row.
func invCardTDBlocks(css string) []string {
	var out []string
	for _, block := range cssBlocksFor(css, ".invoices-table") {
		sel := blockSelector(block)
		if !strings.Contains(sel, "tbody td") || strings.Contains(sel, "::before") ||
			strings.Contains(sel, ".num") || strings.Contains(sel, "empty-row") {
			continue
		}
		out = append(out, block)
	}
	return out
}

// invPhoneMediaBodies returns the bodies of @media blocks capped
// at phone width (≤40rem / ≤640px, either spelling).
func invPhoneMediaBodies(css string) []string {
	css = commentRe.ReplaceAllString(css, "")
	var bodies []string
	for {
		i := strings.Index(css, "@media")
		if i < 0 {
			return bodies
		}
		css = css[i:]
		open := strings.Index(css, "{")
		if open < 0 {
			return bodies
		}
		prelude := css[:open]
		depth, close := 0, -1
		for j := open; j < len(css); j++ {
			switch css[j] {
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					close = j
				}
			}
			if close >= 0 {
				break
			}
		}
		if close < 0 {
			return bodies
		}
		if m := invPhoneMediaRe.FindStringSubmatch(prelude); m != nil {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil &&
				((m[2] == "rem" && v <= 40) || (m[2] == "px" && v <= 640)) {
				bodies = append(bodies, css[open+1:close])
			}
		}
		css = css[close+1:]
	}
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
		// Phone card wrap counter-values: inside the phone
		// block, and a later all-widths rule winning over it.
		"phone card break-word":  "@media (max-width:40rem){body.invoices-page .invoices-table tbody td{overflow-wrap:break-word}}",
		"phone card wrap normal": "@media (width <= 40rem){.invoices-table tbody td{overflow-wrap:normal}}",
		"later card break-word":  "body.invoices-page .invoices-table tbody td{overflow-wrap:break-word}",
	}
	for name, rule := range bad {
		if got := invoicesTableViolations(static.StyleCSS + "\n" + rule); len(got) == 0 {
			t.Errorf("%s: mutation not caught: %s", name, rule)
		}
	}
	// Removing the phone anywhere (leaving only the desktop
	// td.num anywhere, and the explanatory comment) must fail:
	// presence in the stylesheet is not the phone rule.
	removed := strings.Replace(static.StyleCSS,
		"overflow-wrap: anywhere;\n  }\n  body.invoices-page .invoices-table tbody td::before",
		"}\n  body.invoices-page .invoices-table tbody td::before", 1)
	if removed == static.StyleCSS {
		t.Fatal("phone anywhere removal mutation did not apply")
	}
	if got := invoicesTableViolations(removed); len(got) == 0 {
		t.Error("phone card anywhere removed: mutation not caught")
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
