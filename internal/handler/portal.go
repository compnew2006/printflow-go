// Customer portal (Stage 10, Task F1): GET /p/{token} and
// GET /p/{token}/invoices/{publicID} are the no-login customer
// surface; POST /customers/{publicID}/portal-token[/{id}/revoke] is
// the management issue/revoke surface.
//
// Security shape:
//   - The token is 32 random bytes hex; only its SHA-256 hash is
//     stored (migration 030), purpose pinned to 'portal', 30-day
//     expiry, reusable until expiry/revoke/supersede. Verification
//     is portal.Verify (constant-time hash compare).
//   - EVERY dead-token case — malformed, unknown, tampered, expired,
//     revoked, superseded, foreign customer, foreign branch, draft
//     invoice — renders the one generic Arabic 404 page
//     (middleware.WriteErrorPage), byte-identical, so the portal is
//     not an existence oracle. Internal failures on the portal
//     surface also fail closed to that same 404 (logged server-side):
//     a 500 here would distinguish "token exists, DB broke" from
//     "no such token".
//   - Registry mode resolves the tenant from the token hash alone
//     (Registry.PortalTokenDB, the SessionDB scan pattern); the
//     customer and branch scope come from the token row, never from
//     the request. No session is read or set on the portal surface.
//   - Issue/revoke require auth + CSRF + the customers.portal
//     permission (checked before the customer lookup, so existence
//     is not probed), and are branch-scoped: a non-cross issuer's
//     token shows only their branch; only branches.cross issues an
//     all-branches token or revokes one.
//   - The raw token renders exactly once, in the issue response
//     (no-store, never in a redirect URL, never logged).
//
// Residual risk (accepted, fix round F1): the unauthenticated
// surface has no per-IP rate limit. The login lockout pattern
// (5 failures/15 min per slug+login+IP) does not transfer: a portal
// token is 256 bits of randomness, so guessing is infeasible with or
// without throttling, while a 5-strike IP lockout would lock real
// customers behind shared NATs out after a few dead-link clicks, and
// a distinct 429 would break the byte-identical generic 404. What
// remains is read amplification: a well-formed unknown token costs
// one indexed hash lookup per active tenant DB in registry mode
// (malformed tokens are rejected before any DB work), and response
// timing differs between malformed/unknown/live — useless for
// guessing a 256-bit token, but a volumetric scan still costs DB
// reads. last_used_at writes are throttled to one per token per
// hour (store.TouchPortalToken) so a live link cannot force a write
// per request. If scan volume ever matters, the fix is a reverse-
// proxy / edge rate limit on /p/*, not an in-app lockout. Held
// connections are bounded separately (Task F10 fix round): the live
// /events?portal_token= stream is capped per token
// (maxPortalStreamsPerToken concurrent streams, excess gets the
// same generic 404 and the client falls back to polling), so one
// valid link cannot hold unlimited goroutines/tickers/connections
// or force unbounded heartbeat DB queries — that is a per-token
// bound, not a global or per-IP one. Note reverse-proxy access
// logs will record the /events?portal_token= query string (like
// the /p/<token> path): treat portal URLs as credentials in log
// handling.
package handler

