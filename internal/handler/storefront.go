// Storefront + custom request (EgyPrint item 2).
//
// Public surface (no account):
//   - GET  /shop/{slug}          tenant storefront + custom-request form
//   - POST /shop/{slug}/request  submit a custom-print request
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
// (double-submit pf_csrf cookie, re-checked inline) -> honeypot
// field (filled = silently dropped behind a plain thanks page) ->
// per-IP+slug rate limit (default 10 submissions/hour, in memory,
// RemoteAddr only — X-Forwarded-For is never trusted) -> full
// server-side validation (store.ValidateStorefrontInput) BEFORE any
// file is stored -> the existing Task 34/35 upload pipeline for the
// optional design file (allowlist + magic bytes + SVG sanitising +
// per-file cap + tenant storage quota, receiveFile). A successful
// submit finds/creates the customer by WhatsApp mobile and issues
// them a fresh all-branches portal link (IssuePortalToken — issuing
// supersedes their previous all-branches link, which the thanks
// page says out loud), so price/proof approval reuses the F1/F2
// portal with no account and no new credential type.
//
// Staff surface (auth + CSRF + branch scope):
//   - GET  /storefront-requests                        inbox (storefront.view)
//   - POST /storefront-requests/{publicID}/price       price + assign branch (storefront.manage)
//   - POST /storefront-requests/{publicID}/reject      refuse a new request (storefront.manage)
//   - POST /storefront-requests/{publicID}/convert     finalise after approvals (storefront.manage)
//   - GET  /storefront-requests/{publicID}/file        customer file download (storefront.view)
//   - POST /p/{token}/storefront/{publicID}/approve-price  customer approves the price
//
// No online payment gateway: after conversion the portal shows a
// pay-at-shop / bank-transfer note and staff record payment on the
// invoice with the existing payments flow.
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
	"printflow-go/internal/middleware"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var (
	shopTemplate               = template.Must(template.New("shop").Parse(templates.ShopHTML))
	storefrontRequestsTemplate = template.Must(template.New("storefront_requests").Parse(templates.StorefrontRequestsHTML))
)

// defaultStorefrontRateLimit is the public-submit budget per
// IP+slug per hour when Server.StorefrontRateLimit is unset.
const defaultStorefrontRateLimit = 10

const storefrontRateWindow = time.Hour

type shopPage struct {
	ShopName        string
	Slug            string
	Branches        []store.Branch
	WorkTypes       []string
	CSRFToken       string
	Error           string
	Done            bool
	PortalURL       string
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
}

