// Catalog product tabs + production kanban (EgyPrint gap audit
// 2026-12-14): tabbed product page over pos_products, ready sizes,
// availability toggle enforced in POS + shop, and the tracking
// board view with drag-and-drop stage moves over the existing
// POST /work-orders/{id}/stage endpoint.
package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
	"printflow-go/static"
)

func newCatalogKanbanServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	srv.UploadsDir = t.TempDir()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /catalog/products", srv.CatalogProductsPage)
	mux.HandleFunc("POST /catalog/products", srv.CatalogProductCreate)
	mux.HandleFunc("GET /catalog/products/{publicID}", srv.CatalogProductPage)
	mux.HandleFunc("POST /catalog/products/{publicID}/edit", srv.CatalogProductUpdate)
	mux.HandleFunc("POST /catalog/products/{publicID}/availability", srv.CatalogProductAvailability)
	mux.HandleFunc("POST /catalog/products/{publicID}/sizes", srv.CatalogReadySizeCreate)
	mux.HandleFunc("POST /catalog/products/{publicID}/sizes/{sizeID}/delete", srv.CatalogReadySizeDelete)
	mux.HandleFunc("POST /catalog/products/{publicID}/bom", srv.CatalogBOMCreate)
	mux.HandleFunc("POST /catalog/products/{publicID}/bom/{bomID}/delete", srv.CatalogBOMDelete)
	mux.HandleFunc("POST /catalog/products/{publicID}/bom/{bomID}/toggle", srv.CatalogBOMToggle)
	mux.HandleFunc("GET /pos", srv.POSPage)
	mux.HandleFunc("GET /shop/{slug}", srv.ShopPage)
	mux.HandleFunc("GET /work-orders", srv.TrackingList)
	mux.HandleFunc("POST /work-orders/{publicID}/stage", srv.WorkOrderStageTransition)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func TestCatalogProductTabsSizesAvailability(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234561", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234562", "workshop", "workshop")
	ts := newCatalogKanbanServer(t, sqldb)

	// Workshop holds no pos.* switch: catalog products are closed.
	ws := loginAs(t, ts, "workshop")
	if status, _ := getPage(t, ts, "/catalog/products", ws); status != http.StatusForbidden {
		t.Fatalf("workshop GET /catalog/products = %d, want 403", status)
	}

	mgmt := loginAs(t, ts, "management")
	status, body := getPage(t, ts, "/catalog/products", mgmt)
	if status != http.StatusOK || !strings.Contains(body, "منتجات الكتالوج") {
		t.Fatalf("GET /catalog/products = %d; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)

	// Create an area product from the catalog; PRG lands on its page.
	resp := postForm(t, ts.URL+"/catalog/products", url.Values{
		"csrf_token": {csrf}, "name": {"بانر كتالوج"}, "kind": {"area"}, "price": {"50"},
	}, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create product = %d, want 303", resp.StatusCode)
	}
	var prodID string
	if err := sqldb.QueryRow(`SELECT public_id FROM pos_products WHERE name = 'بانر كتالوج'`).Scan(&prodID); err != nil {
		t.Fatal(err)
	}
	detail := "/catalog/products/" + prodID

	// Every tab renders its section.
	for tab, want := range map[string]string{
		"details":      "بيانات المنتج",
		"prices":       "أسعار المنتج",
		"sizes":        "المقاسات الجاهزة",
		"bom":          "خامات المنتج",
		"availability": "توفر المنتج",
	} {
		status, body = getPage(t, ts, detail+"?tab="+tab, mgmt)
		if status != http.StatusOK || !strings.Contains(body, want) || !strings.Contains(body, "بانر كتالوج") {
			t.Fatalf("tab %s = %d, want %q; body: %s", tab, status, want, body)
		}
	}
	// Unknown tab falls back to details, unknown product is 404.
	if status, body = getPage(t, ts, detail+"?tab=nope", mgmt); status != http.StatusOK || !strings.Contains(body, "بيانات المنتج") {
		t.Fatalf("unknown tab = %d; body: %s", status, body)
	}
	if status, _ = getPage(t, ts, "/catalog/products/000000000000000000000000", mgmt); status != http.StatusNotFound {
		t.Fatalf("unknown product = %d, want 404", status)
	}

	// Add a ready size 200x100cm: computed price 100.00 on the tab
	// and on the public shop.
	_, body = getPage(t, ts, detail+"?tab=sizes", mgmt)
	csrf = extractCSRFToken(t, body)
	resp = postForm(t, ts.URL+detail+"/sizes", url.Values{
		"csrf_token": {csrf}, "label": {"كبير"}, "width_cm": {"200"}, "height_cm": {"100"},
	}, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add ready size = %d, want 303", resp.StatusCode)
	}
	_, body = getPage(t, ts, detail+"?tab=sizes", mgmt)
	if !strings.Contains(body, "كبير") || !strings.Contains(body, "100.00") {
		t.Fatalf("sizes tab missing size/computed price; body: %s", body)
	}
	if status, body = getPage(t, ts, "/shop/legacy", nil); status != http.StatusOK ||
		!strings.Contains(body, "بانر كتالوج") || !strings.Contains(body, "كبير") {
		t.Fatalf("shop = %d, want available product + ready size; body: %s", status, body)
	}
	// The product renders in ONE shop section, not duplicated
	// across the legacy list and the orderable grid.
	if n := strings.Count(body, "بانر كتالوج"); n != 1 {
		t.Fatalf("shop renders product %d times, want exactly 1; body: %s", n, body)
	}

	// Availability off: product leaves the shop and the POS grid,
	// but stays in the catalog list marked unavailable.
	_, body = getPage(t, ts, detail+"?tab=availability", mgmt)
	csrf = extractCSRFToken(t, body)
	resp = postForm(t, ts.URL+detail+"/availability", url.Values{
		"csrf_token": {csrf}, "active": {"0"},
	}, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("availability off = %d, want 303", resp.StatusCode)
	}
	if _, body = getPage(t, ts, "/shop/legacy", nil); strings.Contains(body, "بانر كتالوج") {
		t.Fatalf("unavailable product still on shop; body: %s", body)
	}
	if _, body = getPage(t, ts, "/pos", mgmt); strings.Contains(body, "بانر كتالوج") {
		t.Fatalf("unavailable product still on POS page; body: %s", body)
	}
	if _, body = getPage(t, ts, "/catalog/products", mgmt); !strings.Contains(body, "بانر كتالوج") ||
		!strings.Contains(body, "غير متاح") {
		t.Fatalf("catalog list must keep unavailable product marked; body: %s", body)
	}

	// Prices tab edit does not wipe details (partial overlay).
	_, body = getPage(t, ts, detail+"?tab=prices", mgmt)
	csrf = extractCSRFToken(t, body)
	resp = postForm(t, ts.URL+detail+"/edit", url.Values{
		"csrf_token": {csrf}, "price": {"60"}, "price_trade": {"55"}, "price_wholesale": {""},
	}, []*http.Cookie{mgmt})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("prices edit = %d, want 303", resp.StatusCode)
	}
	var name string
	var price int64
	if err := sqldb.QueryRow(`SELECT name, price FROM pos_products WHERE public_id = ?`, prodID).Scan(&name, &price); err != nil {
		t.Fatal(err)
	}
	if name != "بانر كتالوج" || price != 6000 {
		t.Fatalf("after prices edit name=%q price=%d, want kept name + 6000", name, price)
	}
}

