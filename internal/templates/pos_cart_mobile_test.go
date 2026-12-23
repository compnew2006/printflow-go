package templates

import (
	"regexp"
	"strings"
	"testing"

	"printflow-go/static"
)

// Instinct note (v0.4.3 visual acceptance): at 390px the POS cart
// line total was only reachable by scrolling inside the table.
// PR #219 fixed the phone width, PR #220 extended the fit to the
// narrow side panel below 80rem (768px tablet 19rem column,
// 1024px 22rem column), and Instinct accepted 390/768/1024 in
// v0.4.4 — but at 1280px with a 16px root font some large line
// totals were still clipped, a pre-existing defect: the cart
// column stays 22rem at every desktop width, so the panel is
// exactly as narrow at 1280/1440 as at 1024, only the fit stopped
// applying (measured headless before this fix: table 407px inside
// a 352px panel at 1280 and 1440 font16, 458px inside 396px at
// 1440 font18; 1280 font18 already fit because 79.99rem grows
// with the root font). The cart is the money surface: the fit
// must apply at ALL widths with no upper breakpoint, while the
// desktop look for normal amounts stays close to what it was
// (text-sm table font, space-2 cell padding restored from 80rem;
// fixed shares wrap long names an extra line).
func TestPOSCartFitsNarrowPanelWithoutTableScroll(t *testing.T) {
	for _, v := range cartFitViolations(static.StyleCSS) {
		t.Error(v)
	}
}

var (
	cartBadDeclRe   = regexp.MustCompile(`(?i)(display\s*:\s*block|overflow(-x|-inline)?\s*:\s*(auto|scroll|hidden|clip)|overflow-wrap\s*:\s*normal|table-layout\s*:\s*auto|(white-space|text-wrap|text-wrap-mode)\s*:\s*(nowrap|pre))([\s;!}]|$)`)
	cartImportantRe = regexp.MustCompile(`(?i)!\s*important`)
	// Non-visible inline overflow on the cart table, its panel,
	// or the side column containing both masks a clipped total
	// instead of fitting it — clip/hidden hide it outright,
	// auto/scroll put it behind an internal scroll (PR-E
	// mutation 5: overflow-x: clip slipped past a regex that
	// listed auto/scroll/hidden but not clip, and the panel /
	// column selectors were not scanned at all). overflow-y is
	// deliberately not matched: the sticky side column scrolls
	// vertically by design.
	cartOverflowRe = regexp.MustCompile(`(?i)overflow(-x|-inline)?\s*:\s*(clip|hidden|auto|scroll)([\s;!}]|$)`)
	// Any @media prelude, and the spellings that cap width:
	// max-width with any spacing/prefix (@media(max-width:…),
	// @media screen and (max-width: …)), range syntax
	// (width <= …, … >= width), and the device-width forms of
	// both (max-device-width: …, device-width <= …,
	// … >= device-width). A literal "@media (max-width"
	// scan let all of those past (PR #268 review).
	cartMediaRe    = regexp.MustCompile(`(?i)@media[^{]*\{`)
	cartMaxWidthRe = regexp.MustCompile(`(?i)(\bmax-(?:device-)?width\s*:|\b(?:device-)?width\s*<=?|>=?\s*(?:device-)?width\b)`)
)

