// Tests for the Task F8 shipment surface: management add/correct per
// work order (shipments.view/manage + CSRF + branch scope, foreign =
// 404), the job stage never moves and no message is sent, and the
// customer portal shows only that customer's own shipment status.
package handler_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

func newShipmentServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /work-orders/{publicID}/shipments", srv.ShipmentsPage)
	mux.HandleFunc("POST /work-orders/{publicID}/shipments", srv.ShipmentCreate)
	mux.HandleFunc("POST /work-orders/{publicID}/shipments/{shipmentPublicID}/correct", srv.ShipmentCorrect)
	mux.HandleFunc("GET /p/{token}", srv.PortalPage)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func TestShipmentManagementFlowAndPortal(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234541", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234542", "employee", "employee")
	for _, stmt := range []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, 'branchshiphandler0000002', 'فرع تاني')`,
		// Ready for delivery (stage 5): shipment work must not move it.
		`INSERT INTO orders (public_id, branch_id, stage_id, ready_for_delivery)
		 VALUES ('shiphandlerorder00000001', 1, 5, 1)`,
		`INSERT INTO orders (public_id, branch_id, stage_id)
		 VALUES ('shiphandlerorder00000002', 2, 5)`,
		`INSERT INTO orders (public_id, branch_id, stage_id)
		 VALUES ('shiphandlerorder00000003', 1, 5)`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	ts := newShipmentServer(t, sqldb)
	pageURL := "/work-orders/shiphandlerorder00000001/shipments"

	mgmt := loginAs(t, ts, "management")
	status, body := getPage(t, ts, pageURL, mgmt)
	if status != http.StatusOK {
		t.Fatalf("management shipments page = %d; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)

	// Employee holds no shipments.* switch: 403 view and create.
	emp := loginAs(t, ts, "employee")
	if status, _ := getPage(t, ts, pageURL, emp); status != http.StatusForbidden {
		t.Fatalf("employee shipments page = %d, want 403", status)
	}

	create := url.Values{
		"method": {"delivery"}, "tracking_no": {"TRK-123"}, "handed_to": {"مندوب الشحن"},
	}
	// No CSRF: refused, nothing stored.
	resp := postForm(t, ts.URL+pageURL, create, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("create without CSRF = %d, want 403", resp.StatusCode)
	}
	empCreate := url.Values{"csrf_token": {csrf}}
	for k, v := range create {
		empCreate[k] = v
	}
	resp = postForm(t, ts.URL+pageURL, empCreate, []*http.Cookie{emp})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("employee create = %d, want 403", resp.StatusCode)
	}

	// Invalid method re-renders 422 and stores nothing.
	bad := url.Values{"csrf_token": {csrf}, "method": {"drone"}, "tracking_no": {"X"}}
	resp = postForm(t, ts.URL+pageURL, bad, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("bad method create = %d, want 422", resp.StatusCode)
	}

	create.Set("csrf_token", csrf)
	resp = postForm(t, ts.URL+pageURL, create, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("management create = %d, want 303", resp.StatusCode)
	}
	status, body = getPage(t, ts, pageURL, mgmt)
	if status != http.StatusOK || !strings.Contains(body, "TRK-123") ||
		!strings.Contains(body, "قيد التجهيز") || !strings.Contains(body, "توصيل") {
		t.Fatalf("shipments page after create = %d; body: %s", status, body)
	}
	csrf = extractCSRFToken(t, body)

	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	_, listed, err := st.ShipmentsForOrder(context.Background(),
		"shiphandlerorder00000001", store.BranchScope{BranchID: 1})
	if err != nil || len(listed) != 1 {
		t.Fatalf("stored shipments = %+v err %v, want exactly 1", listed, err)
	}
	shipID := listed[0].PublicID

	// Correct to delivered with a new tracking ref.
	correctURL := pageURL + "/" + shipID + "/correct"
	resp = postForm(t, ts.URL+correctURL, url.Values{
		"csrf_token": {csrf}, "status": {"delivered"}, "tracking_no": {"TRK-999"},
	}, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("correct = %d, want 303", resp.StatusCode)
	}
	_, body = getPage(t, ts, pageURL, mgmt)
	for _, want := range []string{"TRK-999", "تم التسليم", "TRK-123", "قيد التجهيز"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page after correction missing %q (audit history); body: %s", want, body)
		}
	}
	var stageID, notifications int
	if err := sqldb.QueryRow(
		`SELECT stage_id FROM orders WHERE public_id = 'shiphandlerorder00000001'`).Scan(&stageID); err != nil {
		t.Fatal(err)
	}
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM notifications`).Scan(&notifications); err != nil {
		t.Fatal(err)
	}
	if stageID != 5 || notifications != 0 {
		t.Fatalf("stage/notifications = %d/%d, want 5/0 unchanged", stageID, notifications)
	}

	// Foreign-branch order: 404 on view, create and correct. The same
	// shipment named under a different (own-branch) order is also 404.
	foreignURL := "/work-orders/shiphandlerorder00000002/shipments"
	if status, _ := getPage(t, ts, foreignURL, mgmt); status != http.StatusNotFound {
		t.Fatalf("foreign shipments page = %d, want 404", status)
	}
	for _, target := range []string{
		foreignURL,
		foreignURL + "/" + shipID + "/correct",
		"/work-orders/shiphandlerorder00000003/shipments/" + shipID + "/correct",
	} {
		form := url.Values{
			"csrf_token": {csrf}, "method": {"pickup"},
			"status": {"delivered"}, "tracking_no": {"TRK-999"},
		}
		resp = postForm(t, ts.URL+target, form, []*http.Cookie{mgmt})
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("POST %s = %d, want 404", target, resp.StatusCode)
		}
	}
}

func TestPortalShowsOnlyOwnShipmentStatus(t *testing.T) {
	sqldb := openTestDB(t)
	a := seedPortalCustomer(t, sqldb, "عميل الشحن ألفا", "بند ألفا", 1, 111100, 50000)
	b := seedPortalCustomer(t, sqldb, "عميل الشحن بيتا", "بند بيتا", 1, 222200, 70000)
	st := portalStore(sqldb)
	ctx := context.Background()

	orderOf := func(invoiceID int64) string {
		t.Helper()
		var publicID string
		if err := sqldb.QueryRow(
			`SELECT public_id FROM orders WHERE invoice_id = ?`, invoiceID).Scan(&publicID); err != nil {
			t.Fatal(err)
		}
		return publicID
	}
	for _, tc := range []struct {
		invoiceID int64
		tracking  string
	}{
		{a.invoice.ID, "TRK-ALPHA-1"},
		{b.invoice.ID, "TRK-BETA-9"},
	} {
		if _, err := st.AddShipment(ctx, store.AddShipmentInput{
			OrderPublicID: orderOf(tc.invoiceID),
			Method:        store.ShipmentMethodDelivery,
			TrackingNo:    tc.tracking,
			Scope:         store.BranchScope{BranchID: 1},
			ActorID:       1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	raw, _, err := st.IssuePortalToken(ctx, a.customer.ID, 1, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	ts := newShipmentServer(t, sqldb)
	status, body, _ := getPortal(t, ts, "/p/"+raw)
	if status != http.StatusOK {
		t.Fatalf("portal = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "TRK-ALPHA-1") || !strings.Contains(body, "قيد التجهيز") {
		t.Fatalf("portal missing own shipment status; body: %s", body)
	}
	if strings.Contains(body, "TRK-BETA-9") {
		t.Fatalf("portal leaked another customer's shipment; body: %s", body)
	}
}
