package templates

import (
	"regexp"
	"strings"
	"testing"

	"printflow-go/static"
)

// Instinct external review 2026-12-15 (v0.4.1, evidence
// 70405_pos-open-shift-390px.jpg): POS with an open shift clipped
// ~20px at 390px. Root cause reproduced headless: the shift-head
// «تفاصيل الوردية (عمليات / وسائل دفع / مطابقة)» link is a
// .filters pill with white-space:nowrap inside a flex row; a flex
// item cannot shrink below its nowrap min-content, so at a larger
// device font scale the pill (377px) outgrew its panel (287px),
// widened the page (scrollWidth 429 at 390 viewport, root font
// 18px) and RTL shifted the whole page right, clipping the top
// bar and cards. body overflow-x:clip alone did not stop the
// html-level horizontal scroll.
func cssBlock(t *testing.T, selector string) string {
	t.Helper()
	i := strings.Index(static.StyleCSS, "\n"+selector+" {")
	if i < 0 {
		t.Fatalf("static/style.css: missing %q rule", selector)
	}
	rest := static.StyleCSS[i:]
	j := strings.Index(rest, "}")
	if j < 0 {
		t.Fatalf("static/style.css: unterminated %q rule", selector)
	}
	return rest[:j]
}

func TestNoPageLevelHorizontalOverflowGuards(t *testing.T) {
	// The viewport itself must not scroll sideways: clip on html
	// as well as body (body-only clip propagated and still let
	// the RTL page shift).
	if block := cssBlock(t, "html"); !strings.Contains(block, "overflow-x: clip;") {
		t.Errorf("html rule lacks overflow-x: clip:\n%s", block)
	}
	for _, block := range cssBlocksFor("html") {
		if badOverflowRe.MatchString(block) {
			t.Errorf("html rule sets a non-clip overflow-x (page can scroll/shift sideways, or sticky breaks):\n%s", block)
		}
	}
	// Long filter pills wrap inside their panel instead of
	// widening the page.
	filters := cssBlock(t, ".filters a")
	for _, want := range []string{"max-width: 100%;", "min-width: 0;", "white-space: normal;"} {
		if !strings.Contains(filters, want) {
			t.Errorf(".filters a lacks %q:\n%s", want, filters)
		}
	}
	if strings.Contains(filters, "white-space: nowrap;") {
		t.Errorf(".filters a still nowrap — long pill widens the page:\n%s", filters)
	}
	// Same nowrap-pill pattern elsewhere: badges and the shell
	// back link must cap at their container and wrap.
	for _, selector := range []string{".badge", ".stage", ".shell-back"} {
		block := cssBlock(t, selector)
		if !strings.Contains(block, "max-width: 100%;") {
			t.Errorf("%s lacks max-width: 100%%:\n%s", selector, block)
		}
	}
	// PR #217 review: a later combined rule (.badge, .stage) can
	// reinstate nowrap at equal specificity and win the cascade,
	// invisible to a first-block-only check. Scan EVERY rule
	// whose selector list contains the target (combined selectors
	// included): none may set nowrap, and wrap must be explicit
	// somewhere in the cascade for badge/stage/shell-back/button.
	for _, selector := range []string{".badge", ".stage", ".shell-back", "button", ".btn", ".filters a"} {
		blocks := cssBlocksFor(selector)
		if len(blocks) == 0 {
			t.Errorf("no CSS rules found for %s", selector)
			continue
		}
		wraps := false
		for _, block := range blocks {
			// Deliberate exception: top-bar buttons carry fixed
			// short labels and the bar wraps between controls;
			// button max-width:100% still caps the box.
			if selector == "button" && strings.Contains(block, ".shell-topbar button") {
				continue
			}
			if noWrapRe.MatchString(block) {
				t.Errorf("%s rule still sets nowrap/pre (wins cascade over wrap):\n%s", selector, block)
			}
			if normalRe.MatchString(block) {
				wraps = true
			}
			if maxWidthNoneRe.MatchString(block) {
				t.Errorf("%s rule removes the width cap (max-width: none):\n%s", selector, block)
			}
		}
		if !wraps {
			t.Errorf("%s: no rule sets white-space: normal — long text spills instead of wrapping", selector)
		}
	}
}

var (
	noWrapRe       = regexp.MustCompile(`white-space\s*:\s*(nowrap|pre)\b`)
	normalRe       = regexp.MustCompile(`white-space\s*:\s*normal\b`)
	maxWidthNoneRe = regexp.MustCompile(`max-width\s*:\s*none\b`)
	badOverflowRe  = regexp.MustCompile(`overflow-x\s*:\s*(visible|auto|scroll|hidden)\b`)
	commentRe      = regexp.MustCompile(`(?s)/\*.*?\*/`)
)

// cssBlocksFor returns every rule block that can style selector:
// combined selector lists (including multiline), descendant and
// compound selectors ending in the target (td .badge, a.badge),
// and rules nested in @media. A part matches when it equals the
// selector or ends with it at a combinator/compound boundary, so
// ".btn" does not match ".btn-secondary" and ".badge" does not
// match ".badge--success".
func cssBlocksFor(selector string) []string {
	css := commentRe.ReplaceAllString(static.StyleCSS, "")
	var blocks []string
	for {
		open := strings.Index(css, "{")
		if open < 0 {
			break
		}
		close := strings.Index(css[open:], "}")
		if close < 0 {
			break
		}
		close += open
		selectorText := css[:open]
		if i := strings.LastIndex(selectorText, "}"); i >= 0 {
			selectorText = selectorText[i+1:]
		}
		if i := strings.LastIndex(selectorText, ";"); i >= 0 {
			selectorText = selectorText[i+1:]
		}
		body := css[open : close+1]
		for _, part := range strings.Split(selectorText, ",") {
			part = strings.Join(strings.Fields(part), " ")
			if part == selector || strings.HasSuffix(part, " "+selector) ||
				strings.HasSuffix(part, ">"+selector) || strings.HasSuffix(part, "a"+selector) {
				blocks = append(blocks, strings.TrimSpace(selectorText)+" "+body)
				break
			}
		}
		css = css[close+1:]
	}
	return blocks
}
