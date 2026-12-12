// Tests for the Task F9 scan surface: POST /scan is workshop-only
// (workshop.scan + CSRF + branch scope, foreign = generic 404),
// garbage and PAY codes record nothing, measured labour minutes are
// shown after a scan, and a finalised invoice carries its PAY code
// on the view and the print copy (drafts do not).
package handler_test

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

const (
	scanHandlerOrderID   = "0123456789abcdef01234567"
	scanHandlerForeignID = "0123456789abcdef01234568"
	scanHandlerInvoiceID = "0123456789abcdef01234570"
	scanHandlerDraftID   = "0123456789abcdef01234571"
)

func newScanServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders", srv.TrackingList)
	mux.HandleFunc("GET /scan", srv.ScanPage)
	mux.HandleFunc("POST /scan", srv.ScanCreate)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("GET /invoices/{publicID}/print", srv.InvoicePrintView)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func scanCount(t *testing.T, sqldb *sql.DB) int {
	t.Helper()
	var n int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM floor_scans`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestScanWorkshopFlow(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234541", "workshop", "workshop")
	seedRoleUser(t, sqldb, "0123456789abcdef01234542", "employee", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "management", "management")
	for _, stmt := range []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, 'branchscanhandler0000002', 'فرع تاني')`,
		`INSERT INTO orders (public_id, branch_id, stage_id) VALUES ('` + scanHandlerOrderID + `', 1, 3)`,
		`INSERT INTO orders (public_id, branch_id, stage_id) VALUES ('` + scanHandlerForeignID + `', 2, 3)`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	// An opening scan 45 minutes ago: the live scan below closes the
	// pair and the page must show the measured 45 minutes.
	var orderID int64
	if err := sqldb.QueryRow(`SELECT id FROM orders WHERE public_id = ?`, scanHandlerOrderID).Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		`INSERT INTO floor_scans (public_id, order_id, branch_id, scanned_by, scanned_at)
		 VALUES ('0123456789abcdef01234569', ?, 1, 1, strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-45 minutes'))`,
		orderID); err != nil {
		t.Fatal(err)
	}

	ts := newScanServer(t, sqldb)
	workshop := loginAs(t, ts, "workshop")
	status, body := getPage(t, ts, "/scan", workshop)
	if status != http.StatusOK {
		t.Fatalf("workshop scan page = %d; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)

	// Employee and management hold no workshop.scan by default.
	for _, login := range []string{"employee", "management"} {
		cookie := loginAs(t, ts, login)
		if status, _ := getPage(t, ts, "/scan", cookie); status != http.StatusForbidden {
			t.Fatalf("%s scan page = %d, want 403", login, status)
		}
		// Their own CSRF token (from the tracking page) still gets
		// 403 on POST: the permission, not CSRF, refuses them.
		_, tracking := getPage(t, ts, "/work-orders", cookie)
		resp := postForm(t, ts.URL+"/scan", url.Values{
			"csrf_token": {extractCSRFToken(t, tracking)},
			"code":       {"JOB-" + scanHandlerOrderID},
		}, []*http.Cookie{cookie})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s POST /scan = %d, want 403", login, resp.StatusCode)
		}
	}

	// No CSRF: refused, nothing stored.
	resp := postForm(t, ts.URL+"/scan", url.Values{"code": {"JOB-" + scanHandlerOrderID}}, []*http.Cookie{workshop})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("scan without CSRF = %d, want 403", resp.StatusCode)
	}
	if got := scanCount(t, sqldb); got != 1 {
		t.Fatalf("floor_scans = %d, want only the seeded opening scan", got)
	}

	post := func(code string) (int, string) {
		t.Helper()
		resp := postForm(t, ts.URL+"/scan", url.Values{
			"csrf_token": {csrf}, "code": {code},
		}, []*http.Cookie{workshop})
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}

	// Garbage and invoice PAY codes are refused and record nothing.
	for _, code := range []string{"garbage", "PAY-" + scanHandlerOrderID, ""} {
		if status, _ := post(code); status != http.StatusUnprocessableEntity {
			t.Fatalf("POST /scan %q = %d, want 422", code, status)
		}
	}
	if got := scanCount(t, sqldb); got != 1 {
		t.Fatalf("floor_scans after refusals = %d, want 1", got)
	}

	// Unknown and foreign-branch job codes: the same generic 404.
	unknownStatus, unknownBody := post("JOB-ffffffffffffffffffffffff")
	foreignStatus, foreignBody := post("JOB-" + scanHandlerForeignID)
	if unknownStatus != http.StatusNotFound || foreignStatus != http.StatusNotFound {
		t.Fatalf("unknown/foreign scan = %d/%d, want 404/404", unknownStatus, foreignStatus)
	}
	if unknownBody != foreignBody {
		t.Fatalf("unknown vs foreign 404 bodies differ:\n%q\n%q", unknownBody, foreignBody)
	}
	if got := scanCount(t, sqldb); got != 1 {
		t.Fatalf("floor_scans after 404s = %d, want 1", got)
	}

	// The real scan closes the pair: 200, measured minutes shown,
	// stage untouched.
	status, body = post("JOB-" + scanHandlerOrderID)
	if status != http.StatusOK {
		t.Fatalf("workshop scan = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "45") || !strings.Contains(body, "دقيقة") {
		t.Fatalf("scan result missing measured labour minutes; body: %s", body)
	}
	if got := scanCount(t, sqldb); got != 2 {
		t.Fatalf("floor_scans = %d, want 2", got)
	}
	var stageID int
	if err := sqldb.QueryRow(`SELECT stage_id FROM orders WHERE public_id = ?`, scanHandlerOrderID).Scan(&stageID); err != nil {
		t.Fatal(err)
	}
	if stageID != 3 {
		t.Fatalf("stage = %d, want 3 unchanged by scanning", stageID)
	}
}

