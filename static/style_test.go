package static

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Design overhaul Group 1 (tokens + controls): the one stylesheet
// carries a light token set and a dark override of the same tokens,
// the full button/field control system, and no CSP-hostile assets
// (no @import, no url(), no data: URIs — default-src 'self').
func TestStyleTokensAndControls(t *testing.T) {
	for _, want := range []string{
		// Tokens, both themes.
		"--color-bg:", "--color-surface:", "--color-surface-raised:",
		"--color-text:", "--color-text-muted:", "--color-placeholder:",
		"--color-border:", "--color-control-border:",
		"--color-accent:", "--color-accent-hover:", "--color-accent-active:",
		"--color-on-accent:", "--color-focus:", "--color-required:",
		"--color-success:", "--color-danger:", "--color-warning-text:",
		"--color-info-text:", "--space-4:", "--radius-control:",
		"--radius-lg:", "--radius-xl:", "--shadow-sm:", "--shadow-md:",
		"--shadow-lg:", "--shadow-focus:", "--font-sans:",
		"--text-base:", "--weight-semibold:", "--control-height: 2.5rem",
		"--control-height-sm: 2.25rem", "color-scheme: light",
		".app-shell.theme-dark {", "color-scheme: dark",
		"body:has(> .app-shell.theme-dark)",
		// Buttons: every variant + states + icon sizing.
		".btn-primary", ".btn-secondary", ".btn-success", ".btn-danger",
		".btn-ghost", ".btn-sm", ".btn-icon", "button svg, .btn svg",
		"button:focus-visible, .btn:focus-visible",
		"button:disabled, .btn:disabled",
		// Fields: custom select, checkbox/radio/toggle, help/error.
		"select {", "appearance: none", "text-overflow: ellipsis",
		`[dir="rtl"] select`, "input::placeholder",
		"font-style: italic", ".field-help", ".field-error",
		`input[aria-invalid="true"]`,
		`input[type="checkbox"]:checked::after`,
		`input[type="radio"]:checked::after`,
		`input[type="checkbox"]:indeterminate`,
		`input[type="checkbox"].toggle`,
		"[required]:not([type=\"checkbox\"])",
		// Top-bar controls never wrap their label (logout defect).
		".shell-topbar button, .shell-topbar summary",
		"white-space: nowrap",
		"overflow-x: clip",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
	// --color-accent-active is a fill token (light on a light tenant
	// primary); as text, hovered links vanish. Text uses
	// --color-accent-text. (border-color/background fills are fine,
	// hence the leading space/brace in these patterns.)
	for _, banned := range []string{"@import", "url(", "data:", "http://", "https://",
		"  color: var(--color-accent-active)", "{ color: var(--color-accent-active)",
		"caret-color: var(--color-accent);"} {
		if strings.Contains(StyleCSS, banned) {
			t.Errorf("style.css contains %q (CSP default-src 'self' / no external assets)", banned)
		}
	}
}

// Design overhaul Group 4 (POS + storefront): the numpad, category
// chips and dimension/returns dialogs are styled (they shipped as
// native/inline boxes), the cashier is two-column from tablet
// width, and the storefront grids/cart/FAQ carry their own rules
// at a shop measure — all in this one stylesheet.
func TestStyleGroup4POSStorefront(t *testing.T) {
	for _, want := range []string{
		"body.pos-page .pos-numpad {",
		`body.pos-page .pos-numpad button[data-pos-key="⌫"]`,
		"body.pos-page .pos-category-chips a {",
		"body.pos-page dialog.dim-dialog, body.pos-page dialog.pos-returns-dialog {",
		"body.pos-page dialog.dim-dialog::backdrop",
		"body.pos-page .pos-returns-dialog .pos-refund-table {",
		// Tablet two-column cashier, capped below the 64rem desktop
		// breakpoint so it cannot override the wider desktop cart.
		"@media (min-width: 48rem) and (max-width: 63.99rem) {\n  body.pos-page .pos-layout",
		// Table block/scroll treatment stops below desktop width;
		// the refund-dialog table keeps it at every width.
		"@media (max-width: 79.99rem) {\n  body.shop-page main > section > .card table {",
		"@media (max-width: 79.99rem) {\n  body.shop-page .cart-section table {",
		"@media (max-width: 79.99rem) {\n  body.portal-page table {",
		// Product-card form column shrinks instead of overflowing
		// a two-across card at 320px.
		"grid-template-columns: minmax(0, 1fr);\n  gap: var(--space-2);\n  margin-top: auto;",
		"body.shop-page .product-card form > * { min-width: 0; }",
		"body.shop-page main { max-width: 72rem; }",
		"body.shop-page .announcement-bar {",
		"body.shop-page .banner-card {",
		"body.shop-page .categories-bar a.badge--info {",
		"body.shop-page .products-grid, body.shop-page .works-grid {",
		"body.shop-page .product-card button {",
		"body.shop-page .cart-section .amount {",
		"body.shop-page .faq-card summary {",
		"body.portal-page .btn-approve, body.portal-page .btn-reject {",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
}

// tokenValue extracts --name: #hex from the first block whose
// selector contains marker (":root {" or ".app-shell.theme-dark {").
func tokenValue(t *testing.T, marker, name string) string {
	t.Helper()
	start := strings.Index(StyleCSS, marker)
	if start < 0 {
		t.Fatalf("block %q not found", marker)
	}
	block := StyleCSS[start:]
	if end := strings.Index(block, "\n}\n"); end >= 0 {
		block = block[:end]
	}
	re := regexp.MustCompile(regexp.QuoteMeta(name) + `:\s*(#[0-9a-fA-F]{3,6})`)
	m := re.FindStringSubmatch(block)
	if m == nil {
		t.Fatalf("token %s not a hex colour in %q block", name, marker)
	}
	return m[1]
}

func contrastRatio(t *testing.T, a, b string) float64 {
	t.Helper()
	lum := func(hex string) float64 {
		hex = strings.TrimPrefix(hex, "#")
		if len(hex) == 3 {
			hex = strings.Repeat(hex[:1], 2) + strings.Repeat(hex[1:2], 2) + strings.Repeat(hex[2:], 2)
		}
		var ch [3]float64
		for i := 0; i < 3; i++ {
			v, err := strconv.ParseInt(hex[i*2:i*2+2], 16, 0)
			if err != nil {
				t.Fatalf("bad hex %q: %v", hex, err)
			}
			c := float64(v) / 255
			if c <= 0.03928 {
				ch[i] = c / 12.92
			} else {
				ch[i] = math.Pow((c+0.055)/1.055, 2.4)
			}
		}
		return 0.2126*ch[0] + 0.7152*ch[1] + 0.0722*ch[2]
	}
	l1, l2 := lum(a), lum(b)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

// Every text/background token pair the controls render clears
// WCAG AA 4.5:1 in BOTH themes.
func TestStyleContrastBothThemes(t *testing.T) {
	pairs := [][2]string{
		{"--color-text", "--color-bg"},
		{"--color-text", "--color-surface"},
		{"--color-text", "--color-surface-muted"},
		{"--color-text-muted", "--color-bg"},
		{"--color-text-muted", "--color-surface"},
		{"--color-placeholder", "--color-surface"},
		{"--color-on-accent", "--color-accent"},
		{"--color-on-accent", "--color-accent-hover"},
		{"--color-on-accent", "--color-accent-active"},
		{"--color-on-accent", "--color-success"},
		{"--color-on-accent", "--color-success-hover"},
		{"--color-accent-text", "--color-surface"},
		{"--color-accent-text", "--color-accent-soft"},
		{"--color-success-text", "--color-success-bg"},
		{"--color-warning-text", "--color-warning-bg"},
		{"--color-danger-text", "--color-danger-bg"},
		{"--color-danger-text", "--color-surface"},
		{"--color-info-text", "--color-info-bg"},
		{"--color-required", "--color-surface"},
	}
	for _, theme := range []string{":root {", ".app-shell.theme-dark {"} {
		for _, pair := range pairs {
			fg := tokenValue(t, theme, pair[0])
			bg := tokenValue(t, theme, pair[1])
			if r := contrastRatio(t, fg, bg); r < 4.5 {
				t.Errorf("%s %s (%s) on %s (%s) = %.2f:1, want >= 4.5:1",
					theme, pair[0], fg, pair[1], bg, r)
			}
		}
		// Control boundary clears WCAG 1.4.11 non-text 3:1.
		for _, bg := range []string{"--color-surface", "--color-bg"} {
			if r := contrastRatio(t, tokenValue(t, theme, "--color-control-border"), tokenValue(t, theme, bg)); r < 3 {
				t.Errorf("%s control border on %s = %.2f:1, want >= 3:1", theme, bg, r)
			}
		}
		// Danger button text is plain white in both themes.
		if r := contrastRatio(t, "#ffffff", tokenValue(t, theme, "--color-danger")); r < 4.5 {
			t.Errorf("%s white on --color-danger = %.2f:1, want >= 4.5:1", theme, r)
		}
		if r := contrastRatio(t, "#ffffff", tokenValue(t, theme, "--color-danger-hover")); r < 4.5 {
			t.Errorf("%s white on --color-danger-hover = %.2f:1, want >= 4.5:1", theme, r)
		}
	}
}

// Neutral surfaces (Instinct review 2026-12-15): a bright tenant
// primary (yellow) tinted large card backgrounds dark olive in
// dark mode. Large surfaces stay neutral; the primary colour is
// for buttons, active indicators, icons and small badges only.
func TestStyleLargeSurfacesNeutral(t *testing.T) {
	large := []string{
		"body.pos-page .pos-shift-head {",
		"body.pos-page .pos-totals {",
		"body.workorder-page .totals, body.invoice-page .totals {",
		"body.portal-invoice-page .totals {",
		"body.invoice-print-page .totals {",
		"body.sheetcut-page .result {",
		"body.shop-page .banner-card {",
		"body.shop-page .announcement-bar {",
		".report-table tr.total-tr td {",
		".shell-nav-link.is-active {",
		".tile:hover {",
	}
	for _, sel := range large {
		i := strings.Index(StyleCSS, sel)
		if i < 0 {
			t.Errorf("style.css missing rule %q", sel)
			continue
		}
		rest := StyleCSS[i:]
		end := strings.Index(rest, "}")
		if end < 0 {
			t.Fatalf("unterminated rule %q", sel)
		}
		if block := rest[:end]; strings.Contains(block, "background: var(--color-accent-soft)") ||
			strings.Contains(block, "background-color: var(--color-accent-soft)") {
			t.Errorf("large surface %q uses accent-soft background: %s", sel, block)
		}
	}
}

// Simulation fix P1 (2026-12-15): the active sub-bar chip rendered
// green-on-green — a:not(.btn):visited (0,2,1) outranked
// .shell-chip.is-active (0,2,0), so a visited active chip took
// --color-accent-text on the --color-accent fill and its label
// vanished. Every accent-filled active link must pin its
// on-accent text in :visited and :hover too, with specificity
// above the global visited/hover link rules. --color-on-accent
// itself is derived per tenant primary (dark on light colours)
// and contrast-swept in internal/store, so this holds for light
// tenant colours as well.
func TestStyleActivePillOnAccentText(t *testing.T) {
	for _, sel := range []string{
		".shell-subbar .shell-chip.is-active",
		".shell-subbar .shell-chip.is-active:visited",
		".shell-subbar .shell-chip.is-active:hover",
		".tabs a.active:visited",
		".tabs a.active:hover",
		".filters a.active:visited",
		".filters a.active:hover",
	} {
		i := strings.Index(StyleCSS, sel)
		if i < 0 {
			t.Errorf("style.css missing active-pill rule %q", sel)
			continue
		}
		rest := StyleCSS[i:]
		end := strings.Index(rest, "}")
		if end < 0 {
			t.Fatalf("unterminated rule %q", sel)
		}
		if block := rest[:end]; !strings.Contains(block, "color: var(--color-on-accent)") &&
			!strings.Contains(block, "color:var(--color-on-accent)") {
			t.Errorf("active-pill rule %q does not pin on-accent text: %s", sel, block)
		}
	}
}

// Simulation fixes P2/P3 (2026-12-15): the work-order pricing
// tab bar stuck at top:8px, sliding under the sticky shell top
// bar (61px desktop, ~110px with the search row) and the sticky
// sub-bar, so the pills were hidden while scrolling and section
// titles landed under the top bar on phones (scroll-margin 5rem
// < top bar + tab bar). The tab bar now sticks below the shell
// chrome via --sticky-offset, titles clear both bars, the last
// tabs stay reachable (end spacer + scroll padding), and the
// machine select spans two grid columns so name + plate price
// are readable instead of clipped at ~172px.
func TestStylePricingTabsStickyAndMachineSelect(t *testing.T) {
	for _, want := range []string{
		"--sticky-offset:",
		"top: var(--sticky-offset);",
		"scroll-margin-top: calc(var(--sticky-offset) + 5rem);",
		"scroll-padding-inline: var(--space-4);",
		"body.workorder-page .tabs::after",
		`label:has(> select[name="machine_id"])`,
		"grid-column: span 2;",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
	if strings.Contains(StyleCSS, "body.workorder-page .tabs {\n  position: sticky;\n  top: var(--space-2);") {
		t.Errorf("pricing tabs still stick at top: var(--space-2), under the shell top bar")
	}
	// Font zoom (18/20px root, headless-measured 2026-12-16): the
	// top bar wraps taller than the CSS rem guess (390px/20px:
	// 202px chrome vs 139px offset, tabs hidden under it), so
	// live.js measures the real sticky chrome and publishes
	// --sticky-offset in px.
	for _, want := range []string{
		"syncStickyOffset",
		"setProperty(\n        '--sticky-offset'",
		"ResizeObserver",
	} {
		if !strings.Contains(LiveJS, want) {
			t.Errorf("live.js missing sticky-offset sync %q", want)
		}
	}
	// No-JS fallback (Instinct v0.6.1 queue): the rem guess can
	// never be trusted to clear wrapped chrome, so without JS
	// the tab bar must not stick at all — it stays static in
	// flow (always fully visible/reachable) and section
	// headings get a generous fixed scroll-margin that clears
	// the tallest measured chrome + tab bar. Sticky tabs and
	// the exact measured margin are progressive enhancement:
	// live.js adds .has-measured-sticky to <html> only after
	// publishing the measured px offset.
	for _, want := range []string{
		"body.workorder-page .tabs {\n  position: static;",
		"html.has-measured-sticky body.workorder-page .tabs {\n  position: sticky;\n  top: var(--sticky-offset);",
		"scroll-margin-top: 16rem;",
		"html.has-measured-sticky body.workorder-page main > h2 {\n  scroll-margin-top: calc(var(--sticky-offset) + 5rem);",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing no-JS sticky fallback %q", want)
		}
	}
	// Narrow-width tier (Instinct #245 caveat, headless-measured
	// 2026-12-16 on the real work-order page, JS disabled,
	// 320/360/390/768/1280px x root font 16/20/24): a flat rem
	// margin scales with the font, but chrome wrapping grows
	// faster as width/font shrinks — at 320px/24px the sticky
	// chrome + tab bar need 406px = 16.9rem, so #245's 14.5rem
	// (348px) landed the heading under the tab bar once JS
	// stuck it, and only 34px below the chrome itself. The
	// breakpoint is in rem on purpose: media-query rem tracks
	// the browser's initial font size, so max-width: 15rem
	// selects exactly the narrow width/font ratios that wrap
	// tallest (<=360px at 24px root, <=300px at 20px), and
	// 18rem clears the worst measured need with headroom.
	// The 16rem base clears every wider measured combo (worst
	// 13.95rem at 320-390px/20px) with headroom for longer
	// shop/user names wrapping one more chrome row.
	const narrowTier = "@media (max-width: 15rem) {\n" +
		"  body.workorder-page main > h2 {\n" +
		"    scroll-margin-top: 18rem;\n" +
		"  }\n" +
		"}"
	if !strings.Contains(StyleCSS, narrowTier) {
		t.Errorf("style.css missing narrow-width no-JS scroll-margin tier %q", narrowTier)
	}
	// The tier must come after the base heading rule or the
	// base 16rem would win at narrow widths.
	if i, j := strings.Index(StyleCSS, "scroll-margin-top: 16rem;"),
		strings.Index(StyleCSS, narrowTier); i < 0 || j < i {
		t.Errorf("narrow-width scroll-margin tier does not follow the base heading rule")
	}
	// No fixed rem scroll-margin may shrink below the measured
	// safe floor (the JS calc() rule is the only other one and
	// is exact by measurement, so it is not matched here).
	for _, m := range regexp.MustCompile(`scroll-margin-top: ([0-9.]+)rem;`).
		FindAllStringSubmatch(StyleCSS, -1) {
		if v, err := strconv.ParseFloat(m[1], 64); err != nil || v < 16 {
			t.Errorf("fixed scroll-margin-top %srem shrinks below the 16rem safe floor", m[1])
		}
	}
	if strings.Contains(StyleCSS, "\nbody.workorder-page .tabs {\n  position: sticky;") {
		t.Errorf("pricing tabs stick without JS at the rem-guess offset, under wrapped chrome")
	}
	if !strings.Contains(LiveJS, "classList.add('has-measured-sticky')") {
		t.Errorf("live.js does not enable measured sticky tabs")
	}
	// The class must be added only after the first measurement,
	// never before it (tabs would stick at the rem guess).
	if i, j := strings.Index(LiveJS, "syncStickyOffset();"),
		strings.Index(LiveJS, "classList.add('has-measured-sticky')"); i < 0 || j < i {
		t.Errorf("live.js enables sticky tabs before measuring the chrome")
	}
}

// Simulation fixes P2 (2026-12-15): invoices KPI cards used
// .kpi-row, which had no rule at all — three full-width tall
// cards stacked (977x110px on desktop) — and the filter tabs
// grew from content width, so the five buttons were unequal.
// Suppliers table measured ~1798px wide because the in-cell
// payment/adjustment forms sized to max-content (~1413px),
// clipping the forms inside an endless internal scroll. The
// KPI row is now an equal grid, invoice tabs share width
// equally, and (Group A polish) the supplier payment/note forms
// collapse behind <details> instead of a capped open form cell.
func TestStyleInvoicesKPIAndSuppliersFormCell(t *testing.T) {
	for _, want := range []string{
		".kpi-row {",
		"grid-template-columns: repeat(auto-fit, minmax(min(100%, 10rem), 1fr));",
		"body.invoices-page .tabs a {",
		"flex: 1 1 0;",
		"body.suppliers-page .supplier-actions label { text-align: start; }",
		"body.suppliers-page .supplier-actions select { width: 100%; min-width: 0; }",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
}

// Open-UI polish PR-A (2026-12-23): motion + press feedback.
// Interaction patterns adapted to PrintFlow's own tokens (the
// upstream gallery carries no licence, so no code/text/assets/
// colours were copied). One ease-out, short durations, no
// bounce/overshoot; press feedback is a transform on every
// tappable surface; hover lift exists only where a fine pointer
// can actually hover; reduced-motion neutralises the press
// transforms themselves (not just their duration), scoped to
// the press selectors so positioning transforms (toggle knob,
// summary chevrons) keep working.
func TestStyleMotionPressFeedback(t *testing.T) {
	// Motion tokens pinned; the single cubic-bezier in the file
	// is the ease-out token (no bounce/overshoot curve anywhere).
	for _, want := range []string{
		"--ease-out: cubic-bezier(.22, 1, .36, 1);",
		"--duration-fast: 120ms;",
		"--duration-base: 180ms;",
		"--press-scale: .98;",
		"--press-scale-lg: .99;",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing motion token %q", want)
		}
	}
	if n := strings.Count(StyleCSS, "cubic-bezier("); n != 1 {
		t.Errorf("style.css has %d cubic-bezier curves, want exactly 1 (--ease-out, no bounce)", n)
	}
	// Keyframes: PR-A banned them (transition-only); PR-B
	// relaxed that narrowly for the two named settle keyframes
	// (details[open] panels must animate on every open with no
	// JS — a transition has no from-state when display flips
	// from none, and @starting-style would leave non-Chromium
	// engines abrupt), and PR-C added pf-spin for the submit
	// busy spinner, and PR-D added pf-alert-in for the
	// error/notice enter. Bodies/selectors are pinned in
	// TestStylePopoverSettle / TestStyleSubmitBusy /
	// TestStyleCompletionAlertEmpty; any fifth keyframes fails.
	if n := len(keyframesRe.FindAllString(cssCommentRe.ReplaceAllString(StyleCSS, ""), -1)); n != 4 {
		t.Errorf("style.css has %d @keyframes, want exactly 4 (pf-settle, pf-backdrop-fade, pf-spin, pf-alert-in)", n)
	}

	// Press feedback on every tappable surface. Buttons keep
	// their 1px settle and add the scale; large link cards use
	// the gentler large scale; .kpi-card/.pos-card are not
	// interactive (the POS card's add button is a <button>), so
	// they deliberately carry no press transform.
	for _, want := range []string{
		"transform: translateY(1px) scale(var(--press-scale));",
		".tile:active { transform: translateY(0) scale(var(--press-scale-lg)); }",
		".report-index-card:active { transform: scale(var(--press-scale-lg)); }",
		".filters a:active, .tabs a:active, .shell-chip:active,",
		".shell-nav-link:active, .shell-app:active, a.badge:active,",
		"body.pos-page .pos-nav a:active, body.pos-page .pos-shift-chips a:active,",
		"body.pos-page .pos-category-chips a:active,",
		".shell-apps summary:active, .shell-notifications summary:active,",
		".shell-user-menu summary:active, .shell-prefs summary:active {",
		"transform: scale(var(--press-scale));",
		"body.pos-page .pos-numpad button:active {",
		// Centre origin is direction-neutral, so press scale
		// needs no RTL mirror.
		"transform-origin: center;",
		".tile:hover:active, .report-index-card:hover:active {",
		// Disabled controls never move.
		"button:disabled, .btn:disabled, .btn[aria-disabled=\"true\"] {",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing press-feedback rule %q", want)
		}
	}
	if i := strings.Index(StyleCSS, "button:disabled, .btn:disabled"); i < 0 ||
		!strings.Contains(StyleCSS[i:i+400], "transform: none;") {
		t.Errorf("disabled buttons no longer pin transform: none")
	}

	rules := cssRules(t, StyleCSS)

	// Hover lift (upward translate) only inside a fine-pointer
	// hover media query — on touch it would stick after a tap.
	lifts := 0
	for _, r := range rules {
		if !strings.Contains(r.selector, ":hover") ||
			!regexp.MustCompile(`transform:[^;]*translateY\(-`).MatchString(r.body) {
			continue
		}
		lifts++
		hoverGated := ruleFinePointerGated(r)
		if !hoverGated {
			t.Errorf("hover lift %q is not inside @media (hover: hover) and (pointer: fine) (context: %v)",
				r.selector, r.context)
		}
	}
	if lifts == 0 {
		t.Errorf("no hover-lift rule found; tile/report-card lift was lost")
	}
	// The base .tile:hover keeps colour only — no transform,
	// no shadow — so touch taps do not stick lifted.
	for _, r := range rules {
		if r.selector == ".tile:hover" && len(r.context) == 0 &&
			(strings.Contains(r.body, "transform:") || strings.Contains(r.body, "box-shadow:")) {
			t.Errorf("base .tile:hover still lifts unconditionally: %s", r.body)
		}
		if r.selector == "button:hover, .btn:hover, .btn-primary:hover" &&
			strings.Contains(r.body, "box-shadow:") {
			t.Errorf("base button hover still shadows unconditionally (sticky on touch): %s", r.body)
		}
	}

	// Button hover shadow vs disabled/press (review fix): the
	// fine-pointer hover rule sits at EOF, after
	// button:disabled { box-shadow: none }, so a bare
	// button:hover (0,1,1) ties disabled and wins on order —
	// a disabled button gained a shadow on hover. And
	// .btn:not(.btn-ghost):hover (0,3,0) outranked the media
	// block's button:active/.btn:active (max 0,2,0), so a
	// hovered .btn kept its shadow while pressed. The hover
	// selectors therefore exclude disabled (and ghost — the
	// :not()s raise button hover above .btn-ghost:hover's
	// shadow:none, so ghost must be excluded explicitly, not
	// left to specificity), and the press rule repeats the
	// hover selectors with :active appended so its
	// specificity strictly beats the hover rule's.
	const hoverBtn = "button:not(:disabled):not(.btn-ghost):hover"
	const hoverBtnClass = ".btn:not(.btn-ghost):not(:disabled):not([aria-disabled=\"true\"]):hover"
	hoverShadowPinned, pressShadowPinned := false, false
	for _, r := range rules {
		hoverGated := ruleFinePointerGated(r)
		if hoverGated && !strings.Contains(r.selector, ":active") &&
			strings.Contains(r.selector, hoverBtn) &&
			strings.Contains(r.selector, hoverBtnClass) &&
			strings.Contains(r.body, "box-shadow: var(--shadow-sm)") {
			hoverShadowPinned = true
		}
		if hoverGated &&
			strings.Contains(r.selector, hoverBtn+":active") &&
			strings.Contains(r.selector, hoverBtnClass+":active") &&
			strings.Contains(r.body, "box-shadow: none") {
			pressShadowPinned = true
		}
	}
	if !hoverShadowPinned {
		t.Errorf("fine-pointer button hover shadow is not pinned to disabled/ghost-excluding selectors %q / %q",
			hoverBtn, hoverBtnClass)
	}
	if !pressShadowPinned {
		t.Errorf("fine-pointer press shadow:none does not outrank hover via %q / %q",
			hoverBtn+":active", hoverBtnClass+":active")
	}
	// General form, so a later rule cannot reintroduce either
	// bug: ANY button/.btn :hover selector that sets a real
	// (non-none) box-shadow must exclude :disabled and
	// .btn-ghost, exclude [aria-disabled="true"] when it
	// targets a .btn* class, and live inside the fine-pointer
	// media query. The class match covers every .btn variant
	// (.btn-primary/-secondary/-success/-danger/-ghost/-sm/
	// -icon/…): variants compose with .btn, so an ungated
	// .btn-primary:hover shadow would shadow a disabled
	// primary, and a .btn:not(:disabled):hover shadow would
	// still shadow ghost and aria-disabled .btn anchors.
	// (box-shadow: none rules like .btn-ghost:hover are
	// exempt — the existing variant hovers set colour only,
	// so none trips this; non-button hover shadows like the
	// active tab pill are out of scope.) Selector lists are
	// split on top-level commas only — commas inside
	// :not(...) do not split.
	splitSelectors := func(sel string) []string {
		var parts []string
		depth, start := 0, 0
		for i := 0; i < len(sel); i++ {
			switch sel[i] {
			case '(':
				depth++
			case ')':
				depth--
			case ',':
				if depth == 0 {
					parts = append(parts, strings.TrimSpace(sel[start:i]))
					start = i + 1
				}
			}
		}
		return append(parts, strings.TrimSpace(sel[start:]))
	}
	// Positive matching strips :not(...) first, so an
	// explicitly non-button selector (a:not(.btn):hover) is
	// not flagged, and the bare-button part's
	// :not(.btn-ghost) does not trigger the aria-disabled
	// requirement — that state is .btn-only styling, while a
	// bare <button> disables via :disabled. Exclusions are
	// still checked against the unstripped selector.
	stripNot := func(sel string) string {
		var b strings.Builder
		for i := 0; i < len(sel); {
			if !strings.HasPrefix(sel[i:], ":not(") {
				b.WriteByte(sel[i])
				i++
				continue
			}
			i += len(":not")
			depth := 0
			for i < len(sel) {
				switch sel[i] {
				case '(':
					depth++
				case ')':
					depth--
				}
				i++
				if depth == 0 {
					break
				}
			}
		}
		return b.String()
	}
	buttonish := regexp.MustCompile(`(^|[\s>+~])button([\s.:#\[]|$)` + `|\.btn[-\w]*`)
	btnClass := regexp.MustCompile(`\.btn[-\w]*`)
	shadowDecl := regexp.MustCompile(`box-shadow:\s*([^;]+);`)
	for _, r := range rules {
		realShadow := false
		for _, m := range shadowDecl.FindAllStringSubmatch(r.body, -1) {
			if strings.TrimSpace(m[1]) != "none" {
				realShadow = true
			}
		}
		if !realShadow {
			continue
		}
		hoverGated := ruleFinePointerGated(r)
		for _, part := range splitSelectors(r.selector) {
			positive := stripNot(part)
			if !strings.Contains(part, ":hover") || !buttonish.MatchString(positive) {
				continue
			}
			if !hoverGated {
				t.Errorf("button hover shadow %q is not inside @media (hover: hover) and (pointer: fine) (context: %v)",
					part, r.context)
			}
			if !strings.Contains(part, ":not(:disabled)") {
				t.Errorf("button hover shadow %q does not exclude :disabled; disabled buttons would shadow on hover", part)
			}
			if !strings.Contains(part, ":not(.btn-ghost)") {
				t.Errorf("button hover shadow %q does not exclude .btn-ghost; ghost buttons would shadow on hover", part)
			}
			if btnClass.MatchString(positive) &&
				!strings.Contains(part, `:not([aria-disabled="true"])`) {
				t.Errorf("button hover shadow %q does not exclude [aria-disabled=\"true\"]; aria-disabled .btn anchors would shadow on hover", part)
			}
		}
	}

	// Work-order tabs: body.workorder-page .tabs a outranks the
	// generic .tabs a transition, so its own transition must
	// carry transform or the press scale snaps instead of
	// easing. Background stays untransitioned so the :target
	// active state still lands instantly on the jump.
	workorderTabs := false
	for _, r := range rules {
		if r.selector != "body.workorder-page .tabs a" || len(r.context) != 0 {
			continue
		}
		workorderTabs = true
		m := regexp.MustCompile(`(?s)transition:\s*([^;]+);`).FindStringSubmatch(r.body)
		if m == nil {
			t.Errorf("work-order tabs rule lost its transition: %s", r.body)
			continue
		}
		if !strings.Contains(m[1], "transform") {
			t.Errorf("work-order tabs transition %q lacks transform; press feedback snaps", m[1])
		}
		if strings.Contains(m[1], "background") {
			t.Errorf("work-order tabs transition %q animates background; :target state must land instantly", m[1])
		}
	}
	if !workorderTabs {
		t.Errorf("body.workorder-page .tabs a rule not found")
	}

	// Reduced motion: durations collapse AND the press/hover
	// transforms themselves are neutralised, scoped to those
	// selectors — never a blanket transform:none, which would
	// break positioning transforms (toggle knob translateY).
	// General form in reducedPressViolations so the mutation
	// test covers this site too: the block only counts under
	// the exact reduced-motion prelude (PR #271 review B2).
	for _, v := range reducedPressViolations(t, StyleCSS) {
		t.Error(v)
	}

	// Motion is transform/opacity/paint only, hover lift/shadow
	// is fine-pointer gated, and the reduced-motion kill switch
	// covers ::backdrop — general form in motionGuardViolations
	// (PR-E: the shorthand-only transition scan, the substring
	// hover-media check, and the selector-blind kill-switch
	// check each let a mutation through; see the mutation test).
	for _, v := range motionGuardViolations(t, StyleCSS) {
		t.Error(v)
	}
}

// Open-UI polish PR-B (2026-12-23): shell popovers (apps grid,
// notifications/user drawers, prefs form) and POS modal dialogs
// settle in — fade + 4px drop + scale .98->1, 180ms, the one
// ease-out, origin at the summary anchor corner. Pattern only
// (picker/cart sheet slides in and settles at a stable resting
// position); no upstream code/text/assets/colours. Keyframes are
// from-only so the resting state is the natural identity:
// reduced motion (duration collapsed to .01ms) and animation end
// leave no transform/opacity applied. Closing stays instant —
// details/dialog close has no CSS exit hook without JS, and
// live.js Esc/focus-restore behaviour is untouched.
func TestStylePopoverSettle(t *testing.T) {
	// Exactly the two named keyframes, exact from-only bodies:
	// transform/opacity only, no overshoot values, no to/100%
	// frame that could pin a non-identity rest state.
	for _, want := range []string{
		"@keyframes pf-settle {\n  from { opacity: 0; transform: translateY(-4px) scale(.98); }\n}",
		"@keyframes pf-backdrop-fade {\n  from { opacity: 0; }\n}",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing settle keyframes %q", want)
		}
	}
	// General form (mutation-tested below): exactly the two
	// named keyframes and two pinned shorthands, no animation
	// longhand/vendor prefix outside the reduced-motion kill
	// switch — fill-mode included, so the rest state stays the
	// natural identity — and the kill switch carrying its
	// pinned duration/delay/iteration longhands.
	for _, v := range settleAnimationViolations(t, StyleCSS) {
		t.Error(v)
	}

	// Every panel animates only while open: shell panels via
	// details[open] (replays each open, closed panels never
	// animate or flash), POS dialogs via :modal (the no-JS
	// server-rendered open fallback sits in flow and must not
	// animate on page load; pos.js showModal() triggers it).
	for _, want := range []string{
		".shell-apps[open] .shell-apps-grid,\n.shell-notifications[open] .shell-drawer,\n.shell-user-menu[open] .shell-drawer,\n.shell-prefs[open] form,\nbody.pos-page dialog.dim-dialog:modal,\nbody.pos-page dialog.pos-returns-dialog:modal {\n  animation: pf-settle var(--duration-base) var(--ease-out);\n}",
		"body.pos-page dialog.dim-dialog::backdrop,\nbody.pos-page dialog.pos-returns-dialog::backdrop {\n  animation: pf-backdrop-fade var(--duration-base) var(--ease-out);\n}",
		// Origins at the anchor corner. Apps grid anchors
		// inset-inline-start (right in RTL); drawers/prefs anchor
		// inset-inline-end (left in RTL). transform-origin has no
		// logical keywords, so physical corners mirror by [dir].
		"[dir=\"rtl\"] .shell-apps[open] .shell-apps-grid { transform-origin: top right; }",
		"[dir=\"ltr\"] .shell-apps[open] .shell-apps-grid { transform-origin: top left; }",
		"[dir=\"rtl\"] .shell-notifications[open] .shell-drawer,\n[dir=\"rtl\"] .shell-user-menu[open] .shell-drawer,\n[dir=\"rtl\"] .shell-prefs[open] form { transform-origin: top left; }",
		"[dir=\"ltr\"] .shell-notifications[open] .shell-drawer,\n[dir=\"ltr\"] .shell-user-menu[open] .shell-drawer,\n[dir=\"ltr\"] .shell-prefs[open] form { transform-origin: top right; }",
		"body.pos-page dialog.dim-dialog:modal,\nbody.pos-page dialog.pos-returns-dialog:modal { transform-origin: center; }",
		// Narrow screens pin panels to the viewport (existing
		// <=56rem rule), so the anchor corner no longer applies.
		"[dir] .shell-apps[open] .shell-apps-grid,\n  [dir] .shell-notifications[open] .shell-drawer,\n  [dir] .shell-user-menu[open] .shell-drawer,\n  [dir] .shell-prefs[open] form { transform-origin: top center; }",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing settle rule %q", want)
		}
	}
	// The <=56rem top-centre origin has the SAME specificity as
	// the [dir="rtl"/"ltr"] corner rules ([dir] is one
	// attribute selector either way), so it wins by source
	// order alone: it must stay after every corner rule.
	centre := strings.Index(StyleCSS, "[dir] .shell-apps[open] .shell-apps-grid,")
	for _, corner := range []string{
		"[dir=\"rtl\"] .shell-apps[open] .shell-apps-grid { transform-origin: top right; }",
		"[dir=\"ltr\"] .shell-apps[open] .shell-apps-grid { transform-origin: top left; }",
		"[dir=\"rtl\"] .shell-prefs[open] form { transform-origin: top left; }",
		"[dir=\"ltr\"] .shell-prefs[open] form { transform-origin: top right; }",
	} {
		if centre < 0 || centre < strings.Index(StyleCSS, corner) {
			t.Errorf("<=56rem top-centre origin must come after corner rule %q (equal specificity, source order decides)", corner)
		}
	}

	// Closed details stay closed (regression pin): the author
	// display on panels overrides the UA hiding rule, so this
	// :not([open]) rule is what keeps closed panels unlaid-out;
	// the settle animation must never resurrect them.
	if !strings.Contains(StyleCSS, ".shell-apps:not([open]) .shell-apps-grid,\n.shell-notifications:not([open]) .shell-drawer,\n.shell-user-menu:not([open]) .shell-drawer,\n.shell-prefs:not([open]) form { display: none; }") {
		t.Errorf("closed-details display:none rule changed; closed panels could flash or lay out")
	}

	// Reduced motion: the kill switch collapses animation
	// duration (and zeroes delay — pinned in
	// settleAnimationViolations), and must name
	// dialog::backdrop explicitly — * / *::before / *::after
	// do not match ::backdrop, so the backdrop fade would
	// otherwise run at full duration.
	if !strings.Contains(StyleCSS, "*, *::before, *::after, dialog::backdrop {") {
		t.Errorf("reduced-motion kill switch does not cover dialog::backdrop")
	}
}