import (
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"
	"sync"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
	"printflow-go/internal/middleware"
	"printflow-go/internal/portal"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var (
	portalTemplate        = template.Must(template.New("portal").Parse(templates.PortalHTML))
	portalInvoiceTemplate = template.Must(template.New("portal_invoice").Parse(templates.PortalInvoiceHTML))
	portalLinkTemplate    = template.Must(template.New("portal_link").Parse(templates.PortalLinkHTML))
)

type portalQuoteRow struct {
	Number     string
	Status     string
	Total      string
	ValidUntil string
}

type portalInvoiceRow struct {
	Number string
	Status string
	Grand  string
	Symbol string // invoice-currency symbol; Paid/Balance are base
	// Pay state (Task F4), the customer's own invoice only.
	PayStatus string
	Paid      string
	Balance   string
	CreatedAt string
	URL       string
}

type portalJobRow struct {
	PublicID       string
	InvoiceNumber  string
	Stage          string
	CanonicalStage string
	StageClass     string
	DueDate        string
	Ready          bool
}

type portalProofRow struct {
	Version      int
	StatusLabel  string
	CustomerNote string
	// Readiness is the warning-only «جاهزية طباعة» summary, shown
	// before the approve/reject buttons; it never blocks either.
	Readiness     string
	InvoiceNumber string
	Pending       bool
	DownloadURL   string
	DecideURL     string
}

type portalShipmentRow struct {
	InvoiceNumber string
	MethodLabel   string
	TrackingNo    string
	StatusLabel   string
}

type portalStorefrontRow struct {
	WorkType            string
	Description         string
	Dimensions          string
	Qty                 int
	NeededBy            string
	StatusLabel         string
	QuotationNumber     string
	QuotationTotal      string
	QuotationValidUntil string
	CanApprovePrice     bool
	PriceApproved       bool
	ApproveURL          string
	PayNote             string
}

type portalPage struct {
	orgHeader
	CustomerName       string
	StorefrontRequests []portalStorefrontRow
	Quotes             []portalQuoteRow
	Proofs             []portalProofRow
	Invoices           []portalInvoiceRow
	Jobs               []portalJobRow
	Shipments          []portalShipmentRow
	CSRFToken          string
}

type portalInvoiceLineRow struct {
	Label     string
	Qty       int
	UnitPrice string
	Total     string
}

type portalInvoicePage struct {
	PaidSymbol string
	orgHeader
	Number       string
	CustomerName string
	Status       string
	CreatedAt    string
	Lines        []portalInvoiceLineRow
	// Totals (D5): Gross before discount, Discount at DiscountPct,
	// Subtotal = net after discount.
	Gross       string
	Discount    string
	DiscountPct int
	Subtotal    string
	VAT         string
	VATPercent  string
	// Fee is the stored POS surcharge, "" when none.
	Fee   string
	Grand string
	// Pay state (Task F4).
	PayStatus string
	Paid      string
	Balance   string
	BackURL   string
}

type portalLinkPage struct {
	CustomerName string
	PortalURL    string
	ExpiresAt    string
	ScopeNote    string
	ProfileURL   string
}

// portalNotFound writes the one generic 404 every dead/foreign
// portal case gets, with the portal's no-store/noindex headers so
// even the headers are identical across cases.
func portalNotFound(w http.ResponseWriter) {
	setPortalHeaders(w)
	middleware.WriteErrorPage(w, http.StatusNotFound)
}

// setPortalHeaders keeps portal responses out of caches and indexes:
// the URL itself is a credential.
func setPortalHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
}

// resolvePortalToken verifies the {token} path value; see
// resolvePortalTokenRaw.
func (s *Server) resolvePortalToken(w http.ResponseWriter, r *http.Request) (*store.Store, store.PortalToken, store.Customer, string, string, bool) {
	return s.resolvePortalTokenRaw(w, r, r.PathValue("token"))
}

