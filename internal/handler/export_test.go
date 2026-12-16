package handler_test

import (
	"bytes"
	"database/sql"
	"encoding/csv"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/handler"
)

// Task 36: GET /reports/export.csv (reports.export) + the invoice
// print view GET /invoices/{publicID}/print. The CSV reuses the same
// store.MonthlySummary the reports page renders, so figures must
// match the page exactly.

func newExportServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /reports", srv.ReportsPage)
	mux.HandleFunc("GET /reports/export.csv", srv.ReportsExportCSV)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("GET /invoices/{publicID}/print", srv.InvoicePrintView)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func getExport(t *testing.T, ts *httptest.Server, path string, cookie *http.Cookie) (int, http.Header, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, body
}

// parseExportCSV strips the UTF-8 BOM (asserted separately) and
// returns header + rows keyed "section|item" -> record.
func parseExportCSV(t *testing.T, body []byte) ([]string, map[string][]string, [][]string) {
	t.Helper()
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
	records, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV: %v\n%s", err, body)
	}
	if len(records) < 2 {
		t.Fatalf("CSV has %d records, want header + rows:\n%s", len(records), body)
	}
	byKey := map[string][]string{}
	for _, rec := range records[1:] {
		if len(rec) != 6 {
			t.Fatalf("CSV record %q has %d fields, want 6", rec, len(rec))
		}
		byKey[rec[0]+"|"+rec[1]] = rec
	}
	return records[0], byKey, records
}

// piasterOf parses a "1234.51" CSV amount back to piasters (test-side
// only; production never parses its own output).
func piasterOf(t *testing.T, s string) int64 {
	t.Helper()
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	parts := strings.Split(s, ".")
	if len(parts) != 2 || len(parts[1]) != 2 {
		t.Fatalf("amount %q is not formatted as 1234.51", s)
	}
	whole, err1 := strconv.ParseInt(parts[0], 10, 64)
	frac, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil {
		t.Fatalf("amount %q not numeric", s)
	}
	v := whole*100 + frac
	if neg {
		return -v
	}
	return v
}

func TestExportCSVRequiresAuth(t *testing.T) {
	sqldb := openTestDB(t)
	seedReportPageData(t, sqldb)
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "mgr-exp", "management")
	ts := newExportServer(t, sqldb)

	status, header, _ := getExport(t, ts, "/reports/export.csv?from=2026-12-01&to=2026-12-31", nil)
	if status != http.StatusFound || header.Get("Location") != "/login" {
		t.Fatalf("anon = %d -> %q, want 302 /login", status, header.Get("Location"))
	}

	mgr := loginAs(t, ts, "mgr-exp")
	status, header, body := getExport(t, ts, "/reports/export.csv?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("management = %d; body: %s", status, body)
	}
	if ct := header.Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/csv; charset=utf-8", ct)
	}
	if cd := header.Get("Content-Disposition"); cd != `attachment; filename="reports-2026-12-01-2026-12-31.csv"` {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	if header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", header.Get("X-Content-Type-Options"))
	}
	// UTF-8 BOM so Excel renders the Arabic headers instead of mojibake.
	if !bytes.HasPrefix(body, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("CSV does not start with UTF-8 BOM: %q", body[:min(16, len(body))])
	}
	firstLine := strings.SplitN(strings.TrimPrefix(string(body), "\ufeff"), "\n", 2)[0]
	if strings.TrimRight(firstLine, "\r") != "القسم,البند,العدد,المبلغ/القيمة,فترة المقارنة,التغير %" {
		t.Fatalf("first line = %q, want the Arabic header", firstLine)
	}
}

