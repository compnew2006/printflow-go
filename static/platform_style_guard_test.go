package static

import (
	"strings"
	"testing"
)

// Platform polish guards (review mutations 2026-12-23): deleting the
// platform CSS block or moving drawer widths out of their wide-screen
// media query must go red — the narrow viewport pinning
// (.shell-drawer width:auto at <=56rem) loses on specificity to the
// two-class drawer selectors if they ever apply there again.
func TestStylePlatformDashboardGuards(t *testing.T) {
	for _, want := range []string{
		".kpi-grid--platform { grid-template-columns: repeat(4, minmax(0, 1fr)); }",
		".kpi-grid--platform { grid-template-columns: repeat(2, minmax(0, 1fr)); }",
		".tenant-create-form { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr));",
		"label:has(> .password-field > input[required])::before",
	} {
		if !strings.Contains(StyleCSS, want) {
			t.Errorf("style.css lacks %q", want)
		}
	}
	media := strings.Index(StyleCSS, "@media (min-width: 56.01rem)")
	if media < 0 {
		t.Fatal("style.css lacks wide-screen drawer media query")
	}
	// Extract the media block by brace counting: drawer width rules
	// must live inside it, with no copy anywhere outside (before or
	// after), or narrow-screen pinning loses on specificity again.
	rest := StyleCSS[media:]
	open := strings.Index(rest, "{")
	depth, end := 0, -1
	for i := open; i < len(rest); i++ {
		switch rest[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		t.Fatal("wide-screen media query block is unbalanced")
	}
	block, outside := rest[open:end], StyleCSS[:media]+rest[end:]
	for _, sel := range []string{".shell-user-menu .shell-drawer", ".shell-notifications .shell-drawer"} {
		if !strings.Contains(block, sel) {
			t.Errorf("%s width rule is not inside the wide-screen media query", sel)
		}
		if strings.Contains(outside, sel+" {") {
			t.Errorf("%s width rule also exists outside the wide-screen media query", sel)
		}
	}
}
