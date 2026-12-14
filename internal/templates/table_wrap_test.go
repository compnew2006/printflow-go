package templates

import (
	"strings"
	"testing"

	"printflow-go/static"
)

// Instinct evaluation 2026-12-14 (polish #160/#161): on mobile the
// customers table header vanished while scrolling because the table
// itself was the horizontal scroll container (display:block +
// overflow-x:auto), so the sticky thead had no vertical scrollport.
// List tables now sit in a .table-wrap that scrolls both axes on
// small screens, keeping the sticky header pinned inside it.
func TestListTablesWrappedForStickyHeader(t *testing.T) {
	pages := map[string]struct {
		html  string
		wraps int
	}{
		"customers.html": {CustomersHTML, 1},
		"suppliers.html": {SuppliersHTML, 2}, // suppliers + payments/adjustments ledger (053)
		"catalog.html":   {CatalogHTML, 1}, // stock-movements ledger (053)
		"treasury.html":  {TreasuryHTML, 2},
		"users.html":     {UsersHTML, 1},
	}
	for name, p := range pages {
		if got := strings.Count(p.html, `<div class="table-wrap">`); got != p.wraps {
			t.Errorf("%s: %d .table-wrap wrappers, want %d", name, got, p.wraps)
		}
	}
	for _, rule := range []string{
		".table-wrap {",
		"overflow: auto;",
		"max-height: 65vh;",
		".table-wrap table {",
		"min-width: 100%;",
	} {
		if !strings.Contains(static.StyleCSS, rule) {
			t.Errorf("static/style.css: missing %q (mobile sticky-header fix)", rule)
		}
	}
}
