// Tests for the tracking list + live stage endpoint (Stage 6,
// Task 26): GET /work-orders role views (workshop/designer see NO
// prices in the HTML, management sees the total), ?late=1, branch
// scoping, POST /work-orders/{publicID}/stage on real orders (MT8
// check order), and the stage-settings POST.
//
// TDD: written before the implementation (RED first).
package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

const (
	trackingOrderLate   = "aaaaaaaaaaaaaaaaaaaaaaaa"
	trackingOrderFuture = "bbbbbbbbbbbbbbbbbbbbbbbb"
	trackingOrderBranch = "cccccccccccccccccccccccc"
)

// newTrackingServer wires the Task 26 routes the way cmd/server/main.go
// does, router CSRF included.
func newTrackingServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	srv.UploadsDir = t.TempDir() // legacy-mode work ticket resolves the uploads dir
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders", srv.TrackingList)
	mux.HandleFunc("POST /work-orders/{publicID}/stage", srv.WorkOrderStageTransition)
	mux.HandleFunc("POST /stages/{stageID}", srv.StageSettingsUpdate)
	mux.HandleFunc("GET /work-orders/{publicID}/ticket", srv.WorkTicketPage)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// seedTrackingData seeds role users, branch 2, and three orders:
// a late branch-1 order linked to an invoice totalling 1140.00 EGP
// (customer عميل التتبع), a future branch-1 order, and a branch-2 order
// that branch-1 sessions must never see.
func seedTrackingData(t *testing.T, sqldb *sql.DB) {
	t.Helper()
	seedRoleUser(t, sqldb, "0123456789abcdef01234501", "workshop", "workshop")
	seedRoleUser(t, sqldb, "0123456789abcdef01234502", "designer", "designer")
	seedRoleUser(t, sqldb, "0123456789abcdef01234503", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234504", "staff", "staff")
	for _, stmt := range []string{
		`INSERT INTO branches (public_id, name) VALUES ('000000000000000000000002', 'الفرع الثاني')`,
		`INSERT INTO customers (public_id, name) VALUES ('cust00000000000000000001', 'عميل التتبع')`,
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
		 VALUES ('inv000000000000000000001', '7', 1, 'finalised', 1, 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (1, 'كروت', 2, 50000, 100000, 1)`,
		`INSERT INTO orders (public_id, invoice_id, stage_id, due_date, branch_id)
		 SELECT '` + trackingOrderLate + `', 1, id, '2020-01-01', 1 FROM stages WHERE name = 'تصميم'`,
		`INSERT INTO orders (public_id, stage_id, due_date, branch_id)
		 SELECT '` + trackingOrderFuture + `', id, '2999-01-01', 1 FROM stages WHERE name = 'جديد'`,
		`INSERT INTO orders (public_id, stage_id, due_date, branch_id)
		 SELECT '` + trackingOrderBranch + `', id, '2020-01-01', 2 FROM stages WHERE name = 'طباعة'`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

func orderStageName(t *testing.T, sqldb *sql.DB, publicID string) string {
	t.Helper()
	var name string
	if err := sqldb.QueryRow(
		`SELECT st.name FROM orders o JOIN stages st ON st.id = o.stage_id
		 WHERE o.public_id = ?`, publicID,
	).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

// TestTrackingRoleViews: workshop and designer HTML carries no price
// or total anywhere; management sees customer + 1140.00 total; the
// branch-2 order is invisible to every branch-1 session.
func TestTrackingRoleViews(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	ts := newTrackingServer(t, sqldb)

	for _, login := range []string{"workshop", "designer"} {
		session := loginAs(t, ts, login)
		status, body, _ := getCustomers(t, ts, "/work-orders", session)
		if status != http.StatusOK {
			t.Fatalf("%s GET /work-orders = %d, want 200; body: %s", login, status, body)
		}
		if !strings.Contains(body, trackingOrderLate) || !strings.Contains(body, "تصميم") {
			t.Fatalf("%s tracking page missing the late order/stage; body: %s", login, body)
		}
		if !strings.Contains(body, "متأخر") {
			t.Fatalf("%s tracking page missing the overdue flag; body: %s", login, body)
		}
		for _, leak := range []string{"1140.00", "1000.00", "الإجمالي", "جنيه"} {
			if strings.Contains(body, leak) {
				t.Fatalf("%s tracking page leaks %q — workshop/designer must see NO prices; body: %s",
					login, leak, body)
			}
		}
		if strings.Contains(body, trackingOrderBranch) {
			t.Fatalf("%s tracking page shows the branch-2 order; body: %s", login, body)
		}
	}

	session := loginAs(t, ts, "management")
	status, body, _ := getCustomers(t, ts, "/work-orders", session)
	if status != http.StatusOK {
		t.Fatalf("management GET /work-orders = %d, want 200; body: %s", status, body)
	}
	if !strings.Contains(body, "عميل التتبع") || !strings.Contains(body, "1140.00") {
		t.Fatalf("management tracking page missing customer/total 1140.00; body: %s", body)
	}
	if strings.Contains(body, trackingOrderBranch) {
		t.Fatalf("management (no branches.cross) tracking page shows the branch-2 order; body: %s", body)
	}

	// ?late=1 keeps only overdue orders.
	status, body, _ = getCustomers(t, ts, "/work-orders?late=1", session)
	if status != http.StatusOK {
		t.Fatalf("management GET /work-orders?late=1 = %d, want 200", status)
	}
	if !strings.Contains(body, trackingOrderLate) || strings.Contains(body, trackingOrderFuture) {
		t.Fatalf("late filter wrong: want late order only; body: %s", body)
	}
}

// TestTrackingStageTransitionEndpoint: the MT8 endpoint live on real
// orders — workshop forward OK (303 PRG back to tracking), workshop
// backward 403, designer تصميم→طباعة OK and anything else 403,
// management backward OK, unknown order 404, no CSRF 403, and a
// branch-2 order is 404 to a branch-1 session.
func TestTrackingStageTransitionEndpoint(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	ts := newTrackingServer(t, sqldb)

	post := func(session *http.Cookie, csrf, publicID, stage string) (int, string, string) {
		t.Helper()
		return postCustomerForm(t, ts, "/work-orders/"+publicID+"/stage",
			url.Values{"csrf_token": {csrf}, "stage": {stage}}, session)
	}

	workshop := loginAs(t, ts, "workshop")
	workshopCSRF := getLogoutCSRF(t, ts, workshop)

	// No CSRF: 403, stage untouched.
	if status, _, _ := post(workshop, "", trackingOrderLate, "طباعة"); status != http.StatusForbidden {
		t.Fatalf("no-CSRF stage POST = %d, want 403", status)
	}
	if got := orderStageName(t, sqldb, trackingOrderLate); got != "تصميم" {
		t.Fatalf("stage after no-CSRF POST = %q, want تصميم", got)
	}
	// Workshop backward: 403.
	if status, _, _ := post(workshop, workshopCSRF, trackingOrderLate, "جديد"); status != http.StatusForbidden {
		t.Fatalf("workshop backward = %d, want 403", status)
	}
	// Unknown order: 404. Branch-2 order from branch 1: also 404.
	if status, _, _ := post(workshop, workshopCSRF, "does-not-exist", "طباعة"); status != http.StatusNotFound {
		t.Fatalf("unknown order = %d, want 404", status)
	}
	if status, _, _ := post(workshop, workshopCSRF, trackingOrderBranch, "تشطيب"); status != http.StatusNotFound {
		t.Fatalf("branch-2 order from branch 1 = %d, want 404", status)
	}

	// Designer: تصميم→طباعة is their one move.
	designer := loginAs(t, ts, "designer")
	designerCSRF := getLogoutCSRF(t, ts, designer)
	status, _, location := post(designer, designerCSRF, trackingOrderLate, "طباعة")
	if status != http.StatusSeeOther || location != "/work-orders" {
		t.Fatalf("designer تصميم→طباعة = %d -> %q, want 303 /work-orders", status, location)
	}
	if got := orderStageName(t, sqldb, trackingOrderLate); got != "طباعة" {
		t.Fatalf("stage after designer move = %q, want طباعة", got)
	}
	if status, _, _ := post(designer, designerCSRF, trackingOrderLate, "تشطيب"); status != http.StatusForbidden {
		t.Fatalf("designer طباعة→تشطيب = %d, want 403", status)
	}

	// Workshop forward, then management backward.
	status, _, location = post(workshop, workshopCSRF, trackingOrderLate, "تشطيب")
	if status != http.StatusSeeOther || location != "/work-orders" {
		t.Fatalf("workshop forward = %d -> %q, want 303 /work-orders", status, location)
	}
	management := loginAs(t, ts, "management")
	managementCSRF := getLogoutCSRF(t, ts, management)
	status, _, location = post(management, managementCSRF, trackingOrderLate, "تصميم")
	if status != http.StatusSeeOther || location != "/work-orders" {
		t.Fatalf("management backward = %d -> %q, want 303 /work-orders", status, location)
	}
	if got := orderStageName(t, sqldb, trackingOrderLate); got != "تصميم" {
		t.Fatalf("stage after management backward = %q, want تصميم", got)
	}
}

// TestStageSettingsPost: rename/reorder/colour is management/admin
// only, CSRF-protected, and lands in the stages table.
func TestStageSettingsPost(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	ts := newTrackingServer(t, sqldb)

	var designID int64
	if err := sqldb.QueryRow("SELECT id FROM stages WHERE name = 'تصميم'").Scan(&designID); err != nil {
		t.Fatal(err)
	}
	path := "/stages/" + strconv.FormatInt(designID, 10)

	workshop := loginAs(t, ts, "workshop")
	workshopCSRF := getLogoutCSRF(t, ts, workshop)
	status, _, _ := postCustomerForm(t, ts, path, url.Values{
		"csrf_token": {workshopCSRF}, "name": {"تصميم جديد"}, "colour": {"#123abc"}, "position": {"2"},
	}, workshop)
	if status != http.StatusForbidden {
		t.Fatalf("workshop stage-settings POST = %d, want 403", status)
	}

	management := loginAs(t, ts, "management")
	managementCSRF := getLogoutCSRF(t, ts, management)
	status, _, _ = postCustomerForm(t, ts, path, url.Values{
		"name": {"تصميم جديد"}, "colour": {"#123abc"}, "position": {"2"},
	}, management)
	if status != http.StatusForbidden {
		t.Fatalf("no-CSRF stage-settings POST = %d, want 403", status)
	}
	status, body, location := postCustomerForm(t, ts, path, url.Values{
		"csrf_token": {managementCSRF}, "name": {"تصميم جديد"}, "colour": {"#123abc"}, "position": {"2"},
	}, management)
	if status != http.StatusSeeOther || location != "/work-orders" {
		t.Fatalf("management stage-settings POST = %d -> %q, want 303 /work-orders; body: %s",
			status, location, body)
	}
	var name, colour string
	if err := sqldb.QueryRow(
		"SELECT name, colour FROM stages WHERE id = ?", designID,
	).Scan(&name, &colour); err != nil {
		t.Fatal(err)
	}
	if name != "تصميم جديد" || colour != "#123abc" {
		t.Fatalf("stage after settings POST = %q/%q, want تصميم جديد/#123abc", name, colour)
	}
}

// TestTrackingFeeLinePricingGate (Instinct 13:03): the tracking total
// already includes the stored POS fee, so the staff pricing view must
// show the «رسوم دفع» line that explains it — management only.
// Workshop/designer tracking and their work ticket stay priceless:
// no fee, no total, no جنيه anywhere.
func TestTrackingFeeLinePricingGate(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	// Stored POS fee 28.50 EGP on the late order's invoice:
	// lines 1000.00 + VAT 140.00 + fee 28.50 = grand 1168.50.
	for _, stmt := range []string{
		`UPDATE invoices SET fee_amount = 2850 WHERE id = 1`,
		`INSERT INTO proofs (public_id, order_id, version, file_path, status, branch_id)
		 SELECT 'proof0000000000000000fee', id, 1, 'fee.svg', 'approved', 1
		 FROM orders WHERE public_id = '` + trackingOrderLate + `'`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed fee %q: %v", stmt, err)
		}
	}
	ts := newTrackingServer(t, sqldb)

	management := loginAs(t, ts, "management")
	status, body, _ := getCustomers(t, ts, "/work-orders", management)
	if status != http.StatusOK {
		t.Fatalf("management GET /work-orders = %d, want 200; body: %s", status, body)
	}
	for _, want := range []string{"1168.50", "رسوم دفع: 28.50"} {
		if !strings.Contains(body, want) {
			t.Fatalf("management tracking page missing %q — fee line must explain the total; body: %s", want, body)
		}
	}

	for _, login := range []string{"workshop", "designer"} {
		session := loginAs(t, ts, login)
		for _, path := range []string{"/work-orders", "/work-orders/" + trackingOrderLate + "/ticket"} {
			status, body, _ := getCustomers(t, ts, path, session)
			if status != http.StatusOK {
				t.Fatalf("%s GET %s = %d, want 200; body: %s", login, path, status, body)
			}
			for _, leak := range []string{"رسوم دفع", "28.50", "1168.50", "1140.00", "جنيه"} {
				if strings.Contains(body, leak) {
					t.Fatalf("%s GET %s leaks %q — workshop/designer views stay priceless; body: %s",
						login, path, leak, body)
				}
			}
		}
	}
}
