// Tracking list + live stage endpoint (Stage 6, Task 26): closes
// Instinct blocker 4 — the workshop/management order views go live on
// real orders.
//
//   - GET /work-orders (the dashboard tile target): orders with stage,
//     due date and overdue flag (متأخر يوم/يومين/N أيام), ?late=1 filter,
//     branch-scoped unless branches.cross. Role views per MT8:
//     workshop/designer see NO prices anywhere on the page (the total
//     is never even put in the page data for them); management sees
//     customer + invoice total. The gate is workshop.CanSeePricing.
//   - POST /work-orders/{publicID}/stage: the MT8 TransitionHandler
//     wired to the real store, branch-scoped so another branch's
//     order is 404 exactly like an unknown one. MT8 check order is
//     preserved inside TransitionHandler; success is 303 PRG back to
//     the tracking list.
//   - POST /stages/{stageID}: stage rename/reorder/colour,
//     management/admin only (management.approve — the existing
//     permission pattern), CSRF-checked like every POST.
//   - Production kanban (?view=board, EgyPrint gap audit): the same
//     rows grouped into stage columns; cards drag (HTML5, external
//     /static/kanban.js) onto a column and POST the existing stage
//     endpoint above — permission/transition rules unchanged, a
//     refused move stays put with the server's message. Auto-refresh
//     reuses the live client below: on a stage event it re-reads the
//     fragment and moves the card to its new column (SSE, 15s
//     polling fallback when the stream is down).
//   - Live updates (Task L2): each tracking row carries
//     data-order-id and an identifiable stage cell; the external
//     /static/live.js client subscribes to GET /events and, on a
//     stage event, re-reads GET /orders/{publicID}/status-fragment
//     (below) and swaps the cell — never applying the event payload
//     blindly, because the hub drops events for slow subscribers.
//     The fragment is the current stage only, escaped, no prices,
//     so it is safe for workshop/designer/management alike. The
//     dashboard has no order fragment/KPI feed yet — wiring live
//     dashboard KPIs is a follow-up, not invented here.
package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
	"printflow-go/internal/workshop"
)

var trackingTemplate = template.Must(template.New("tracking").Parse(templates.TrackingHTML))

// stageOption is one transition-form option: the canonical
// workshop.Stages name is posted, the display (possibly renamed) name
// is shown.
type stageOption struct {
	Canonical string
	Display   string
}

// trackingRow is one tracking-list row. Total and Fee (the stored
// POS surcharge inside that total, "" when none) are populated ONLY
// when the role may see pricing (workshop.CanSeePricing); for
// workshop/designer they stay empty and the template renders no
// price column at all — the fee line explains the total to staff
// pricing viewers and never reaches the workshop/designer views.
type trackingRow struct {
	PublicID       string
	Label          string // human work-order number, see orderLabel
	InvoiceNumber  string
	CustomerName   string
	Stage          string
	CanonicalStage string
	StageClass     string // badge colour class, see stageBadgeClass
	DueDate        string
	AssigneeName   string
	Overdue        bool
	OverdueDays    int
	OverdueLabel   string // متأخر + correct Arabic plural, see overdueLabel
	HasInvoice     bool
	Total          string
	Fee            string
}

// kanbanColumn is one production-board column: a canonical stage
// (the drop target value posted to the existing stage endpoint),
// its display name, and the orders currently in it.
type kanbanColumn struct {
	Canonical  string
	Display    string
	StageClass string
	Orders     []trackingRow
}

type trackingPage struct {
	Error           string
	LateOnly        bool
	Board           bool // ?view=board: production kanban instead of the list
	ShowPricing     bool
	CanManageStages bool
	CanShipments    bool // shipments.view (Task F8): show the per-order link
	CanScan         bool // workshop.scan (Task F9): show the floor-scan link
	Orders          []trackingRow
	Columns         []kanbanColumn
	StageOptions    []stageOption
	Stages          []store.Stage
	CSRFToken       string
}

