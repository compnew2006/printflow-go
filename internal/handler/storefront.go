// Storefront + custom request (EgyPrint item 2).
//
// Public surface (no account):
//   - GET  /shop/{slug}          tenant storefront + custom-request form
//   - POST /shop/{slug}/request  submit a custom-print request
//   - GET  /r/{token}            request-scoped page (this request only)
//   - POST /r/{token}/approve-price
//   - GET  /r/{token}/proofs/{publicID}          scoped proof download
//   - POST /r/{token}/proofs/{publicID}/decide   scoped proof decision
//
// The tenant is named by the slug in the URL — the simplest scoping
// consistent with the multi-tenancy model (one SQLite file per
// tenant, ADR-7): the slug resolves through the registry exactly
// like a login slug, an unknown/suspended/malformed slug is the one
// generic 404, and every row/file lands in that tenant's DB/uploads
// dir only. Legacy single-DB mode has no tenants, so the slug is
// display-only there and the one DB serves every shop URL.
//
// Anti-abuse on the public POST, in order: router-wide RequireCSRF
// (double-submit pf_csrf cookie, re-checked inline; multipart body
// pre-capped at ~11 MB for /shop/* in the middleware, before
// parsing) -> honeypot field (filled = silently dropped behind a
// plain thanks page) -> rate limits (in memory, sliding hour:
// per-IP+tenant default 10, tenant-global default 100, per-phone
// default 5 after validation; RemoteAddr only — X-Forwarded-For is
// never trusted, so behind a reverse proxy every submitter shares
// the proxy IP and the per-IP cap becomes a second tenant cap: the
// tenant-global and per-phone caps still bound abuse there, and a
// deployment that needs true per-IP limits must enforce them at the
// proxy) -> full server-side validation
// (store.ValidateStorefrontInput) BEFORE any file is stored -> the
// existing Task 34/35 upload pipeline for the optional design file
// (allowlist + magic bytes + SVG sanitising + per-file cap + tenant
// storage quota, receiveFile) -> store caps in the create
// transaction (pending requests tenant/per-customer, quarantined
// pending customers).
//
// A successful submit finds/creates the customer by WhatsApp mobile
// and issues a PURPOSE-SCOPED token for this one request (/r/{token},
// migration 043): it sees/decides only this request's quote and
// proof, never customer history, and never revokes the customer's
// real portal link. A phone number typed into a public form proves
// no identity, so it must never yield a portal credential — that
// was the PR #125 P0. The real portal (/p/{token}) keeps its
// storefront section for customers staff issued a link to.
//
// Staff surface (auth + CSRF + branch scope):
//   - GET  /storefront-requests                        inbox (storefront.view)
//   - POST /storefront-requests/{publicID}/price       price + assign branch (storefront.manage)
//   - POST /storefront-requests/{publicID}/reject      refuse a new request (storefront.manage)
//   - POST /storefront-requests/{publicID}/convert     finalise after approvals (storefront.manage)
//   - GET  /storefront-requests/{publicID}/file        customer file download (storefront.view)
//   - POST /p/{token}/storefront/{publicID}/approve-price  customer approves the price
//
// No online payment gateway: after conversion the scoped page (and
// the portal) shows a pay-at-shop / bank-transfer note and staff
// record payment on the invoice with the existing payments flow.
package handler

