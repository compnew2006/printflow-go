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
	for _, sel := range []string{".shell-user-menu .shell-drawer", ".shell-notifications .shell-drawer"} {
		if i := strings.Index(StyleCSS, sel); i < media {
			t.Errorf("%s width rule at %d is outside the wide-screen media query at %d", sel, i, media)
		}
	}
}