func TestInvoiceCarriesPayCode(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234543", "management", "management")
	var mgmtID int64
	if err := sqldb.QueryRow(`SELECT id FROM users WHERE login = 'management'`).Scan(&mgmtID); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO invoices (id, public_id, number, status, created_by, branch_id)
		 VALUES (101, '` + scanHandlerInvoiceID + `', 'INV-101', 'finalised', ` + strconv.FormatInt(mgmtID, 10) + `, 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (101, 'بند', 1, 10000, 10000, 1)`,
		`INSERT INTO invoices (id, public_id, status, created_by, branch_id)
		 VALUES (102, '` + scanHandlerDraftID + `', 'draft', ` + strconv.FormatInt(mgmtID, 10) + `, 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (102, 'بند', 1, 10000, 10000, 1)`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	ts := newScanServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")

	for _, path := range []string{
		"/invoices/" + scanHandlerInvoiceID,
		"/invoices/" + scanHandlerInvoiceID + "/print",
	} {
		status, body := getPage(t, ts, path, mgmt)
		if status != http.StatusOK || !strings.Contains(body, "PAY-"+scanHandlerInvoiceID) {
			t.Fatalf("GET %s = %d, want 200 with PAY code; body: %s", path, status, body)
		}
	}
	// A draft is not payable yet: no PAY code on view or print.
	for _, path := range []string{
		"/invoices/" + scanHandlerDraftID,
		"/invoices/" + scanHandlerDraftID + "/print",
	} {
		status, body := getPage(t, ts, path, mgmt)
		if status != http.StatusOK || strings.Contains(body, "PAY-") {
			t.Fatalf("GET %s = %d, want 200 without PAY code; body: %s", path, status, body)
		}
	}
}

// TestScanDuplicateWithinWindow (Instinct #91): a second scan of the
// same job seconds later records nothing and tells the user in
// Arabic it was already recorded moments ago, showing the current
// labour minutes; once the last scan is older than the window, a
// scan records normally again.
func TestScanDuplicateWithinWindow(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234541", "workshop", "workshop")
	if _, err := sqldb.Exec(
		`INSERT INTO orders (public_id, branch_id, stage_id) VALUES ('` + scanHandlerOrderID + `', 1, 3)`); err != nil {
		t.Fatal(err)
	}
	var orderID int64
	if err := sqldb.QueryRow(`SELECT id FROM orders WHERE public_id = ?`, scanHandlerOrderID).Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		`INSERT INTO floor_scans (public_id, order_id, branch_id, scanned_by, scanned_at)
		 VALUES ('0123456789abcdef01234569', ?, 1, 1, strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-45 minutes'))`,
		orderID); err != nil {
		t.Fatal(err)
	}
	ts := newScanServer(t, sqldb)
	workshop := loginAs(t, ts, "workshop")
	_, page := getPage(t, ts, "/scan", workshop)
	csrf := extractCSRFToken(t, page)
	post := func() (int, string) {
		t.Helper()
		resp := postForm(t, ts.URL+"/scan", url.Values{
			"csrf_token": {csrf}, "code": {"JOB-" + scanHandlerOrderID},
		}, []*http.Cookie{workshop})
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}

	status, body := post()
	if status != http.StatusOK || strings.Contains(body, "اتسجل من لحظات") {
		t.Fatalf("first scan = %d; body: %s", status, body)
	}
	if got := scanCount(t, sqldb); got != 2 {
		t.Fatalf("floor_scans after first scan = %d, want 2", got)
	}

	// Immediate re-scan: duplicate note + current minutes, no row,
	// no extra activity row.
	status, body = post()
	if status != http.StatusOK {
		t.Fatalf("duplicate scan = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "اتسجل من لحظات") {
		t.Fatalf("duplicate scan missing Arabic duplicate note; body: %s", body)
	}
	if !strings.Contains(body, "45") || !strings.Contains(body, "دقيقة") {
		t.Fatalf("duplicate scan missing current labour minutes; body: %s", body)
	}
	if got := scanCount(t, sqldb); got != 2 {
		t.Fatalf("floor_scans after duplicate = %d, want 2", got)
	}
	var logged int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM activity_log WHERE action = 'workshop.scan'`).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	if logged != 1 {
		t.Fatalf("workshop.scan activity rows = %d, want 1", logged)
	}

	// Age the last scan past the window: scanning records again.
	if _, err := sqldb.Exec(
		`UPDATE floor_scans SET scanned_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-61 seconds')
		 WHERE id = (SELECT MAX(id) FROM floor_scans WHERE order_id = ?)`, orderID); err != nil {
		t.Fatal(err)
	}
	status, body = post()
	if status != http.StatusOK || strings.Contains(body, "اتسجل من لحظات") {
		t.Fatalf("scan after window = %d; body: %s", status, body)
	}
	if got := scanCount(t, sqldb); got != 3 {
		t.Fatalf("floor_scans after window scan = %d, want 3", got)
	}
}
