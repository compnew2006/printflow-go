package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

// Sheet-cut calculator (EgyPrint item 5): GET+POST
// /sheet-cut-calculator, gated by the existing catalog screen
// permission (inventory.view), server-rendered result + SVG layout.

func newSheetCutServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /sheet-cut-calculator", srv.SheetCutCalculatorPage)
	mux.HandleFunc("POST /sheet-cut-calculator", srv.SheetCutCalculator)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func sheetCutExactForm(csrf string) url.Values {
	return url.Values{
		"csrf_token":     {csrf},
		"sheet_w":        {"122"},
		"sheet_h":        {"244"},
		"piece_w":        {"30"},
		"piece_h":        {"20"},
		"kerf_mm":        {"3"},
		"qty":            {"20"},
		"sheet_price":    {"300"},
		"allow_rotation": {"1"},
	}
}

func TestSheetCutCalculatorExactExample(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newSheetCutServer(t, sqldb)

	// Anonymous -> login redirect, no calculator content.
	status, body, location := getCustomers(t, ts, "/sheet-cut-calculator", nil)
	if status != http.StatusFound || location != "/login" {
		t.Fatalf("anonymous GET = %d -> %q, want 302 /login; body: %s", status, location, body)
	}

	cookie := loginAs(t, ts, "admin")
	status, body, _ = getCustomers(t, ts, "/sheet-cut-calculator", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET status = %d; body: %s", status, body)
	}
	for _, want := range []string{
		"حاسبة تقطيع الفرخ",
		`name="sheet_w"`, `name="sheet_h"`,
		`name="piece_w"`, `name="piece_h"`,
		`name="kerf_mm"`, `name="qty"`, `name="sheet_price"`,
		`name="allow_rotation"`,
		`<link rel="stylesheet" href="/static/style.css">`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET page missing %q; body: %s", want, body)
		}
	}
	csrf := extractCSRFToken(t, body)

	// Exact example: 122x244 sheet, 30x20 piece, 3mm kerf, qty 20,
	// 300 EGP/sheet -> 48/sheet, 1 sheet, waste 3.3%, 15.00/piece.
	status, body, _ = postCustomerForm(t, ts, "/sheet-cut-calculator",
		sheetCutExactForm(csrf), cookie)
	if status != http.StatusOK {
		t.Fatalf("POST status = %d; body: %s", status, body)
	}
	for _, want := range []string{
		"48 قطعة في الفرخ",
		// Instinct #138 display finding: bare «4 × 12» reads swapped
		// in RTL; the label names columns/rows explicitly.
		"4 أعمدة × 12 صف",
		"عدد الأفرخ المطلوبة: 1",
		`الهالك: <span class="pct">3.3%</span>`, // bidi-isolated percent (polish Group C)
		"تكلفة القطعة: 15.00 جنيه",
		"<svg",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("result missing %q; body: %s", want, body)
		}
	}
	// Visual layout: one server-rendered SVG rect per piece on the
	// sheet (48), plus the sheet outline rect.
	if n := strings.Count(body, `class="sheet-cut-piece"`); n != 48 {
		t.Fatalf("SVG piece rects = %d, want 48; body: %s", n, body)
	}
	// CSP-safe: no inline style/script anywhere on the page.
	// The shell live/validate clients are external same-origin scripts
	// (CSP-safe); strip them so the ban still catches inline/other scripts.
	body = strings.ReplaceAll(body, `<script src="/static/live.js" defer></script>`, "")
	body = strings.ReplaceAll(body, `<script src="/static/validate.js" defer></script>`, "")
	for _, banned := range []string{"<style", "style=", "<script"} {
		if strings.Contains(body, banned) {
			t.Fatalf("page contains CSP-blocked %q; body: %s", banned, body)
		}
	}
	// Form echoes survive the result render.
	if !strings.Contains(body, `value="122"`) || !strings.Contains(body, `value="300"`) {
		t.Fatalf("result page lost form echoes; body: %s", body)
	}
}

func TestSheetCutCalculatorPermissionGate(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234511", "emp1", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234512", "mgr1", "management")
	ts := newSheetCutServer(t, sqldb)

	// Employee does not hold inventory.view (the catalog screen gate).
	emp := loginAs(t, ts, "emp1")
	status, body, _ := getCustomers(t, ts, "/sheet-cut-calculator", emp)
	if status != http.StatusForbidden {
		t.Fatalf("employee GET = %d, want 403; body: %s", status, body)
	}
	empCSRF := getLogoutCSRF(t, ts, emp)
	status, body, _ = postCustomerForm(t, ts, "/sheet-cut-calculator",
		sheetCutExactForm(empCSRF), emp)
	if status != http.StatusForbidden {
		t.Fatalf("employee POST = %d, want 403; body: %s", status, body)
	}
	if strings.Contains(body, "48 قطعة") {
		t.Fatalf("employee POST leaked the result; body: %s", body)
	}

	// Management holds inventory.view by default.
	mgr := loginAs(t, ts, "mgr1")
	status, body, _ = getCustomers(t, ts, "/sheet-cut-calculator", mgr)
	if status != http.StatusOK {
		t.Fatalf("management GET = %d, want 200; body: %s", status, body)
	}
}

