package handler_test

// UI polish Group C (2026-12-16), finding 7: settings subpages
// (branches/numbering/templates/setup) marked «إعدادات المؤسسة»
// active because the nav had no item of their own and the longest
// href-prefix match fell back to /settings — the same defect
// appearance had before #255. And in simple mode treasury/expenses
// (advancedTiles) were filtered out of the nav entirely, so their
// own pages carried no active sidebar item / sub-bar chip at all
// and the sub-bar fell back to الرئيسية. Each settings section now
// has its own settings.view nav item, and the active item is never
// hidden by the simple-mode filter (other advanced items still hide).

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestShellSettingsSubpagesMarkOwnItemActive(t *testing.T) {
	sqldb := openTestDB(t)
	_, ts := newSettingsCenterServer(t, sqldb, nil)
	cookie := loginSession(t, ts)

	for _, tc := range []struct{ path, label string }{
		{"/settings/setup", "معالج الإعداد"},
		{"/settings/branches", "الفروع"},
		{"/settings/numbering", "ترقيم الفواتير"},
		{"/settings/whatsapp-templates", "قوالب واتساب"},
		{"/settings/center", "مركز الإعدادات"},
		{"/settings/appearance", "المظهر"},
		{"/settings", "إعدادات المؤسسة"},
	} {
		status, body, _ := getCustomers(t, ts, tc.path, cookie)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d; body: %s", tc.path, status, body)
		}
		sub := shellSubBar(t, body)
		want := `class="shell-chip is-active" href="` + tc.path + `">` + tc.label + `</a>`
		if !strings.Contains(sub, want) {
			t.Errorf("GET %s sub-bar does not mark %q active; sub-bar: %s", tc.path, tc.label, sub)
		}
		if n := strings.Count(sub, "shell-chip is-active"); n != 1 {
			t.Errorf("GET %s sub-bar has %d active chips, want 1", tc.path, n)
		}
		if !strings.Contains(body, `href="`+tc.path+`" aria-current="page">`+tc.label+`</a>`) {
			t.Errorf("GET %s side menu does not mark %q as current page", tc.path, tc.label)
		}
		if tc.path != "/settings" && strings.Contains(body, `href="/settings" aria-current="page">`) {
			t.Errorf("GET %s side menu still marks «إعدادات المؤسسة» current", tc.path)
		}
	}
}

func TestShellSimpleModeKeepsActiveTreasuryExpenses(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newShellServer(t, sqldb)
	cookie := loginSession(t, ts)

	_, body, _ := getCustomers(t, ts, "/customers", cookie)
	csrf := extractCSRFToken(t, body)
	status, _, _ := postCustomerForm(t, ts, "/preferences", url.Values{
		"csrf_token": {csrf}, "simple_mode": {"1"}, "next": {"/customers"},
	}, cookie)
	if status != http.StatusSeeOther {
		t.Fatalf("POST /preferences simple_mode = %d", status)
	}

	for _, tc := range []struct{ path, label string }{
		{"/treasury", "الخزينة"},
		{"/expenses", "المصروفات"},
	} {
		status, body, _ := getCustomers(t, ts, tc.path, cookie)
		if status != http.StatusOK {
			t.Fatalf("GET %s simple mode = %d", tc.path, status)
		}
		if !strings.Contains(body, `href="`+tc.path+`" aria-current="page">`+tc.label+`</a>`) {
			t.Errorf("simple mode GET %s: own nav item missing/not active", tc.path)
		}
		sub := shellSubBar(t, body)
		if !strings.Contains(sub, `class="shell-chip is-active" href="`+tc.path+`">`+tc.label+`</a>`) {
			t.Errorf("simple mode GET %s: sub-bar has no active %q chip; sub-bar: %s", tc.path, tc.label, sub)
		}
	}

	// Simple mode still hides advanced items that are not current.
	_, body, _ = getCustomers(t, ts, "/customers", cookie)
	if strings.Contains(body, `class="shell-nav-link" href="/treasury"`) ||
		strings.Contains(body, `href="/treasury" aria-current="page"`) {
		t.Errorf("simple mode on /customers still shows treasury nav item")
	}
}