// resolvePortalTokenRaw verifies one raw portal token (path value on
// /p/{token}/…, query value on the live /events subscription, Task
// F10) and returns the tenant store, the token row, its customer,
// the tenant uploads directory (proof downloads, Task F2; "" in
// legacy mode without UploadsDir configured — serveStoredFile then
// 404s) and the tenant slug ("" in legacy mode; the live hub key).
// ok=false means the generic 404 has already been written — for
// every failure reason, including internal ones (logged, fail
// closed).
func (s *Server) resolvePortalTokenRaw(w http.ResponseWriter, r *http.Request, raw string) (*store.Store, store.PortalToken, store.Customer, string, string, bool) {
	if !portal.ValidFormat(raw) {
		portalNotFound(w)
		return nil, store.PortalToken{}, store.Customer{}, "", "", false
	}
	hash := portal.HashToken(raw)

	var st *store.Store
	uploadsDir := s.UploadsDir
	tenantSlug := ""
	if s.Reg == nil {
		st = store.NewStore(s.DB, legacyLimits)
	} else {
		tenantDB, slug, err := s.Reg.PortalTokenDB(hash)
		if err != nil {
			log.Printf("portal tenant lookup: %v", err)
			portalNotFound(w)
			return nil, store.PortalToken{}, store.Customer{}, "", "", false
		}
		if tenantDB == nil {
			portalNotFound(w)
			return nil, store.PortalToken{}, store.Customer{}, "", "", false
		}
		var tenantID int64
		if err := s.Reg.SystemDB().QueryRow(
			"SELECT id FROM tenants WHERE slug = ?", slug,
		).Scan(&tenantID); err != nil {
			log.Printf("portal tenant id %q: %v", slug, err)
			portalNotFound(w)
			return nil, store.PortalToken{}, store.Customer{}, "", "", false
		}
		lim, err := limits.For(s.Reg.SystemDB(), tenantID)
		if err != nil {
			log.Printf("portal tenant limits %q: %v", slug, err)
			portalNotFound(w)
			return nil, store.PortalToken{}, store.Customer{}, "", "", false
		}
		st = store.NewStore(tenantDB, lim)
		dir, err := s.Reg.UploadsDir(slug)
		if err != nil {
			log.Printf("portal uploads dir %q: %v", slug, err)
			portalNotFound(w)
			return nil, store.PortalToken{}, store.Customer{}, "", "", false
		}
		uploadsDir = dir
		tenantSlug = slug
	}

	tok, cust, err := st.PortalTokenByHash(r.Context(), hash)
	if errors.Is(err, store.ErrPortalTokenNotFound) {
		portalNotFound(w)
		return nil, store.PortalToken{}, store.Customer{}, "", "", false
	}
	if err != nil {
		log.Printf("portal token lookup: %v", err)
		portalNotFound(w)
		return nil, store.PortalToken{}, store.Customer{}, "", "", false
	}
	if !portal.Verify(raw, tok.TokenHash, tok.Purpose, tok.ExpiresAt, tok.RevokedAt, time.Now()) {
		portalNotFound(w)
		return nil, store.PortalToken{}, store.Customer{}, "", "", false
	}
	if err := st.TouchPortalToken(r.Context(), tok.ID); err != nil {
		log.Printf("portal token touch: %v", err)
	}
	return st, tok, cust, uploadsDir, tenantSlug, true
}

