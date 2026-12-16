// Tracking filter tabs: exactly one of كل الأوامر / المتأخرة بس /
// لوحة الإنتاج is active (green) at a time. Regression: the board
// view lit both كل الأوامر and لوحة الإنتاج because the all-orders
// tab only checked LateOnly and ignored Board.
package handler_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestTrackingFilterTabsSingleActive(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	ts := newCatalogKanbanServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")

	const active = ` class="active" aria-current="page"`
	cases := []struct {
		path string
		want string // the one anchor that must carry the active class
	}{
		{"/work-orders", `<a href="/work-orders"` + active + `>كل الأوامر</a>`},
		{"/work-orders?late=1", `<a href="/work-orders?late=1"` + active + `>المتأخرة بس</a>`},
		{"/work-orders?view=board", `<a href="/work-orders?view=board"` + active + `>لوحة الإنتاج</a>`},
		// Board + late together: the board is the current view, so
		// it alone is active (the late filter still applies to the
		// cards shown).
		{"/work-orders?view=board&late=1", `<a href="/work-orders?view=board"` + active + `>لوحة الإنتاج</a>`},
	}
	for _, tc := range cases {
		status, body := getPage(t, ts, tc.path, mgmt)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d; body: %s", tc.path, status, body)
		}
		if n := strings.Count(body, active); n != 1 {
			t.Errorf("GET %s has %d active filter tabs, want exactly 1; body: %s", tc.path, n, body)
		}
		if !strings.Contains(body, tc.want) {
			t.Errorf("GET %s missing active tab %q; body: %s", tc.path, tc.want, body)
		}
	}
}
