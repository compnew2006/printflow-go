package handler_test

// Fix 4 (2026-12-16): the appearance page (/settings/appearance)
// marked «إعدادات المؤسسة» (/settings) active in the shell sub-bar
// because the nav had no «المظهر» item, so the longest href-prefix
// match fell back to /settings. The nav now carries a «المظهر»
// item gated by settings.view (the page's own gate), so the
// sub-bar chip and the side-menu item for the appearance page
// itself are the active ones.

import (
	"net/http"
	"strings"
	"testing"
)

// shellSubBar extracts the sub-bar nav markup so chip assertions
// cannot be satisfied by same-href links elsewhere in the page
// (side menu, user drawer, page body).
func shellSubBar(t *testing.T, body string) string {
	t.Helper()
	start := strings.Index(body, `<nav class="shell-subbar"`)
	if start < 0 {
		t.Fatalf("page carries no shell sub-bar; body: %s", body)
	}
	rest := body[start:]
	end := strings.Index(rest, "</nav>")
	if end < 0 {
		t.Fatalf("shell sub-bar is not closed; body: %s", body)
	}
	return rest[:end]
}

func TestShellAppearancePageMarksAppearanceActive(t *testing.T) {
	sqldb := openTestDB(t)
	_, ts := newSettingsCenterServer(t, sqldb, nil)
	cookie := loginSession(t, ts)

	status, body, _ := getCustomers(t, ts, "/settings/appearance", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /settings/appearance = %d; body: %s", status, body)
	}
	sub := shellSubBar(t, body)
	if !strings.Contains(sub, `class="shell-chip is-active" href="/settings/appearance">المظهر</a>`) {
		t.Errorf("appearance sub-bar does not mark «المظهر» active; sub-bar: %s", sub)
	}
	if strings.Contains(sub, `class="shell-chip is-active" href="/settings">`) {
		t.Errorf("appearance sub-bar still marks «إعدادات المؤسسة» active; sub-bar: %s", sub)
	}
	if n := strings.Count(sub, "shell-chip is-active"); n != 1 {
		t.Errorf("appearance sub-bar has %d active chips, want exactly 1; sub-bar: %s", n, sub)
	}
	// Side menu agrees: aria-current sits on the appearance item,
	// not on org settings.
	if !strings.Contains(body, `href="/settings/appearance" aria-current="page">المظهر</a>`) {
		t.Errorf("side menu does not mark «المظهر» as the current page")
	}
	if strings.Contains(body, `href="/settings" aria-current="page">`) {
		t.Errorf("side menu still marks «إعدادات المؤسسة» as the current page")
	}

	// Regression guard: org settings itself still marks its own
	// chip active, not «المظهر».
	status, body, _ = getCustomers(t, ts, "/settings", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /settings = %d; body: %s", status, body)
	}
	sub = shellSubBar(t, body)
	if !strings.Contains(sub, `class="shell-chip is-active" href="/settings">إعدادات المؤسسة</a>`) {
		t.Errorf("org-settings sub-bar does not mark «إعدادات المؤسسة» active; sub-bar: %s", sub)
	}
	if strings.Contains(sub, `class="shell-chip is-active" href="/settings/appearance">`) {
		t.Errorf("org-settings sub-bar wrongly marks «المظهر» active; sub-bar: %s", sub)
	}
}

// The «المظهر» nav item is gated by settings.view, the appearance
// page's own gate: an employee (no settings.view) must not see it
// in the shell, exactly like «مركز الإعدادات».
func TestShellAppearanceNavHiddenWithoutSettingsView(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "emp00000000000000000002", "emp-appearance", "employee")
	ts := newShellServer(t, sqldb)
	cookie := loginAs(t, ts, "emp-appearance")

	status, body, _ := getCustomers(t, ts, "/customers", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /customers as employee = %d", status)
	}
	if strings.Contains(body, `href="/settings/appearance">المظهر</a>`) {
		t.Errorf("employee shell shows «المظهر» nav item without settings.view")
	}
}
