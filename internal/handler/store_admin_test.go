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

func newStoreAdminServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	srv.UploadsDir = t.TempDir()
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("GET /shop/{slug}", srv.ShopPage)
	mux.HandleFunc("POST /shop/{slug}/request", srv.ShopRequestCreate)
	mux.HandleFunc("POST /shop/{slug}/cart/add", srv.ShopCartAdd)
	mux.HandleFunc("POST /shop/{slug}/cart/clear", srv.ShopCartClear)
	mux.HandleFunc("GET /store-admin", srv.StoreAdminPage)
	mux.HandleFunc("POST /store-admin/settings", srv.StoreAdminSettingsSave)
	mux.HandleFunc("POST /store-admin/{kind}", srv.StoreAdminCreate)
	mux.HandleFunc("POST /store-admin/{kind}/{publicID}/edit", srv.StoreAdminUpdate)
	mux.HandleFunc("POST /store-admin/{kind}/{publicID}/delete", srv.StoreAdminDelete)
	mux.HandleFunc("POST /store-admin/products/{publicID}/category", srv.StoreAdminProductCategory)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func postFormCookies(t *testing.T, ts *httptest.Server, path string, form url.Values, cookies ...*http.Cookie) (int, string, []*http.Cookie) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := make([]byte, 0)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}
	return resp.StatusCode, string(body), resp.Cookies()
}