// The CSV figures are the reports page figures (same MonthlySummary,
// recomputed from qty x unit_price — the stored line_total is poisoned
// here and must be ignored), with the equal-days comparison column.
func TestExportCSVMatchesReportsPage(t *testing.T) {
	sqldb := openTestDB(t)
	seedReportPageData(t, sqldb)
	if _, err := sqldb.Exec(`UPDATE invoice_lines SET line_total = 999999`); err != nil {
		t.Fatal(err)
	}
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "mgr-exp", "management")
	ts := newExportServer(t, sqldb)
	mgr := loginAs(t, ts, "mgr-exp")

	status, pageBody, _ := getCustomers(t, ts, "/reports?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("reports page = %d; body: %s", status, pageBody)
	}
	// Export link on the page, gated by reports.export, carrying the period.
	if !strings.Contains(pageBody, "/reports/export.csv?from=2026-12-01") {
		t.Fatalf("reports page missing export link; body: %s", pageBody)
	}

	status, _, body := getExport(t, ts, "/reports/export.csv?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("export = %d; body: %s", status, body)
	}
	_, rows, _ := parseExportCSV(t, body)

	// label -> {count, amount, previous, change%} exactly as seeded:
	// Dec grand 228.00 vs equal-days Oct31-Nov30 grand 114.00 (+100%).
	want := map[string][4]string{
		"الملخص|عدد الفواتير المقفولة":            {"1", "", "1", "0.0"},
		"الملخص|المبيعات قبل الضريبة":             {"", "200.00", "100.00", "100.0"},
		"الملخص|ضريبة القيمة المضافة":             {"", "28.00", "14.00", "100.0"},
		"الملخص|إجمالي المبيعات":                  {"", "228.00", "114.00", "100.0"},
		"الملخص|متوسط الفاتورة":                   {"", "228.00", "114.00", "100.0"},
		"الملخص|التكلفة المعروفة":                 {"", "120.00", "60.00", "100.0"},
		"الملخص|مجمل الربح (بنود معروفة التكلفة)": {"", "80.00", "40.00", "100.0"},
		"الملخص|المصروفات":                        {"", "30.00", "0.00", ""},
		"الملخص|الصافي بعد المصروفات":             {"", "50.00", "40.00", "25.0"},
		"الملخص|صافي التحصيلات (حركات المحافظ)":   {"", "198.00", "0.00", ""},
		"الفترة|من":                             {"", "2026-12-01", "", ""},
		"الفترة|إلى":                            {"", "2026-12-31", "", ""},
		"الفترة|فترة المقارنة من":               {"", "2026-10-31", "", ""},
		"الفترة|فترة المقارنة إلى":              {"", "2026-11-30", "", ""},
		"أعلى الخدمات|طباعة":                    {"1", "200.00", "", ""},
		"تسوية المحافظ|خزينة — رصيد آخر الفترة": {"", "1198.00", "", ""},
		"ملاحظات|بنود تكلفتها مش معروفة (مستبعدة من الربح)": {"0", "0.00", "", ""},
	}
	for key, w := range want {
		rec, ok := rows[key]
		if !ok {
			t.Fatalf("CSV missing row %q; rows: %v", key, rows)
		}
		got := [4]string{rec[2], rec[3], rec[4], rec[5]}
		if got != w {
			t.Fatalf("CSV row %q = %v, want %v", key, got, w)
		}
		// Every amount shown must also be a figure on the reports page.
		if w[1] != "" && strings.Contains(w[1], ".") && !strings.Contains(pageBody, w[1]) {
			t.Fatalf("CSV amount %s (%q) not on reports page", w[1], key)
		}
	}

	// B8: named collection components sum exactly to the net total.
	var compSum int64
	for key, rec := range rows {
		if strings.HasPrefix(key, "التحصيلات|") && !strings.HasSuffix(key, "|الصافي") {
			compSum += piasterOf(t, rec[3])
		}
	}
	total, ok := rows["التحصيلات|الصافي"]
	if !ok {
		t.Fatalf("CSV missing collections total row; rows: %v", rows)
	}
	if compSum != piasterOf(t, total[3]) || total[3] != "198.00" {
		t.Fatalf("components sum %d piasters, total row %q — B8 gap", compSum, total[3])
	}
}