func TestProductionKanbanBoard(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	ts := newCatalogKanbanServer(t, sqldb)

	mgmt := loginAs(t, ts, "management")
	status, body := getPage(t, ts, "/work-orders?view=board", mgmt)
	if status != http.StatusOK {
		t.Fatalf("board = %d; body: %s", status, body)
	}
	for _, want := range []string{
		"لوحة الإنتاج",
		`data-kanban-board`,
		`data-kanban-column="جديد"`,
		`data-kanban-column="تصميم"`,
		`data-kanban-column="تم التسليم"`,
		`draggable="true"`,
		`data-order-id="` + trackingOrderLate + `"`,
		`<script src="/static/kanban.js" defer></script>`,
		`<script src="/static/live.js" defer></script>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("board missing %q; body: %s", want, body)
		}
	}
	// The late order sits in the تصميم column (seeded stage), the
	// branch-2 order is not on a branch-1 board.
	designCol := strings.Index(body, `data-kanban-column="تصميم"`)
	lateCard := strings.Index(body, `data-order-id="`+trackingOrderLate+`"`)
	printCol := strings.Index(body, `data-kanban-column="طباعة"`)
	if !(designCol < lateCard && lateCard < printCol) {
		t.Fatalf("late card not inside تصميم column (col %d card %d next %d)", designCol, lateCard, printCol)
	}
	if strings.Contains(body, trackingOrderBranch) {
		t.Fatalf("branch-2 order leaked onto branch-1 board; body: %s", body)
	}
	// Workshop board carries no prices (same rule as the list).
	ws := loginAs(t, ts, "workshop")
	if status, body = getPage(t, ts, "/work-orders?view=board", ws); status != http.StatusOK ||
		strings.Contains(body, "1140") {
		t.Fatalf("workshop board = %d, must hide totals; body: %s", status, body)
	}
	// List view stays the default and does not load kanban.js.
	if _, body = getPage(t, ts, "/work-orders", mgmt); strings.Contains(body, "kanban.js") {
		t.Fatalf("list view loads kanban.js; body: %s", body)
	}

	// The drag client posts to the existing stage endpoint with the
	// page CSRF token, same-origin only.
	js := static.KanbanJS
	for _, want := range []string{"dragstart", "dragover", "drop", "/stage", "csrf_token", "data-kanban-column"} {
		if !strings.Contains(js, want) {
			t.Fatalf("kanban.js missing %q", want)
		}
	}
	if strings.Contains(js, "http://") || strings.Contains(js, "https://") {
		t.Fatalf("kanban.js must stay same-origin")
	}
	// live.js moves a board card to its new column on a stage event
	// (SSE + polling fallback reuse), not just the badge.
	if !strings.Contains(static.LiveJS, "data-kanban-column") {
		t.Fatalf("live.js does not move kanban cards on stage events")
	}
}