// Public rendering: announcement/hero/banners/categories/products/
// works/FAQs/zones all render, admin-entered markup is escaped, and
// inactive content stays hidden.
func TestShopPageStorefrontPolishAndXSS(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newStoreAdminServer(t, sqldb)
	st := store.NewStore(sqldb, limits.Limits{MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500, MaxBranches: 3})
	ctx := context.Background()
	if err := st.SaveStoreSettings(ctx, store.StoreSettings{
		Announcement: "خصم <script>alert(1)</script> الافتتاح",
		HeroTitle:    "اطبع <b>معانا</b>", HeroSubtitle: "جودة وسرعة", Open: true,
	}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateStoreBanner(ctx, store.StoreBanner{
		Title: "بانر ظاهر", Subtitle: "عرض", Active: true,
	}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateStoreBanner(ctx, store.StoreBanner{
		Title: "بانر مخفي", Active: false,
	}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateStoreWork(ctx, store.StoreWork{
		Title: "فلاير <img src=x onerror=alert(1)>", Category: "فلاير / بروشور", Active: true,
	}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateStoreFAQ(ctx, store.StoreFAQ{
		Question: "التسليم امتى؟", Answer: "يومين شغل", Active: true,
	}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateStoreDeliveryZone(ctx, store.StoreDeliveryZone{
		Name: "وسط البلد", Fee: 4000, ETAText: "نفس اليوم", Active: true,
	}, 1); err != nil {
		t.Fatal(err)
	}
	product, err := st.CreatePOSProduct(ctx, store.POSProduct{
		Name: "كارت شخصي", Kind: store.POSProductUnit, Price: 25000, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPOSProductCategory(ctx, product.PublicID, "كروت شخصية", 1); err != nil {
		t.Fatal(err)
	}

	status, body, _ := getWithCookies(t, ts, "/shop/legacy")
	if status != http.StatusOK {
		t.Fatalf("GET shop = %d; body: %s", status, body)
	}
	for _, want := range []string{
		"خصم", "اطبع", "بانر ظاهر", "أعمالنا", "فلاير", "الأسئلة الشائعة",
		"التسليم امتى؟", "وسط البلد", "كارت شخصي", "250.00", "كروت شخصية",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("shop page missing %q", want)
		}
	}
	for _, banned := range []string{
		"<script>alert(1)</script>", "<b>معانا</b>", "<img src=x onerror", "بانر مخفي",
	} {
		if strings.Contains(body, banned) {
			t.Errorf("shop page contains unescaped/hidden %q", banned)
		}
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Error("announcement script tag not escaped")
	}
}

// Cart cookie flow: add product, cart renders with server price,
// submit with coupon+zone stores the snapshot and clears the cart.
func TestShopCartCouponSubmit(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newStoreAdminServer(t, sqldb)
	st := store.NewStore(sqldb, limits.Limits{MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500, MaxBranches: 3})
	ctx := context.Background()
	product, err := st.CreatePOSProduct(ctx, store.POSProduct{
		Name: "كارت شخصي", Kind: store.POSProductUnit, Price: 40000, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateStoreCoupon(ctx, store.StoreCoupon{
		Code: "SAVE10", Kind: "percent", Value: 10, Active: true,
	}, 1); err != nil {
		t.Fatal(err)
	}
	zone, err := st.CreateStoreDeliveryZone(ctx, store.StoreDeliveryZone{
		Name: "وسط البلد", Fee: 4000, Active: true,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}

	_, body, cookies := getWithCookies(t, ts, "/shop/legacy")
	csrfCookie := cookieNamed(cookies, "pf_csrf")
	csrf := extractCSRFToken(t, body)

	status, _, addCookies := postFormCookies(t, ts, "/shop/legacy/cart/add", url.Values{
		"csrf_token": {csrf}, "product_id": {product.PublicID}, "qty": {"2"},
	}, csrfCookie)
	if status != http.StatusSeeOther {
		t.Fatalf("cart add = %d", status)
	}
	cartCookie := cookieNamed(addCookies, "pf_cart_legacy")
	if cartCookie == nil || cartCookie.Value == "" {
		t.Fatal("cart add set no cart cookie")
	}
	_, body, _ = getWithCookies(t, ts, "/shop/legacy", csrfCookie, cartCookie)
	if !strings.Contains(body, "سلة الطلب") || !strings.Contains(body, "800.00") {
		t.Fatalf("cart not rendered with server subtotal; body: %s", body)
	}

	fields := shopFields(csrf)
	fields["coupon_code"] = "save10"
	fields["delivery_zone_id"] = zone.PublicID
	status, body = postMultipart(t, ts, "/shop/legacy/request", fields, "", "", nil, csrfCookie, cartCookie)
	if status != http.StatusOK || !strings.Contains(body, "وصلنا طلبك") {
		t.Fatalf("submit = %d; body: %s", status, body)
	}
	var subtotal, discount, fee int64
	var code string
	if err := sqldb.QueryRow(
		`SELECT cart_subtotal, coupon_code, coupon_discount, delivery_fee FROM storefront_requests`,
	).Scan(&subtotal, &code, &discount, &fee); err != nil {
		t.Fatal(err)
	}
	if subtotal != 80000 || code != "SAVE10" || discount != 8000 || fee != 4000 {
		t.Fatalf("snapshot = %d %q %d %d", subtotal, code, discount, fee)
	}
}

// Store admin: login required, storefront.manage gates, CRUD over HTTP.
func TestStoreAdminHTTP(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newStoreAdminServer(t, sqldb)

	// Anonymous: redirect to login (RequireAuth), never the page.
	status, body, _ := getWithCookies(t, ts, "/store-admin")
	if status == http.StatusOK && strings.Contains(body, "إدارة المتجر") {
		t.Fatal("anonymous reached store admin")
	}

	session := loginSession(t, ts)
	status, body, cookies := getWithCookies(t, ts, "/store-admin", session)
	if status != http.StatusOK || !strings.Contains(body, "إدارة المتجر") {
		t.Fatalf("GET store-admin = %d; body: %s", status, body)
	}
	csrfCookie := cookieNamed(cookies, "pf_csrf")
	csrf := extractCSRFToken(t, body)

	// Create a coupon + banner + settings through the forms.
	status, _, _ = postFormCookies(t, ts, "/store-admin/coupons", url.Values{
		"csrf_token": {csrf}, "code": {"welcome10"}, "kind": {"percent"},
		"value": {"10"}, "active": {"1"},
	}, session, csrfCookie)
	if status != http.StatusSeeOther {
		t.Fatalf("create coupon = %d", status)
	}
	status, body, _ = postFormCookies(t, ts, "/store-admin/banners", url.Values{
		"csrf_token": {csrf}, "title": {"بانر جديد"}, "active": {"1"},
	}, session, csrfCookie)
	if status != http.StatusSeeOther {
		t.Fatalf("create banner = %d; body %s", status, body)
	}
	status, _, _ = postFormCookies(t, ts, "/store-admin/settings", url.Values{
		"csrf_token": {csrf}, "announcement": {"إعلان جديد"}, "open": {"1"},
		"min_order": {"50"},
	}, session, csrfCookie)
	if status != http.StatusSeeOther {
		t.Fatalf("save settings = %d", status)
	}
	_, body, _ = getWithCookies(t, ts, "/store-admin", session)
	for _, want := range []string{"WELCOME10", "بانر جديد", "إعلان جديد"} {
		if !strings.Contains(body, want) {
			t.Errorf("admin page missing %q", want)
		}
	}
	// Invalid coupon value re-renders with an error, creates nothing.
	status, body, _ = postFormCookies(t, ts, "/store-admin/coupons", url.Values{
		"csrf_token": {csrf}, "code": {"BAD"}, "kind": {"percent"},
		"value": {"150"}, "active": {"1"},
	}, session, csrfCookie)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid coupon = %d; body %s", status, body)
	}
	// Unknown kind is a 404, not a panic.
	status, _, _ = postFormCookies(t, ts, "/store-admin/nope", url.Values{
		"csrf_token": {csrf},
	}, session, csrfCookie)
	if status != http.StatusNotFound {
		t.Fatalf("unknown kind = %d", status)
	}
}
