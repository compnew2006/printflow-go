package templates

import (
	"strings"
	"testing"

	"printflow-go/static"
)

// Instinct evaluation 2026-12-14 (polish #160/#161), finding ج: long
// permission keys broke mid-token on mobile (work_orders.vie/w)
// because the switch card used overflow-wrap:anywhere and the key
// sat inline after the Arabic label. The key now renders on its own
// line under the label and only breaks at natural points.
func TestPermissionKeyDoesNotBreakMidToken(t *testing.T) {
	css := static.StyleCSS
	start := strings.Index(css, "body.users-page .switches label.check {")
	if start < 0 {
		t.Fatal("switch card rule not found")
	}
	card := css[start:]
	if end := strings.Index(card, "}"); end >= 0 {
		card = card[:end]
	}
	if !strings.Contains(card, "flex-wrap: wrap;") {
		t.Errorf("switch card must flex-wrap so key/note take own lines: %s", card)
	}
	if strings.Contains(card, "overflow-wrap: anywhere") {
		t.Errorf("switch card must not use overflow-wrap:anywhere (breaks keys mid-token): %s", card)
	}
	keyStart := strings.Index(css, "body.users-page .key {")
	if keyStart < 0 {
		t.Fatal(".key rule not found")
	}
	key := css[keyStart:]
	if end := strings.Index(key, "}"); end >= 0 {
		key = key[:end]
	}
	for _, want := range []string{"flex: 1 1 100%;", "overflow-wrap: break-word;"} {
		if !strings.Contains(key, want) {
			t.Errorf(".key rule missing %q: %s", want, key)
		}
	}
}