// The settle guard itself is mutation-tested (PR #268 review):
// animation longhands and vendor prefixes must not bypass the
// pinned shorthands/keyframes, and an animation-delay anywhere
// outside the reduced-motion kill switch defeats reduced motion
// (the element waits, then animates) even with duration collapsed.
func TestStylePopoverSettleGuardMutations(t *testing.T) {
	bad := map[string]string{
		"longhands":              StyleCSS + "\n.shell-apps-grid{animation-name:pf-settle;animation-duration:2s;animation-timing-function:linear}",
		"vendor keyframes":       StyleCSS + "\n@-webkit-keyframes pf-x{from{width:1px}}\n.shell-apps-grid{-webkit-animation-name:pf-x;-webkit-animation-duration:2s}",
		"vendor shorthand":       StyleCSS + "\n.shell-apps-grid{-webkit-animation:pf-settle 2s}",
		"backdrop delay":         StyleCSS + "\ndialog.dim-dialog::backdrop{animation-delay:1s}",
		"extra keyframes":        StyleCSS + "\n@keyframes pf-x{from{opacity:0}}",
		"unpinned shorthand":     StyleCSS + "\n.shell-apps-grid{animation:pf-settle 2s linear}",
		"fill mode":              StyleCSS + "\n.shell-apps[open] .shell-apps-grid{animation-fill-mode:both}",
		"kill-switch delay gone": strings.Replace(StyleCSS, "    animation-delay: 0ms !important;\n", "", 1),
		// Prepending a selector to the grouped settle rule
		// broadens who animates while the substring pin and a
		// contains-[open] scope check both still pass.
		"selector broadened": strings.Replace(StyleCSS, ".shell-apps[open] .shell-apps-grid,\n.shell-notifications[open] .shell-drawer,", ".anything,\n.shell-apps[open] .shell-apps-grid,\n.shell-notifications[open] .shell-drawer,", 1),
		// PR-C spinner: the pf-spin shorthand is pinned to the
		// exact .is-busy ::after selector and value; broadening
		// the selector, retiming it, or spinning anything else
		// must fail the same guard.
		"spinner selector broadened": strings.Replace(StyleCSS, "button.is-busy::after {", "button.is-busy::after, .anything::after {", 1),
		"spinner retimed":            strings.Replace(StyleCSS, "animation: pf-spin .7s linear infinite;", "animation: pf-spin 2s linear infinite;", 1),
		"spinner elsewhere":          StyleCSS + "\n.tile::after{animation:pf-spin .7s linear infinite}",
		"spinner longhand":           StyleCSS + "\nbutton.is-busy::after{animation-duration:2s}",
		// PR-D alert enter: pinned to the role-scoped summaries
		// only. Dropping the [role=...] scope (the PR #270 B1
		// regression) would animate every static/in-form
		// p.error/p.notice note on load; adding a selector
		// broadens it the same way.
		"alert role scope dropped": strings.Replace(StyleCSS, `p.error[role="alert"], p.notice[role="status"] {`, "p.error, p.notice {", 1),
		"alert selector broadened": strings.Replace(StyleCSS, `p.error[role="alert"], p.notice[role="status"] {`, `p.error[role="alert"], p.notice[role="status"], .warning {`, 1),
		"alert retimed":            strings.Replace(StyleCSS, "animation: pf-alert-in var(--duration-base) var(--ease-out);", "animation: pf-alert-in 2s linear;", 1),
		"alert elsewhere":          StyleCSS + "\n.warning{animation:pf-alert-in var(--duration-base) var(--ease-out)}",
	}
	for name, css := range bad {
		if got := settleAnimationViolations(t, css); len(got) == 0 {
			t.Errorf("%s: mutation not caught", name)
		}
	}
	good := map[string]string{
		"origin tweak":  StyleCSS + "\n.shell-apps-grid{transform-origin:top center}",
		"comment only":  StyleCSS + "\n/* animation-delay: 1s; @keyframes pf-x {} */",
		"transition ok": StyleCSS + "\n.shell-apps-grid{transition:opacity var(--duration-base) var(--ease-out)}",
	}
	for name, css := range good {
		if got := settleAnimationViolations(t, css); len(got) != 0 {
			t.Errorf("%s: false positive %v", name, got)
		}
	}
}