// cartFitViolations walks the cascade in the style of the #217
// overflow guard: the fit block must exist at top level with NO
// max-width breakpoint capping it (the 22rem cart column is just
// as narrow at 1280/1440 as at 1024), carry the fixed-layout
// declarations, restore the desktop font/padding from 80rem so
// normal amounts look unchanged, and no later cart rule may
// reinstate block/scroll/nowrap — nor may any cart rule do so
// with !important, which would win regardless of order.
func cartFitViolations(css string) []string {
	var violations []string
	marker := "/* POS cart panel fit"
	i := strings.Index(css, marker)
	if i < 0 {
		return []string{"missing " + marker + " block: cart table still scrolls sideways in its panel"}
	}
	block := css[i:]
	// The fit rule itself must be unconditional: no @media may
	// open between the marker comment and the fit rule, or a
	// max-width cap would re-clip large totals on desktop.
	if i := strings.Index(block, "body.pos-page .pos-cart-table {"); i < 0 {
		violations = append(violations, "cart fit rule missing after marker")
	} else if strings.Contains(block[:i], "@media") {
		violations = append(violations, "cart fit is wrapped in a media query (must apply at all widths incl. 1280/1440 desktop)")
	}
	// No part of the fit may be capped either: wrapping just the
	// sub-rules (column shares, amount wrap) in a max-width query
	// would re-clip desktop while the first rule stays bare.
	// Scoped to media blocks that actually contain cart rules
	// (PR-B, 2026-12-23): the unscoped check banned every later
	// max-width query in the sheet, including the shell-popover
	// settle origin, which cannot cap the cart.
	for rest := block; ; {
		loc := cartMediaRe.FindStringIndex(rest)
		if loc == nil {
			break
		}
		prelude := rest[loc[0]:loc[1]]
		rest = rest[loc[0]:]
		open := len(prelude) - 1 // the '{' ending the prelude
		depth, end := 0, len(rest)
		for j := open; j < len(rest); j++ {
			switch rest[j] {
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					end = j + 1
				}
			}
			if end != len(rest) {
				break
			}
		}
		if cartMaxWidthRe.MatchString(prelude) && strings.Contains(rest[:end], ".pos-cart-table") {
			violations = append(violations, "part of the cart fit is capped by a max-width media query (must apply at all widths incl. 1280/1440 desktop)")
		}
		// Advance past the prelude only, so a max-width query
		// nested inside another media block is scanned too.
		rest = rest[open+1:]
	}
	for _, want := range []string{
		"body.pos-page .pos-cart-table {",
		"display: table;",
		"table-layout: fixed;",
		"overflow-x: visible;",
		"body.pos-page .pos-cart-table td:first-child { min-width: 0;",
		"body.pos-page .pos-cart-table td.amount { white-space: normal; overflow-wrap: anywhere; }",
		"body.pos-page .pos-cart-table th { white-space: normal; overflow-wrap: break-word; }",
		// Desktop look for normal amounts: same table font and
		// cell padding as before the fit existed.
		"@media (min-width: 80rem)",
		"body.pos-page .pos-cart-table th,\n  body.pos-page .pos-cart-table td { padding-inline: var(--space-2); }",
	} {
		if !strings.Contains(block, want) {
			violations = append(violations, "cart panel fit block missing "+want)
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
	// Inline overflow anywhere on the cart table, panel, or
	// side column — before or after the fit, important or not:
	// the panel/column have no fit rule overriding them, and a
	// higher-specificity table rule could beat the fit, so the
	// ban is unconditional (PR-E). The fit's own
	// overflow-x: visible is the only inline overflow allowed.
	for _, sel := range []string{".pos-cart-table", ".pos-cart", ".pos-col-side"} {
		for _, b := range cssBlocksFor(css, sel) {
			if cartOverflowRe.MatchString(b) {
				violations = append(violations, "cart selector "+sel+" sets non-visible inline overflow, masking a clipped total:\n"+b)
			}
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
		"capped breakpoint":        strings.Replace(static.StyleCSS, "body.pos-page .pos-cart-table {\n  display: table;", "@media (max-width: 79.99rem) {\nbody.pos-page .pos-cart-table {\n  display: table;", 1),
		"partial cap on sub-rule":  strings.Replace(static.StyleCSS, "body.pos-page .pos-cart-table td.amount { white-space: normal; overflow-wrap: anywhere; }", "@media (max-width: 79.99rem) { body.pos-page .pos-cart-table td.amount { white-space: normal; overflow-wrap: anywhere; } }", 1),
		"amount wrap removed":      static.StyleCSS + "\n.pos-cart-table td.amount{overflow-wrap:normal}",
		"desktop restore removed":  strings.Replace(static.StyleCSS, "body.pos-page .pos-cart-table td { padding-inline: var(--space-2); }", "body.pos-page .pos-cart-table td { padding-inline: var(--space-1); }", 1),
		"combined selector scroll": static.StyleCSS + "\n.pos-cart-table, .other{overflow-x:auto}",
		"descendant amount nowrap": static.StyleCSS + "\n.pos-cart .pos-cart-table .amount{white-space:nowrap}",
		"text-wrap nowrap":         static.StyleCSS + "\n.pos-cart-table td.amount{text-wrap:nowrap}",
		// Alternate max-width spellings capping a cart rule
		// (PR #268 review): no space after @media, a media-type
		// prefix, range syntax, and max-device-width must all
		// be caught, not just the literal "@media (max-width".
		"capped no-space":         static.StyleCSS + "\n@media(max-width:79.99rem){.pos-cart-table{padding:0}}",
		"capped screen prefix":    static.StyleCSS + "\n@media screen and (max-width: 79.99rem){.pos-cart-table{padding:0}}",
		"capped range syntax":     static.StyleCSS + "\n@media (width <= 79.99rem){.pos-cart-table{padding:0}}",
		"capped max-device-width": static.StyleCSS + "\n@media (max-device-width:79.99rem){.pos-cart-table{padding:0}}",
		// PR-E mutation 5: overflow-x: clip (and its spellings)
		// on the table, panel, or side column masks clipping.
		"cart table overflow-x clip":    static.StyleCSS + "\nbody.pos-page .pos-cart-table{overflow-x:clip}",
		"cart panel overflow-x clip":    static.StyleCSS + "\nbody.pos-page .pos-cart{overflow-x:clip}",
		"cart column overflow-x hidden": static.StyleCSS + "\nbody.pos-page .pos-col-side{overflow-x:hidden}",
		"cart panel overflow shorthand": static.StyleCSS + "\n.pos-cart{overflow:clip}",
		"cart table overflow-inline":    static.StyleCSS + "\n.pos-cart-table{overflow-inline:clip}",
		"cart panel clip pre-fit":       ".pos-cart{overflow-x:clip !important}\n" + static.StyleCSS,
		"cart table clip in media":      static.StyleCSS + "\n@media (min-width:64rem){.pos-cart-table{overflow-x:clip}}",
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
		// Unrelated max-width query after the fit (shell popover
		// settle origin, PR-B) cannot cap the cart.
		"unrelated max-width media": static.StyleCSS + "\n@media (max-width: 56rem){.shell-apps-grid{transform-origin:top center}}",
		// Same scoping for the alternate spellings: an unrelated
		// range-syntax query cannot cap the cart either.
		"unrelated range media": static.StyleCSS + "\n@media (width <= 56rem){.shell-apps-grid{transform-origin:top center}}",
		// Visible inline overflow and vertical scrolling of the
		// sticky column are the design, not masking.
		"panel overflow-x visible": static.StyleCSS + "\n.pos-cart{overflow-x:visible}",
		"column overflow-y auto":   static.StyleCSS + "\n.pos-col-side{overflow-y:auto}",
		"page overflow-x clip":     static.StyleCSS + "\nhtml{overflow-x:clip}",
	}
	for name, css := range good {
		if got := cartFitViolations(css); len(got) != 0 {
			t.Errorf("%s: false positive %v", name, got)
		}
	}
}