// trackingStore builds the tenant store for the session (403 Arabic
// for a system session, 500 otherwise), same session→tenant
// resolution as every other tenant page.
func (s *Server) trackingStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "أوامر الشغل للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("tracking store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// canManageStages reports whether user may edit stage settings: the
// stages.settings key (Task 32; management/admin/owner hold it by
// default, an explicit deny removes it).
func canManageStages(sqldb *sql.DB, user *auth.User) bool {
	ok, err := auth.HasPermission(sqldb, user, "stages", "settings")
	return err == nil && ok
}

// TrackingList serves GET /work-orders and GET /work-orders?late=1
// (tracking.view; a workshop/designer user additionally needs their
// workshop.view/designer.view key, so revoking it closes their view
// without touching anyone else's).
func (s *Server) TrackingList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		st, sqldb, ok := s.trackingStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "tracking", "view", "مش مسموح لك تشوف تتبع أوامر الشغل") {
			return
		}
		if user.Role == "workshop" &&
			!requirePermission(w, r, sqldb, "workshop", "view", "مش مسموح لك تشوف عرض الورشة") {
			return
		}
		if user.Role == "designer" &&
			!requirePermission(w, r, sqldb, "designer", "view", "مش مسموح لك تشوف عرض التصميم") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		s.renderTracking(w, r, st, sqldb, sc, http.StatusOK, "")
	})(w, r)
}

