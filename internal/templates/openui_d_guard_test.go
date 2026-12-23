package templates

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Open-UI polish PR-D (2026-12-23): alert announce scope.
// Audit: .Error/.Notice are top-of-page summary blocks (41/5
// templates), not inline field errors, so the summary carries
// role="alert" / role="status" and announces once. Static
// notes (.warning pricing/draft text, .alert--info, shop
// announcement, scan result) carry no live role — announcing
// them on every load would be noise. Suppliers' top error is
// the one exception: the in-form payment error already carries
// role="alert" + aria-describedby when the wallet field is
// focused, so a second alert on the same message would
// announce it twice. The kanban error box is filled by JS, so
// its role="alert" is a genuine live-region insertion.
func TestOpenUIAlertAnnounceScope(t *testing.T) {
	files, err := filepath.Glob("*.html")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 40 {
		t.Fatalf("template glob found %d files, want >= 40", len(files))
	}
	alerts, statuses := 0, 0
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		html := string(b)
		alerts += strings.Count(html, `{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}`)
		statuses += strings.Count(html, `{{if .Notice}}<p class="notice" role="status">{{.Notice}}</p>{{end}}`)
		// No bare top summary left behind (suppliers excepted,
		// documented above; its in-form error announces).
		if name != "suppliers.html" && strings.Contains(html, `{{if .Error}}<p class="error">{{.Error}}</p>{{end}}`) {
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
	// 41 templates render a top .Error; suppliers is the
	// documented exception, leaving 40 role=alert summaries.
	if alerts != 40 {
		t.Errorf("top .Error role=alert summaries = %d, want 40 (41 templates minus suppliers)", alerts)
	}
	if statuses != 5 {
		t.Errorf("top .Notice role=status summaries = %d, want 5", statuses)
	}
	// Suppliers: top stays bare, in-form focused error keeps
	// its single role=alert + describedby link.
	if !strings.Contains(SuppliersHTML, `{{if .Error}}<p class="error">{{.Error}}</p>{{end}}`) {
		t.Error("suppliers.html top error changed; want bare (in-form error announces)")
	}
	if !strings.Contains(SuppliersHTML, `role="alert"{{end}}>{{$.Error}}</p>`) {
		t.Error("suppliers.html in-form payment error lost role=alert")
	}
	// Kanban JS-filled error announces as a live region.
	if !strings.Contains(TrackingHTML, `<p class="error" role="alert" data-kanban-error hidden></p>`) {
		t.Error("tracking.html kanban error box has no role=alert")
	}
}
