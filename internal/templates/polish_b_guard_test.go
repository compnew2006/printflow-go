package templates

import (
	"strings"
	"testing"

	"printflow-go/static"
)

// UI polish Group B (2026-12-16): production board, pricing tabs,
// tracking list.
//  5. Board: columns ran off-screen with no scroll affordance,
//     empty columns stretched to the tallest column (~380px),
//     card links wrapped mid-label, and every card repeated the
//     stage badge its column header already shows. The board now
//     carries a fade edge + thin styled scrollbar (live.js drops
//     the fade at the scroll end), columns size to their content,
//     card links are tidy nowrap pills, and the duplicate badge
//     is hidden — data-stage-cell stays in the DOM because
//     live.js reads its data-stage to move the card on a stage
//     event.
//  6. Pricing tabs: the last tabs sat off-screen behind a thick
//     default scrollbar with no affordance, and the active tab
//     only followed :target, never the scroll position. Thin
//     styled scrollbar + fade affordance (shared with the board),
//     and a scrollspy in live.js marks the section in view; the
//     pure-CSS :target active state and the measured-sticky
//     behaviour stay as the no-JS fallback (#245/#250).
//  8. Tracking list: four stacked 44px links made ~200px rows,
//     the stage select sat misaligned against its button, the
//     filter row duplicated the shell sub-bar's counters/scan
//     links, and stage settings repeated the same three labels
//     per stage with colour blocks showing no hex. Row links
//     collapse behind <details>, select+button share one control
//     height on one nowrap line, the duplicated filter links go,
//     and stage settings get one header row with the hex code
//     printed beside each colour (live.js keeps it in sync while
//     picking).
func TestUIPolishGroupBBoardTabsTracking(t *testing.T) {
	css := static.StyleCSS
	js := static.LiveJS

	// 5. Board affordance, compact empty columns, tidy card
	// links, duplicate badge hidden but live hook kept.
	for _, want := range []string{
		`<div data-kanban-board data-scroll-fade tabindex="0"`,
		`<p data-stage-cell hidden>`,
	} {
		if !strings.Contains(TrackingHTML, want) {
			t.Errorf("tracking.html missing %q", want)
		}
	}
	for _, want := range []string{
		"[data-scroll-fade]::-webkit-scrollbar { height: .375rem; }",
		"[data-scroll-fade].scroll-at-end",
		"[data-kanban-board] { align-items: start;",
		"[data-kanban-column] .empty {",
		"body.tracking-page [data-kanban-column] .row-links a {",
		"white-space: nowrap;",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing board rule %q", want)
		}
	}

	// 6. Pricing tabs: fade hook on the nav, scrollspy in
	// live.js, :target fallback untouched in CSS.
	if !strings.Contains(WorkOrderHTML, `<nav class="tabs" data-scroll-fade data-pricing-tabs`) {
		t.Error("workorder.html pricing tabs missing data-scroll-fade/data-pricing-tabs hooks")
	}
	for _, want := range []string{
		"data-pricing-tabs",
		"has-scrollspy",
		"scroll-at-end",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("live.js missing scrollspy/affordance wiring %q", want)
		}
	}
	if !strings.Contains(css, `main:has(> #tab-offset:target) .tabs a[href="#tab-offset"]`) {
		t.Error("style.css lost the no-JS :target active-tab fallback")
	}
	if !strings.Contains(css, "html.has-scrollspy body.workorder-page .tabs a.active") {
		t.Error("style.css missing scrollspy active-tab rule")
	}

	// 8a. Tracking rows: links behind <details>, no stacked
	// 44px link column.
	for _, want := range []string{
		`<details class="tracking-actions">`,
		"<summary>روابط الشغل</summary>",
		`<div class="tracking-action-links">`,
	} {
		if !strings.Contains(TrackingHTML, want) {
			t.Errorf("tracking.html missing %q", want)
		}
	}
	if strings.Contains(css, "body.tracking-page td.row-links a {\n  display: flex;") {
		t.Error("style.css still stacks tracking row links as full-height flex rows")
	}
	for _, want := range []string{
		"body.tracking-page .tracking-actions summary {",
		"body.tracking-page form.stage-form { flex-wrap: nowrap; align-items: stretch;",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing tracking rule %q", want)
		}
	}

	// 8b. Filter row no longer duplicates the shell sub-bar
	// (عدادات الماكينات / مسح باركود الورشة live in إنتاج).
	for _, dup := range []string{`<a href="/counters">`, `<a href="/scan">`} {
		if strings.Contains(TrackingHTML, dup) {
			t.Errorf("tracking.html still duplicates shell link %s in the filter row", dup)
		}
	}

	// 8c. Stage settings: one header, hex beside the colour,
	// per-input aria-labels instead of repeated label text.
	for _, want := range []string{
		`<div class="stage-settings-head" aria-hidden="true">`,
		`aria-label="اسم المرحلة {{.Name}}"`,
		`data-colour-hex`,
		`<output class="colour-hex" dir="ltr">{{.Colour}}</output>`,
	} {
		if !strings.Contains(TrackingHTML, want) {
			t.Errorf("tracking.html missing stage-settings %q", want)
		}
	}
	if n := strings.Count(TrackingHTML, "اسم المرحلة"); n != 2 {
		t.Errorf("tracking.html repeats «اسم المرحلة» %d times, want 2 (one header + one aria-label)", n)
	}
	for _, want := range []string{
		"body.tracking-page .stage-settings-head,",
		"body.tracking-page .colour-hex {",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing stage-settings rule %q", want)
		}
	}
	if !strings.Contains(js, "data-colour-hex") {
		t.Error("live.js does not keep the stage colour hex in sync while picking")
	}
}
