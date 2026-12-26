package templates

import (
	"html/template"
	"regexp"
	"strings"
	"testing"

	"printflow-go/static"
)

// Login first-screen polish (owner note 2026-12-23, v0.6.5 on his
// Mac): the first-login hint's long English path
// (/Users/airm2/Downloads/data/first-login.txt) broke out of the
// notice box on the left and wrapped ugly with no direction
// isolation. Root cause: the path was a bare inline <code dir=ltr>
// with no break rule, inside a flex-centred card whose min-width
// defaults to min-content — the unbreakable path widened/spilled
// the card instead of wrapping inside it.
//
// Guard: the hint path is its own block, LTR-isolated and safely
// breakable anywhere (paths have no spaces; a single segment can
// exceed the card), and the auth/error cards may shrink below
// min-content. Presence alone is not enough (independent review
// of PR #274): a later cascade rule reinstating a counter value
// (overflow-wrap:normal, code{white-space:nowrap} — the path sets
// no white-space of its own, a non-zero card min-width, or
// inline/rtl/unisolated/uncapped path) brought the spill back
// while a presence-only guard stayed green, measured at 390px.
// So every counter value is banned in ANY block that can style
// the path, the hint, bare code, or the cards — the winning
// declaration can never be a counter value. Rendering a very
// long path pins the markup end to end.
func TestLoginFirstLoginHintPathIsolatedAndBreakable(t *testing.T) {
	longPath := "/Users/airm2/Downloads/some-very-long-folder-name/" +
		"another-extremely-long-segment-without-any-spaces/data/first-login.txt"
	tmpl, err := template.New("login").Parse(LoginHTML)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	data := struct {
		Error          string
		CSRFToken      string
		FirstLoginHint string
	}{CSRFToken: "tok", FirstLoginHint: longPath}
	if err := tmpl.Execute(&out, data); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{
		`<p class="notice first-login-hint">`,
		`<code class="first-login-path" dir="ltr">` + longPath + `</code>`,
		`<bdi dir="ltr">system</bdi>`,
		`<bdi dir="ltr">admin</bdi>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered login missing %q", want)
		}
	}
	if strings.Contains(html, "<br><code") {
		t.Error("login hint still glues the path inline with <br><code>")
	}

	css := static.StyleCSS

	// Counter values that undo the fix, banned in any matching
	// block (a later one would win the cascade). word-wrap is
	// the legacy alias of overflow-wrap. The white-space ban
	// matches nowrap and bare pre only: pre-wrap/pre-line wrap
	// and stay legal (a plain \b after pre also matched the
	// hyphen in pre-wrap and banned it by mistake).
	var (
		inlineRe     = regexp.MustCompile(`(?i)(^|[^a-z-])display\s*:\s*inline`)
		rtlRe        = regexp.MustCompile(`(?i)(^|[^a-z-])direction\s*:\s*rtl\b`)
		bidiRe       = regexp.MustCompile(`(?i)unicode-bidi\s*:\s*([a-z-]+)`)
		maxNoneRe    = regexp.MustCompile(`(?i)max-(width|inline-size)\s*:\s*(none|initial|unset|revert)\b`)
		noWrapRe     = regexp.MustCompile(`(?i)white-space\s*:\s*(nowrap|pre)(\s|;|}|!|$)`)
		textNoWrapRe = regexp.MustCompile(`(?i)text-wrap\s*:\s*nowrap\b`)
		minWidthRe   = regexp.MustCompile(`(?i)min-(width|inline-size)\s*:\s*([^;}!]+)`)
		zeroRe       = regexp.MustCompile(`^0(\.0+)?[a-z%]*$`)
	)
	banNoWrap := func(selector string, blocks []string) {
		for _, block := range blocks {
			if noWrapRe.MatchString(block) || textNoWrapRe.MatchString(block) {
				t.Errorf("%s rule forbids wrapping (path spills the box):\n%s", selector, block)
			}
		}
	}

	// The path block: isolated LTR, block-level so it owns its
	// lines, breakable anywhere, capped to the notice box — and
	// no matching rule may reinstate a counter value.
	pathBlocks := cssBlocksFor(css, ".first-login-path")
	if len(pathBlocks) == 0 {
		t.Fatal("style.css has no .first-login-path rule")
	}
	joined := strings.Join(pathBlocks, "\n")
	for _, decl := range []string{
		"display: block",
		"direction: ltr",
		"unicode-bidi: isolate",
		"overflow-wrap: anywhere",
		"max-width: 100%",
	} {
		if !strings.Contains(joined, decl) {
			t.Errorf(".first-login-path cascade missing %q:\n%s", decl, joined)
		}
	}
	for _, block := range pathBlocks {
		if loginBreakNormalRe.MatchString(block) {
			t.Errorf(".first-login-path rule un-breaks the path (normal/keep-all spills the box):\n%s", block)
		}
		if inlineRe.MatchString(block) {
			t.Errorf(".first-login-path rule is inline-level (path no longer owns its lines):\n%s", block)
		}
		if rtlRe.MatchString(block) {
			t.Errorf(".first-login-path rule forces direction: rtl (path loses LTR isolation):\n%s", block)
		}
		for _, m := range bidiRe.FindAllStringSubmatch(block, -1) {
			if !strings.EqualFold(m[1], "isolate") {
				t.Errorf(".first-login-path rule sets unicode-bidi: %s (only isolate keeps the path isolated):\n%s", m[1], block)
			}
		}
		if maxNoneRe.MatchString(block) {
			t.Errorf(".first-login-path rule uncaps the path (max-width none/initial/unset/revert):\n%s", block)
		}
	}
	banNoWrap(".first-login-path", pathBlocks)

	// The hint box itself wraps long tokens instead of spilling
	// (see firstLoginHintViolations), and neither bare code (the
	// path is a <code> and sets no white-space of its own, so a
	// generic code rule — or a universal one — would win) nor a
	// universal rule may forbid wrapping.
	for _, v := range firstLoginHintViolations(css) {
		t.Error(v)
	}
	banNoWrap("code", cssBlocksFor(css, "code"))
	banNoWrap("*", cssBlocksFor(css, "*"))

	// Auth (login + change-password share body.auth-page) and
	// error cards are flex items: without min-width: 0 their
	// min-content (a long path/message) forces them wider than
	// the viewport instead of letting content wrap inside. Any
	// non-zero min-width in any matching block is banned (auto
	// is the min-content default; a var() is not a literal zero
	// this guard can verify).
	for _, selector := range []string{"body.auth-page main", ".error-card"} {
		blocks := cssBlocksFor(css, selector)
		if len(blocks) == 0 {
			t.Errorf("style.css has no %s rule", selector)
			continue
		}
		if !strings.Contains(strings.Join(blocks, "\n"), "min-width: 0") {
			t.Errorf("%s cascade missing min-width: 0 (flex card cannot shrink below min-content):\n%s",
				selector, strings.Join(blocks, "\n"))
		}
		for _, block := range blocks {
			for _, m := range minWidthRe.FindAllStringSubmatch(block, -1) {
				if value := strings.TrimSpace(m[2]); !zeroRe.MatchString(value) {
					t.Errorf("%s rule sets min-%s: %s (card cannot shrink below it; only 0 keeps content wrapping inside):\n%s",
						selector, m[1], value, block)
				}
			}
		}
	}
	if !strings.Contains(ChangePasswordHTML, `<body class="auth-page">`) {
		t.Error("change_password.html no longer shares the auth card shell")
	}
}

// loginBreakNormalRe matches the break counter values banned on
// both the hint box and the path inside it (word-wrap is the
// legacy alias of overflow-wrap). One shared pattern so the two
// levels cannot drift apart again: instinct781's PR #274
// evaluation (2026-12-26) found the hint level checked presence
// and nowrap only, so a later .first-login-hint rule setting
// overflow-wrap: normal won the cascade uncaught — weak impact
// while the path carries its own break rules, but a silent
// regression the header comment already claimed was banned.
var loginBreakNormalRe = regexp.MustCompile(`(?i)(overflow-wrap|word-wrap|word-break)\s*:\s*(normal|keep-all)\b`)

// firstLoginHintViolations reports every .first-login-hint rule
// that could stop the hint box wrapping long tokens: the cascade
// must set overflow-wrap: anywhere, and no matching block may
// reinstate a break counter value or forbid wrapping. Extracted
// so the guard is mutation-tested below, like overflowViolations.
func firstLoginHintViolations(css string) []string {
	var violations []string
	blocks := cssBlocksFor(css, ".first-login-hint")
	if !strings.Contains(strings.Join(blocks, "\n"), "overflow-wrap: anywhere") {
		violations = append(violations,
			".first-login-hint cascade missing overflow-wrap: anywhere:\n"+
				strings.Join(blocks, "\n"))
	}
	for _, block := range blocks {
		if loginBreakNormalRe.MatchString(block) {
			violations = append(violations,
				".first-login-hint rule un-breaks the hint (normal/keep-all spills the box):\n"+block)
		}
		if noWrapRe.MatchString(block) {
			violations = append(violations,
				".first-login-hint rule forbids wrapping (hint spills the box):\n"+block)
		}
	}
	return violations
}

// The hint guard itself is mutation-tested: each synthetic
// stylesheet is the real one plus one later rule. A later
// equal-specificity rule wins the cascade, so a counter value
// there must be caught even though the original
// overflow-wrap: anywhere is still present earlier.
func TestLoginFirstLoginHintGuardMutations(t *testing.T) {
	bad := map[string]string{
		"later overflow-wrap normal": ".first-login-hint{overflow-wrap:normal}",
		"later word-wrap normal":     ".first-login-hint{word-wrap:normal}",
		"later word-break keep-all":  ".first-login-hint{word-break:keep-all}",
		"compound hint normal":       "p.first-login-hint{overflow-wrap:normal}",
		"media hint normal":          "@media (max-width:40rem){ .first-login-hint{overflow-wrap:normal} }",
		"uppercase hint normal":      ".first-login-hint{OVERFLOW-WRAP:NORMAL}",
		"later hint nowrap":          ".first-login-hint{white-space:nowrap}",
	}
	for name, rule := range bad {
		if got := firstLoginHintViolations(static.StyleCSS + "\n" + rule); len(got) == 0 {
			t.Errorf("%s: mutation not caught: %s", name, rule)
		}
	}
	// Legitimate rules must not false-positive.
	good := map[string]string{
		"hint anywhere again": ".first-login-hint{overflow-wrap:anywhere}",
		"hint pre-wrap wraps": ".first-login-hint{white-space:pre-wrap}",
		"hint variant":        ".first-login-hint--compact{overflow-wrap:normal}",
	}
	for name, rule := range good {
		if got := firstLoginHintViolations(static.StyleCSS + "\n" + rule); len(got) != 0 {
			t.Errorf("%s: false positive %v for %s", name, got, rule)
		}
	}
}