// PortalPage serves GET /p/{token}: that customer's quotes, proofs
// (approve/reject, Task F2), finalised invoices and in-production
// jobs — nothing else, no other customer, no admin data.
func (s *Server) PortalPage(w http.ResponseWriter, r *http.Request) {
	st, tok, cust, _, _, ok := s.resolvePortalToken(w, r)
	if !ok {
		return
	}
	data, err := st.PortalDataFor(r.Context(), cust.ID, tok.BranchID)
	if err != nil {
		log.Printf("portal data: %v", err)
		portalNotFound(w)
		return
	}
	proofs, err := st.PortalProofs(r.Context(), cust.ID, tok.BranchID)
	if err != nil {
		log.Printf("portal proofs: %v", err)
		portalNotFound(w)
		return
	}
	storefrontRequests, err := st.PortalStorefrontRequests(r.Context(), cust.ID, tok.BranchID)
	if err != nil {
		log.Printf("portal storefront requests: %v", err)
		portalNotFound(w)
		return
	}
	shipments, err := st.PortalShipments(r.Context(), cust.ID, tok.BranchID)
	if err != nil {
		log.Printf("portal shipments: %v", err)
		portalNotFound(w)
		return
	}
	today := time.Now().Format("2006-01-02")
	page := portalPage{orgHeader: loadOrgHeader(r, st, "/p/"+r.PathValue("token")+"/logo"), CustomerName: cust.Name, CSRFToken: s.portalCSRFToken(w, r)}
	for _, req := range storefrontRequests {
		row := portalStorefrontRow{
			WorkType: req.WorkType, Description: req.Description,
			Dimensions: req.Dimensions, Qty: req.Qty, NeededBy: req.NeededBy,
			StatusLabel:         storefrontStatusLabel(req.Status),
			QuotationNumber:     req.QuotationNumber,
			QuotationValidUntil: req.QuotationValidUntil,
			CanApprovePrice: req.Status == store.StorefrontStatusPriced &&
				req.PriceApprovedAt == "",
			PriceApproved: req.PriceApprovedAt != "",
			ApproveURL: "/p/" + r.PathValue("token") + "/storefront/" +
				req.PublicID + "/approve-price",
		}
		if req.QuotationID > 0 {
			row.QuotationTotal = req.QuotationTotal.String()
		}
		switch {
		case req.Status == store.StorefrontStatusConverted:
			row.PayNote = "الدفع في المحل أو تحويل بنكي — تواصل مع المطبعة لإتمام الدفع."
		case req.Status == store.StorefrontStatusPriced &&
			req.PriceApprovedAt != "" && req.LatestProofStatus == store.ProofStatusApproved:
			row.PayNote = "اعتمدت السعر والبروفة — المطبعة هتحوّل طلبك لفاتورة وأمر شغل، والدفع في المحل أو تحويل بنكي."
		}
		page.StorefrontRequests = append(page.StorefrontRequests, row)
	}
	for _, proof := range proofs {
		page.Proofs = append(page.Proofs, portalProofRow{
			Version: proof.Version, StatusLabel: proofStatusLabel(proof.Status),
			CustomerNote: proof.CustomerNote, Readiness: proof.Readiness,
			InvoiceNumber: proof.InvoiceNumber,
			Pending:       proof.Status == store.ProofStatusPending,
			DownloadURL:   "/p/" + r.PathValue("token") + "/proofs/" + proof.PublicID,
			DecideURL:     "/p/" + r.PathValue("token") + "/proofs/" + proof.PublicID + "/decide",
		})
	}
	for _, q := range data.Quotes {
		page.Quotes = append(page.Quotes, portalQuoteRow{
			Number: q.Number, Status: q.DisplayStatus(today),
			Total: q.Total.String(), ValidUntil: q.ValidUntil,
		})
	}
	for _, inv := range data.Invoices {
		page.Invoices = append(page.Invoices, portalInvoiceRow{
			Number: inv.Number, Status: "مقفولة",
			Grand:     inv.Grand.String(),
			Symbol:    invoiceSymbol(r, st, inv.CurrencyCode, page.CurrencySymbol),
			PayStatus: store.PayStatusLabel(inv.PayStatus),
			Paid:      inv.Paid.String(), Balance: inv.Balance.String(),
			CreatedAt: formatInvoiceDate(inv.CreatedAt),
			URL:       "/p/" + r.PathValue("token") + "/invoices/" + inv.PublicID,
		})
	}
	for _, job := range data.Jobs {
		page.Jobs = append(page.Jobs, portalJobRow{
			PublicID: job.PublicID, InvoiceNumber: job.InvoiceNumber,
			Stage: job.Stage, CanonicalStage: job.CanonicalStage,
			StageClass: stageBadgeClass(job.StageColour),
			DueDate:    job.DueDate, Ready: job.Ready,
		})
	}
	for _, sh := range shipments {
		page.Shipments = append(page.Shipments, portalShipmentRow{
			InvoiceNumber: sh.InvoiceNumber,
			MethodLabel:   store.ShipmentMethodLabel(sh.Method),
			TrackingNo:    sh.TrackingNo,
			StatusLabel:   store.ShipmentStatusLabel(sh.Status),
		})
	}
	setPortalHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = portalTemplate.Execute(w, page)
}