// Same gates as the reports page plus reports.export: workshop and
// designer (CanSeePricing) and a management user whose reports.export
// switch is denied all get 403 with no numbers; the export link is
// hidden from the denied user too.
func TestExportCSVGates(t *testing.T) {
	sqldb := openTestDB(t)
	seedReportPageData(t, sqldb)
	seedRoleUser(t, sqldb, "0123456789abcdef01234541", "ws-exp", "workshop")
	seedRoleUser(t, sqldb, "0123456789abcdef01234542", "des-exp", "designer")
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "mgr-exp", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234544", "mgr-noexp", "management")
	if _, err := sqldb.Exec(
		`INSERT INTO permissions (user_id, screen, operation, allowed) VALUES (?, 'reports', 'export', 0)`,
		userIDByLogin(t, sqldb, "mgr-noexp"),
	); err != nil {
		t.Fatal(err)
	}
	ts := newExportServer(t, sqldb)

	for _, login := range []string{"ws-exp", "des-exp", "mgr-noexp"} {
		cookie := loginAs(t, ts, login)
		status, _, body := getExport(t, ts, "/reports/export.csv?from=2026-12-01&to=2026-12-31", cookie)
		if status != http.StatusForbidden {
			t.Fatalf("%s export = %d, want 403; body: %s", login, status, body)
		}
		if strings.Contains(string(body), "228.00") {
			t.Fatalf("%s 403 body leaks numbers: %s", login, body)
		}
	}

	// Denied user still sees the reports page, just no export link.
	cookie := loginAs(t, ts, "mgr-noexp")
	status, pageBody, _ := getCustomers(t, ts, "/reports?from=2026-12-01&to=2026-12-31", cookie)
	if status != http.StatusOK {
		t.Fatalf("denied manager reports page = %d", status)
	}
	if strings.Contains(pageBody, "/reports/export.csv") {
		t.Fatalf("export link shown without reports.export; body: %s", pageBody)
	}

	// The catalogue switch is now enforced by this real surface.
	for _, sw := range auth.AllSwitches() {
		if sw.Key() == "reports.export" && !sw.Enforced {
			t.Fatalf("reports.export still labelled incomplete: %+v", sw)
		}
	}
}