import (
	"errors"
	"html/template"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
	"printflow-go/internal/live"
	"printflow-go/internal/middleware"
	"printflow-go/internal/portal"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var (
	shopTemplate               = template.Must(template.New("shop").Parse(templates.ShopHTML))
	storefrontRequestsTemplate = template.Must(template.New("storefront_requests").Parse(templates.StorefrontRequestsHTML))
	storefrontRequestTemplate  = template.Must(template.New("storefront_request").Parse(templates.StorefrontRequestHTML))
)

// Public-submit rate budgets per hour when the Server fields are
// unset: per IP+tenant, tenant-global, and per normalised phone.
const (
	defaultStorefrontRateLimit       = 10
	defaultStorefrontTenantRateLimit = 100
	defaultStorefrontPhoneRateLimit  = 5
)

const storefrontRateWindow = time.Hour

// shopProductRow is one available catalog product on the public
// shop (availability = pos_products.active; unavailable products
// never render here). Prices are the retail catalog prices.
type shopProductRow struct {
	PublicID   string
	Name       string
	KindLabel  string
	Price      string
	BranchName string
	Category   string
	Sizes      []shopSizeRow
}

type shopSizeRow struct {
	Label string
	Dims  string
	Price string
}

type shopPage struct {
	orgHeader
	Products        []shopProductRow
	ShopName        string
	Slug            string
	Branches        []store.Branch
	WorkTypes       []string
	CSRFToken       string
	Error           string
	Done            bool
	RequestURL      string
	FormName        string
	FormPhone       string
	FormBranchID    int64
	FormWorkType    string
	FormDescription string
	FormDimensions  string
	FormQty         string
	FormMaterial    string
	FormFinish      string
	FormNeededBy    string
	// Storefront polish (migration 074): announcement/hero, banners,
	// category chips, product grid, works grid, FAQs, delivery
	// zones and the cookie cart — all admin-managed content,
	// rendered escaped by html/template.
	Announcement       string
	HeroTitle          string
	HeroSubtitle       string
	StoreOpen          bool
	MinOrder           string
	Banners            []store.StoreBanner
	Categories         []string
	SelectedCategory   string
	Works              []store.StoreWork
	FAQs               []store.StoreFAQ
	DeliveryZones      []store.StoreDeliveryZone
	CartLines          []store.CartLine
	CartSubtotal       string
	FormCouponCode     string
	FormDeliveryZoneID string
}

// resolveShopTenant resolves the {slug} path value to that tenant's
// upload context, display name and rate-limit tenant key. Every
// failure — unknown, suspended, malformed slug, internal error —
// writes the one generic 404, so the storefront is not a
// tenant-existence oracle beyond "this shop URL works or it does
// not". The tenant key is the slug in registry mode and the CONSTANT
// "legacy" in legacy mode: legacy serves every slug from one DB, so
// keying rate limits on the URL slug there would let a submitter
// bypass the cap by varying the slug.
func (s *Server) resolveShopTenant(w http.ResponseWriter, r *http.Request) (uploadContext, string, string, bool) {
	slug := r.PathValue("slug")
	if s.Reg == nil {
		return uploadContext{
			st: store.NewStore(s.DB, legacyLimits), sqldb: s.DB,
			lim: legacyLimits, dir: s.UploadsDir,
		}, "المطبعة", "legacy", true
	}
	var tenantID int64
	var name string
	err := s.Reg.SystemDB().QueryRowContext(r.Context(),
		"SELECT id, name FROM tenants WHERE slug = ? AND status = 'active'", slug,
	).Scan(&tenantID, &name)
	if err != nil {
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return uploadContext{}, "", "", false
	}
	tenantDB, err := s.Reg.DB(slug)
	if err != nil {
		log.Printf("shop tenant db %q: %v", slug, err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return uploadContext{}, "", "", false
	}
	lim, err := limits.For(s.Reg.SystemDB(), tenantID)
	if err != nil {
		log.Printf("shop tenant limits %q: %v", slug, err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return uploadContext{}, "", "", false
	}
	dir, err := s.Reg.UploadsDir(slug)
	if err != nil {
		log.Printf("shop uploads dir %q: %v", slug, err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return uploadContext{}, "", "", false
	}
	return uploadContext{
		st: store.NewStore(tenantDB, lim), sqldb: tenantDB, lim: lim, dir: dir,
	}, name, slug, true
}

func (s *Server) renderShop(w http.ResponseWriter, r *http.Request, uc uploadContext, shopName string, status int, page shopPage) {
	branches, err := uc.st.ListBranches(r.Context())
	if err != nil {
		log.Printf("shop branches: %v", err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return
	}
	page.orgHeader = loadOrgHeader(r, uc.st, "/shop/"+r.PathValue("slug")+"/logo")
	page.ShopName = shopName
	if page.OrgName != "" {
		page.ShopName = page.OrgName
	}
	page.Slug = r.PathValue("slug")
	page.Branches = branches
	// Available catalog products (ready sizes attached). A load
	// failure hides the section, never the request form.
	if shopProducts, err := uc.st.ListShopProducts(r.Context()); err == nil {
		branchName := make(map[int64]string, len(branches))
		for _, b := range branches {
			branchName[b.ID] = b.Name
		}
		for _, sp := range shopProducts {
			row := shopProductRow{
				PublicID: sp.Product.PublicID, Name: sp.Product.Name, KindLabel: posKindLabel(sp.Product.Kind),
				Price: sp.Product.Price.String(), BranchName: branchName[sp.Product.BranchID], Category: sp.Product.Category,
			}
			for _, size := range sp.Sizes {
				row.Sizes = append(row.Sizes, shopSizeRow{
					Label: size.Label,
					Dims:  trimCM(size.WidthMM) + "×" + trimCM(size.HeightMM) + " سم",
					Price: size.EffectivePrice(sp.Product).String(),
				})
			}
			page.Products = append(page.Products, row)
		}
	} else {
		log.Printf("shop products: %v", err)
	}
	page.WorkTypes = store.StorefrontWorkTypes
	if page.FormWorkType == "" {
		// A work-type chip link (?work_type=…#request) preselects
		// that type so the chip reads active and the form agrees.
		for _, wt := range page.WorkTypes {
			if wt == r.URL.Query().Get("work_type") {
				page.FormWorkType = wt
			}
		}
	}
	s.loadShopContent(r, uc, &page)
	page.CSRFToken = s.portalCSRFToken(w, r)
	if page.FormQty == "" {
		page.FormQty = "100"
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = shopTemplate.Execute(w, page)
}

// ShopPage serves GET /shop/{slug}: the public storefront.
func (s *Server) ShopPage(w http.ResponseWriter, r *http.Request) {
	uc, shopName, _, ok := s.resolveShopTenant(w, r)
	if !ok {
		return
	}
	s.renderShop(w, r, uc, shopName, http.StatusOK, shopPage{})
}

// storefrontRateLimited records one public-submit attempt against
// the per-IP+tenant and tenant-global hourly budgets and reports
// whether either is exceeded. tenantKey is the registry slug, or the
// constant "legacy" in legacy mode (never the URL slug there — that
// was a bypass). IP is RemoteAddr only: X-Forwarded-For is never
// trusted (see the file header's reverse-proxy note).
func (s *Server) storefrontRateLimited(r *http.Request, tenantKey string) bool {
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	return s.storefrontHit([]storefrontBudget{
		{key: "ip|" + tenantKey + "|" + ip, limit: s.StorefrontRateLimit, fallback: defaultStorefrontRateLimit},
		{key: "tenant|" + tenantKey, limit: s.StorefrontTenantRateLimit, fallback: defaultStorefrontTenantRateLimit},
	})
}

// storefrontPhoneRateLimited records one attempt against the
// per-phone+tenant hourly budget. Called after validation, with the
// normalised phone, so junk numbers never consume a victim's budget
// and format variants (+20…) share one.
func (s *Server) storefrontPhoneRateLimited(tenantKey, phone string) bool {
	return s.storefrontHit([]storefrontBudget{
		{key: "phone|" + tenantKey + "|" + phone, limit: s.StorefrontPhoneRateLimit, fallback: defaultStorefrontPhoneRateLimit},
	})
}

type storefrontBudget struct {
	key      string
	limit    int
	fallback int
}

// storefrontHit checks every budget first and records the attempt
// in all of them only when none is exceeded, so a refused attempt
// does not burn the other budgets. Keys whose window empties are
// deleted; past a size threshold the whole map is swept, so one-off
// submitters (rotating IPs/phones) cannot grow it without bound.
func (s *Server) storefrontHit(budgets []storefrontBudget) bool {
	now := time.Now()
	cutoff := now.Add(-storefrontRateWindow)
	s.storefrontMu.Lock()
	defer s.storefrontMu.Unlock()
	if s.storefrontHits == nil {
		s.storefrontHits = make(map[string][]time.Time)
	}
	if len(s.storefrontHits) > 1024 {
		for key, hits := range s.storefrontHits {
			kept := hits[:0]
			for _, at := range hits {
				if at.After(cutoff) {
					kept = append(kept, at)
				}
			}
			if len(kept) == 0 {
				delete(s.storefrontHits, key)
			} else {
				s.storefrontHits[key] = kept
			}
		}
	}
	kept := make([][]time.Time, len(budgets))
	for i, b := range budgets {
		limit := b.limit
		if limit <= 0 {
			limit = b.fallback
		}
		hits := s.storefrontHits[b.key][:0]
		for _, at := range s.storefrontHits[b.key] {
			if at.After(cutoff) {
				hits = append(hits, at)
			}
		}
		kept[i] = hits
		if len(hits) >= limit {
			// Write back only the budgets computed so far (j <= i):
			// kept[j] for j > i is still nil, and storing it would
			// delete that budget's key — a per-IP refusal resetting
			// the tenant-global cap.
			for j, bb := range budgets[:i+1] {
				if len(kept[j]) == 0 {
					delete(s.storefrontHits, bb.key)
				} else {
					s.storefrontHits[bb.key] = kept[j]
				}
			}
			return true
		}
	}
	for i, b := range budgets {
		s.storefrontHits[b.key] = append(kept[i], now)
	}
	return false
}

// ShopRequestCreate serves POST /shop/{slug}/request.
func (s *Server) ShopRequestCreate(w http.ResponseWriter, r *http.Request) {
	uc, shopName, tenantKey, ok := s.resolveShopTenant(w, r)
	if !ok {
		return
	}
	// Inline CSRF re-check (defence in depth; RequireCSRF already
	// ran). A staff session in the same browser changes the expected
	// token — expectedCSRFToken mirrors that, like the portal.
	expected, err := s.expectedCSRFToken(r)
	if err != nil {
		log.Printf("shop csrf resolve: %v", err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return
	}
	if !auth.ValidateCSRF(expected, r.FormValue(auth.CSRFFormField)) {
		renderForbidden403(w)
		return
	}
	// Honeypot: a human never sees or fills this field. Drop the
	// submission silently behind the plain thanks page (no request
	// link — nothing was created).
	if strings.TrimSpace(r.FormValue("website")) != "" {
		s.renderShop(w, r, uc, shopName, http.StatusOK, shopPage{Done: true})
		return
	}
	if s.storefrontRateLimited(r, tenantKey) {
		s.renderShop(w, r, uc, shopName, http.StatusTooManyRequests, shopPage{
			Error: "بعت طلبات كتير في وقت قصير — استنى شوية وحاول تاني، أو كلمنا واتساب",
		})
		return
	}

	form := shopPage{
		FormName: r.FormValue("name"), FormPhone: r.FormValue("phone"),
		FormWorkType: r.FormValue("work_type"), FormDescription: r.FormValue("description"),
		FormDimensions: r.FormValue("dimensions"), FormQty: r.FormValue("qty"),
		FormMaterial: r.FormValue("material"), FormFinish: r.FormValue("finish"),
		FormNeededBy:       r.FormValue("needed_by"),
		FormCouponCode:     r.FormValue("coupon_code"),
		FormDeliveryZoneID: r.FormValue("delivery_zone_id"),
	}
	qty, qtyErr := strconv.Atoi(strings.TrimSpace(form.FormQty))
	branchID, branchErr := strconv.ParseInt(strings.TrimSpace(r.FormValue("branch_id")), 10, 64)
	if branchErr == nil {
		form.FormBranchID = branchID
	}
	if qtyErr != nil {
		form.Error = "الكمية لازم تكون رقم صحيح"
		s.renderShop(w, r, uc, shopName, http.StatusUnprocessableEntity, form)
		return
	}
	in := store.StorefrontInput{
		Name: form.FormName, Phone: form.FormPhone, BranchID: branchID,
		WorkType: form.FormWorkType, Description: form.FormDescription,
		Dimensions: form.FormDimensions, Qty: qty, Material: form.FormMaterial,
		Finish: form.FormFinish, NeededBy: form.FormNeededBy,
		// Cart claims from the cookie + coupon/zone from the form;
		// every amount is resolved server-side in the store.
		CartItems:            readCartCookie(r, r.PathValue("slug")),
		CouponCode:           form.FormCouponCode,
		DeliveryZonePublicID: form.FormDeliveryZoneID,
	}
	// Validate before any file bytes are stored.
	validated, err := store.ValidateStorefrontInput(in)
	if err != nil {
		form.Error = err.Error()
		s.renderShop(w, r, uc, shopName, http.StatusUnprocessableEntity, form)
		return
	}
	if s.storefrontPhoneRateLimited(tenantKey, validated.Phone) {
		s.renderShop(w, r, uc, shopName, http.StatusTooManyRequests, shopPage{
			Error: "بعت طلبات كتير بنفس الرقم في وقت قصير — استنى شوية وحاول تاني، أو كلمنا واتساب",
		})
		return
	}
	branches, err := uc.st.ListBranches(r.Context())
	if err != nil {
		log.Printf("shop branches: %v", err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return
	}
	branchKnown := false
	for _, b := range branches {
		if b.ID == branchID {
			branchKnown = true
			break
		}
	}
	if !branchKnown {
		form.Error = "اختار فرع الاستلام من القايمة"
		s.renderShop(w, r, uc, shopName, http.StatusUnprocessableEntity, form)
		return
	}

	var scopedRaw string
	create := func() error {
		var err error
		_, _, scopedRaw, err = uc.st.CreateStorefrontRequest(r.Context(), in)
		return err
	}
	hasFile := false
	if r.MultipartForm != nil {
		if files := r.MultipartForm.File["file"]; len(files) > 0 && files[0].Filename != "" {
			hasFile = true
		}
	}
	if hasFile {
		if uc.dir == "" {
			form.Error = "رفع الملفات مش متاح دلوقتي — ابعت الطلب من غير ملف وهنطلب التصميم واتساب"
			s.renderShop(w, r, uc, shopName, http.StatusUnprocessableEntity, form)
			return
		}
		var createErr error
		// checkReadiness=false: the pdfready scan is proof-only
		// (#122); a storefront request file stores no readiness.
		_, refusal := s.receiveFile(r, uc, false, false, func(f receivedFile) error {
			in.FileStoredName = f.StoredName
			in.FileOriginalName = f.OriginalName
			in.FileExt = f.Ext
			in.FileSizeBytes = f.SizeBytes
			createErr = create()
			return createErr
		})
		if refusal != nil {
			// A store refusal (validation / abuse cap / limit) is a
			// 422 with its Arabic message, not the upload pipeline's
			// generic 500; the file was already cleaned up.
			if errors.Is(createErr, store.ErrValidation) || limits.IsLimitError(createErr) {
				form.Error = createErr.Error()
				s.renderShop(w, r, uc, shopName, http.StatusUnprocessableEntity, form)
				return
			}
			form.Error = refusal.message
			s.renderShop(w, r, uc, shopName, refusal.status, form)
			return
		}
	} else if err := create(); err != nil {
		if errors.Is(err, store.ErrValidation) || limits.IsLimitError(err) {
			form.Error = err.Error()
			s.renderShop(w, r, uc, shopName, http.StatusUnprocessableEntity, form)
			return
		}
		log.Printf("create storefront request: %v", err)
		form.Error = "حصلت مشكلة من عندنا — حاول تاني بعد شوية"
		s.renderShop(w, r, uc, shopName, http.StatusInternalServerError, form)
		return
	}

	// The scoped link for THIS request only (issued in the create
	// transaction). No portal token is issued or revoked by a public
	// submit — a typed phone number proves no identity. The cart
	// is consumed by the request, so its cookie clears.
	writeCartCookie(w, r.PathValue("slug"), nil)
	s.renderShop(w, r, uc, shopName, http.StatusOK,
		shopPage{Done: true, RequestURL: "/r/" + scopedRaw})
}

// --- Staff inbox ---

type storefrontBranchOption struct {
	ID       int64
	Name     string
	Selected bool
}

type storefrontRow struct {
	PublicID            string
	CustomerName        string
	CustomerPhone       string
	WorkType            string
	Description         string
	Dimensions          string
	Qty                 int
	Material            string
	Finish              string
	NeededBy            string
	BranchName          string
	StatusLabel         string
	QuotationNumber     string
	QuotationTotal      string
	QuotationValidUntil string
	PriceApproved       bool
	ProofLabel          string
	InvoiceNumber       string
	FileURL             string
	FileOriginalName    string
	ProofsURL           string
	CanPrice            bool
	CanConvert          bool
	Branches            []storefrontBranchOption
	// CartSummary is the cart/coupon/delivery snapshot (migration
	// 074) staff see before pricing: pricing applies the discount
	// and fee server-side to the gross total they enter.
	CartSummary string
	// ActionsOpen reopens this request's actions <details> after
	// a failed staff action (same pattern as suppliers,
	// Instinct #258/#259), preserving the entered price fields.
	ActionsOpen     bool
	PriceTotal      string
	PriceValidUntil string
}

// storefrontOpenAction carries a failed price/reject/convert POST
// back into the inbox re-render.
type storefrontOpenAction struct {
	RequestID  string
	Total      string
	ValidUntil string
	BranchID   int64
}

type storefrontInboxPage struct {
	Error  string
	Notice string
	// ShopPath is the public storefront link for this tenant
	// (/shop/{slug}), shown copyable so staff can share it; empty
	// hides the section (slug unresolvable — never show a wrong link).
	ShopPath          string
	Requests          []storefrontRow
	CSRFToken         string
	DefaultValidUntil string
	Page              int
	TotalPages        int
	PrevPage          int
	NextPage          int
}

// storefrontInboxPageSize bounds one inbox render; the pending cap
// (200) plus history would otherwise render unbounded rows.
const storefrontInboxPageSize = 50

func storefrontStatusLabel(status string) string {
	switch status {
	case store.StorefrontStatusNew:
		return "جديد — مستني التسعير"
	case store.StorefrontStatusPriced:
		return "اتسعّر — مستني اعتماد العميل"
	case store.StorefrontStatusConverted:
		return "اتحوّل لفاتورة وأمر شغل"
	case store.StorefrontStatusRejected:
		return "اترفض"
	}
	return status
}

// storefrontStaffStore is the shared staff gate: tenant store, the
// storefront permission (before any request lookup), branch scope.
func (s *Server) storefrontStaffStore(w http.ResponseWriter, r *http.Request, op string) (*store.Store, store.BranchScope, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "طلبات المتجر للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, store.BranchScope{}, false
	}
	if err != nil {
		log.Printf("storefront store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, store.BranchScope{}, false
	}
	if !requirePermission(w, r, sqldb, "storefront", op, "مش مسموح لك تتعامل مع طلبات المتجر") {
		return nil, store.BranchScope{}, false
	}
	sc, ok := sessionBranchScope(w, r, sqldb)
	if !ok {
		return nil, store.BranchScope{}, false
	}
	return st, sc, true
}

// shopPath is the public storefront path for the session's tenant:
// /shop/{slug} in registry mode (slug from the session row, never
// the request), /shop/legacy in legacy single-DB mode (no slug;
// ShopPage serves any slug there and "legacy" is the established
// convention). "legacy" is substituted only when s.Reg == nil: in
// registry mode an empty slug (no live session) or the reserved
// "system" slug (super-admin session) names no tenant storefront,
// so shopPath returns "" and the inbox hides the link section
// instead of advertising a wrong one.
func (s *Server) shopPath(r *http.Request) string {
	if s.Reg == nil {
		return "/shop/legacy"
	}
	slug, err := s.sessionTenantSlug(r)
	if err != nil {
		log.Printf("shop path slug: %v", err)
		return ""
	}
	if slug == "" || slug == "system" {
		return ""
	}
	return "/shop/" + slug
}

func (s *Server) renderStorefrontInbox(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, errMsg, notice string, open *storefrontOpenAction) {
	pageNum, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if pageNum < 1 {
		pageNum = 1
	}
	requests, total, err := st.ListStorefrontRequests(r.Context(), sc,
		storefrontInboxPageSize, (pageNum-1)*storefrontInboxPageSize)
	if err != nil {
		log.Printf("list storefront requests: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	branches, err := st.ListBranches(r.Context())
	if err != nil {
		log.Printf("storefront branches: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	totalPages := (total + storefrontInboxPageSize - 1) / storefrontInboxPageSize
	if totalPages < 1 {
		totalPages = 1
	}
	page := storefrontInboxPage{
		Error: errMsg, Notice: notice, CSRFToken: token,
		ShopPath:          s.shopPath(r),
		DefaultValidUntil: time.Now().AddDate(0, 0, 14).Format("2006-01-02"),
		Page:              pageNum, TotalPages: totalPages,
	}
	if pageNum > 1 {
		page.PrevPage = pageNum - 1
	}
	if pageNum < totalPages {
		page.NextPage = pageNum + 1
	}
	buildRow := func(req store.StorefrontRequest) storefrontRow {
		row := storefrontRow{
			PublicID: req.PublicID, CustomerName: req.CustomerName,
			CustomerPhone: req.CustomerPhone, WorkType: req.WorkType,
			Description: req.Description, Dimensions: req.Dimensions, Qty: req.Qty,
			Material: req.Material, Finish: req.Finish, NeededBy: req.NeededBy,
			BranchName: req.BranchName, StatusLabel: storefrontStatusLabel(req.Status),
			QuotationNumber: req.QuotationNumber, QuotationValidUntil: req.QuotationValidUntil,
			PriceApproved: req.PriceApprovedAt != "", InvoiceNumber: req.InvoiceNumber,
			FileOriginalName: req.FileOriginalName,
			CanPrice:         req.Status == store.StorefrontStatusNew,
			CanConvert: req.Status == store.StorefrontStatusPriced &&
				req.PriceApprovedAt != "" && req.LatestProofStatus == store.ProofStatusApproved,
		}
		if req.QuotationID > 0 {
			row.QuotationTotal = req.QuotationTotal.String()
		}
		if len(req.CartItems) > 0 || req.CouponCode != "" || req.DeliveryZoneName != "" {
			var parts []string
			for _, line := range req.CartItems {
				parts = append(parts, line.Name+" × "+strconv.Itoa(line.Qty))
			}
			if req.CartSubtotal > 0 {
				parts = append(parts, "سلة "+req.CartSubtotal.String()+" جنيه")
			}
			if req.CouponDiscount > 0 {
				parts = append(parts, "خصم كوبون "+req.CouponCode+" -"+req.CouponDiscount.String())
			}
			if req.DeliveryZoneName != "" {
				parts = append(parts, "توصيل "+req.DeliveryZoneName+" +"+req.DeliveryFee.String())
			}
			row.CartSummary = strings.Join(parts, " — ")
		}
		if req.LatestProofStatus != "" {
			row.ProofLabel = proofStatusLabel(req.LatestProofStatus)
		}
		if req.FileStoredName != "" {
			row.FileURL = "/storefront-requests/" + req.PublicID + "/file"
		}
		if req.OrderPublicID != "" {
			row.ProofsURL = "/work-orders/" + req.OrderPublicID + "/proofs"
		}
		for _, b := range branches {
			row.Branches = append(row.Branches, storefrontBranchOption{
				ID: b.ID, Name: b.Name, Selected: b.ID == req.BranchID,
			})
		}
		if open != nil && req.PublicID == open.RequestID {
			row.ActionsOpen = true
			row.PriceTotal = open.Total
			row.PriceValidUntil = open.ValidUntil
			if open.BranchID > 0 {
				for i := range row.Branches {
					row.Branches[i].Selected = row.Branches[i].ID == open.BranchID
				}
			}
		}
		return row
	}
	for _, req := range requests {
		page.Requests = append(page.Requests, buildRow(req))
	}
	if open != nil {
		found := false
		for _, row := range page.Requests {
			if row.PublicID == open.RequestID {
				found = true
			}
		}
		if !found {
			// The failed request is beyond this inbox page: prepend
			// its row so the reopened actions are actually visible.
			if req, err := st.StorefrontRequestByPublicID(r.Context(), open.RequestID, sc); err == nil {
				page.Requests = append([]storefrontRow{buildRow(req)}, page.Requests...)
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = storefrontRequestsTemplate.Execute(w, page)
}

// StorefrontInbox serves GET /storefront-requests (storefront.view).
func (s *Server) StorefrontInbox(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sc, ok := s.storefrontStaffStore(w, r, "view")
		if !ok {
			return
		}
		s.renderStorefrontInbox(w, r, st, sc, http.StatusOK, "", "", nil)
	})(w, r)
}

// storefrontAction runs one staff POST action with the shared gate
// and error mapping, redirecting back to the inbox on success.
func (s *Server) storefrontAction(w http.ResponseWriter, r *http.Request,
	run func(st *store.Store, sc store.BranchScope, userID int64) error) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sc, ok := s.storefrontStaffStore(w, r, "manage")
		if !ok {
			return
		}
		err := run(st, sc, user.ID)
		branchID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("branch_id")), 10, 64)
		open := &storefrontOpenAction{
			RequestID: r.PathValue("publicID"), Total: r.FormValue("total"),
			ValidUntil: r.FormValue("valid_until"), BranchID: branchID,
		}
		switch {
		case err == nil:
			http.Redirect(w, r, "/storefront-requests", http.StatusSeeOther)
		case errors.Is(err, store.ErrStorefrontNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, store.ErrStorefrontState):
			s.renderStorefrontInbox(w, r, st, sc, http.StatusUnprocessableEntity,
				"الخطوة دي مش متاحة لحالة الطلب دلوقتي — التحويل محتاج اعتماد العميل للسعر واعتماد آخر بروفة الأول", "", open)
		case errors.Is(err, store.ErrValidation) || limits.IsLimitError(err):
			s.renderStorefrontInbox(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), "", open)
		default:
			log.Printf("storefront action: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	})(w, r)
}

// StorefrontPrice serves POST /storefront-requests/{publicID}/price:
// staff-entered net total (EGP, strict parser, piasters server-side)
// + quotation validity + assigned branch.
func (s *Server) StorefrontPrice(w http.ResponseWriter, r *http.Request) {
	s.storefrontAction(w, r, func(st *store.Store, sc store.BranchScope, userID int64) error {
		total, ok := parseMoneyEGP(r.FormValue("total"))
		if !ok {
			return &store.ValidationError{Msg: "إجمالي الطلب لازم يكون مبلغ صحيح بالجنيه (زي 1250 أو 1250.50)"}
		}
		branchID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("branch_id")), 10, 64)
		_, err := st.PriceStorefrontRequest(r.Context(), r.PathValue("publicID"),
			sc, userID, branchID, total, r.FormValue("valid_until"))
		return err
	})
}

// StorefrontReject serves POST /storefront-requests/{publicID}/reject.
func (s *Server) StorefrontReject(w http.ResponseWriter, r *http.Request) {
	s.storefrontAction(w, r, func(st *store.Store, sc store.BranchScope, userID int64) error {
		return st.RejectStorefrontRequest(r.Context(), r.PathValue("publicID"), sc, userID)
	})
}

// StorefrontConvert serves POST /storefront-requests/{publicID}/convert.
func (s *Server) StorefrontConvert(w http.ResponseWriter, r *http.Request) {
	s.storefrontAction(w, r, func(st *store.Store, sc store.BranchScope, userID int64) error {
		_, err := st.ConvertStorefrontRequest(r.Context(), r.PathValue("publicID"), sc, userID)
		return err
	})
}

// StorefrontFileDownload serves GET /storefront-requests/{publicID}/file:
// the customer's design file as an attachment (storefront.view +
// branch scope; unknown/other-branch/no-file are the same 404).
func (s *Server) StorefrontFileDownload(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, uc.sqldb, "storefront", "view", "مش مسموح لك تشوف طلبات المتجر") {
			return
		}
		sc, ok := sessionBranchScope(w, r, uc.sqldb)
		if !ok {
			return
		}
		req, err := uc.st.StorefrontRequestByPublicID(r.Context(), r.PathValue("publicID"), sc)
		if errors.Is(err, store.ErrStorefrontNotFound) || (err == nil && req.FileStoredName == "") {
			http.Error(w, "الملف غير موجود", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("storefront file lookup: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		serveStoredFile(w, uc.dir, req.FileStoredName, req.PublicID)
	})(w, r)
}

// PortalStorefrontApprovePrice serves
// POST /p/{token}/storefront/{publicID}/approve-price: the customer
// approves the quotation total in their portal. Foreign/unknown is
// the generic portal 404; wrong state is 409; expired quote 422.
func (s *Server) PortalStorefrontApprovePrice(w http.ResponseWriter, r *http.Request) {
	st, tok, cust, _, _, ok := s.resolvePortalToken(w, r)
	if !ok {
		return
	}
	expected, err := s.expectedCSRFToken(r)
	if err != nil {
		log.Printf("portal storefront csrf resolve: %v", err)
		portalNotFound(w)
		return
	}
	if !auth.ValidateCSRF(expected, r.FormValue(auth.CSRFFormField)) {
		renderForbidden403(w)
		return
	}
	err = st.ApproveStorefrontPrice(r.Context(), cust.ID, tok.BranchID,
		r.PathValue("publicID"), time.Now())
	switch {
	case err == nil:
		setPortalHeaders(w)
		http.Redirect(w, r, "/p/"+r.PathValue("token"), http.StatusSeeOther)
	case errors.Is(err, store.ErrStorefrontNotFound):
		portalNotFound(w)
	case errors.Is(err, store.ErrStorefrontState):
		http.Error(w, "السعر ده مش مستني اعتماد دلوقتي", http.StatusConflict)
	case errors.Is(err, store.ErrValidation):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	default:
		log.Printf("approve storefront price: %v", err)
		portalNotFound(w)
	}
}

// --- Request-scoped page (/r/{token}) ---

// resolveStorefrontToken verifies the {token} path value as a
// request-scoped token and returns the tenant store, the token row,
// its ONE request, the uploads dir and the tenant slug. Every
// failure — malformed, unknown, expired, revoked, wrong purpose,
// internal — is the one generic portal 404, exactly like
// resolvePortalTokenRaw. A portal token never resolves here (separate
// table) and a scoped token never resolves there.
func (s *Server) resolveStorefrontToken(w http.ResponseWriter, r *http.Request) (*store.Store, store.StorefrontToken, store.StorefrontRequest, string, string, bool) {
	raw := r.PathValue("token")
	if !portal.ValidFormat(raw) {
		portalNotFound(w)
		return nil, store.StorefrontToken{}, store.StorefrontRequest{}, "", "", false
	}
	hash := portal.HashToken(raw)

	var st *store.Store
	uploadsDir := s.UploadsDir
	tenantSlug := ""
	if s.Reg == nil {
		st = store.NewStore(s.DB, legacyLimits)
	} else {
		tenantDB, slug, err := s.Reg.StorefrontTokenDB(hash)
		if err != nil {
			log.Printf("storefront token tenant lookup: %v", err)
			portalNotFound(w)
			return nil, store.StorefrontToken{}, store.StorefrontRequest{}, "", "", false
		}
		if tenantDB == nil {
			portalNotFound(w)
			return nil, store.StorefrontToken{}, store.StorefrontRequest{}, "", "", false
		}
		var tenantID int64
		if err := s.Reg.SystemDB().QueryRow(
			"SELECT id FROM tenants WHERE slug = ?", slug,
		).Scan(&tenantID); err != nil {
			log.Printf("storefront token tenant id %q: %v", slug, err)
			portalNotFound(w)
			return nil, store.StorefrontToken{}, store.StorefrontRequest{}, "", "", false
		}
		lim, err := limits.For(s.Reg.SystemDB(), tenantID)
		if err != nil {
			log.Printf("storefront token tenant limits %q: %v", slug, err)
			portalNotFound(w)
			return nil, store.StorefrontToken{}, store.StorefrontRequest{}, "", "", false
		}
		st = store.NewStore(tenantDB, lim)
		dir, err := s.Reg.UploadsDir(slug)
		if err != nil {
			log.Printf("storefront token uploads dir %q: %v", slug, err)
			portalNotFound(w)
			return nil, store.StorefrontToken{}, store.StorefrontRequest{}, "", "", false
		}
		uploadsDir = dir
		tenantSlug = slug
	}

	tok, req, err := st.StorefrontTokenByHash(r.Context(), hash)
	if errors.Is(err, store.ErrStorefrontNotFound) {
		portalNotFound(w)
		return nil, store.StorefrontToken{}, store.StorefrontRequest{}, "", "", false
	}
	if err != nil {
		log.Printf("storefront token lookup: %v", err)
		portalNotFound(w)
		return nil, store.StorefrontToken{}, store.StorefrontRequest{}, "", "", false
	}
	if !portal.VerifyPurpose(raw, tok.TokenHash, tok.Purpose,
		store.StorefrontTokenPurpose, tok.ExpiresAt, tok.RevokedAt, time.Now()) {
		portalNotFound(w)
		return nil, store.StorefrontToken{}, store.StorefrontRequest{}, "", "", false
	}
	if err := st.TouchStorefrontToken(r.Context(), tok.ID); err != nil {
		log.Printf("storefront token touch: %v", err)
	}
	return st, tok, req, uploadsDir, tenantSlug, true
}

type scopedProofRow struct {
	Version      int
	StatusLabel  string
	CustomerNote string
	// Readiness is the warning-only «جاهزية طباعة» summary, shown
	// exactly like the portal proof list: the customer approving
	// the proof on /r/ sees the same warning.
	Readiness   string
	Pending     bool
	DownloadURL string
	DecideURL   string
}

type scopedRequestPage struct {
	PrimaryCSSURL       string
	CurrencySymbol      string
	WorkType            string
	Description         string
	Dimensions          string
	Qty                 int
	Material            string
	Finish              string
	NeededBy            string
	BranchName          string
	StatusLabel         string
	QuotationNumber     string
	QuotationTotal      string
	QuotationValidUntil string
	CanApprovePrice     bool
	PriceApproved       bool
	ApproveURL          string
	InvoiceNumber       string
	PayNote             string
	Proofs              []scopedProofRow
	CSRFToken           string
}

// StorefrontRequestPage serves GET /r/{token}: exactly this one
// request — status, quote + price approval, its order's proofs, pay
// note. No customer name/phone, no history: the submitter proved no
// identity, so the page must not confirm whose phone was typed.
func (s *Server) StorefrontRequestPage(w http.ResponseWriter, r *http.Request) {
	st, tok, req, _, _, ok := s.resolveStorefrontToken(w, r)
	if !ok {
		return
	}
	proofs, err := st.ScopedProofs(r.Context(), req.ID, tok.BranchID)
	if err != nil {
		log.Printf("scoped proofs: %v", err)
		portalNotFound(w)
		return
	}
	page := scopedRequestPage{
		PrimaryCSSURL:  "/r/" + r.PathValue("token") + "/primary.css",
		CurrencySymbol: currencySymbolFor(r, st),
		WorkType:       req.WorkType, Description: req.Description,
		Dimensions: req.Dimensions, Qty: req.Qty, Material: req.Material,
		Finish: req.Finish, NeededBy: req.NeededBy, BranchName: req.BranchName,
		StatusLabel:         storefrontStatusLabel(req.Status),
		QuotationNumber:     req.QuotationNumber,
		QuotationValidUntil: req.QuotationValidUntil,
		CanApprovePrice: req.Status == store.StorefrontStatusPriced &&
			req.PriceApprovedAt == "",
		PriceApproved: req.PriceApprovedAt != "",
		ApproveURL:    "/r/" + r.PathValue("token") + "/approve-price",
		InvoiceNumber: req.InvoiceNumber,
		CSRFToken:     s.portalCSRFToken(w, r),
	}
	if req.QuotationID > 0 {
		page.QuotationTotal = req.QuotationTotal.String()
	}
	switch {
	case req.Status == store.StorefrontStatusConverted:
		page.PayNote = "الدفع في المحل أو تحويل بنكي — تواصل مع المطبعة لإتمام الدفع."
	case req.Status == store.StorefrontStatusPriced &&
		req.PriceApprovedAt != "" && req.LatestProofStatus == store.ProofStatusApproved:
		page.PayNote = "اعتمدت السعر والبروفة — المطبعة هتحوّل طلبك لفاتورة وأمر شغل، والدفع في المحل أو تحويل بنكي."
	}
	for _, proof := range proofs {
		page.Proofs = append(page.Proofs, scopedProofRow{
			Version:      proof.Version,
			StatusLabel:  proofStatusLabel(proof.Status),
			CustomerNote: proof.CustomerNote,
			Readiness:    proof.Readiness,
			Pending:      proof.Status == store.ProofStatusPending,
			DownloadURL:  "/r/" + r.PathValue("token") + "/proofs/" + proof.PublicID,
			DecideURL:    "/r/" + r.PathValue("token") + "/proofs/" + proof.PublicID + "/decide",
		})
	}
	setPortalHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = storefrontRequestTemplate.Execute(w, page)
}

// scopedCSRF re-checks the double-submit token inline, like the
// portal POSTs. ok=false means the response is already written.
func (s *Server) scopedCSRF(w http.ResponseWriter, r *http.Request) bool {
	expected, err := s.expectedCSRFToken(r)
	if err != nil {
		log.Printf("scoped csrf resolve: %v", err)
		portalNotFound(w)
		return false
	}
	if !auth.ValidateCSRF(expected, r.FormValue(auth.CSRFFormField)) {
		renderForbidden403(w)
		return false
	}
	return true
}

// StorefrontScopedApprovePrice serves POST /r/{token}/approve-price:
// approve THIS request's quotation total. Wrong state is 409,
// expired quote 422, dead token the generic 404.
func (s *Server) StorefrontScopedApprovePrice(w http.ResponseWriter, r *http.Request) {
	st, tok, req, _, _, ok := s.resolveStorefrontToken(w, r)
	if !ok {
		return
	}
	if !s.scopedCSRF(w, r) {
		return
	}
	err := st.ApproveStorefrontPriceScoped(r.Context(), req.ID, tok.BranchID, time.Now())
	switch {
	case err == nil:
		setPortalHeaders(w)
		http.Redirect(w, r, "/r/"+r.PathValue("token"), http.StatusSeeOther)
	case errors.Is(err, store.ErrStorefrontNotFound):
		portalNotFound(w)
	case errors.Is(err, store.ErrStorefrontState):
		http.Error(w, "السعر ده مش مستني اعتماد دلوقتي", http.StatusConflict)
	case errors.Is(err, store.ErrValidation):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	default:
		log.Printf("scoped approve price: %v", err)
		portalNotFound(w)
	}
}

// StorefrontScopedProofDownload serves
// GET /r/{token}/proofs/{publicID}: this request's order's proof
// file only; anything else is the generic 404.
func (s *Server) StorefrontScopedProofDownload(w http.ResponseWriter, r *http.Request) {
	st, tok, req, dir, _, ok := s.resolveStorefrontToken(w, r)
	if !ok {
		return
	}
	proof, err := st.ScopedProofFile(r.Context(), req.ID, tok.BranchID, r.PathValue("publicID"))
	if errors.Is(err, store.ErrProofNotFound) {
		portalNotFound(w)
		return
	}
	if err != nil {
		log.Printf("scoped proof file: %v", err)
		portalNotFound(w)
		return
	}
	setPortalHeaders(w)
	serveStoredFile(w, dir, proof.FilePath, proof.PublicID)
}

// StorefrontScopedProofDecide serves
// POST /r/{token}/proofs/{publicID}/decide: decide this request's
// order's proof only (PortalProofDecide's scoped twin).
func (s *Server) StorefrontScopedProofDecide(w http.ResponseWriter, r *http.Request) {
	st, tok, req, _, slug, ok := s.resolveStorefrontToken(w, r)
	if !ok {
		return
	}
	if !s.scopedCSRF(w, r) {
		return
	}
	var approved bool
	switch r.FormValue("decision") {
	case "approve":
		approved = true
	case "reject":
		approved = false
	default:
		http.Error(w, "اختار اعتماد أو رفض", http.StatusUnprocessableEntity)
		return
	}
	proof, err := st.DecideProofScoped(r.Context(), req.ID, tok.BranchID,
		r.PathValue("publicID"), approved, r.FormValue("note"), time.Now())
	switch {
	case err == nil:
		if approved && proof.OrderPublicID != "" && proof.OrderStage != "" {
			s.liveHub().Publish(slug, live.Event{
				OrderPublicID: proof.OrderPublicID,
				Stage:         proof.OrderStage,
				At:            time.Now().UTC().Format(time.RFC3339),
			})
		}
		setPortalHeaders(w)
		http.Redirect(w, r, "/r/"+r.PathValue("token"), http.StatusSeeOther)
	case errors.Is(err, store.ErrProofNotFound):
		portalNotFound(w)
	case errors.Is(err, store.ErrProofNoteRequired):
		http.Error(w, store.ErrProofNoteRequired.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, store.ErrValidation):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, store.ErrProofAlreadyDecided):
		http.Error(w, store.ErrProofAlreadyDecided.Error(), http.StatusConflict)
	default:
		log.Printf("scoped decide proof: %v", err)
		portalNotFound(w)
	}
}