// PortalInvoicePage serves GET /p/{token}/invoices/{publicID}: one
// of the token customer's finalised invoices. A foreign, draft,
// out-of-branch or unknown invoice is the generic 404.
func (s *Server) PortalInvoicePage(w http.ResponseWriter, r *http.Request) {
	st, tok, cust, _, _, ok := s.resolvePortalToken(w, r)
	if !ok {
		return
	}
	inv, lines, err := st.PortalInvoiceDetail(r.Context(), cust.ID, tok.BranchID, r.PathValue("publicID"))
	if errors.Is(err, store.ErrInvoiceNotFound) {
		portalNotFound(w)
		return
	}
	if err != nil {
		log.Printf("portal invoice detail: %v", err)
		portalNotFound(w)
		return
	}
	page := portalInvoicePage{
		orgHeader: loadOrgHeader(r, st, "/p/"+r.PathValue("token")+"/logo"),
		Number:    inv.Number, CustomerName: cust.Name, Status: "مقفولة",
		CreatedAt: formatInvoiceDate(inv.CreatedAt),
		Gross:     inv.Gross.String(), Discount: inv.Discount.String(),
		DiscountPct: inv.DiscountPct,
		Subtotal:    inv.Subtotal.String(), VAT: inv.VAT.String(), VATPercent: vatPercentLabel(inv.VATBps),
		Grand:     inv.Grand.String(),
		PayStatus: store.PayStatusLabel(inv.PayStatus),
		Paid:      inv.Paid.String(), Balance: inv.Balance.String(),
		BackURL: "/p/" + r.PathValue("token"),
	}
	page.PaidSymbol = page.CurrencySymbol
	page.CurrencySymbol = invoiceSymbol(r, st, inv.CurrencyCode, page.CurrencySymbol)
	if inv.Fee > 0 {
		page.Fee = inv.Fee.String()
	}
	for _, line := range lines {
		page.Lines = append(page.Lines, portalInvoiceLineRow{
			Label: line.Label, Qty: line.Qty,
			UnitPrice: line.UnitPrice.String(), Total: line.Total.String(),
		})
	}
	setPortalHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = portalInvoiceTemplate.Execute(w, page)
}

// portalStatusFragmentTemplate renders the live portal stage cell
// (Task F10): exactly the markup portal.html's job row holds, so the
// shared live.js client swaps it in verbatim — stage badge plus the
// ready note, escaped, colour as a CSS class (CSP), no money.
var portalStatusFragmentTemplate = template.Must(template.New("portal-status-fragment").Parse(
	`<span class="stage {{.StageClass}}" data-stage="{{.CanonicalStage}}">{{.Stage}}</span>{{if .Ready}} — جاهز للاستلام{{end}}`,
))

type portalStatusFragment struct {
	Stage          string
	CanonicalStage string
	StageClass     string
	Ready          bool
}

// PortalOrderStatusFragment serves
// GET /p/{token}/orders/{publicID}/status-fragment (Task F10): the
// current stage of one of the token customer's own orders, re-read
// by the live client on each SSE event and by its 15s polling
// fallback. A foreign, out-of-branch or unknown order — or a dead
// token — is the one generic portal 404.
func (s *Server) PortalOrderStatusFragment(w http.ResponseWriter, r *http.Request) {
	st, tok, cust, _, _, ok := s.resolvePortalToken(w, r)
	if !ok {
		return
	}
	status, err := st.PortalOrderStatus(r.Context(), cust.ID, tok.BranchID, r.PathValue("publicID"))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("portal order status fragment: %v", err)
		}
		portalNotFound(w)
		return
	}
	setPortalHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = portalStatusFragmentTemplate.Execute(w, portalStatusFragment{
		Stage:          status.Stage,
		CanonicalStage: status.CanonicalStage,
		StageClass:     stageBadgeClass(status.StageColour),
		Ready:          status.Ready,
	})
}

// resolvePortalLiveOrder is the gate for the token-scoped SSE
// subscription (Task F10, GET /events?order=…&portal_token=…): the
// token must be live and the order must be that customer's own,
// inside the token's branch scope. Every failure — dead/tampered/
// foreign token, foreign/unknown order — writes the one generic
// portal 404 and returns ok=false: no stream, no events, no oracle.
// On success it returns the tenant slug (the hub key, from the token
// resolution only, never the request) and a stillValid probe the
// stream re-checks on every heartbeat, so revoking or expiring the
// token closes an already-open stream instead of letting it receive
// stage events forever. The probe re-reads the token row without
// touching last_used_at (no write per heartbeat).
func (s *Server) resolvePortalLiveOrder(w http.ResponseWriter, r *http.Request, rawToken, orderID string) (string, func() bool, bool) {
	if orderID == "" {
		// No tenant feed for customers: a portal subscription names
		// exactly one of the customer's own orders.
		portalNotFound(w)
		return "", nil, false
	}
	st, tok, cust, _, slug, ok := s.resolvePortalTokenRaw(w, r, rawToken)
	if !ok {
		return "", nil, false
	}
	if _, err := st.PortalOrderStatus(r.Context(), cust.ID, tok.BranchID, orderID); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("portal live order gate: %v", err)
		}
		portalNotFound(w)
		return "", nil, false
	}
	hash := portal.HashToken(rawToken)
	stillValid := func() bool {
		row, _, err := st.PortalTokenByHash(r.Context(), hash)
		return err == nil && row.ID == tok.ID &&
			portal.Verify(rawToken, row.TokenHash, row.Purpose, row.ExpiresAt, row.RevokedAt, time.Now())
	}
	return slug, stillValid, true
}