// Branch scope: a branch-1 manager exports branch 1 only; granting
// branches.cross opens every branch (same scope as the page).
func TestExportCSVBranchScope(t *testing.T) {
	sqldb := openTestDB(t)
	seedReportPageData(t, sqldb)
	stmts := []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
		`INSERT INTO customers (id, public_id, name) VALUES (9, 'cust00000000000000000009', 'عميل الفرع الثاني')`,
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (9, 'inv000000000000000000009', '9', 9, 'finalised', 1, '2026-12-15T12:00:00.000Z', 2)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (9, 'خدمة الفرع الثاني', 1, 100000, 100000, '{"cost_piasters":50000}', 2)`,
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed branch2: %v\n%s", err, stmt)
		}
	}
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "mgr-exp", "management")
	ts := newExportServer(t, sqldb)
	mgr := loginAs(t, ts, "mgr-exp")

	status, _, body := getExport(t, ts, "/reports/export.csv?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("export = %d; body: %s", status, body)
	}
	for _, banned := range []string{"عميل الفرع الثاني", "خدمة الفرع الثاني", "1140.00", "1368.00"} {
		if strings.Contains(string(body), banned) {
			t.Fatalf("branch-1 export leaks %q:\n%s", banned, body)
		}
	}
	_, rows, _ := parseExportCSV(t, body)
	if got := rows["الملخص|إجمالي المبيعات"][3]; got != "228.00" {
		t.Fatalf("branch-1 grand = %q, want 228.00", got)
	}

	if _, err := sqldb.Exec(
		`INSERT INTO permissions (user_id, screen, operation, allowed) VALUES (?, 'branches', 'cross', 1)`,
		userIDByLogin(t, sqldb, "mgr-exp"),
	); err != nil {
		t.Fatal(err)
	}
	status, _, body = getExport(t, ts, "/reports/export.csv?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("cross export = %d; body: %s", status, body)
	}
	_, rows, _ = parseExportCSV(t, body)
	if got := rows["الملخص|إجمالي المبيعات"][3]; got != "1368.00" {
		t.Fatalf("cross-branch grand = %q, want 1368.00", got)
	}
	if !strings.Contains(string(body), "عميل الفرع الثاني") {
		t.Fatalf("cross-branch export missing branch-2 customer:\n%s", body)
	}
}

// CSV formula injection: text cells (customer/service names) starting
// with = + - @ tab or CR are neutralised with a leading apostrophe;
// numeric cells (incl. negative amounts) stay numeric.
func TestExportCSVFormulaInjectionNeutralised(t *testing.T) {
	sqldb := openTestDB(t)
	stmts := []string{
		`INSERT INTO customers (id, public_id, name) VALUES (1, 'cust00000000000000000001', '=2+5+cmd')`,
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 1, 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
	}
	labels := []string{"+خدمة", "-خدمة", "@خدمة", "\tخدمة", "\rخدمة"}
	for i, label := range labels {
		stmts = append(stmts, `INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, '`+label+`', 1, `+strconv.Itoa(1000*(i+1))+`, 0, '{}', 1)`)
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed injection: %v\n%s", err, stmt)
		}
	}
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "mgr-exp", "management")
	ts := newExportServer(t, sqldb)
	mgr := loginAs(t, ts, "mgr-exp")

	status, _, body := getExport(t, ts, "/reports/export.csv?from=2026-12-01&to=2026-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("export = %d; body: %s", status, body)
	}
	_, _, records := parseExportCSV(t, body)
	seen := map[string]bool{}
	for _, rec := range records[1:] {
		for _, cell := range rec {
			if cell == "" {
				continue
			}
			if strings.ContainsRune("=+-@\t\r", rune(cell[0])) {
				// The only cells allowed to start with '-' are
				// negative numbers (amount / change columns).
				if _, err := strconv.ParseFloat(cell, 64); err != nil {
					t.Fatalf("dangerous cell not neutralised: %q in record %q", cell, rec)
				}
			}
			seen[cell] = true
		}
	}
	for _, want := range []string{"'=2+5+cmd", "'+خدمة", "'-خدمة", "'@خدمة", "'\tخدمة", "'\rخدمة"} {
		if !seen[want] {
			t.Fatalf("neutralised cell %q missing; body:\n%s", want, body)
		}
	}
	// Unknown-cost lines (pricing_json '{}') are excluded from profit
	// and counted, exactly like the page.
	_, rows, _ := parseExportCSV(t, body)
	rec := rows["ملاحظات|بنود تكلفتها مش معروفة (مستبعدة من الربح)"]
	if rec[2] != "5" || rec[3] != "150.00" {
		t.Fatalf("cost-unknown row = %q, want count 5 amount 150.00", rec)
	}
	if got := rows["الملخص|مجمل الربح (بنود معروفة التكلفة)"][3]; got != "0.00" {
		t.Fatalf("gross profit = %q, want 0.00 (all costs unknown)", got)
	}
}

// Strict period validation: malformed, reversed and oversize (>366
// days) ranges are 422 Arabic, never a silent default or a huge file.
func TestExportCSVInvalidRanges(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "mgr-exp", "management")
	ts := newExportServer(t, sqldb)
	mgr := loginAs(t, ts, "mgr-exp")

	for _, path := range []string{
		"/reports/export.csv?from=banana&to=2026-12-31",
		"/reports/export.csv?from=2026-12-31&to=2026-12-01",
		"/reports/export.csv?from=2026-02-30&to=2026-03-01",
		"/reports/export.csv?from=2026-2-3&to=2026-03-01",
		"/reports/export.csv?from=2025-01-01&to=2026-01-02", // 367 days
		"/reports/export.csv?from=2020-01-01&to=2026-12-31",
	} {
		status, _, body := getExport(t, ts, path, mgr)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("%s = %d, want 422; body: %s", path, status, body)
		}
		if !strings.Contains(string(body), "تاريخ") && !strings.Contains(string(body), "الفترة") {
			t.Fatalf("%s 422 body not Arabic date message: %s", path, body)
		}
	}
	// Exactly 366 days (leap year) is allowed.
	status, _, body := getExport(t, ts, "/reports/export.csv?from=2024-01-01&to=2024-12-31", mgr)
	if status != http.StatusOK {
		t.Fatalf("366-day export = %d; body: %s", status, body)
	}
}

// Print view regression: GET /invoices/{publicID}/print is the
// customer copy — RTL, real qty, recomputed totals, no
// nav/form, no cost or profit anywhere. Polish D adds exactly
// one screen-only toolbar (back anchor + print button, hidden
// by the print CSS) wired by the one same-origin live.js script;
// the only <link>s are the stylesheet + primary colour.
func TestInvoicePrintView(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234511", "owner-p", "employee")
	ts := newExportServer(t, sqldb)
	inv := seedInvoiceDraft(t, sqldb, userIDByLogin(t, sqldb, "owner-p"), 1)
	cookie := loginAs(t, ts, "owner-p")

	status, _, _ := getExport(t, ts, "/invoices/"+inv.PublicID+"/print", nil)
	if status != http.StatusFound {
		t.Fatalf("anon print = %d, want 302", status)
	}

	status, _, raw := getExport(t, ts, "/invoices/"+inv.PublicID+"/print", cookie)
	body := string(raw)
	if status != http.StatusOK {
		t.Fatalf("print = %d; body: %s", status, body)
	}
	for _, want := range []string{
		`dir="rtl"`, ">1000<", "فلايرز A4", "120.00", "16.80", "136.80",
		`<link rel="stylesheet" href="/static/style.css">`,
		`<body class="invoice-print-page">`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("print view missing %q; body: %s", want, body)
		}
	}
	for _, want := range []string{
		`class="print-toolbar"`, `data-print-button`,
		`href="/invoices/` + inv.PublicID + `"`,
		`<script src="/static/live.js" defer></script>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("print view missing toolbar %q; body: %s", want, body)
		}
	}
	if n := strings.Count(body, "<script"); n != 1 {
		t.Fatalf("print view has %d <script> tags, want exactly 1 (live.js print wiring)", n)
	}
	if n := strings.Count(body, "<a "); n != 1 {
		t.Fatalf("print view has %d anchors, want exactly 1 (toolbar back link)", n)
	}
	for _, banned := range []string{
		"<nav", "<form", "<style", "style=",
		"التكلفة", "بعد الربح", "100.00", "csrf",
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("print view contains banned %q; body: %s", banned, body)
		}
	}
	// Exactly two <link>s: the stylesheet + the tenant primary
	// colour overrides (2026-12-15), nothing else.
	if !strings.Contains(body, `<link rel="stylesheet" href="/theme/primary.css">`) {
		t.Fatalf("print view missing primary colour stylesheet; body: %s", body)
	}
	if n := strings.Count(body, "<link"); n != 2 {
		t.Fatalf("print view has %d <link> tags, want 2 (stylesheet + primary colour)", n)
	}

	// The invoice page links to the print copy.
	status, pageBody, _ := getCustomers(t, ts, "/invoices/"+inv.PublicID, cookie)
	if status != http.StatusOK || !strings.Contains(pageBody, "/invoices/"+inv.PublicID+"/print") {
		t.Fatalf("invoice page = %d missing print link; body: %s", status, pageBody)
	}
}
