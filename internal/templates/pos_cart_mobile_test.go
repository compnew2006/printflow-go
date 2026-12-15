package templates

import (
	"strings"
	"testing"

	"printflow-go/static"
)

// Instinct note (v0.4.3 visual acceptance): at 390px the POS cart
// line total was only reachable by scrolling inside the table.
// The cart is the money surface: on small screens it must fit its
// panel with no in-table horizontal scroll, even with long item
// names and large quantities, while desktop stays untouched.
func TestPOSCartFitsSmallScreensWithoutTableScroll(t *testing.T) {
	css := static.StyleCSS
	marker := "/* POS cart small-screen fit"
	i := strings.Index(css, marker)
	if i < 0 {
		t.Fatalf("missing %q block: cart table still scrolls sideways at 390px", marker)
	}
	block := css[i:]
	// The fit must be scoped to small screens so desktop is unchanged.
	if !strings.Contains(block, "@media (max-width: 47.99rem)") {
		t.Error("cart fit is not scoped to max-width: 47.99rem (desktop must stay unchanged)")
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
			t.Errorf("small-screen cart block missing %q", want)
		}
	}
}