// maxPortalStreamsPerToken bounds the concurrent live SSE streams
// one portal token may hold (Task F10 fix round). Every held stream
// costs a goroutine, a heartbeat ticker, a connection and one DB
// query per heartbeat (the stillValid re-validation), so without a
// server-side bound anyone holding one valid link could open
// unlimited streams. 16 is well above the client's own 4-row cap,
// leaving room for the same link open in several tabs/devices,
// while still bounding what one link can hold. Excess requests get
// the same generic portal 404 as a dead token — no distinguishable
// response — and the client already falls back to polling.
const maxPortalStreamsPerToken = 16

// acquirePortalStream claims one of the token's concurrent-stream
// slots, keyed by the token HASH (the raw token is never stored or
// logged). ok=false means the token is already at the cap; the
// caller answers the generic portal 404 and opens no stream. The
// returned release frees the slot exactly once (idempotent) and
// deletes the counter at zero so the map cannot leak entries; the
// caller defers it for the life of the stream, so disconnect or
// stream close always decrements.
func (s *Server) acquirePortalStream(tokenHash string) (release func(), ok bool) {
	s.portalStreamsMu.Lock()
	defer s.portalStreamsMu.Unlock()
	if s.portalStreams == nil {
		s.portalStreams = make(map[string]int)
	}
	if s.portalStreams[tokenHash] >= maxPortalStreamsPerToken {
		return nil, false
	}
	s.portalStreams[tokenHash]++
	var once sync.Once
	return func() {
		once.Do(func() {
			s.portalStreamsMu.Lock()
			defer s.portalStreamsMu.Unlock()
			if s.portalStreams[tokenHash] <= 1 {
				delete(s.portalStreams, tokenHash)
			} else {
				s.portalStreams[tokenHash]--
			}
		})
	}, true
}

// portalManagementStore is the shared gate for issue/revoke: auth
// (RequireAuth at the call site), CSRF, tenant store, then the
// customers.portal permission — before any customer lookup, so a
// user without the switch cannot probe which customers exist.
func (s *Server) portalManagementStore(w http.ResponseWriter, r *http.Request) (*store.Store, store.BranchScope, bool) {
	if !s.checkCustomerCSRF(w, r) {
		return nil, store.BranchScope{}, false
	}
	st, sqldb, ok := s.customerStore(w, r)
	if !ok {
		return nil, store.BranchScope{}, false
	}
	if !requirePermission(w, r, sqldb, "customers", "portal", "مش مسموح لك تصدر روابط بوابة للعملاء") {
		return nil, store.BranchScope{}, false
	}
	sc, ok := sessionBranchScope(w, r, sqldb)
	if !ok {
		return nil, store.BranchScope{}, false
	}
	return st, sc, true
}