// resolveShopTenant resolves the {slug} path value to that tenant's
// upload context + display name. Every failure — unknown, suspended,
// malformed slug, internal error — writes the one generic 404, so
// the storefront is not a tenant-existence oracle beyond "this shop
// URL works or it does not".
func (s *Server) resolveShopTenant(w http.ResponseWriter, r *http.Request) (uploadContext, string, bool) {
	slug := r.PathValue("slug")
	if s.Reg == nil {
		return uploadContext{
			st: store.NewStore(s.DB, legacyLimits), sqldb: s.DB,
			lim: legacyLimits, dir: s.UploadsDir,
		}, "المطبعة", true
	}
	var tenantID int64
	var name string
	err := s.Reg.SystemDB().QueryRowContext(r.Context(),
		"SELECT id, name FROM tenants WHERE slug = ? AND status = 'active'", slug,
	).Scan(&tenantID, &name)
	if err != nil {
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return uploadContext{}, "", false
	}
	tenantDB, err := s.Reg.DB(slug)
	if err != nil {
		log.Printf("shop tenant db %q: %v", slug, err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return uploadContext{}, "", false
	}
	lim, err := limits.For(s.Reg.SystemDB(), tenantID)
	if err != nil {
		log.Printf("shop tenant limits %q: %v", slug, err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return uploadContext{}, "", false
	}
	dir, err := s.Reg.UploadsDir(slug)
	if err != nil {
		log.Printf("shop uploads dir %q: %v", slug, err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return uploadContext{}, "", false
	}
	return uploadContext{
		st: store.NewStore(tenantDB, lim), sqldb: tenantDB, lim: lim, dir: dir,
	}, name, true
}

func (s *Server) renderShop(w http.ResponseWriter, r *http.Request, uc uploadContext, shopName string, status int, page shopPage) {
	branches, err := uc.st.ListBranches(r.Context())
	if err != nil {
		log.Printf("shop branches: %v", err)
		middleware.WriteErrorPage(w, http.StatusNotFound)
		return
	}
	page.ShopName = shopName
	page.Slug = r.PathValue("slug")
	page.Branches = branches
	page.WorkTypes = store.StorefrontWorkTypes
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
	uc, shopName, ok := s.resolveShopTenant(w, r)
	if !ok {
		return
	}
	s.renderShop(w, r, uc, shopName, http.StatusOK, shopPage{})
}

// storefrontRateLimited records one public-submit attempt for
// slug+IP and reports whether it exceeds the hourly budget. The map
// is pruned on every call and keys are deleted when their window
// empties, so it cannot grow without bound beyond live submitters.
func (s *Server) storefrontRateLimited(r *http.Request, slug string) bool {
	limit := s.StorefrontRateLimit
	if limit <= 0 {
		limit = defaultStorefrontRateLimit
	}
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	key := slug + "|" + ip
	now := time.Now()
	s.storefrontMu.Lock()
	defer s.storefrontMu.Unlock()
	if s.storefrontHits == nil {
		s.storefrontHits = make(map[string][]time.Time)
	}
	cutoff := now.Add(-storefrontRateWindow)
	hits := s.storefrontHits[key][:0]
	for _, at := range s.storefrontHits[key] {
		if at.After(cutoff) {
			hits = append(hits, at)
		}
	}
	if len(hits) >= limit {
		s.storefrontHits[key] = hits
		return true
	}
	s.storefrontHits[key] = append(hits, now)
	return false
}

// ShopRequestCreate serves POST /shop/{slug}/request.
func (s *Server) ShopRequestCreate(w http.ResponseWriter, r *http.Request) {
	uc, shopName, ok := s.resolveShopTenant(w, r)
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
	// submission silently behind the plain thanks page (no portal
	// link — nothing was created).
	if strings.TrimSpace(r.FormValue("website")) != "" {
		s.renderShop(w, r, uc, shopName, http.StatusOK, shopPage{Done: true})
		return
	}
	if s.storefrontRateLimited(r, r.PathValue("slug")) {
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
		FormNeededBy: r.FormValue("needed_by"),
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
	}
	// Validate before any file bytes are stored.
	if _, err := store.ValidateStorefrontInput(in); err != nil {
		form.Error = err.Error()
		s.renderShop(w, r, uc, shopName, http.StatusUnprocessableEntity, form)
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

	var req store.StorefrontRequest
	var cust store.Customer
	create := func() error {
		var err error
		req, cust, err = uc.st.CreateStorefrontRequest(r.Context(), in)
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
		_, refusal := s.receiveFile(r, uc, false, func(f receivedFile) error {
			in.FileStoredName = f.StoredName
			in.FileOriginalName = f.OriginalName
			in.FileExt = f.Ext
			in.FileSizeBytes = f.SizeBytes
			return create()
		})
		if refusal != nil {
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

	// Fresh all-branches portal link for this customer (supersedes
	// their previous all-branches link — the thanks page says so).
	// A failure here never loses the request: staff follow up on
	// WhatsApp and can re-issue from the customer profile.
	portalURL := ""
	if raw, _, err := uc.st.IssuePortalToken(r.Context(), cust.ID, 0, 0, req.BranchID); err != nil {
		log.Printf("issue storefront portal token: %v", err)
	} else {
		portalURL = "/p/" + raw
	}
	s.renderShop(w, r, uc, shopName, http.StatusOK, shopPage{Done: true, PortalURL: portalURL})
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
}

type storefrontInboxPage struct {
	Error             string
	Notice            string
	Requests          []storefrontRow
	CSRFToken         string
	DefaultValidUntil string
}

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

func (s *Server) renderStorefrontInbox(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, errMsg, notice string) {
	requests, err := st.ListStorefrontRequests(r.Context(), sc)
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
	page := storefrontInboxPage{
		Error: errMsg, Notice: notice, CSRFToken: token,
		DefaultValidUntil: time.Now().AddDate(0, 0, 14).Format("2006-01-02"),
	}
	for _, req := range requests {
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
		page.Requests = append(page.Requests, row)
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
		s.renderStorefrontInbox(w, r, st, sc, http.StatusOK, "", "")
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
		switch {
		case err == nil:
			http.Redirect(w, r, "/storefront-requests", http.StatusSeeOther)
		case errors.Is(err, store.ErrStorefrontNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, store.ErrStorefrontState):
			s.renderStorefrontInbox(w, r, st, sc, http.StatusUnprocessableEntity,
				"الخطوة دي مش متاحة لحالة الطلب دلوقتي — التحويل محتاج اعتماد العميل للسعر واعتماد آخر بروفة الأول", "")
		case errors.Is(err, store.ErrValidation) || limits.IsLimitError(err):
			s.renderStorefrontInbox(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), "")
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