// Open-UI polish PR-C (2026-12-23): submit busy state. Pattern
// adapted (primary CTA morphs to an in-button spinner while the
// request is in flight; checks expose progress and announce
// completion once) — no upstream code/text/assets/colours. The
// adaptation is busy-only: NO fake success check, because the
// server-rendered next page is the success signal. live.js adds
// .is-busy + aria-busy on submit and disables the submitter on
// the next tick (disabling synchronously would drop a named
// submitter's value from the entry list). The spinner is a
// border-drawn ::after overlay (currentColor, no asset/data-URI,
// CSP-safe) positioned absolute so the button never changes size
// — no layout jump in table cells or the POS cart panel. Busy
// colours are captured by live.js into --pf-busy-* before
// disabling, so the CTA keeps its identity (primary/danger/
// secondary/POS checkout, dark + tenant primary themes) instead
// of greying out like a plain disabled button; the var()
// fallbacks are the primary tokens for any path that sets the
// class without capture.
func TestStyleSubmitBusy(t *testing.T) {
	for _, want := range []string{
		"@keyframes pf-spin {\n  to { transform: rotate(360deg); }\n}",
		"button.is-busy, button.is-busy:hover, button.is-busy:active {",
		"position: relative;",
		"cursor: progress;",
		"color: var(--pf-busy-color, var(--color-on-accent));",
		"background: var(--pf-busy-bg, var(--color-accent));",
		"border-color: var(--pf-busy-border, var(--color-accent));",
		"button.is-busy::after {",
		"content: \"\";",
		"position: absolute;",
		// Geometry pinned (PR #269 review B1): the ring must fit
		// inside the button's inline padding zone so it never
		// covers the label on narrow short-label submits
		// (btn-sm «انقل»: 12px padding, 14px font). The absolute
		// ::after's containing block is the padding box, so the
		// 1px border is NOT available: inset + ring must stay
		// under the padding alone. .7em ring at 2px inset ends
		// at 2px+.7em — btn-sm 2+9.8=11.8px < 12px padding,
		// normal button 2+10.5=12.5px < 16px (15px font). The
		// earlier .8em ended at 13.2px on btn-sm, intruding
		// 1.2px past the padding onto the label's final ل tail;
		// the original 1em at var(--space-2)=8px intruded ~9px.
		"inset-inline-end: 2px;",
		"width: .7em;",
		"height: .7em;",
		"border: 2px solid currentColor;",
		"border-top-color: transparent;",
		"border-radius: 50%;",
		"animation: pf-spin .7s linear infinite;",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing submit-busy rule %q", want)
		}
	}
	// The spinner rule itself must stay layout-neutral: absolute
	// overlay only, no width/height/padding/margin-inline that
	// would resize the button or shift neighbours (margin-top
	// centres the ring without a transform, so reduced motion's
	// static ring stays centred).
	for _, r := range cssRules(t, StyleCSS) {
		if r.selector != "button.is-busy::after" {
			continue
		}
		for _, banned := range []string{"padding", "margin-inline", "margin-left", "margin-right", "float"} {
			if strings.Contains(r.body, banned) {
				t.Errorf("spinner rule uses %q; overlay must not shift layout: %s", banned, r.body)
			}
		}
		if !strings.Contains(r.body, "margin-top: -.35em;") {
			t.Errorf("spinner rule lost margin-top centring: %s", r.body)
		}
	}
	// live.js wiring pins: deferred disable (entry-list safety),
	// bfcache restore, opt-out. Behaviour is asserted in
	// static/live.test.js; these keep the hooks from vanishing.
	for _, want := range []string{
		"data-no-busy",
		"is-busy",
		"aria-busy",
		"pageshow",
		"--pf-busy-bg",
	} {
		if !strings.Contains(LiveJS, want) {
			t.Errorf("live.js missing submit-busy wiring %q", want)
		}
	}
}