// renderTracking renders the tracking list at status. Pricing data is
// only put into the page when workshop.CanSeePricing(role) — for
// workshop/designer the totals never leave the store row.
func (s *Server) renderTracking(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, sc store.BranchScope, status int, errMsg string) {
	user := UserFromContext(r)
	lateOnly := r.URL.Query().Get("late") == "1"
	today := time.Now().Format("2006-01-02")
	orders, err := st.ListOrders(r.Context(), sc, lateOnly, today)
	if err != nil {
		log.Printf("list orders: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	stages, err := st.ListStages(r.Context())
	if err != nil {
		log.Printf("list stages: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Pricing needs BOTH the role rule (workshop/designer never) and
	// the management.pricing.view switch (Task 32: an explicit deny
	// hides prices even from management).
	pricingKey, pricingErr := auth.HasPermission(sqldb, user, "management", "pricing.view")
	showPricing := workshop.CanSeePricing(user.Role) && pricingErr == nil && pricingKey
	shipmentsKey, shipmentsErr := auth.HasPermission(sqldb, user, "shipments", "view")
	scanKey, scanErr := auth.HasPermission(sqldb, user, "workshop", "scan")
	page := trackingPage{
		Error:           errMsg,
		LateOnly:        lateOnly,
		Board:           r.URL.Query().Get("view") == "board",
		ShowPricing:     showPricing,
		CanManageStages: canManageStages(sqldb, user),
		CanShipments:    shipmentsErr == nil && shipmentsKey,
		CanScan:         scanErr == nil && scanKey,
		Stages:          stages,
		CSRFToken:       token,
	}
	// Transition options in canonical state-machine order, labelled
	// with the display names.
	displayByID := make(map[int64]string, len(stages))
	for _, stage := range stages {
		displayByID[stage.ID] = stage.Name
	}
	for i, canonical := range workshop.Stages {
		display := displayByID[int64(i+1)]
		if display == "" {
			display = canonical
		}
		page.StageOptions = append(page.StageOptions, stageOption{
			Canonical: canonical, Display: display,
		})
	}
	for _, o := range orders {
		row := trackingRow{
			PublicID:       o.PublicID,
			Label:          orderLabel(o.ID),
			InvoiceNumber:  o.InvoiceNumber,
			CustomerName:   o.CustomerName,
			Stage:          o.Stage,
			CanonicalStage: o.CanonicalStage,
			StageClass:     stageBadgeClass(o.StageColour),
			DueDate:        o.DueDate,
			AssigneeName:   o.AssigneeName,
			Overdue:        o.Overdue,
			OverdueDays:    o.OverdueDays,
			OverdueLabel:   overdueLabel(o.OverdueDays),
			HasInvoice:     o.HasInvoice,
		}
		if showPricing && o.HasInvoice {
			row.Total = money.Piaster(o.TotalPiasters).String()
			if o.FeePiasters > 0 {
				row.Fee = money.Piaster(o.FeePiasters).String()
			}
		}
		page.Orders = append(page.Orders, row)
	}
	// Kanban columns: the same rows grouped by canonical stage in
	// state-machine order (empty stages still get a column — they
	// are drop targets). Pricing visibility is already decided per
	// row above, so the board inherits the list's role rules.
	if page.Board {
		colourByID := make(map[int64]string, len(stages))
		for _, stage := range stages {
			colourByID[stage.ID] = stage.Colour
		}
		for i, canonical := range workshop.Stages {
			display := displayByID[int64(i+1)]
			if display == "" {
				display = canonical
			}
			col := kanbanColumn{
				Canonical:  canonical,
				Display:    display,
				StageClass: stageBadgeClass(colourByID[int64(i+1)]),
			}
			for _, row := range page.Orders {
				if row.CanonicalStage == canonical {
					col.Orders = append(col.Orders, row)
				}
			}
			page.Columns = append(page.Columns, col)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = trackingTemplate.Execute(w, page)
}

// scopedStageStore wraps the real store with the caller's branch
// scope for the transition endpoint: an order outside the scope reads
// exactly like an unknown one (sql.ErrNoRows → 404 in
// TransitionHandler), so the MT8 check order is unchanged and another
// branch's order can neither be seen nor moved.
type scopedStageStore struct {
	st  *store.Store
	sc  store.BranchScope
	srv *Server
}

// NotifyOrderReady implements the transition handler's optional
// order-ready notification (Task F3) against the real store,
// branch-scoped like the move itself.
func (s scopedStageStore) NotifyOrderReady(ctx context.Context, orderPublicID string, byUser int64) {
	if s.srv == nil || !s.visible(ctx, orderPublicID) {
		return
	}
	s.srv.notifyOrderReady(ctx, s.st, orderPublicID, byUser)
}

func (s scopedStageStore) visible(ctx context.Context, publicID string) bool {
	if s.sc.CrossBranch {
		return true
	}
	branchID, err := s.st.OrderBranch(ctx, publicID)
	return err == nil && branchID == s.sc.BranchID
}

func (s scopedStageStore) GetOrderStage(ctx context.Context, publicID string) (string, error) {
	if !s.visible(ctx, publicID) {
		return "", sql.ErrNoRows
	}
	return s.st.GetOrderStage(ctx, publicID)
}

func (s scopedStageStore) SetStage(ctx context.Context, publicID, stage string, byUser int64) error {
	if !s.visible(ctx, publicID) {
		return sql.ErrNoRows
	}
	return s.st.SetStage(ctx, publicID, stage, byUser)
}

// WorkOrderStageTransition serves POST /work-orders/{publicID}/stage:
// the MT8 TransitionHandler behind RequireAuth (the wrapper its
// contract requires — it reads the user via UserFromContext), wired
// to the session tenant's real store, branch-scoped.
func (s *Server) WorkOrderStageTransition(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.trackingStore(w, r)
		if !ok {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		s.TransitionHandler(scopedStageStore{st: st, sc: sc, srv: s})(w, r)
	})(w, r)
}

// stageBadgeClass maps a stage colour to its badge class in
// /static/style.css. CSP default-src 'self' blocks inline style
// attributes, so the colour can never be inlined (badges rendered
// grey in a real browser — FIX-BADGE-CSP). The seeded colours
// (migration 022) each have a class; stage colour is tenant-editable
// in the DB, so any custom colour falls back to the neutral class
// rather than weakening the CSP with 'unsafe-inline'.
func stageBadgeClass(colour string) string {
	switch strings.ToLower(colour) {
	case "#6b7280": // جديد
		return "stage-badge--grey"
	case "#8b5cf6": // تصميم
		return "stage-badge--purple"
	case "#2563eb": // طباعة
		return "stage-badge--blue"
	case "#d97706": // تشطيب
		return "stage-badge--amber"
	case "#059669": // جاهز للتسليم
		return "stage-badge--green"
	case "#374151": // تم التسليم
		return "stage-badge--dark"
	default: // tenant-custom colour
		return "stage-badge--neutral"
	}
}

// statusFragment is the live fragment's data: the stage badge only,
// exactly the markup the tracking row's stage cell holds, so live.js
// can swap it in verbatim. CanonicalStage travels as data-stage
// (FIX-SELECT-LIVE) so live.js can also sync the row's «نقل لمرحلة»
// select, whose option values are canonical; Stage stays the
// tenant-renamable display name.
type statusFragment struct {
	Stage          string
	CanonicalStage string
	StageClass     string
}

// statusFragmentTemplate renders the fragment; html/template escapes
// the tenant-renamable stage name and the canonical data-stage, the
// colour travels as a CSS class (see stageBadgeClass) — never an
// inline style, CSP blocks it — and the data carries no prices.
var statusFragmentTemplate = template.Must(template.New("status-fragment").Parse(
	`<span class="stage {{.StageClass}}" data-stage="{{.CanonicalStage}}">{{.Stage}}</span>`,
))

// OrderStatusFragment serves GET /orders/{publicID}/status-fragment
// (Task L2): the order's current stage as a small HTML fragment for
// the live client to swap into the tracking row. Session auth
// required; the order must exist in the session tenant and inside
// the caller's branch scope, else a generic 404 with no data —
// unknown, cross-tenant, and other-branch orders are
// indistinguishable, exactly like GET /events?order= and the
// transition endpoint. Stage only: no customer, no prices, ever, so
// every role (workshop/designer/management) may read it.
func (s *Server) OrderStatusFragment(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.trackingStore(w, r)
		if !ok {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		status, err := st.OrderStatus(r.Context(), r.PathValue("publicID"))
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !sc.CrossBranch && status.BranchID != sc.BranchID) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("order status fragment: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// The fragment IS the current state the client re-reads
		// after an event; a cached copy would defeat the re-read.
		w.Header().Set("Cache-Control", "no-store")
		_ = statusFragmentTemplate.Execute(w, statusFragment{
			Stage:          status.Stage,
			CanonicalStage: status.CanonicalStage,
			StageClass:     stageBadgeClass(status.StageColour),
		})
	})(w, r)
}

// StageSettingsUpdate serves POST /stages/{stageID} with
// name, colour and position. Management/admin only; validation
// failures re-render the tracking page at 422 with the Arabic error.
func (s *Server) StageSettingsUpdate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.trackingStore(w, r)
		if !ok {
			return
		}
		if !canManageStages(sqldb, user) {
			http.Error(w, "إعدادات المراحل للإدارة بس", http.StatusForbidden)
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		stageID, err := strconv.ParseInt(r.PathValue("stageID"), 10, 64)
		if err != nil {
			http.Error(w, "المرحلة غير موجودة", http.StatusNotFound)
			return
		}
		position, err := strconv.Atoi(r.FormValue("position"))
		if err != nil {
			s.renderTracking(w, r, st, sqldb, sc, http.StatusUnprocessableEntity,
				"ترتيب المرحلة لازم يكون رقم")
			return
		}
		if err := st.UpdateStage(r.Context(), stageID,
			r.FormValue("name"), r.FormValue("colour"), position); err != nil {
			if errors.Is(err, store.ErrStageNotFound) {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			s.renderTracking(w, r, st, sqldb, sc, http.StatusUnprocessableEntity, err.Error())
			return
		}
		http.Redirect(w, r, "/work-orders", http.StatusSeeOther)
	})(w, r)
}

// overdueLabel renders the overdue flag with the correct Arabic
// plural: يوم (1 and 11+), يومين (2), أيام (3-10) — never «متأخر 3 يوم».
func overdueLabel(days int) string {
	switch {
	case days <= 1:
		return "متأخر يوم"
	case days == 2:
		return "متأخر يومين"
	case days <= 10:
		return fmt.Sprintf("متأخر %d أيام", days)
	default:
		return fmt.Sprintf("متأخر %d يوم", days)
	}
}

// orderLabel is the human work-order identifier shown on the
// tracking list/board (owner defect 2026-12-14): the sequential
// order number, never the long internal public ID — that stays in
// hrefs and data attributes only, where routing needs it.
func orderLabel(id int64) string {
	return fmt.Sprintf("أمر شغل #%d", id)
}
