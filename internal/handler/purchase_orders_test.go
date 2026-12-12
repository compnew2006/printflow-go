// Tests for the Task F5 management purchase-order surface: create a
// PO with lines, receive it partially then fully (permission + CSRF +
// branch scope), over-receiving refused with 422, stock incremented
// in the PO's branch only.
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

func newPOServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /purchase-orders", srv.PurchaseOrdersList)
	mux.HandleFunc("POST /purchase-orders", srv.PurchaseOrderCreate)
	mux.HandleFunc("GET /purchase-orders/{publicID}", srv.PurchaseOrderView)
	mux.HandleFunc("POST /purchase-orders/{publicID}/receive", srv.PurchaseOrderReceive)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

// seedPOHandlerData: management + employee users, one supplier, two
// papers, and a second branch holding a PO the branch-1 management
// user must not see.
func seedPOHandlerData(t *testing.T, sqldb *sql.DB) (foreignPO string) {
	t.Helper()
	seedRoleUser(t, sqldb, "0123456789abcdef01234531", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234532", "employee", "employee")
	for _, stmt := range []string{
		`INSERT INTO suppliers (public_id, name, phone) VALUES ('suppohandler000000000001', 'مورد الورق', '01000000002')`,
		`INSERT INTO papers (public_id, kind, gsm, width_mm, height_mm, price_per_sheet)
		 VALUES ('paperpohandler0000000001', 'كوشيه', 300, 700, 1000, 875)`,
		`INSERT INTO papers (public_id, kind, gsm, width_mm, height_mm, price_per_sheet)
		 VALUES ('paperpohandler0000000002', 'دوبلكس', 350, 700, 1000, 1250)`,
		`INSERT INTO branches (id, public_id, name) VALUES (2, 'branchpohandler000000002', 'فرع تاني')`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	po, err := st.CreatePurchaseOrder(context.Background(), store.CreatePurchaseOrderInput{
		SupplierID: 1, BranchID: 2, ConfirmationRef: "FOREIGN-1",
		Lines: []store.PurchaseOrderLineInput{{PaperID: 1, QtyOrdered: 10, UnitPrice: 800}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return po.PublicID
}

func TestPurchaseOrderManagementFlow(t *testing.T) {
	sqldb := openTestDB(t)
	foreignPO := seedPOHandlerData(t, sqldb)
	ts := newPOServer(t, sqldb)

	mgmt := loginAs(t, ts, "management")
	status, body := getPage(t, ts, "/purchase-orders", mgmt)
	if status != http.StatusOK {
		t.Fatalf("management PO list = %d; body: %s", status, body)
	}
	for _, want := range []string{"مورد الورق", "كوشيه", "دوبلكس"} {
		if !strings.Contains(body, want) {
			t.Fatalf("PO list missing %q; body: %s", want, body)
		}
	}
	if strings.Contains(body, "FOREIGN-1") {
		t.Fatalf("branch-2 PO leaked into branch-1 list; body: %s", body)
	}
	csrf := extractCSRFToken(t, body)

	create := url.Values{
		"supplier":         {"suppohandler000000000001"},
		"confirmation_ref": {"CONF-123"},
		"paper":            {"paperpohandler0000000001", "paperpohandler0000000002", ""},
		"qty":              {"100", "50", ""},
		"price":            {"8.00", "12.50", ""},
	}
	// No CSRF: refused, nothing stored.
	resp := postForm(t, ts.URL+"/purchase-orders", create, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("create without CSRF = %d, want 403", resp.StatusCode)
	}
	// Employee has no purchase_orders.* switch: 403 on list and create.
	emp := loginAs(t, ts, "employee")
	if status, _ := getPage(t, ts, "/purchase-orders", emp); status != http.StatusForbidden {
		t.Fatalf("employee PO list = %d, want 403", status)
	}
	_, homeBody := getPage(t, ts, "/", emp)
	empCreate := url.Values{}
	for k, v := range create {
		empCreate[k] = v
	}
	empCreate.Set("csrf_token", extractCSRFToken(t, homeBody))
	resp = postForm(t, ts.URL+"/purchase-orders", empCreate, []*http.Cookie{emp})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("employee create = %d, want 403", resp.StatusCode)
	}

	// Management create: PRG to the new PO's page.
	create.Set("csrf_token", csrf)
	resp = postForm(t, ts.URL+"/purchase-orders", create, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("management create = %d, want 303", resp.StatusCode)
	}
	poURL := resp.Header.Get("Location")
	if !strings.HasPrefix(poURL, "/purchase-orders/") {
		t.Fatalf("create redirect = %q, want PO page", poURL)
	}
	status, body = getPage(t, ts, poURL, mgmt)
	if status != http.StatusOK {
		t.Fatalf("PO page = %d; body: %s", status, body)
	}
	// Total 100*8.00 + 50*12.50 = 1425.00 EGP; status ordered.
	for _, want := range []string{"CONF-123", "1425.00", "مطلوب", "100", "50"} {
		if !strings.Contains(body, want) {
			t.Fatalf("PO page missing %q; body: %s", want, body)
		}
	}
	csrf = extractCSRFToken(t, body)

	// Line public ids come from the receive forms on the page.
	st := store.NewStore(sqldb, limits.Limits{MaxBranches: 3})
	pos, err := st.ListPurchaseOrders(context.Background(), store.BranchScope{BranchID: 1})
	if err != nil || len(pos) != 1 || len(pos[0].Lines) != 2 {
		t.Fatalf("stored POs = %+v err %v", pos, err)
	}
	lineA, lineB := pos[0].Lines[0].PublicID, pos[0].Lines[1].PublicID

	receive := func(line, qty string) (int, string) {
		resp := postForm(t, ts.URL+poURL+"/receive", url.Values{
			"csrf_token": {csrf}, "line": {line}, "qty": {qty},
		}, []*http.Cookie{mgmt})
		defer resp.Body.Close()
		buf := make([]byte, 0, 4096)
		tmp := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(tmp)
			buf = append(buf, tmp[:n]...)
			if err != nil {
				break
			}
		}
		return resp.StatusCode, string(buf)
	}

	// Partial: 30 of 100 -> partial status, branch-1 stock 30.
	if status, _ := receive(lineA, "30"); status != http.StatusSeeOther {
		t.Fatalf("partial receive = %d, want 303", status)
	}
	_, body = getPage(t, ts, poURL, mgmt)
	if !strings.Contains(body, "استلام جزئي") || !strings.Contains(body, "30") {
		t.Fatalf("PO page after partial missing partial/30; body: %s", body)
	}
	var stock int
	if err := sqldb.QueryRow(
		`SELECT qty FROM branch_stock WHERE paper_id = 1 AND branch_id = 1`).Scan(&stock); err != nil || stock != 30 {
		t.Fatalf("branch-1 stock = %d err %v, want 30", stock, err)
	}

	// Over-receive: 80 more exceeds 100 -> 422, stock unchanged.
	if status, body := receive(lineA, "80"); status != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "هيعدّي الكمية المطلوبة") {
		t.Fatalf("over-receive = %d body %s, want 422 Arabic refusal", status, body)
	}
	if err := sqldb.QueryRow(
		`SELECT qty FROM branch_stock WHERE paper_id = 1 AND branch_id = 1`).Scan(&stock); err != nil || stock != 30 {
		t.Fatalf("stock after over-receive = %d err %v, want 30", stock, err)
	}

	// Complete both lines -> received.
	if status, _ := receive(lineA, "70"); status != http.StatusSeeOther {
		t.Fatalf("complete line A = %d, want 303", status)
	}
	if status, _ := receive(lineB, "50"); status != http.StatusSeeOther {
		t.Fatalf("complete line B = %d, want 303", status)
	}
	_, body = getPage(t, ts, poURL, mgmt)
	if !strings.Contains(body, "تم الاستلام") {
		t.Fatalf("PO page after full receive missing received status; body: %s", body)
	}

	// Foreign branch PO: 404 on view, and receive is refused too.
	if status, _ := getPage(t, ts, "/purchase-orders/"+foreignPO, mgmt); status != http.StatusNotFound {
		t.Fatalf("foreign PO view = %d, want 404", status)
	}
	resp = postForm(t, ts.URL+"/purchase-orders/"+foreignPO+"/receive", url.Values{
		"csrf_token": {csrf}, "line": {lineA}, "qty": {"1"},
	}, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign PO receive = %d, want 404", resp.StatusCode)
	}
}