// Open-UI polish PR-D (2026-12-23): completion recede, alert
// enter, empty-state anchor. Patterns adapted (Asana Shot 0315:
// completing the final checklist item crossfades/morphs and the
// content slides up; Shop Shot 0364: animated empty state) —
// no upstream code/text/assets/colours (gallery has no
// licence), and no mascot/celebration: calm ERP. Honest limit:
// the checklist is server-rendered, so there is no in-place
// morph/collapse without JS (none added for this) and no load
// animation (it would replay on every dashboard visit);
// instead done rows recede visually and carry transition
// properties ready for any future in-place state change.
// No strikethrough: a done step's link stays useful (review /
// edit), so it recedes by weight + muted colour only and
// returns to accent-text on hover/focus. Muted text stays
// >=4.5:1: light #52645a on the done-row mix (#f8f9f7) is
// 5.97:1 and on the empty mix (#f5f7f5) 5.86:1; dark #b9c8be
// on #1e2721 / #1f2822 is 8.83:1 / 8.71:1. The filled done
// mark pairs --color-accent with --color-on-accent (the button
// pairing, tenant-derived), never a fixed colour.
func TestStyleCompletionAlertEmpty(t *testing.T) {
	for _, want := range []string{
		// Checklist: pending = hollow ring + semibold link;
		// done = filled mark, muted regular-weight link on a
		// subtle wash. The pending ○ glyph is transparent —
		// the ring itself is the mark (aria-hidden either way).
		".checklist li {\n  transition: color var(--duration-base) var(--ease-out),\n    background-color var(--duration-base) var(--ease-out);\n}",
		".checklist-mark {\n  display: inline-flex;\n  align-items: center;\n  justify-content: center;\n  height: 1.25rem;\n  border: 2px solid var(--color-control-border);\n  border-radius: 50%;\n  color: transparent;\n  font-size: var(--text-xs);\n  line-height: 1;\n  transition: color var(--duration-base) var(--ease-out),\n    background-color var(--duration-base) var(--ease-out),\n    border-color var(--duration-base) var(--ease-out);\n}",
		".checklist li.is-done {\n  background: color-mix(in srgb, var(--color-surface-muted) 40%, var(--color-surface));\n}",
		".checklist li.is-done .checklist-mark {\n  background: var(--color-accent);\n  border-color: var(--color-accent);\n  color: var(--color-on-accent);\n}",
		".checklist li.is-done a { font-weight: 400; }",
		".checklist li.is-done a:hover,\n.checklist li.is-done a:focus-visible { color: var(--color-accent-text); }",
		// Wizard checklist shares the recede (its badge already
		// carries ✓ تمت/لسه as text).
		".setup-table tr.is-done a { color: var(--color-text-muted); font-weight: 400; }",
		".setup-table tr.is-done a:hover,\n.setup-table tr.is-done a:focus-visible { color: var(--color-accent-text); }",
		// Alert enter: from-only fade + 2px drop, scoped by the
		// live role so only announced summaries animate. Bare
		// p.error/p.notice also carries static/in-form notes
		// (POS payment-method warnings, shop announcement,
		// login hint, scan result, in-form duplicates) which
		// must never animate on load (PR #270 review B1).
		"@keyframes pf-alert-in {\n  from { opacity: 0; transform: translateY(-2px); }\n}",
		`p.error[role="alert"], p.notice[role="status"] {` + "\n  animation: pf-alert-in var(--duration-base) var(--ease-out);\n}",
		// Empty anchor: dashed ring + centre dot, CSS shapes
		// only (no emoji/asset/data-URI), on the existing
		// .empty / .empty-row / .pos-empty surfaces — no
		// template churn, Arabic text unchanged. Static, not
		// looping: an empty list is a resting state.
		".empty::before,\ntbody tr.empty-row td::before,\nbody.pos-page .pos-empty::before {\n  content: \"\";\n  display: block;\n  width: 2.25rem;\n  height: 2.25rem;\n  margin: 0 auto var(--space-3);\n  border: 2px dashed var(--color-control-border);\n  border-radius: 50%;\n  background: radial-gradient(circle, var(--color-control-border) 0 3px, transparent 4px);\n}",
		// Compact surfaces keep no anchor: kanban columns and
		// the POS cart would bloat; print never shows it.
		"[data-kanban-column] .empty::before,\ntbody tr.empty-row.pos-cart-empty td::before { content: none; }",
		"@media print {\n  .empty::before,\n  tbody tr.empty-row td::before,\n  body.pos-page .pos-empty::before { content: none; }\n}",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css missing completion/alert/empty rule %q", want)
		}
	}
	// No strikethrough on done links (still useful), and no
	// opacity recede (it would drop muted text under 4.5:1).
	for _, r := range cssRules(t, StyleCSS) {
		if strings.Contains(r.selector, ".checklist") || strings.Contains(r.selector, ".setup-table") {
			if strings.Contains(r.body, "line-through") {
				t.Errorf("done checklist rule %q strikes through a still-useful link", r.selector)
			}
			if strings.Contains(r.body, "opacity:") {
				t.Errorf("checklist rule %q recedes via opacity (contrast risk)", r.selector)
			}
		}
	}
	// The alert animation is covered by the reduced-motion
	// kill switch (duration collapsed, delay zeroed — pinned
	// in settleAnimationViolations); from-only keyframes leave
	// the resting state at natural identity.
	for _, v := range settleAnimationViolations(t, StyleCSS) {
		t.Error(v)
	}
}

