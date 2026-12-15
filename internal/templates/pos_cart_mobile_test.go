package templates

import (
	"regexp"
	"strings"
	"testing"

	"printflow-go/static"
)

// Instinct note (v0.4.3 visual acceptance): at 390px the POS cart
// line total was only reachable by scrolling inside the table.
// PR #219 fixed the phone width, but its reviewer found the same
// defect in the narrow side panel: at 768px the tablet cart is a
// 19rem column, so even normal amounts scroll inside the table
// (measured headless: table scrollWidth 317 > clientWidth 262,
// line-total cell clipped outside the panel), and at 1024px the
// 22rem cart scrolls with extreme amounts. The cart is the money
// surface: whenever the generic bare-table block/scroll trick
// applies (below 80rem) the cart table must fit its panel with no
// in-table horizontal scroll, while desktop (>=80rem, 1280px)
// stays untouched.
func TestPOSCartFitsNarrowPanelWithoutTableScroll(t *testing.T) {
	for _, v := range cartFitViolations(static.StyleCSS) {
		t.Error(v)
	}
}

var (
	cartBadDeclRe   = regexp.MustCompile(`(?i)(display\s*:\s*block|overflow(-x|-inline)?\s*:\s*(auto|scroll)|table-layout\s*:\s*auto|(white-space|text-wrap|text-wrap-mode)\s*:\s*(nowrap|pre))([\s;!}]|$)`)
	cartImportantRe = regexp.MustCompile(`(?i)!\s*important`)
)

// cartFitViolations walks the cascade in the style of the #217
// overflow guard: the fit block must exist, be scoped below the
// 80rem desktop breakpoint (covering the 768px tablet panel and
// the 1024px side panel, excluding 1280px), carry the fixed-layout
// declarations, and no later cart rule may reinstate block/scroll/
// nowrap — nor may any cart rule do so with !important, which
// would win regardless of order.
func cartFitViolations(css string) []string {
	var violations []string
	marker := "/* POS cart narrow-panel fit"
	i := strings.Index(css, marker)
	if i < 0 {
		return []string{"missing " + marker + " block: cart table still scrolls sideways in the narrow side panel"}
	}
	block := css[i:]
	if !strings.Contains(block, "@media (max-width: 79.99rem)") {
		violations = append(violations, "cart fit is not scoped to max-width: 79.99rem (must cover 768/1024 side panel, exclude 1280 desktop)")
	}
	for _, want := range []string{
		"body.pos-page .pos-cart-table {",
		"display: table;",
		"table-layout: fixed;",
		"overflow-x: visible;",
		"body.pos-page .pos-cart-table td:first-child { min-width: 0;",
		"body.pos-page .pos-cart-table td.amount { white-space: normal; overflow-wrap: anywhere; }",
	} {
		if !strings.Contains(block, want) {
			violations = append(violations, "narrow-panel cart block missing "+want)
		}
	}
	// Later rules at equal specificity win the cascade: none may
	// reinstate the scroll trick or nowrap amounts after the fit.
	for _, b := range cssBlocksFor(block, ".pos-cart-table") {
		if cartBadDeclRe.MatchString(b) {
			violations = append(violations, "cart rule after the fit reinstates block/scroll/nowrap:\n"+b)
		}
	}
	// An !important bad declaration anywhere wins over the fit
	// regardless of source order.
	for _, b := range cssBlocksFor(css, ".pos-cart-table") {
		if cartBadDeclRe.MatchString(b) && cartImportantRe.MatchString(b) {
			violations = append(violations, "cart rule forces block/scroll/nowrap with !important:\n"+b)
		}
	}
	return violations
}

// The guard itself is mutation-tested, like #217's.
func TestPOSCartFitGuardMutations(t *testing.T) {
	bad := map[string]string{
		"appended block scroll":    static.StyleCSS + "\nbody.pos-page .pos-cart-table{display:block;overflow-x:auto}",
		"media amount nowrap":      static.StyleCSS + "\n@media (max-width:63.99rem){body.pos-page .pos-cart-table td.amount{white-space:nowrap}}",
		"table-layout auto":        static.StyleCSS + "\n.pos-cart-table{table-layout:auto}",
		"important nowrap pre-fit": "body.pos-page .pos-cart-table td.amount{white-space:nowrap !important}\n" + static.StyleCSS,
		"important scroll pre-fit": ".pos-cart-table{overflow-x:scroll !important}\n" + static.StyleCSS,
		"phone-only breakpoint":    strings.Replace(static.StyleCSS, "@media (max-width: 79.99rem) {\n  body.pos-page .pos-cart-table", "@media (max-width: 47.99rem) {\n  body.pos-page .pos-cart-table", 1),
		"combined selector scroll": static.StyleCSS + "\n.pos-cart-table, .other{overflow-x:auto}",
		"descendant amount nowrap": static.StyleCSS + "\n.pos-cart .pos-cart-table .amount{white-space:nowrap}",
		"text-wrap nowrap":         static.StyleCSS + "\n.pos-cart-table td.amount{text-wrap:nowrap}",
	}
	for name, css := range bad {
		if got := cartFitViolations(css); len(got) == 0 {
			t.Errorf("%s: mutation not caught", name)
		}
	}
	good := map[string]string{
		"padding tweak": static.StyleCSS + "\nbody.pos-page .pos-cart-table td{padding-inline:var(--space-2)}",
		"amount normal": static.StyleCSS + "\n.pos-cart-table td.amount{white-space:normal}",
		"variant class": static.StyleCSS + "\n.pos-cart-table-wide{display:block;overflow-x:auto}",
	}
	for name, css := range good {
		if got := cartFitViolations(css); len(got) != 0 {
			t.Errorf("%s: false positive %v", name, got)
		}
	}
}
