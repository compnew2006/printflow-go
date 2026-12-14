// Store admin + shop cart (EgyPrint gap audit 2026-12-14;
// migration 074). Staff surface, all behind storefront.manage:
//   - GET  /store-admin                                  banners/works/FAQs/zones/coupons/settings + product categories
//   - POST /store-admin/settings
//   - POST /store-admin/{kind}                           create (banners|works|faqs|zones|coupons)
//   - POST /store-admin/{kind}/{publicID}/edit|delete
//   - POST /store-admin/products/{publicID}/category     storefront category for a pos_products row
//
// Public cart (no account, like the shop itself):
//   - POST /shop/{slug}/cart/add|clear                   cookie cart; prices always re-resolved server-side
//
// The cart cookie carries only product public ids + quantities —
// name/price/subtotal/coupon/delivery are computed by the store at
// render and again inside the submit transaction, so a tampered
// cookie can only change the tamperer's own cart contents, never a
// price. Content is tenant-wide (shop URL = tenant).
package handler

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/middleware"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var storeAdminTemplate = template.Must(template.New("store_admin").Parse(templates.StoreAdminHTML))

// --- cart cookie ---

func cartCookieName(slug string) string {
	var b strings.Builder
	b.WriteString("pf_cart_")
	for _, r := range slug {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func readCartCookie(r *http.Request, slug string) []store.CartItemInput {
	cookie, err := r.Cookie(cartCookieName(slug))
	if err != nil || cookie.Value == "" {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		return nil
	}
	var items []store.CartItemInput
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	if len(items) > store.MaxCartLines {
		items = items[:store.MaxCartLines]
	}
	return items
}

func writeCartCookie(w http.ResponseWriter, slug string, items []store.CartItemInput) {
	cookie := &http.Cookie{
		Name: cartCookieName(slug), Path: "/shop/" + slug,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	}
	if len(items) == 0 {
		cookie.Value = ""
		cookie.MaxAge = -1
		cookie.Expires = time.Unix(0, 0).UTC()
	} else {
		raw, err := json.Marshal(items)
		if err != nil {
			return
		}
		cookie.Value = base64.RawURLEncoding.EncodeToString(raw)
		cookie.MaxAge = int((7 * 24 * time.Hour).Seconds())
		cookie.Expires = time.Now().Add(7 * 24 * time.Hour)
	}
	http.SetCookie(w, cookie)
}

// shopCartAction is the shared public cart POST gate: tenant
// resolve + inline CSRF (mirrors ShopRequestCreate), then mutate
// the cookie and redirect back to the shop.
func (s *Server) shopCartAction(w http.ResponseWriter, r *http.Request,
	mutate func(items []store.CartItemInput) []store.CartItemInput) {
	_, _, _, ok := s.resolveShopTenant(w, r)
	if !ok {
		return
	}
	expected, err := s.expectedCSRFToken(r)
	if err != nil {
		log.Printf("shop cart csrf resolve: %v", err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return
	}
	if !auth.ValidateCSRF(expected, r.FormValue(auth.CSRFFormField)) {
		renderForbidden403(w)
		return
	}
	slug := r.PathValue("slug")
	writeCartCookie(w, slug, mutate(readCartCookie(r, slug)))
	http.Redirect(w, r, "/shop/"+slug+"#cart", http.StatusSeeOther)
}

// ShopCartAdd serves POST /shop/{slug}/cart/add.
func (s *Server) ShopCartAdd(w http.ResponseWriter, r *http.Request) {
	productID := strings.TrimSpace(r.FormValue("product_id"))
	qty, err := strconv.Atoi(strings.TrimSpace(r.FormValue("qty")))
	if productID == "" || err != nil || qty < 1 {
		qty = 1
	}
	if qty > store.MaxCartLineQty {
		qty = store.MaxCartLineQty
	}
	s.shopCartAction(w, r, func(items []store.CartItemInput) []store.CartItemInput {
		for i := range items {
			if items[i].ProductPublicID == productID {
				items[i].Qty += qty
				if items[i].Qty > store.MaxCartLineQty {
					items[i].Qty = store.MaxCartLineQty
				}
				return items
			}
		}
		if len(items) >= store.MaxCartLines {
			return items
		}
		return append(items, store.CartItemInput{ProductPublicID: productID, Qty: qty})
	})
}

// ShopCartClear serves POST /shop/{slug}/cart/clear.
func (s *Server) ShopCartClear(w http.ResponseWriter, r *http.Request) {
	s.shopCartAction(w, r, func([]store.CartItemInput) []store.CartItemInput { return nil })
}

// --- shop content (renderShop) ---

// loadShopContent fills the storefront-polish sections of shopPage:
// settings (announcement/hero/open/min-order), banners, categories,
// products, works, FAQs, delivery zones and the resolved cart.
// Failures degrade to the plain request form (logged), never a 500
// on the public page; the submit path re-validates everything.
func (s *Server) loadShopContent(r *http.Request, uc uploadContext, page *shopPage) {
	ctx := r.Context()
	page.StoreOpen = true
	if settings, err := uc.st.StoreSettings(ctx); err == nil {
		page.Announcement = settings.Announcement
		page.HeroTitle = settings.HeroTitle
		page.HeroSubtitle = settings.HeroSubtitle
		page.StoreOpen = settings.Open
		if settings.MinOrder > 0 {
			page.MinOrder = settings.MinOrder.String()
		}
	} else {
		log.Printf("shop settings: %v", err)
	}
	if banners, err := uc.st.ListStoreBanners(ctx, true); err == nil {
		page.Banners = banners
	} else {
		log.Printf("shop banners: %v", err)
	}
	if works, err := uc.st.ListStoreWorks(ctx, true); err == nil {
		page.Works = works
	} else {
		log.Printf("shop works: %v", err)
	}
	if faqs, err := uc.st.ListStoreFAQs(ctx, true); err == nil {
		page.FAQs = faqs
	} else {
		log.Printf("shop faqs: %v", err)
	}
	if zones, err := uc.st.ListStoreDeliveryZones(ctx, true); err == nil {
		page.DeliveryZones = zones
	} else {
		log.Printf("shop delivery zones: %v", err)
	}
	if products, err := uc.st.StorefrontProducts(ctx); err == nil {
		for _, pr := range products {
			found := false
			for _, ex := range page.Products {
				if ex.Name == pr.Name && ex.Price == pr.Price.String() {
					found = true
				}
			}
			if !found {
				page.Products = append(page.Products, shopProductRow{PublicID: pr.PublicID, Name: pr.Name, KindLabel: posKindLabel(pr.Kind), Price: pr.Price.String(), Category: pr.Category})
			}
		}
	} else {
		log.Printf("shop products: %v", err)
	}
	// Category chips: distinct product + work categories, in
	// first-seen order; ?category= filters both grids server-side.
	page.SelectedCategory = strings.TrimSpace(r.URL.Query().Get("category"))
	seen := map[string]bool{}
	for _, p := range page.Products {
		if p.Category != "" && !seen[p.Category] {
			seen[p.Category] = true
			page.Categories = append(page.Categories, p.Category)
		}
	}
	for _, wk := range page.Works {
		if wk.Category != "" && !seen[wk.Category] {
			seen[wk.Category] = true
			page.Categories = append(page.Categories, wk.Category)
		}
	}
	if page.SelectedCategory != "" {
		products := page.Products[:0]
		for _, p := range page.Products {
			if p.Category == page.SelectedCategory {
				products = append(products, p)
			}
		}
		page.Products = products
		works := page.Works[:0]
		for _, wk := range page.Works {
			if wk.Category == page.SelectedCategory {
				works = append(works, wk)
			}
		}
		page.Works = works
	}
	if wt := strings.TrimSpace(r.URL.Query().Get("work_type")); wt != "" && page.FormWorkType == "" {
		for _, known := range store.StorefrontWorkTypes {
			if wt == known {
				page.FormWorkType = wt
			}
		}
	}
	if items := readCartCookie(r, r.PathValue("slug")); len(items) > 0 {
		if lines, subtotal, err := uc.st.ResolveCart(ctx, items); err == nil {
			page.CartLines = lines
			page.CartSubtotal = subtotal.String()
		} else {
			log.Printf("shop cart resolve: %v", err)
		}
	}
}

// --- staff admin ---

// couponRow prefills the edit form's value field in the unit the
// form parses: percent as-is, fixed as EGP text.
type couponRow struct {
	store.StoreCoupon
	ValueText string
}

type storeAdminPage struct {
	Error     string
	Notice    string
	ShopPath  string
	CSRFToken string
	Settings  store.StoreSettings
	MinOrder  string
	Banners   []store.StoreBanner
	Works     []store.StoreWork
	FAQs      []store.StoreFAQ
	Zones     []store.StoreDeliveryZone
	Coupons   []couponRow
	Products  []store.POSProduct
}

// storeAdminStore is the staff gate: tenant store + storefront.manage
// (the same permission that prices/rejects/converts requests).
func (s *Server) storeAdminStore(w http.ResponseWriter, r *http.Request) (*store.Store, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "إدارة المتجر للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, false
	}
	if err != nil {
		log.Printf("store admin store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, false
	}
	if !requirePermission(w, r, sqldb, "storefront", "manage", "مش مسموح لك تدير المتجر") {
		return nil, false
	}
	return st, true
}

func (s *Server) renderStoreAdmin(w http.ResponseWriter, r *http.Request, st *store.Store, status int, errMsg string) {
	ctx := r.Context()
	page := storeAdminPage{Error: errMsg, ShopPath: s.shopPath(r)}
	var err error
	if page.Settings, err = st.StoreSettings(ctx); err != nil {
		log.Printf("store admin settings: %v", err)
	}
	if page.Settings.MinOrder > 0 {
		page.MinOrder = page.Settings.MinOrder.String()
	}
	if page.Banners, err = st.ListStoreBanners(ctx, false); err != nil {
		log.Printf("store admin banners: %v", err)
	}
	if page.Works, err = st.ListStoreWorks(ctx, false); err != nil {
		log.Printf("store admin works: %v", err)
	}
	if page.FAQs, err = st.ListStoreFAQs(ctx, false); err != nil {
		log.Printf("store admin faqs: %v", err)
	}
	if page.Zones, err = st.ListStoreDeliveryZones(ctx, false); err != nil {
		log.Printf("store admin zones: %v", err)
	}
	if coupons, err := st.ListStoreCoupons(ctx); err == nil {
		for _, c := range coupons {
			row := couponRow{StoreCoupon: c, ValueText: strconv.FormatInt(c.Value, 10)}
			if c.Kind == store.CouponKindFixed {
				row.ValueText = money.Piaster(c.Value).String()
			}
			page.Coupons = append(page.Coupons, row)
		}
	} else {
		log.Printf("store admin coupons: %v", err)
	}
	if page.Products, err = st.StorefrontProducts(ctx); err != nil {
		log.Printf("store admin products: %v", err)
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page.CSRFToken = token
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = storeAdminTemplate.Execute(w, page)
}

// StoreAdminPage serves GET /store-admin (storefront.manage).
func (s *Server) StoreAdminPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, ok := s.storeAdminStore(w, r)
		if !ok {
			return
		}
		s.renderStoreAdmin(w, r, st, http.StatusOK, "")
	})(w, r)
}

// storeAdminAction runs one staff POST with the shared gate; success
// redirects back, validation re-renders the page with the message.
func (s *Server) storeAdminAction(w http.ResponseWriter, r *http.Request,
	run func(st *store.Store, userID int64) error) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, ok := s.storeAdminStore(w, r)
		if !ok {
			return
		}
		err := run(st, user.ID)
		switch {
		case err == nil:
			http.Redirect(w, r, "/store-admin", http.StatusSeeOther)
		case errors.Is(err, store.ErrStoreAdminNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, store.ErrValidation):
			s.renderStoreAdmin(w, r, st, http.StatusUnprocessableEntity, err.Error())
		default:
			log.Printf("store admin action: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	})(w, r)
}

func formBool(r *http.Request, name string) bool { return r.FormValue(name) == "1" }

// formIntValue adapts the settings-center formIntOrZero (value, ok)
// to the admin forms' optional-int fields (blank/invalid = 0).
func formIntValue(r *http.Request, name string) int {
	n, _ := formIntOrZero(r, name)
	return int(n)
}

// formMoney parses an optional EGP amount field (empty = 0).
func formMoney(r *http.Request, name string) (money.Piaster, error) {
	raw := strings.TrimSpace(r.FormValue(name))
	if raw == "" {
		return 0, nil
	}
	value, ok := parseMoneyEGP(raw)
	if !ok {
		return 0, &store.ValidationError{Msg: "اكتب المبلغ بالجنيه صح — أرقام بس، زي 50 أو 50.50"}
	}
	return value, nil
}

// StoreAdminSettingsSave serves POST /store-admin/settings.
func (s *Server) StoreAdminSettingsSave(w http.ResponseWriter, r *http.Request) {
	s.storeAdminAction(w, r, func(st *store.Store, userID int64) error {
		minOrder, err := formMoney(r, "min_order")
		if err != nil {
			return err
		}
		return st.SaveStoreSettings(r.Context(), store.StoreSettings{
			Announcement: r.FormValue("announcement"),
			HeroTitle:    r.FormValue("hero_title"),
			HeroSubtitle: r.FormValue("hero_subtitle"),
			Open:         formBool(r, "open"),
			MinOrder:     minOrder,
		}, userID)
	})
}

// parseStoreAdminKind builds the create/update call for one kind.
// publicID empty = create. Unknown kind = ErrStoreAdminNotFound
// mapped to 404 by the action wrapper (a forged kind is not a page).
func parseStoreAdminKind(r *http.Request, kind, publicID string) (func(st *store.Store, userID int64) error, error) {
	ctx := r.Context()
	switch kind {
	case "banners":
		b := store.StoreBanner{
			PublicID: publicID, Title: r.FormValue("title"), Subtitle: r.FormValue("subtitle"),
			ImageURL: r.FormValue("image_url"), LinkURL: r.FormValue("link_url"),
			SortOrder: formIntValue(r, "sort_order"), Active: formBool(r, "active"),
		}
		return func(st *store.Store, userID int64) error {
			if publicID == "" {
				_, err := st.CreateStoreBanner(ctx, b, userID)
				return err
			}
			return st.UpdateStoreBanner(ctx, b, userID)
		}, nil
	case "works":
		wk := store.StoreWork{
			PublicID: publicID, Title: r.FormValue("title"), Category: r.FormValue("category"),
			Description: r.FormValue("description"), ImageURL: r.FormValue("image_url"),
			SortOrder: formIntValue(r, "sort_order"), Active: formBool(r, "active"),
		}
		return func(st *store.Store, userID int64) error {
			if publicID == "" {
				_, err := st.CreateStoreWork(ctx, wk, userID)
				return err
			}
			return st.UpdateStoreWork(ctx, wk, userID)
		}, nil
	case "faqs":
		f := store.StoreFAQ{
			PublicID: publicID, Question: r.FormValue("question"), Answer: r.FormValue("answer"),
			SortOrder: formIntValue(r, "sort_order"), Active: formBool(r, "active"),
		}
		return func(st *store.Store, userID int64) error {
			if publicID == "" {
				_, err := st.CreateStoreFAQ(ctx, f, userID)
				return err
			}
			return st.UpdateStoreFAQ(ctx, f, userID)
		}, nil
	case "zones":
		fee, err := formMoney(r, "fee")
		if err != nil {
			return nil, err
		}
		z := store.StoreDeliveryZone{
			PublicID: publicID, Name: r.FormValue("name"), Fee: fee,
			ETAText: r.FormValue("eta_text"), SortOrder: formIntValue(r, "sort_order"),
			Active: formBool(r, "active"),
		}
		return func(st *store.Store, userID int64) error {
			if publicID == "" {
				_, err := st.CreateStoreDeliveryZone(ctx, z, userID)
				return err
			}
			return st.UpdateStoreDeliveryZone(ctx, z, userID)
		}, nil
	case "coupons":
		couponKind := r.FormValue("kind")
		var value int64
		if couponKind == store.CouponKindFixed {
			amount, err := formMoney(r, "value")
			if err != nil {
				return nil, err
			}
			value = int64(amount)
		} else {
			value = int64(formIntValue(r, "value"))
		}
		minSubtotal, err := formMoney(r, "min_subtotal")
		if err != nil {
			return nil, err
		}
		maxDiscount, err := formMoney(r, "max_discount")
		if err != nil {
			return nil, err
		}
		c := store.StoreCoupon{
			PublicID: publicID, Code: r.FormValue("code"), Kind: couponKind, Value: value,
			MinSubtotal: minSubtotal, MaxDiscount: maxDiscount,
			StartsOn: r.FormValue("starts_on"), EndsOn: r.FormValue("ends_on"),
			MaxUses: formIntValue(r, "max_uses"), Active: formBool(r, "active"),
		}
		return func(st *store.Store, userID int64) error {
			if publicID == "" {
				_, err := st.CreateStoreCoupon(ctx, c, userID)
				return err
			}
			return st.UpdateStoreCoupon(ctx, c, userID)
		}, nil
	}
	return nil, store.ErrStoreAdminNotFound
}

// StoreAdminCreate serves POST /store-admin/{kind}.
func (s *Server) StoreAdminCreate(w http.ResponseWriter, r *http.Request) {
	s.storeAdminAction(w, r, func(st *store.Store, userID int64) error {
		run, err := parseStoreAdminKind(r, r.PathValue("kind"), "")
		if err != nil {
			return err
		}
		return run(st, userID)
	})
}

// StoreAdminUpdate serves POST /store-admin/{kind}/{publicID}/edit.
func (s *Server) StoreAdminUpdate(w http.ResponseWriter, r *http.Request) {
	s.storeAdminAction(w, r, func(st *store.Store, userID int64) error {
		run, err := parseStoreAdminKind(r, r.PathValue("kind"), r.PathValue("publicID"))
		if err != nil {
			return err
		}
		return run(st, userID)
	})
}

// StoreAdminDelete serves POST /store-admin/{kind}/{publicID}/delete.
func (s *Server) StoreAdminDelete(w http.ResponseWriter, r *http.Request) {
	s.storeAdminAction(w, r, func(st *store.Store, userID int64) error {
		ctx := r.Context()
		publicID := r.PathValue("publicID")
		switch r.PathValue("kind") {
		case "banners":
			return st.DeleteStoreBanner(ctx, publicID, userID)
		case "works":
			return st.DeleteStoreWork(ctx, publicID, userID)
		case "faqs":
			return st.DeleteStoreFAQ(ctx, publicID, userID)
		case "zones":
			return st.DeleteStoreDeliveryZone(ctx, publicID, userID)
		case "coupons":
			return st.DeleteStoreCoupon(ctx, publicID, userID)
		}
		return store.ErrStoreAdminNotFound
	})
}

// StoreAdminProductCategory serves
// POST /store-admin/products/{publicID}/category.
func (s *Server) StoreAdminProductCategory(w http.ResponseWriter, r *http.Request) {
	s.storeAdminAction(w, r, func(st *store.Store, userID int64) error {
		return st.SetPOSProductCategory(r.Context(), r.PathValue("publicID"),
			r.FormValue("category"), userID)
	})
}