var (
	// Vendor-prefixed keyframes count too: @-webkit-keyframes
	// slipped past a literal "@keyframes" count (PR #268 review).
	keyframesRe = regexp.MustCompile(`(?i)@(?:-\w+-)?keyframes\s+([\w-]+)`)
	// Any animation property: shorthand, longhand
	// (animation-name/-duration/-delay/-fill-mode/…), or
	// vendor-prefixed (-webkit-animation-*). Longhands slipped
	// past the shorthand-only pin (PR #268 review).
	animationPropRe = regexp.MustCompile(`(?i)(?:^|[;{])\s*(-(?:webkit|moz|ms|o)-)?(animation(?:-[a-z-]+)?)\s*:\s*([^;}]+)`)
	cssCommentRe    = regexp.MustCompile(`(?s)/\*.*?\*/`)
	// The only animated rules allowed, keyed by their exact
	// normalized grouped selector (cssRules collapses
	// whitespace). Exact equality, not a contains-[open]/
	// :modal/::backdrop scope check: prepending ".anything,"
	// to the grouped settle rule broadened who animates while
	// both that check and the substring pin still passed
	// (PR #268 re-review).
	pinnedSettleRules = map[string]string{
		".shell-apps[open] .shell-apps-grid, .shell-notifications[open] .shell-drawer, .shell-user-menu[open] .shell-drawer, .shell-prefs[open] form, body.pos-page dialog.dim-dialog:modal, body.pos-page dialog.pos-returns-dialog:modal": "pf-settle var(--duration-base) var(--ease-out)",
		"body.pos-page dialog.dim-dialog::backdrop, body.pos-page dialog.pos-returns-dialog::backdrop":                                                                                                                                      "pf-backdrop-fade var(--duration-base) var(--ease-out)",
		// PR-C: the submit busy spinner — the only infinite
		// animation, linear (a rotation must not ease), scoped
		// to the busy submitter's pseudo-element.
		"button.is-busy::after": "pf-spin .7s linear infinite",
		// PR-D: error/notice summary enter (fade + 2px drop),
		// role-scoped so static/in-form bare p.error/p.notice
		// notes never animate on load (PR #270 review B1). The
		// kanban box and the suppliers wallet-focus in-form
		// error carry role="alert", so they animate when they
		// genuinely appear — each is the single announced copy
		// on its path.
		`p.error[role="alert"], p.notice[role="status"]`: "pf-alert-in var(--duration-base) var(--ease-out)",
	}
	// The only animation longhands allowed anywhere, and only
	// inside the reduced-motion kill switch, at these values.
	// Delay is zeroed as well as banned outside: a delay would
	// defeat reduced motion (wait, then animate) even with the
	// duration collapsed, and zeroing it here keeps that true
	// if a future pinned shorthand ever gains a delay.
	killSwitchLonghands = map[string]string{
		"animation-duration":        ".01ms !important",
		"animation-delay":           "0ms !important",
		"animation-iteration-count": "1 !important",
	}
)

// settleAnimationViolations is the general form of the settle
// pin: exactly the four named keyframes (PR-B settle/backdrop
// + PR-C pf-spin + PR-D pf-alert-in), exactly the four pinned animation
// shorthands on exactly the three pinned selectors (normalized
// exact equality), no animation longhand or vendor prefix
// outside the reduced-motion kill switch, and the kill switch
// itself carrying its three pinned longhands. The kill switch
// (*, *::before, *::after) also freezes the spinner under
// reduced motion: duration .01ms + iteration 1 leaves a static
// ring, still paired with aria-busy + disabled.
func settleAnimationViolations(t *testing.T, css string) []string {
	t.Helper()
	var violations []string
	names := keyframesRe.FindAllStringSubmatch(cssCommentRe.ReplaceAllString(css, ""), -1)
	if len(names) != 4 {
		violations = append(violations, "keyframes count is not exactly 4 (pf-settle, pf-backdrop-fade, pf-spin, pf-alert-in)")
	}
	for _, m := range names {
		if m[1] != "pf-settle" && m[1] != "pf-backdrop-fade" && m[1] != "pf-spin" && m[1] != "pf-alert-in" {
			violations = append(violations, "unpinned keyframes "+m[1])
		}
	}
	shorthands := 0
	killSeen := map[string]bool{}
	for _, r := range cssRules(t, css) {
		// Exact prelude only (PR #271 review B2): a negated or
		// narrowed media query that merely contains the feature
		// does not run the kill switch, so its longhands are
		// unpinned animation like anywhere else.
		reduced := ruleReducedMotion(r)
		props := animationPropRe.FindAllStringSubmatch(r.body, -1)
		if len(props) == 0 {
			continue
		}
		if reduced {
			for _, p := range props {
				prop, value := strings.ToLower(p[2]), strings.Join(strings.Fields(p[3]), " ")
				if p[1] != "" || killSwitchLonghands[prop] != value {
					violations = append(violations, "reduced-motion rule "+r.selector+" has unpinned animation declaration "+p[1]+prop+": "+value)
					continue
				}
				// Coverage, not just presence (PR-E): the pin
				// only counts on the full kill-switch selector.
				// Moving animation-duration to a
				// *,*::before,*::after rule without
				// dialog::backdrop left the backdrop fade at
				// full duration while this check still passed.
				if killSwitchSelector(r.selector) {
					killSeen[prop] = true
				}
			}
			continue
		}
		for _, p := range props {
			prop, value := strings.ToLower(p[2]), strings.Join(strings.Fields(p[3]), " ")
			if p[1] != "" || prop != "animation" {
				violations = append(violations, "rule "+r.selector+" uses animation longhand/vendor prefix "+p[1]+prop+" (only the pinned shorthands may animate)")
				continue
			}
			shorthands++
			// Normalized exact equality with one of the two
			// pinned grouped selectors (and its shorthand):
			// any added, removed, or swapped selector fails,
			// however well scoped it looks.
			selector := strings.ReplaceAll(r.selector, " ,", ",")
			if want, ok := pinnedSettleRules[selector]; !ok {
				violations = append(violations, "animated rule "+r.selector+" is not exactly one of the four pinned animated selectors")
			} else if value != want {
				violations = append(violations, "animation "+value+" is not the pinned shorthand for "+r.selector)
			}
		}
		if strings.Contains(r.body, "transform:") || strings.Contains(r.body, "opacity:") {
			violations = append(violations, "settle rule "+r.selector+" pins transform/opacity at rest; from-only keyframes must end at identity")
		}
	}
	if shorthands != 4 {
		violations = append(violations, "animation shorthand count is not exactly 4 (settle + backdrop fade + busy spinner + alert enter)")
	}
	for prop := range killSwitchLonghands {
		if !killSeen[prop] {
			violations = append(violations, "reduced-motion kill switch missing "+prop+": "+killSwitchLonghands[prop])
		}
	}
	return violations
}

type cssRule struct {
	selector string
	body     string
	// context is every enclosing prelude, outermost first —
	// @media, @supports, @container, @keyframes, and style-rule
	// selectors (CSS nesting) alike. Recording only @media
	// ancestors left the rest invisible: wrapping the
	// reduced-motion block in @supports (pf-never: pf-never)
	// disabled the kill switch while guards stayed green
	// (residual B2).
	context []string
}

// cssRules flattens the stylesheet into leaf rules with their
// full enclosing context. Deliberately small: this sheet has
// no braces inside strings, so comment-stripping + brace
// tracking is exact enough for guard tests.
func cssRules(t *testing.T, css string) []cssRule {
	t.Helper()
	css = cssCommentRe.ReplaceAllString(css, "")
	var rules []cssRule
	var stack []string // preludes of open blocks
	start := 0
	for i := 0; i < len(css); i++ {
		switch css[i] {
		case '{':
			prelude := strings.TrimSpace(css[start:i])
			stack = append(stack, prelude)
			start = i + 1
		case '}':
			if len(stack) == 0 {
				t.Fatalf("unbalanced } at byte %d", i)
			}
			prelude := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !strings.HasPrefix(prelude, "@") {
				context := make([]string, len(stack))
				for j, p := range stack {
					context[j] = strings.Join(strings.Fields(p), " ")
				}
				rules = append(rules, cssRule{
					selector: strings.Join(strings.Fields(prelude), " "),
					body:     css[start:i],
					context:  context,
				})
			}
			start = i + 1
		case ';':
			if len(stack) == 0 {
				start = i + 1
			}
		}
	}
	if len(stack) != 0 {
		t.Fatalf("unbalanced { in stylesheet: %v", stack)
	}
	return rules
}

