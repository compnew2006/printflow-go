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
	for _, selector := range []string{".badge", ".stage", ".shell-back", "button"} {
		blocks := cssBlocksFor(selector)
		if len(blocks) == 0 {
			t.Errorf("no CSS rules found for %s", selector)
			continue
		}
		wraps := false
		for _, block := range blocks {
			if strings.Contains(block, "white-space: nowrap;") {
				t.Errorf("%s rule still sets nowrap (wins cascade over wrap):\n%s", selector, block)
			}
			if strings.Contains(block, "white-space: normal;") {
				wraps = true
			}
		}
		if !wraps {
			t.Errorf("%s: no rule sets white-space: normal — long text spills instead of wrapping", selector)
		}
	}
}

// cssBlocksFor returns every top-level rule block whose selector
// list contains selector as a whole selector (so ".badge" matches
// ".badge {" and ".badge, .stage {" but not ".badge--success {"
// or "a.badge {").
func cssBlocksFor(selector string) []string {
	re := regexp.MustCompile(`(?m)^([^\n{}]*` + regexp.QuoteMeta(selector) + `[^\n{}]*)\{([^}]*)\}`)
	var blocks []string
	for _, m := range re.FindAllStringSubmatch(static.StyleCSS, -1) {
		for _, part := range strings.Split(m[1], ",") {
			if strings.TrimSpace(part) == selector {
				blocks = append(blocks, m[0])
				break
			}
		}
	}
	return blocks
}
