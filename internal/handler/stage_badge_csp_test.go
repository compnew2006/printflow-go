// Tests for FIX-BADGE-CSP: CSP default-src 'self' blocks inline
// style attributes, so stage badges rendered grey in a real browser.
// Badge colours must come from classes in /static/style.css: seeded
// stage colours map to a class each, a tenant-custom colour falls
// back to the neutral class, and no page/fragment carries style=.
//
// TDD: written before the implementation (RED first).
package handler_test

import (
	"net/http"
	"strings"
	"testing"

	"printflow-go/internal/templates"
	"printflow-go/static"
)

// TestStageBadgeClassesNoInlineStyle: the tracking page and the live
// status fragment render the badge with its seeded-colour class
// (تصميم = #8b5cf6 = purple) and zero style= attributes.
func TestStageBadgeClassesNoInlineStyle(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	_, ts := newLiveServer(t, sqldb)
	session := loginAs(t, ts, "workshop")

	status, body, _ := getCustomers(t, ts, "/work-orders", session)
	if status != http.StatusOK {
		t.Fatalf("GET /work-orders = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, `class="stage stage-badge--purple"`) {
		t.Errorf("tracking page missing purple badge class for تصميم; body: %s", body)
	}
	if !strings.Contains(body, `class="stage stage-badge--grey"`) {
		t.Errorf("tracking page missing grey badge class for جديد; body: %s", body)
	}
	if strings.Contains(body, "style=") {
		t.Errorf("tracking page carries a style= attribute (CSP-blocked); body: %s", body)
	}

	status, body, _ = getCustomers(t, ts, "/orders/"+trackingOrderLate+"/status-fragment", session)
	if status != http.StatusOK {
		t.Fatalf("fragment = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, `class="stage stage-badge--purple"`) {
		t.Errorf("fragment missing purple badge class; body: %s", body)
	}
	if strings.Contains(body, "style=") {
		t.Errorf("fragment carries a style= attribute (CSP-blocked); body: %s", body)
	}
}

// TestStageBadgeCustomColourFallsBackNeutral: stage colour is
// tenant-editable in the DB; a custom (non-seeded) colour cannot be
// inlined under CSP, so the badge falls back to the neutral class —
// on the tracking page and in the fragment alike. Case differences
// in a seeded colour still map to its class.
func TestStageBadgeCustomColourFallsBackNeutral(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	if _, err := sqldb.Exec(
		"UPDATE stages SET colour = '#123abc' WHERE name = 'تصميم'",
	); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		"UPDATE stages SET colour = '#6B7280' WHERE name = 'جديد'",
	); err != nil {
		t.Fatal(err)
	}
	_, ts := newLiveServer(t, sqldb)
	session := loginAs(t, ts, "workshop")

	status, body, _ := getCustomers(t, ts, "/orders/"+trackingOrderLate+"/status-fragment", session)
	if status != http.StatusOK {
		t.Fatalf("fragment = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, `class="stage stage-badge--neutral"`) {
		t.Errorf("fragment for custom colour missing neutral badge class; body: %s", body)
	}
	if strings.Contains(body, "style=") || strings.Contains(body, "#123abc") {
		t.Errorf("fragment inlines the custom colour; body: %s", body)
	}

	status, body, _ = getCustomers(t, ts, "/work-orders", session)
	if status != http.StatusOK {
		t.Fatalf("GET /work-orders = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, `class="stage stage-badge--neutral"`) {
		t.Errorf("tracking page missing neutral badge class for custom colour; body: %s", body)
	}
	if !strings.Contains(body, `class="stage stage-badge--grey"`) {
		t.Errorf("tracking page: upper-case seeded colour #6B7280 did not map to grey class; body: %s", body)
	}
	if strings.Contains(body, "style=") {
		t.Errorf("tracking page carries a style= attribute (CSP-blocked); body: %s", body)
	}
}

// TestStageBadgeCSSClasses: every badge class the handler can emit
// exists in the external stylesheet with its badge colour, plus the
// base .stage badge shape (it used to live in tracking.html's inline
// <style> block, which CSP blocks too). Purple/green are the seeded
// hues darkened one step (polish PR 3) so white badge text clears
// 4.5:1 contrast; the handler still maps the seeded DB colours
// (#8b5cf6 / #059669) to these classes.
func TestStageBadgeCSSClasses(t *testing.T) {
	for class, colour := range map[string]string{
		".stage-badge--grey":    "#6b7280",
		".stage-badge--purple":  "#7c3aed",
		".stage-badge--blue":    "#2563eb",
		".stage-badge--amber":   "#d97706",
		".stage-badge--green":   "#047857",
		".stage-badge--dark":    "#374151",
		".stage-badge--neutral": "#6b7280",
	} {
		if !strings.Contains(static.StyleCSS, class) {
			t.Errorf("style.css missing %s", class)
		}
		if !strings.Contains(static.StyleCSS, colour) {
			t.Errorf("style.css missing seeded colour %s for %s", colour, class)
		}
	}
	if !strings.Contains(static.StyleCSS, ".stage {") {
		t.Error("style.css missing base .stage badge rule")
	}
	if !strings.Contains(static.StyleCSS, ".confirm-check") {
		t.Error("style.css missing .confirm-check (quotations delete checkbox)")
	}
}

// TestNoTemplateInlineStyleAttr: no embedded template carries a
// style= attribute — CSP default-src 'self' blocks them all, so any
// one of them is dead styling in a real browser.
func TestNoTemplateInlineStyleAttr(t *testing.T) {
	for name, html := range map[string]string{
		"login":            templates.LoginHTML,
		"admin_tenants":    templates.AdminTenantsHTML,
		"change_password":  templates.ChangePasswordHTML,
		"workshop":         templates.WorkshopHTML,
		"management":       templates.ManagementHTML,
		"workorder":        templates.WorkOrderHTML,
		"invoice":          templates.InvoiceHTML,
		"customers":        templates.CustomersHTML,
		"customer_profile": templates.CustomerProfileHTML,
		"suppliers":        templates.SuppliersHTML,
		"expenses":         templates.ExpensesHTML,
		"treasury":         templates.TreasuryHTML,
		"layout":           templates.LayoutHTML,
		"dashboard":        templates.DashboardHTML,
		"tracking":         templates.TrackingHTML,
		"employees":        templates.EmployeesHTML,
		"counters":         templates.CountersHTML,
		"quotations":       templates.QuotationsHTML,
		"reports":          templates.ReportsHTML,
		"activity":         templates.ActivityHTML,
	} {
		if strings.Contains(html, "style=") {
			t.Errorf("template %s carries a style= attribute (CSP-blocked)", name)
		}
	}
}