// ---- Open-UI polish PR-E: motion guard hardening (2026-12-23) ----
// Instinct's partial evaluation of #267+#268 failed the guard
// criterion (P2): five mutations passed every guard undetected.
// Each was reproduced against the pre-PR-E sheet first (all five
// green), then closed here and in the POS cart guard:
//  1. hover media AND -> comma/or: the gate check was two
//     substring Contains, so "@media (hover: hover),
//     (pointer: fine)" — hover lift on coarse pointers, shadow
//     on no-hover devices — passed. The prelude must now be the
//     exact conjunction, either order, nothing else.
//  2. animation-duration split into a reduced-motion rule
//     without dialog::backdrop: presence was checked, coverage
//     was not, so the backdrop fade kept full duration. Every
//     kill-switch pin must now sit on the full selector
//     *,*::before,*::after,dialog::backdrop.
//  3. .report-index-card:hover shadow outside any media query:
//     only buttons and the base .tile:hover were checked. Any
//     :hover rule carrying a real box-shadow or a transform-
//     family declaration must now be fine-pointer gated;
//     colour-only hovers stay unconditional (they cannot stick
//     lifted on touch). Review follow-up (PR #271 B1): the
//     transform check recognises no lift spellings at all — it
//     is inverted, so any ungated :hover transform/translate/
//     scale/rotate that is not press scale (.98/.99 or its
//     token), translateY(0), none, or resting-identical fails,
//     including translate3d/calc/matrix/scale(var(…)) and the
//     individual properties, which the first spelling list
//     missed. B2: the reduced-motion block is likewise
//     recognised only by its exact prelude, never by substring,
//     at all three sites that look for it. Residual B2: only
//     @media ancestors were recorded, so wrapping that block
//     in @supports (pf-never: pf-never), @container, or a style
//     rule (CSS nesting) still left every guard green while the
//     kill switch never applied; cssRule now records every
//     enclosing prelude and the exact prelude must be the whole
//     context stack.
//  4. transition-property: width via longhand: only the
//     shorthand was scanned, and only at line start. Longhands
//     (and vendor prefixes) are now banned outside the kill
//     switch, like animation longhands in PR-B, and the
//     shorthand property list is validated from parsed rules.
//  5. overflow-x: clip on the POS cart: closed in
//     internal/templates (pos_cart_mobile_test.go).
// Plus the phone apps launcher: icon-only at <=40rem it measured
// ~31x40 at 390px, under the 44px touch floor; it now carries
// --touch-min on both axes in that breakpoint (pinned below,
// measured headless at 390 font16/18).

// finePointerHoverMediaRe is the exact conjunction — both
// features required, either order, no comma list, no `or`, no
// extra feature. A substring check cannot tell AND from OR.
var finePointerHoverMediaRe = regexp.MustCompile(
	`(?i)^@media\s*\(\s*(?:hover\s*:\s*hover\s*\)\s+and\s+\(\s*pointer\s*:\s*fine|pointer\s*:\s*fine\s*\)\s+and\s+\(\s*hover\s*:\s*hover)\s*\)$`)

// ruleFinePointerGated: the exact conjunction anywhere in the
// enclosing context. Unlike the kill switch, extra enclosing
// conditions (@supports, a narrower query) only narrow when a
// gated lift applies, so they cannot un-gate it on touch.
func ruleFinePointerGated(r cssRule) bool {
	for _, m := range r.context {
		if finePointerHoverMediaRe.MatchString(strings.Join(strings.Fields(m), " ")) {
			return true
		}
	}
	return false
}

// splitTopLevel splits on sep outside parentheses, so
// cubic-bezier(.22, 1, .36, 1) and :not(.a, .b) stay whole.
func splitTopLevel(s string, sep byte) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		default:
			if s[i] == sep && depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

type cssDecl struct{ prop, value string }

func cssDecls(body string) []cssDecl {
	var decls []cssDecl
	for _, part := range splitTopLevel(body, ';') {
		prop, value, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		decls = append(decls, cssDecl{
			prop:  strings.ToLower(strings.TrimSpace(prop)),
			value: strings.Join(strings.Fields(value), " "),
		})
	}
	return decls
}

// reducedMotionMediaRe is the exact reduced-motion prelude —
// the one feature, nothing else (PR #271 review B2). The old
// substring check recognised "@media not all and
// (prefers-reduced-motion: reduce)" and "(prefers-reduced-motion:
// reduce) and (min-width: 99999px)" as the kill switch even
// though neither ever applies in a browser, so negating or
// narrowing the query disabled reduced motion while every
// guard stayed green. Whitespace is normalised before matching,
// so extra spaces still count; any added word, feature, comma
// alternative, or screen prefix does not. All three sites that
// recognise the block — the kill-switch/transition guards
// (ruleReducedMotion), the settle guard, and the
// press-neutralisation check — go through this helper.
var reducedMotionMediaRe = regexp.MustCompile(`(?i)^@media \(prefers-reduced-motion: reduce\)$`)

func isReducedMotionMedia(prelude string) bool {
	return reducedMotionMediaRe.MatchString(strings.Join(strings.Fields(prelude), " "))
}

func ruleReducedMotion(r cssRule) bool {
	// The exact prelude must be the rule's whole enclosing
	// context — stack exactly [exact reduced prelude]. Any
	// other ancestor narrows or scopes when the kill switch
	// applies just as an extra feature in the same prelude
	// would: another @media, a never-matching @supports or
	// @container, or a style rule it is nested inside
	// (residual B2: only @media ancestors used to be recorded,
	// so those wrappers were invisible).
	return len(r.context) == 1 && isReducedMotionMedia(r.context[0])
}

// reducedPressViolations: inside the exact reduced-motion
// block, durations collapse AND the press/hover transforms
// themselves are neutralised, scoped to the press selectors —
// never a blanket transform:none, which would break
// positioning transforms (toggle knob, summary chevrons).
func reducedPressViolations(t *testing.T, css string) []string {
	t.Helper()
	reduced := ""
	var violations []string
	for _, r := range cssRules(t, css) {
		if !ruleReducedMotion(r) {
			continue
		}
		reduced += r.selector + " {" + r.body + "}\n"
		if strings.Contains(r.selector, "*") && strings.Contains(r.body, "transform") {
			violations = append(violations, "reduced-motion blanket rule "+r.selector+
				" touches transform; scope it to press selectors")
		}
	}
	if reduced == "" {
		return append(violations, "no exact @media (prefers-reduced-motion: reduce) block found")
	}
	for _, want := range []string{
		"transition-duration: .01ms !important;",
		"button:active", ".btn:active", ".btn-primary:active",
		".tile:active", ".tile:hover",
		".report-index-card:active", ".report-index-card:hover",
		".filters a:active", ".tabs a:active", ".shell-chip:active",
		".shell-nav-link:active", ".shell-app:active", "a.badge:active",
		// Topbar summaries and POS nav/shift chips press too;
		// pin them so dropping them from the list fails here.
		".shell-apps summary:active", ".shell-notifications summary:active",
		".shell-user-menu summary:active", ".shell-prefs summary:active",
		"body.pos-page .pos-nav a:active",
		"body.pos-page .pos-shift-chips a:active",
		"body.pos-page .pos-category-chips a:active",
		"body.pos-page .pos-numpad button:active",
		"transform: none !important;",
	} {
		if !strings.Contains(reduced, want) {
			violations = append(violations, "reduced-motion block missing "+want)
		}
	}
	return violations
}

var (
	importantSuffixRe = regexp.MustCompile(`(?i)\s*!\s*important\s*$`)
	pressScaleVarRe   = regexp.MustCompile(`(?i)^var\(\s*(--press-scale(?:-lg)?)\s*\)$`)
	hoverPseudoRe     = regexp.MustCompile(`(?i):hover`)
	zeroLengthRe      = regexp.MustCompile(`(?i)^[+-]?(?:0+(?:\.0*)?|\.0+)(?:[a-z%]+)?$`)
)

// isPressScaleValue reports whether v is exactly the press
// scale — .98/.99 or the token that carries it. Anything else
// (scale(1), scale(var(--lift)), a calc) is not press feedback.
func isPressScaleValue(v string) bool {
	v = strings.TrimSpace(v)
	if m := pressScaleVarRe.FindStringSubmatch(v); m != nil {
		// Custom-property names are case-sensitive: only the
		// exact tokens count, not --PRESS-SCALE.
		return m[1] == "--press-scale" || m[1] == "--press-scale-lg"
	}
	f, err := strconv.ParseFloat(v, 64)
	return err == nil && (f == 0.98 || f == 0.99)
}

// hoverTransformExempt is the inverted whitelist (PR #271
// review B1): an ungated :hover transform-family declaration
// is allowed only as none, press scale, or translateY(0)
// (combinations of the last two included, e.g. the tile
// press rule translateY(0) scale(var(--press-scale-lg))).
// Every other spelling — translate3d, calc, matrix, rotate,
// the individual translate/scale/rotate properties at any
// other value — is a hover-introduced movement that would
// stick after a touch tap, however it is spelled.
func hoverTransformExempt(prop, value string) bool {
	v := strings.TrimSpace(importantSuffixRe.ReplaceAllString(value, ""))
	if strings.EqualFold(v, "none") {
		return true
	}
	switch prop {
	case "scale":
		return isPressScaleValue(v)
	case "translate", "rotate":
		return false
	case "transform":
		// A sequence of functions, each whitelisted, covering
		// the whole value — no trailing junk, no other function.
		count := 0
		for i := 0; i < len(v); {
			for i < len(v) && v[i] == ' ' {
				i++
			}
			if i >= len(v) {
				break
			}
			start := i
			for i < len(v) && (v[i] == '-' ||
				(v[i] >= 'a' && v[i] <= 'z') || (v[i] >= 'A' && v[i] <= 'Z')) {
				i++
			}
			if start == i || i >= len(v) || v[i] != '(' {
				return false
			}
			name := strings.ToLower(v[start:i])
			depth, argStart := 0, i+1
			for i < len(v) {
				switch v[i] {
				case '(':
					depth++
				case ')':
					depth--
				}
				i++
				if depth == 0 {
					break
				}
			}
			if depth != 0 {
				return false
			}
			arg := strings.TrimSpace(v[argStart : i-1])
			switch name {
			case "translatey":
				if !zeroLengthRe.MatchString(arg) {
					return false
				}
			case "scale":
				if !isPressScaleValue(arg) {
					return false
				}
			default:
				return false
			}
			count++
		}
		return count > 0
	}
	return false
}

