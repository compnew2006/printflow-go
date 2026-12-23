package templates

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Open-UI polish PR-D (2026-12-23): alert announce scope.
// .Error/.Notice top-of-page summaries carry role="alert" /
// role="status" and announce once; the pf-alert-in enter
// animation is scoped to those same roles in style.css, so a
// live role here also means "animates". Bare p.error/p.notice
// is NOT summary-only: it also carries static/in-form notes
// (dashboard due-obligations, followups WhatsApp-off, POS
// payment-method warnings, login first-login hint, scan
// result, shop announcement, workorder Suggestion,
// storefront PayNote, work-ticket message, in-form duplicate
// errors) — those carry no live role and never animate
// (PR #270 review B1).
//
// Suppliers announces exactly once on every path (B2): the
// in-form payment error carries role="alert" only when
// Focus="payment-wallet" (aria-describedby target); on every
// other path (create, payment amount, adjustment, 500s) the
// top summary carries it instead, via the handler-set
// .AnnounceError flag. The kanban error box is filled by JS,
// so its role="alert" is a genuine live-region insertion;
// it animates when unhidden, which is the same event.
func TestOpenUIAlertAnnounceScope(t *testing.T) {
	files, err := filepath.Glob("*.html")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 40 {
		t.Fatalf("template glob found %d files, want >= 40", len(files))
	}
	alerts, statuses := 0, 0
	totalAlerts, totalStatuses := 0, 0
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		html := string(b)
		alerts += strings.Count(html, `{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}`)
		statuses += strings.Count(html, `{{if .Notice}}<p class="notice" role="status">{{.Notice}}</p>{{end}}`)
		totalAlerts += strings.Count(html, `role="alert"`)
		totalStatuses += strings.Count(html, `role="status"`)
		// No bare top summary left behind anywhere — suppliers
		// included (its top role is conditional, never absent
		// on a path where nothing else announces).
		if strings.Contains(html, `{{if .Error}}<p class="error">{{.Error}}</p>{{end}}`) {
			t.Errorf("%s top .Error summary has no role=alert", name)
		}
		if strings.Contains(html, `{{if .Notice}}<p class="notice">{{.Notice}}</p>{{end}}`) {
			t.Errorf("%s top .Notice summary has no role=status", name)
		}
		// Static warnings never become live regions.
		if strings.Contains(html, `class="warning" role=`) || strings.Contains(html, `class="alert--info" role=`) {
			t.Errorf("%s static warning/info note carries a live role", name)
		}
	}
	// 40 templates render an unconditional top .Error alert;
	// suppliers' top alert is conditional (below), so it is
	// not in this count.
	if alerts != 40 {
		t.Errorf("top .Error role=alert summaries = %d, want 40", alerts)
	}
	// 8 notice summaries: the original 5 + customers/suppliers/
	// treasury post-create success notices (inner tour 2026-12-23).
	if statuses != 8 {
		t.Errorf("top .Notice role=status summaries = %d, want 8", statuses)
	}
	// Total live-role occurrences are pinned as an allowlist:
	// 43 role="alert" = 40 top summaries + kanban box +
	// suppliers in-form wallet-focus error + suppliers
	// conditional top summary; 8 role="status" = the notice
	// summaries. Adding a live role to any static p.error /
	// p.notice note (which would also make it animate via the
	// role-scoped pf-alert-in selector) fails here.
	if totalAlerts != 43 {
		t.Errorf(`total role="alert" occurrences = %d, want 43 (40 summaries + kanban + suppliers in-form + suppliers conditional top)`, totalAlerts)
	}
	if totalStatuses != 8 {
		t.Errorf(`total role="status" occurrences = %d, want 8 (notice summaries only)`, totalStatuses)
	}
	// Suppliers: top role is handler-gated so exactly one copy
	// announces per path; the in-form wallet-focus error keeps
	// its single role=alert + describedby link.
	if !strings.Contains(SuppliersHTML, `{{if .Error}}<p class="error"{{if .AnnounceError}} role="alert"{{end}}>{{.Error}}</p>{{end}}`) {
		t.Error("suppliers.html top error is not the .AnnounceError-gated role=alert")
	}
	if !strings.Contains(SuppliersHTML, `role="alert"{{end}}>{{$.Error}}</p>`) {
		t.Error("suppliers.html in-form payment error lost role=alert")
	}
	// Kanban JS-filled error announces as a live region.
	if !strings.Contains(TrackingHTML, `<p class="error" role="alert" data-kanban-error hidden></p>`) {
		t.Error("tracking.html kanban error box has no role=alert")
	}
}