// PortalTokenIssue serves POST /customers/{publicID}/portal-token.
// The response page shows the raw link exactly once (no-store, no
// redirect carrying it). Scope: the issuer's branch, or every branch
// for a branches.cross holder.
func (s *Server) PortalTokenIssue(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		st, sc, ok := s.portalManagementStore(w, r)
		if !ok {
			return
		}
		cust, err := st.CustomerByPublicID(r.Context(), r.PathValue("publicID"))
		if errors.Is(err, store.ErrCustomerNotFound) {
			http.Error(w, "العميل غير موجود", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("portal issue customer lookup: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		branchID := sc.BranchID
		scopeNote := " وبيظهر شغل فرعك بس"
		if sc.CrossBranch {
			branchID = 0
			scopeNote = " وبيظهر شغل كل الفروع"
		}
		raw, tok, err := st.IssuePortalToken(r.Context(), cust.ID, branchID, user.ID, sessionBranchID(user))
		if err != nil {
			log.Printf("issue portal token: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		setPortalHeaders(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = portalLinkTemplate.Execute(w, portalLinkPage{
			CustomerName: cust.Name,
			PortalURL:    "/p/" + raw,
			ExpiresAt:    formatInvoiceDate(tok.ExpiresAt),
			ScopeNote:    scopeNote,
			ProfileURL:   "/customers/" + cust.PublicID,
		})
	})(w, r)
}

// PortalTokenRevoke serves
// POST /customers/{publicID}/portal-token/{tokenPublicID}/revoke.
// A token outside the caller's branch scope (or another customer's,
// or already revoked) is the generic 404 — the same bytes as a dead
// portal link.
func (s *Server) PortalTokenRevoke(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		st, sc, ok := s.portalManagementStore(w, r)
		if !ok {
			return
		}
		err := st.RevokePortalToken(r.Context(),
			r.PathValue("publicID"), r.PathValue("tokenPublicID"), sc, user.ID)
		if errors.Is(err, store.ErrPortalTokenNotFound) {
			portalNotFound(w)
			return
		}
		if err != nil {
			log.Printf("revoke portal token: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/customers/"+r.PathValue("publicID"), http.StatusSeeOther)
	})(w, r)
}

// portalProfileSection builds the customer-profile portal section:
// visible only to a customers.portal holder, listing the live tokens
// in their branch scope with revoke forms. otherScopeLive reports
// (existence only — no expiry, scope or id) that a live link exists
// outside the caller's scope, which they cannot revoke themselves:
// without the notice a branch manager would believe no link is out
// there while an all-branches link stays live. Display only — issue
// and revoke enforce permission + scope server-side regardless.
func (s *Server) portalProfileSection(r *http.Request, st *store.Store, sqldb *sql.DB, cust store.Customer) (bool, []portalTokenRow, bool) {
	user := UserFromContext(r)
	can, err := auth.HasPermission(sqldb, user, "customers", "portal")
	if err != nil {
		log.Printf("customers.portal check: %v", err)
		return false, nil, false
	}
	if !can {
		return false, nil, false
	}
	sc, ok := sessionBranchScopeDiscard(r, sqldb)
	if !ok {
		return true, nil, false
	}
	otherScopeLive, err := st.HasOtherScopeLivePortalToken(r.Context(), cust.ID, sc)
	if err != nil {
		log.Printf("other-scope portal token check: %v", err)
		otherScopeLive = false
	}
	tokens, err := st.ListPortalTokens(r.Context(), cust.ID, sc)
	if err != nil {
		log.Printf("list portal tokens: %v", err)
		return true, nil, otherScopeLive
	}
	var rows []portalTokenRow
	for _, tok := range tokens {
		scopeNote := " — كل الفروع"
		if tok.BranchID > 0 {
			scopeNote = " — فرع واحد"
		}
		rows = append(rows, portalTokenRow{
			ExpiresAt:    formatInvoiceDate(tok.ExpiresAt),
			ScopeNote:    scopeNote,
			RevokeAction: "/customers/" + cust.PublicID + "/portal-token/" + tok.PublicID + "/revoke",
		})
	}
	return true, rows, otherScopeLive
}

type portalTokenRow struct {
	ExpiresAt    string
	ScopeNote    string
	RevokeAction string
}

// sessionBranchScopeDiscard is sessionBranchScope without writing an
// error response, for display-only callers (the profile section)
// where a failed scope check simply hides the token list.
func sessionBranchScopeDiscard(r *http.Request, sqldb *sql.DB) (store.BranchScope, bool) {
	user := UserFromContext(r)
	cross, err := auth.HasPermission(sqldb, user, "branches", "cross")
	if err != nil {
		log.Printf("branches.cross check: %v", err)
		return store.BranchScope{}, false
	}
	return store.BranchScope{BranchID: sessionBranchID(user), CrossBranch: cross}, true
}

// invoiceSymbol resolves an invoice currency code to its display
// symbol (base symbol for ""/unknown).
func invoiceSymbol(r *http.Request, st *store.Store, code, baseSymbol string) string {
	if code == "" {
		return baseSymbol
	}
	if cur, err := st.CurrencyByCode(r.Context(), code); err == nil {
		return cur.Symbol
	}
	return code
}