// hoverLiftShadowViolations: every :hover rule with a real
// box-shadow or a non-whitelisted transform-family declaration
// (transform/translate/scale/rotate, vendor-prefixed transform
// included) must sit inside the exact fine-pointer conjunction.
// The transform check is inverted (PR #271 review B1): instead
// of recognising lift spellings — translate3d, calc, matrix,
// scale(var(…)), and the individual properties all slipped
// past the old regex — anything that is not press scale,
// translateY(0), or none is gated, however spelled.
// Colour/background/border hovers are unrestricted. A
// shadow/transform the element already carries at rest (same
// selector without :hover, same property and value, applying
// unconditionally or in the same context) is not hover-introduced
// — the active tab pill pins its resting shadow in :hover too
// so a:hover cannot strip it — but deepening it on hover
// (different value) is gated like any other hover shadow. At
// least one gated lift/shadow must exist, so deleting the
// block is caught too.
func hoverLiftShadowViolations(t *testing.T, css string) []string {
	t.Helper()
	rules := cssRules(t, css)
	// classify reports whether d is a shadow/transform-family
	// declaration at all, and whether it is whitelisted
	// (shadow none, or hoverTransformExempt).
	classify := func(d cssDecl) (relevant, exempt bool) {
		prop := d.prop
		for _, prefix := range []string{"-webkit-", "-moz-", "-ms-", "-o-"} {
			prop = strings.TrimPrefix(prop, prefix)
		}
		switch prop {
		case "box-shadow":
			v := strings.TrimSpace(importantSuffixRe.ReplaceAllString(d.value, ""))
			return true, strings.EqualFold(v, "none")
		case "transform", "translate", "scale", "rotate":
			return true, hoverTransformExempt(prop, d.value)
		}
		return false, false
	}
	// :hover inside :not(…) is the opposite state, not a hover
	// rule; strip those spans before looking for :hover.
	stripNot := func(sel string) string {
		var b strings.Builder
		for i := 0; i < len(sel); {
			if !strings.EqualFold(sel[i:min(i+5, len(sel))], ":not(") {
				b.WriteByte(sel[i])
				i++
				continue
			}
			i += len(":not")
			depth := 0
			for i < len(sel) {
				switch sel[i] {
				case '(':
					depth++
				case ')':
					depth--
				}
				i++
				if depth == 0 {
					break
				}
			}
		}
		return b.String()
	}
	hovers := func(part string) bool {
		return strings.Contains(strings.ToLower(stripNot(part)), ":hover")
	}
	// Resting shadow/transform declarations by selector + full
	// enclosing context, whitelisted or not — resting-identical
	// is exempt either way. Keying on @media only let a resting
	// value inside a never-matching @supports exempt the same
	// value introduced on :hover outside it (residual B2).
	resting := map[string]bool{}
	for _, r := range rules {
		for _, part := range splitTopLevel(r.selector, ',') {
			part = strings.TrimSpace(part)
			if hovers(part) {
				continue
			}
			for _, d := range cssDecls(r.body) {
				if relevant, _ := classify(d); relevant {
					resting[part+"\x00"+strings.Join(r.context, "|")+"\x00"+d.prop+":"+d.value] = true
				}
			}
		}
	}
	var violations []string
	gated := 0
	for _, r := range rules {
		var decls []cssDecl
		for _, d := range cssDecls(r.body) {
			if relevant, exempt := classify(d); relevant && !exempt {
				decls = append(decls, d)
			}
		}
		if len(decls) == 0 {
			continue
		}
		var parts []string
		for _, part := range splitTopLevel(r.selector, ',') {
			if part = strings.TrimSpace(part); hovers(part) {
				parts = append(parts, part)
			}
		}
		if len(parts) == 0 {
			continue
		}
		if ruleFinePointerGated(r) {
			gated++
			continue
		}
		for _, part := range parts {
			base := hoverPseudoRe.ReplaceAllString(part, "")
			for _, d := range decls {
				if resting[base+"\x00\x00"+d.prop+":"+d.value] ||
					resting[base+"\x00"+strings.Join(r.context, "|")+"\x00"+d.prop+":"+d.value] {
					continue // already the resting state
				}
				violations = append(violations, "hover lift/shadow "+part+" ("+d.prop+": "+d.value+
					") is not inside the exact @media (hover: hover) and (pointer: fine) conjunction (context: "+
					strings.Join(r.context, " | ")+"); on touch it would stick after a tap")
			}
		}
	}
	if gated == 0 {
		violations = append(violations, "no fine-pointer-gated hover lift/shadow rule found; tile/report-card lift was lost")
	}
	return violations
}

// killSwitchPins are the reduced-motion declarations that must
// cover every animated surface, ::backdrop included. Delay is
// zeroed for transitions as well as animations: a delay defeats
// reduced motion (wait, then animate) even collapsed.
var killSwitchPins = map[string]string{
	"transition-duration":       ".01ms !important",
	"transition-delay":          "0ms !important",
	"animation-duration":        ".01ms !important",
	"animation-delay":           "0ms !important",
	"animation-iteration-count": "1 !important",
	"scroll-behavior":           "auto !important",
}

// killSwitchSelector reports whether sel is exactly the full
// kill-switch selector set — * alone does not match
// dialog::backdrop, and a split rule that drops it leaves the
// backdrop fade running (mutation 2).
func killSwitchSelector(sel string) bool {
	want := map[string]bool{
		"*": true, "*::before": true, "*::after": true,
		"dialog::backdrop": true,
	}
	parts := splitTopLevel(sel, ',')
	if len(parts) != len(want) {
		return false
	}
	for _, p := range parts {
		if !want[strings.TrimSpace(p)] {
			return false
		}
	}
	return true
}

func reducedMotionKillSwitchViolations(t *testing.T, css string) []string {
	t.Helper()
	seen := map[string]bool{}
	for _, r := range cssRules(t, css) {
		if !ruleReducedMotion(r) || !killSwitchSelector(r.selector) {
			continue
		}
		for _, d := range cssDecls(r.body) {
			if killSwitchPins[d.prop] == d.value {
				seen[d.prop] = true
			}
		}
	}
	var violations []string
	for prop, value := range killSwitchPins {
		if !seen[prop] {
			violations = append(violations, "reduced-motion kill switch missing "+prop+": "+value+
				" on *, *::before, *::after, dialog::backdrop (a split rule without ::backdrop does not cover the backdrop fade)")
		}
	}
	return violations
}

var transitionPropRe = regexp.MustCompile(`^(-(?:webkit|moz|ms|o)-)?transition(-[a-z-]+)?$`)

// transitionGuardViolations: motion is transform/opacity/paint
// only. The shorthand's property list is validated from parsed
// rules (the old line-anchored scan missed inline rules), and
// longhands/vendor prefixes are banned outside the kill switch
// — transition-property: width would otherwise animate layout
// while the shorthand scan stayed green (mutation 4).
func transitionGuardViolations(t *testing.T, css string) []string {
	t.Helper()
	safe := map[string]bool{
		"color": true, "background": true, "background-color": true,
		"border-color": true, "box-shadow": true,
		"transform": true, "opacity": true, "none": true,
	}
	var violations []string
	for _, r := range cssRules(t, css) {
		for _, d := range cssDecls(r.body) {
			m := transitionPropRe.FindStringSubmatch(d.prop)
			if m == nil {
				continue
			}
			if m[1] != "" {
				violations = append(violations, "rule "+r.selector+" uses vendor-prefixed "+d.prop)
				continue
			}
			if m[2] != "" { // longhand
				if ruleReducedMotion(r) && killSwitchSelector(r.selector) &&
					killSwitchPins[d.prop] == d.value {
					continue
				}
				violations = append(violations, "rule "+r.selector+" uses transition longhand "+d.prop+
					" outside the reduced-motion kill switch (only the validated shorthand may transition)")
				continue
			}
			for _, part := range splitTopLevel(d.value, ',') {
				fields := strings.Fields(part)
				if len(fields) == 0 || !safe[strings.ToLower(fields[0])] {
					violations = append(violations, "rule "+r.selector+
						" transition animates unsafe property in "+strings.TrimSpace(part))
				}
			}
		}
	}
	return violations
}

func motionGuardViolations(t *testing.T, css string) []string {
	t.Helper()
	violations := hoverLiftShadowViolations(t, css)
	violations = append(violations, reducedMotionKillSwitchViolations(t, css)...)
	violations = append(violations, transitionGuardViolations(t, css)...)
	return violations
}

// The phone apps launcher is icon-only at <=40rem (label
// hidden); without an explicit floor it measured ~31x40 at
// 390px. Pin --touch-min (2.75rem = 44px at font16) on both
// axes in that breakpoint.
func TestStyleAppsLauncherTouchTarget(t *testing.T) {
	if !strings.Contains(StyleCSS, ".shell-apps-label, .shell-current-app { display: none; }") {
		t.Errorf("phone breakpoint no longer hides the apps label; re-measure the launcher target")
	}
	found := false
	for _, r := range cssRules(t, StyleCSS) {
		if r.selector != ".shell-apps summary" {
			continue
		}
		for _, m := range r.context {
			if strings.Join(strings.Fields(m), " ") != "@media (max-width: 40rem)" {
				continue
			}
			found = true
			for _, want := range []string{
				"min-width: var(--touch-min);",
				"min-height: var(--touch-min);",
				"justify-content: center;",
			} {
				if !strings.Contains(r.body, want) {
					t.Errorf("phone .shell-apps summary missing %q (icon-only target under 44px): %s", want, r.body)
				}
			}
		}
	}
	if !found {
		t.Errorf("no .shell-apps summary rule in @media (max-width: 40rem); icon-only launcher has no 44px floor")
	}
}