func TestSheetCutCalculatorValidationAndCSRF(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newSheetCutServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	_, body, _ := getCustomers(t, ts, "/sheet-cut-calculator", cookie)
	csrf := extractCSRFToken(t, body)

	// No CSRF -> 403.
	form := sheetCutExactForm("")
	form.Del("csrf_token")
	status, _, _ := postCustomerForm(t, ts, "/sheet-cut-calculator", form, cookie)
	if status != http.StatusForbidden {
		t.Fatalf("POST without CSRF = %d, want 403", status)
	}

	// Invalid inputs -> 422 Arabic, echoes kept, no result/SVG.
	for name, mutate := range map[string]func(url.Values){
		"zero sheet":    func(f url.Values) { f.Set("sheet_w", "0") },
		"text piece":    func(f url.Values) { f.Set("piece_w", "abc") },
		"negative kerf": func(f url.Values) { f.Set("kerf_mm", "-1") },
		"zero qty":      func(f url.Values) { f.Set("qty", "0") },
		"text price":    func(f url.Values) { f.Set("sheet_price", "x") },
		"piece too big": func(f url.Values) { f.Set("piece_w", "300"); f.Set("piece_h", "300") },
		// Regression: tiny piece overflowed cols*rows negative.
		"tiny piece": func(f url.Values) { f.Set("piece_w", "0.000000001"); f.Set("piece_h", "0.000000001") },
		"piece <1mm": func(f url.Values) { f.Set("piece_w", "0.01") },
		"too dense": func(f url.Values) {
			f.Set("sheet_w", "1000")
			f.Set("sheet_h", "1000")
			f.Set("piece_w", "0.1")
			f.Set("piece_h", "0.1")
			f.Set("kerf_mm", "0")
		},
	} {
		form := sheetCutExactForm(csrf)
		mutate(form)
		status, body, _ := postCustomerForm(t, ts, "/sheet-cut-calculator", form, cookie)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("%s: POST = %d, want 422; body: %s", name, status, body)
		}
		if strings.Contains(body, `class="sheet-cut-piece"`) {
			t.Fatalf("%s: invalid POST rendered a layout; body: %s", name, body)
		}
	}
}

// Instinct #146 linguistic note: the columns/rows label must use
// correct Arabic count forms — singular for 1, dual for 2, plural
// for 3-10, singular again for 11+ — not «1 أعمدة» / «2 صف».
func TestSheetCutCalculatorArabicCountForms(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newSheetCutServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	_, body, _ := getCustomers(t, ts, "/sheet-cut-calculator", cookie)
	csrf := extractCSRFToken(t, body)

	// 10x10 pieces, no kerf, no rotation: sheet dims pick cols/rows.
	for _, tc := range []struct{ sheetW, sheetH, want, wantPieces string }{
		{"10", "10", "1 عمود × 1 صف", "1 قطعة في الفرخ"},
		{"20", "10", "2 عمودان × 1 صف", "2 قطعتان في الفرخ"},
		{"20", "20", "2 عمودان × 2 صفان", "4 قطع في الفرخ"},
		{"30", "50", "3 أعمدة × 5 صفوف", "15 قطعة في الفرخ"},
		{"100", "100", "10 أعمدة × 10 صفوف", "100 قطعة في الفرخ"},
		{"110", "120", "11 عمود × 12 صف", "132 قطعة في الفرخ"},
	} {
		form := sheetCutExactForm(csrf)
		form.Set("sheet_w", tc.sheetW)
		form.Set("sheet_h", tc.sheetH)
		form.Set("piece_w", "10")
		form.Set("piece_h", "10")
		form.Set("kerf_mm", "0")
		form.Del("allow_rotation")
		status, body, _ := postCustomerForm(t, ts, "/sheet-cut-calculator", form, cookie)
		if status != http.StatusOK {
			t.Fatalf("sheet %sx%s: POST = %d; body: %s", tc.sheetW, tc.sheetH, status, body)
		}
		if !strings.Contains(body, tc.want) {
			t.Fatalf("sheet %sx%s: result missing %q; body: %s", tc.sheetW, tc.sheetH, tc.want, body)
		}
		if !strings.Contains(body, "شكل التقطيع: "+tc.wantPieces) {
			t.Fatalf("sheet %sx%s: aria-label missing %q; body: %s", tc.sheetW, tc.sheetH, tc.wantPieces, body)
		}
		if !strings.Contains(body, tc.wantPieces) {
			t.Fatalf("sheet %sx%s: result missing %q; body: %s", tc.sheetW, tc.sheetH, tc.wantPieces, body)
		}
	}
}