// The hardened guard itself is mutation-tested with the five
// Instinct mutations (1-4 here, 5 in the cart guard) plus their
// spelling variants and the PR #271 review bypasses (B1 hover
// lift spellings, B2 reduced-motion prelude, residual B2
// @supports/@container/nesting context wraps). Every bad sheet
// must fail at least one of the motion, settle, or
// press-neutralisation guards; colour-only hovers, press scale,
// translateY(0), none, resting-identical values, gated lifts,
// the reversed conjunction order, and a whitespace-variant
// reduced-motion prelude must not false-positive.
func TestStyleMotionGuardHardeningMutations(t *testing.T) {
	rep := func(old, new string) string {
		if !strings.Contains(StyleCSS, old) {
			t.Fatalf("mutation anchor %q not in style.css", old)
		}
		return strings.Replace(StyleCSS, old, new, 1)
	}
	// Move one kill-switch declaration into a split rule that
	// drops dialog::backdrop (mutation 2's shape).
	splitKill := func(decl string) string {
		css := rep("    "+decl+"\n", "")
		anchor := "  /* Press/hover transforms off entirely"
		if !strings.Contains(css, anchor) {
			t.Fatalf("kill-switch anchor not in style.css")
		}
		return strings.Replace(css, anchor,
			"  *, *::before, *::after {\n    "+decl+"\n  }\n"+anchor, 1)
	}
	// Nest the whole reduced-motion block inside a width query
	// that never matches: the exact prelude is still present,
	// but the kill switch no longer applies (B2's shape via
	// nesting instead of an extra feature).
	nestedReduced := func() string {
		css := rep("@media (prefers-reduced-motion: reduce) {",
			"@media (prefers-reduced-motion: reduce) {\n  @media (min-width: 99999px) {")
		anchor := "    transform: none !important;\n  }\n}"
		if !strings.Contains(css, anchor) {
			t.Fatalf("reduced-motion closing anchor not in style.css")
		}
		return strings.Replace(css, anchor,
			"    transform: none !important;\n  }\n  }\n}", 1)
	}
	// Wrap the whole reduced-motion block in a condition that
	// never matches (or a selector that never matches): the
	// exact prelude is still present, but the kill switch no
	// longer applies. cssRules used to record only @media
	// ancestors, so @supports/@container/style-rule wrappers
	// were invisible to every guard (residual B2).
	wrapReduced := func(wrapper string) string {
		css := rep("@media (prefers-reduced-motion: reduce) {",
			wrapper+" {\n  @media (prefers-reduced-motion: reduce) {")
		anchor := "    transform: none !important;\n  }\n}"
		if !strings.Contains(css, anchor) {
			t.Fatalf("reduced-motion closing anchor not in style.css")
		}
		return strings.Replace(css, anchor,
			"    transform: none !important;\n  }\n}\n}", 1)
	}
	// Same, with the never-matching condition inside the
	// reduced-motion block around both of its rules.
	nestInReduced := func(wrapper string) string {
		css := rep("@media (prefers-reduced-motion: reduce) {",
			"@media (prefers-reduced-motion: reduce) {\n  "+wrapper+" {")
		anchor := "    transform: none !important;\n  }\n}"
		if !strings.Contains(css, anchor) {
			t.Fatalf("reduced-motion closing anchor not in style.css")
		}
		return strings.Replace(css, anchor,
			"    transform: none !important;\n  }\n  }\n}", 1)
	}
	bad := map[string]string{
		// 1. AND -> OR/comma/partial conjunction.
		"hover media comma":         rep("@media (hover: hover) and (pointer: fine) {", "@media (hover: hover), (pointer: fine) {"),
		"hover media or":            rep("@media (hover: hover) and (pointer: fine) {", "@media (hover: hover) or (pointer: fine) {"),
		"hover media hover only":    rep("@media (hover: hover) and (pointer: fine) {", "@media (hover: hover) {"),
		"hover media pointer only":  rep("@media (hover: hover) and (pointer: fine) {", "@media (pointer: fine) {"),
		"hover media extra feature": rep("@media (hover: hover) and (pointer: fine) {", "@media (hover: hover) and (pointer: fine) and (min-width: 40rem) {"),
		"hover media screen prefix": rep("@media (hover: hover) and (pointer: fine) {", "@media screen and (hover: hover) and (pointer: fine) {"),
		// 2. Kill-switch pins split off ::backdrop.
		"animation-duration split":     splitKill("animation-duration: .01ms !important;"),
		"transition-duration split":    splitKill("transition-duration: .01ms !important;"),
		"transition-delay split":       splitKill("transition-delay: 0ms !important;"),
		"animation-delay split":        splitKill("animation-delay: 0ms !important;"),
		"animation-iteration split":    splitKill("animation-iteration-count: 1 !important;"),
		"kill switch backdrop only":    rep("*, *::before, *::after, dialog::backdrop {", "dialog::backdrop {"),
		"kill switch backdrop dropped": rep("*, *::before, *::after, dialog::backdrop {", "*, *::before, *::after {"),
		// 3. Ungated hover shadow/lift on any surface.
		"report card hover shadow":    StyleCSS + "\n.report-index-card:hover { box-shadow: var(--shadow-md); }",
		"report card hover lift":      StyleCSS + "\n.report-index-card:hover { transform: translateY(-1px); }",
		"tile hover shadow":           StyleCSS + "\n.tile:hover { box-shadow: var(--shadow-md); }",
		"chip hover lift":             StyleCSS + "\n.shell-chip:hover { transform: translateY(-1px); }",
		"chip hover scale up":         StyleCSS + "\n.shell-chip:hover { transform: scale(1.05); }",
		"button hover shadow":         StyleCSS + "\n.btn:hover { box-shadow: var(--shadow-sm); }",
		"hover shadow in width media": StyleCSS + "\n@media (min-width: 40rem) { .report-index-card:hover { box-shadow: var(--shadow-md); } }",
		"hover shadow deepened":       StyleCSS + "\n.report-index-card { box-shadow: var(--shadow-sm); }\n.report-index-card:hover { box-shadow: var(--shadow-md); }",
		// 3b. Hover lift bypass spellings (PR #271 review B1):
		// the lift regex only knew translateY(-…)/translate(…,-…)/
		// scale(>1), so every other spelling of the same lift —
		// and the individual transform properties — passed
		// ungated. The guard is inverted: any ungated :hover
		// transform/translate/scale/rotate that is not press
		// scale, translateY(0), none, or resting-identical fails.
		"hover lift translate3d":      StyleCSS + "\n.shell-chip:hover { transform: translate3d(0, -1px, 0); }",
		"hover lift translateY calc":  StyleCSS + "\n.shell-chip:hover { transform: translateY(calc(-1 * 1px)); }",
		"hover lift translate prop":   StyleCSS + "\n.shell-chip:hover { translate: 0 -1px; }",
		"hover lift scale prop":       StyleCSS + "\n.shell-chip:hover { scale: 1.05; }",
		"hover lift scale prop var":   StyleCSS + "\n.shell-chip:hover { scale: var(--lift-scale); }",
		"hover lift rotate prop":      StyleCSS + "\n.shell-chip:hover { rotate: -2deg; }",
		"hover lift matrix":           StyleCSS + "\n.shell-chip:hover { transform: matrix(1, 0, 0, 1, 0, -1); }",
		"hover lift scale var":        StyleCSS + "\n.shell-chip:hover { transform: scale(var(--lift-scale)); }",
		"hover lift rotate fn":        StyleCSS + "\n.shell-chip:hover { transform: rotate(-2deg); }",
		"hover lift translateX":       StyleCSS + "\n.shell-chip:hover { transform: translateX(-1px); }",
		"hover lift vendor transform": StyleCSS + "\n.shell-chip:hover { -webkit-transform: translateY(-1px); }",
		"hover lift uppercase":        StyleCSS + "\n.shell-chip:hover { TRANSFORM: TRANSLATE3D(0, -1PX, 0); }",
		"hover lift important":        StyleCSS + "\n.shell-chip:hover { transform: translate3d(0, -1px, 0) !important; }",
		"hover transform scale 1":     StyleCSS + "\n.shell-chip:hover { transform: scale(1); }",
		"hover translate zero pair":   StyleCSS + "\n.shell-chip:hover { transform: translate(0, 0); }",
		"hover lift in width media":   StyleCSS + "\n@media (min-width: 40rem) { .shell-chip:hover { transform: translate3d(0, -1px, 0); } }",
		"hover lift deepened resting": StyleCSS + "\n.shell-chip { transform: rotate(45deg); }\n.shell-chip:hover { transform: rotate(90deg); }",
		// 2b. Reduced-motion prelude substring (PR #271 review
		// B2): the kill switch was recognised by substring, so
		// negating or narrowing its media query disabled it in
		// the browser while every guard stayed green. The
		// prelude must be exactly the one feature, nothing else.
		"reduced media not all":       rep("@media (prefers-reduced-motion: reduce) {", "@media not all and (prefers-reduced-motion: reduce) {"),
		"reduced media extra feature": rep("@media (prefers-reduced-motion: reduce) {", "@media (prefers-reduced-motion: reduce) and (min-width: 99999px) {"),
		"reduced media comma list":    rep("@media (prefers-reduced-motion: reduce) {", "@media (prefers-reduced-motion: reduce), (min-width: 99999px) {"),
		"reduced media screen prefix": rep("@media (prefers-reduced-motion: reduce) {", "@media screen and (prefers-reduced-motion: reduce) {"),
		"reduced media nested narrow": nestedReduced(),
		// 2c. Reduced-motion context bypass (residual B2):
		// only @media ancestors were recorded, so wrapping the
		// exact-prelude block in a never-matching @supports /
		// @container, or nesting it inside a style rule that
		// never matches, disabled the kill switch while every
		// guard stayed green. The exact prelude must now be
		// the rule's whole enclosing context.
		"reduced supports wrap":   wrapReduced("@supports (pf-never: pf-never)"),
		"reduced supports nested": nestInReduced("@supports (pf-never: pf-never)"),
		"reduced container wrap":  wrapReduced("@container (min-width: 99999px)"),
		"reduced nesting wrap":    wrapReduced(".pf-never"),
		// Resting-identical exemption keyed on @media only: a
		// resting value inside a never-matching @supports
		// exempted the same value introduced on :hover
		// outside it, where it is not the resting state.
		"resting in never supports": StyleCSS + "\n@supports (pf-never: pf-never) { .shell-chip { transform: rotate(45deg); } }\n.shell-chip:hover { transform: rotate(45deg); }",
		// 4. Transition longhands / unsafe shorthand.
		"transition-property width":          StyleCSS + "\n.tile { transition-property: width; transition-duration: 1s; }",
		"transition-duration longhand":       StyleCSS + "\n.tile { transition-duration: 1s; }",
		"transition-delay longhand":          StyleCSS + "\n.tile { transition-delay: 1s; }",
		"transition-timing longhand":         StyleCSS + "\n.tile { transition-timing-function: linear; }",
		"transition vendor longhand":         StyleCSS + "\n.tile { -webkit-transition-property: width; }",
		"transition shorthand width":         StyleCSS + "\n.tile { transition: width 1s; }",
		"transition shorthand all":           StyleCSS + "\n.tile { transition: all 1s; }",
		"transition shorthand inline height": StyleCSS + "\n.tile{transition:height 1s}",
	}
	for name, css := range bad {
		got := motionGuardViolations(t, css)
		got = append(got, settleAnimationViolations(t, css)...)
		got = append(got, reducedPressViolations(t, css)...)
		if len(got) == 0 {
			t.Errorf("%s: mutation not caught", name)
		}
	}
	good := map[string]string{
		"colour hover":                StyleCSS + "\n.report-index-card:hover { border-color: var(--color-accent); }",
		"shadow none hover":           StyleCSS + "\n.tile:hover { box-shadow: none; }",
		"press scale hover":           StyleCSS + "\n.tile:hover:active { transform: scale(.99); }",
		"transition opacity":          StyleCSS + "\n.tile { transition: opacity var(--duration-base) var(--ease-out); }",
		"comment only":                StyleCSS + "\n/* .tile:hover{box-shadow:x} transition-property: width; @media (hover:hover), (pointer:fine) {} */",
		"reversed conjunction":        rep("@media (hover: hover) and (pointer: fine) {", "@media (pointer: fine) and (hover: hover) {"),
		"redundant partial kill rule": StyleCSS + "\n@media (prefers-reduced-motion: reduce) { *, *::before, *::after { animation-duration: .01ms !important; } }",
		// B1 good cases: the inverted whitelist must not
		// false-positive on press scale (literal or token),
		// translateY(0), none, resting-identical values, or a
		// properly gated lift in any spelling.
		"press scale var hover":        StyleCSS + "\n.tile:hover:active { transform: scale(var(--press-scale-lg)); }",
		"press scale token hover":      StyleCSS + "\n.shell-chip:hover:active { transform: scale(var(--press-scale)); }",
		"press scale 98 hover":         StyleCSS + "\n.shell-chip:hover { transform: scale(.98); }",
		"translateY zero hover":        StyleCSS + "\n.tile:hover { transform: translateY(0); }",
		"translateY zero press hover":  StyleCSS + "\n.tile:hover:active { transform: translateY(0) scale(.99); }",
		"transform none hover":         StyleCSS + "\n.tile:hover { transform: none; }",
		"individual none hover":        StyleCSS + "\n.tile:hover { translate: none; scale: none; rotate: none; }",
		"individual press scale hover": StyleCSS + "\n.tile:hover:active { scale: .99; }",
		"individual press var hover":   StyleCSS + "\n.tile:hover:active { scale: var(--press-scale); }",
		"resting transform hover":      StyleCSS + "\n.shell-chip { transform: rotate(45deg); }\n.shell-chip:hover { transform: rotate(45deg); }",
		"resting translate prop hover": StyleCSS + "\n.shell-chip { translate: 0 -1px; }\n.shell-chip:hover { translate: 0 -1px; }",
		"resting shadow hover":         StyleCSS + "\n.report-index-card { box-shadow: var(--shadow-sm); }\n.report-index-card:hover { box-shadow: var(--shadow-sm); }",
		"gated translate3d hover":      StyleCSS + "\n@media (hover: hover) and (pointer: fine) { .shell-chip:hover { transform: translate3d(0, -1px, 0); } }",
		"gated translate prop hover":   StyleCSS + "\n@media (hover: hover) and (pointer: fine) { .shell-chip:hover { translate: 0 -1px; } }",
		// B2 good case: extra whitespace in the exact prelude
		// still counts (whitespace-normalised comparison).
		"reduced media whitespace": rep("@media (prefers-reduced-motion: reduce) {", "@media   (prefers-reduced-motion:    reduce) {"),
		// Context recording must not break the fine-pointer
		// gate or the resting exemption: extra enclosing
		// conditions only narrow a gated lift, and a resting
		// value repeated on :hover in the same context is
		// still resting-identical.
		"gated lift in supports":   StyleCSS + "\n@supports (display: block) { @media (hover: hover) and (pointer: fine) { .shell-chip:hover { transform: translate3d(0, -1px, 0); } } }",
		"resting in same supports": StyleCSS + "\n@supports (display: block) { .shell-chip { transform: rotate(45deg); } .shell-chip:hover { transform: rotate(45deg); } }",
	}
	for name, css := range good {
		got := motionGuardViolations(t, css)
		got = append(got, settleAnimationViolations(t, css)...)
		got = append(got, reducedPressViolations(t, css)...)
		if len(got) != 0 {
			t.Errorf("%s: false positive %v", name, got)
		}
	}
}
