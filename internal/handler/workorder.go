// Work-order page (Stage 3, Task 16; Stage 4, Task 21): GET
// /work-orders/new renders all 11 tabs functional, plus the current
// draft's lines and totals recomputed from the stored lines. POST
// /work-orders/new/lines prices one job SERVER-side via the pricing
// package (tab discriminator in the form) and appends it to the draft.
//
// HONESTY RULE (Task 21): the nine Stage 4 tabs price through basis
// formulas that are [يحتاج تحققًا] until the Stage 4 checkpoint
// compares them against the original, so every such section is
// labelled «تسعير مبدئي — لسه بيتراجع» in the UI and its pricing_json
// carries pricing_basis=basis_pending_verification. Paper prints &
// services has no pricing function: it is an honest services line
// (label + qty + unit price validated server-side), no invented
// formula. For the basis tabs the form carries the calculator inputs
// (unit prices, tiers, material) explicitly — there are no catalog
// tables for them yet, and none are invented.
//
// Money rules: paper/machine/finishing prices are read from the tenant
// catalog in the database, never from the form; the only money the form
// carries is the digital tier prices (calculator inputs), parsed to
// int64 piasters by a strict parser. A client-supplied total field is
// ignored entirely — there is no code path that reads one. The priced
// line is stored as qty=1 × after-profit unit price so the stored
// line_total (and InvoiceTotals' SUM(qty × unit_price)) is exact to the
// piaster; the job's real quantity and every calculator input live in
// pricing_json, and the page shows the real quantity from there.
// (Storing qty=job-qty with a rounded unit price would drift the total
// by up to half a piaster per copy.)
//
// The draft is the user's latest draft invoice in the DB (ADR-5): it is
// created on the first GET if none exists and reused until a later task
// finalises it, so a reload always shows the same lines. Validation
// runs BEFORE any draft creation on POST, so a rejected line neither
// changes the draft nor burns an invoices/month slot.
package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var workOrderTemplate = template.Must(template.New("workorder").Parse(templates.WorkOrderHTML))

// laserMaterials is the exact-match material list for the laser tab
// (the audit's materials; pricing.LaserCost validates against the same
// list). Rendered as the form's options and checked server-side — an
// unknown material is a 422, never a silent default.
var laserMaterials = []string{"أكريليك", "MDF", "خشب", "جلد", "زجاج", "معدن"}

// legacyLimits mirrors the seeded 'default' plan for legacy single-DB
// mode, which has no system DB to resolve limits from. Production runs
// registry mode and resolves real per-tenant limits via limits.For.
var legacyLimits = limits.Limits{
	MaxUsers: 5, MaxCustomers: 500, MaxWorkOrdersMonth: 500,
	MaxInvoicesMonth: 500, MaxBranches: 3, MaxEmployees: 10,
	MaxStorageBytes: 1073741824, MaxFileBytes: 20971520,
}

// errSystemSession marks a super-admin session: the work-order page is a
// tenant page and a system session has no tenant database to price into.
var errSystemSession = errors.New("system session has no tenant")

type woMachine struct {
	ID              int64
	Name            string
	PlatePrice      money.Piaster
	ImpressionPrice money.Piaster
}

type woFinishing struct {
	ID         int64
	Label      string
	Basis      string
	BasisLabel string
	Rate       money.Piaster
}

type woLine struct {
	ID          int64
	Label       string
	Qty         int
	Cost        string
	AfterProfit string
}

// woCustomerOption is one row of the customer picker: id + name
// only (the quotations picker precedent — no phone/balance on a
// pricing page).
type woCustomerOption struct {
	ID   int64
	Name string
}

type woPage struct {
	Error          string
	Notice         string
	Suggestion     string
	Warning        string
	CSRFToken      string
	LaserMaterials []string
	Papers         []store.Paper
	Machines       []woMachine
	Finishing      []woFinishing
	Lines          []woLine
	// Customer picker: the tenant's customers (tenant-shared, no
	// branch filter), the draft's linked customer (0 = walk-in) and
	// its name for the «العميل الحالي» line.
	Customers    []woCustomerOption
	CustomerID   int64
	CustomerName string
	// Totals (D5): Gross before discount, Discount amount at
	// DiscountPct, Subtotal = net after discount (taxable base),
	// VAT on the net, Grand.
	Gross       string
	Discount    string
	DiscountPct int
	Subtotal    string
	VAT         string
	// Fee is the stored POS surcharge, "" when none.
	Fee   string
	Grand string
	// CanEditDraft renders the draft-edit forms (customer picker,
	// discount) only for an invoices.create holder (the POSTs' own
	// gate — a work_orders.view viewer without it never sees a form
	// that would 403, nor the customer names behind the picker).
	CanEditDraft bool
	// FinaliseAction/InvoicePath render the clear final save step
	// («احفظ واقفل الفاتورة» + link to the invoice) once the draft
	// has lines and the viewer holds invoices.finalise (the POST's
	// own gate — fail closed like CanEditDraft, so nobody is shown
	// a button that would 403). The form posts to the existing
	// POST /invoices/{publicID}/finalise endpoint; nothing new is
	// stored by showing it.
	FinaliseAction string
	InvoicePath    string
	// SizedProducts is the catalog picker for the by-size section
	// (POS products + papers + finishing, branch-scoped POS rows);
	// CustomerLevel is the draft customer's price level label.
	SizedProducts []store.POSProduct
	CustomerLevel string
}

// WorkOrderNew serves GET /work-orders/new (work_orders.view — the
// pricing page; workshop/designer do not hold it, so prices and
// profit never reach them here either).
func (s *Server) WorkOrderNew(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		st, sqldb, err := s.workOrderStore(r)
		if errors.Is(err, errSystemSession) {
			http.Error(w, "صفحة أوامر الشغل للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !requirePermission(w, r, sqldb, "work_orders", "view", "مش مسموح لك تفتح صفحة أمر الشغل والتسعير") {
			return
		}
		// First visit creates the draft (brief/ADR-5); later visits
		// reuse it, so the lines survive reloads.
		draftID, err := s.currentDraft(r.Context(), st, sqldb, user, true)
		if err != nil {
			s.renderWorkOrderStoreError(w, r, st, sqldb, 0, err)
			return
		}
		s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusOK, "", "", "", "")
	})(w, r)
}

// WorkOrderAddLine serves POST /work-orders/new/lines.
func (s *Server) WorkOrderAddLine(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if err := r.ParseForm(); err != nil {
			renderForbidden403(w)
			return
		}
		// Inline CSRF check, same primitive as /logout (the router-wide
		// RequireCSRF is defence in depth on top).
		storedToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
			renderForbidden403(w)
			return
		}
		st, sqldb, err := s.workOrderStore(r)
		if errors.Is(err, errSystemSession) {
			http.Error(w, "صفحة أوامر الشغل للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !requirePermission(w, r, sqldb, "invoices", "create", "مش مسموح لك تضيف بنود فواتير") {
			return
		}
		// Validate and price first: a rejected line leaves the draft
		// untouched and creates nothing. The by-size section prices
		// catalog products at the draft customer's price level
		// (walk-in/no draft yet = retail).
		level := store.PriceLevelRetail
		if existingID, err := s.currentDraft(r.Context(), st, sqldb, user, false); err == nil && existingID > 0 {
			var customerID sql.NullInt64
			if err := sqldb.QueryRowContext(r.Context(),
				`SELECT customer_id FROM invoices WHERE id = ?`, existingID).Scan(&customerID); err == nil {
				level = st.CustomerPriceLevel(r.Context(), customerID.Int64)
			}
		}
		priced, validationErr := priceWorkOrderLine(r, sqldb, st, level, sessionBranchID(user))
		if validationErr != "" {
			draftID, err := s.currentDraft(r.Context(), st, sqldb, user, false)
			if err != nil {
				s.renderWorkOrderStoreError(w, r, st, sqldb, 0, err)
				return
			}
			s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusUnprocessableEntity, validationErr, "", "", "")
			return
		}
		draftID, err := s.currentDraft(r.Context(), st, sqldb, user, true)
		if err != nil {
			s.renderWorkOrderStoreError(w, r, st, sqldb, 0, err)
			return
		}
		if err := st.AddLine(r.Context(), draftID, store.LineInput{
			Label:       priced.label,
			Qty:         1, // exact-money storage; real qty is in pricing_json
			UnitPrice:   priced.afterProfit,
			PricingJSON: priced.pricingJSON,
		}); err != nil {
			s.renderWorkOrderStoreError(w, r, st, sqldb, draftID, err)
			return
		}
		s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusOK, "",
			"اتضافت الشغلانة للمسودة", priced.suggestion, priced.warning)
	})(w, r)
}

// WorkOrderDeleteLine serves POST /work-orders/new/lines/{lineID}/delete:
// removes one line from the user's CURRENT draft (live tour
// 2026-12-23: no visible delete/edit on draft lines — correcting a
// line is delete + re-add, the pricing forms carry 12 tabs of inputs
// so an in-place edit form is not a small change). Same gates as
// adding a line (auth, CSRF, invoices.create). The draft is resolved
// from the session (never from the form), and the store's guarded
// delete only fires for a line on that draft while it is still a
// draft — a finalised invoice's line, another draft's line and an
// unknown id all refuse with the same clear 422 and delete nothing.
// No draft is created by a delete attempt.
func (s *Server) WorkOrderDeleteLine(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if err := r.ParseForm(); err != nil {
			renderForbidden403(w)
			return
		}
		storedToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
			renderForbidden403(w)
			return
		}
		st, sqldb, err := s.workOrderStore(r)
		if errors.Is(err, errSystemSession) {
			http.Error(w, "صفحة أوامر الشغل للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !requirePermission(w, r, sqldb, "invoices", "create", "مش مسموح لك تعدل بنود الفواتير") {
			return
		}
		lineID, ok := parseIntField(r.PathValue("lineID"))
		draftID, err := s.currentDraft(r.Context(), st, sqldb, user, false)
		if err != nil {
			s.renderWorkOrderStoreError(w, r, st, sqldb, 0, err)
			return
		}
		if !ok || lineID <= 0 || draftID == 0 {
			s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusUnprocessableEntity,
				store.ErrInvoiceLineNotInDraft.Error(), "", "", "")
			return
		}
		if err := st.DeleteDraftLine(r.Context(), draftID, int64(lineID), user.ID); err != nil {
			if errors.Is(err, store.ErrInvoiceLineNotInDraft) || errors.Is(err, store.ErrStorefrontState) {
				s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusUnprocessableEntity, err.Error(), "", "", "")
				return
			}
			s.renderWorkOrderStoreError(w, r, st, sqldb, draftID, err)
			return
		}
		s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusOK, "",
			"اتحذف السطر من المسودة", "", "")
	})(w, r)
}

// renderWorkOrderStoreError renders a draft-create/AddLine failure
// without leaking raw internal error text to the page. The one
// user-facing failure — the invoices/month limit, whose message is
// already Egyptian Arabic («وصلت للحد الأقصى…») — keeps its message at 422;
// anything else is logged server-side and shown as a generic Arabic
// 500. (AddLine's own Arabic validation errors are unreachable from
// here: label/qty/unit-price are validated before the call.)
func (s *Server) renderWorkOrderStoreError(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, draftID int64, err error) {
	if limits.IsLimitError(err) || errors.Is(err, store.ErrStorefrontState) {
		s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusUnprocessableEntity, err.Error(), "", "", "")
		return
	}
	log.Printf("work order: %v", err)
	s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusInternalServerError,
		"حصلت مشكلة من عندنا — حاول تاني بعد شوية", "", "", "")
}

// workOrderStore builds the store for the session's tenant: slug →
// tenant id (system DB) → limits.For → store.NewStore(tenantDB, lim).
// Legacy single-DB mode uses s.DB with the default-plan limits.
func (s *Server) workOrderStore(r *http.Request) (*store.Store, *sql.DB, error) {
	if s.Reg == nil {
		return store.NewStore(s.DB, legacyLimits), s.DB, nil
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, nil, errors.New("no session cookie")
	}
	tenantDB, slug, err := s.Reg.SessionDB(c.Value)
	if err != nil {
		return nil, nil, err
	}
	if tenantDB == nil {
		return nil, nil, errors.New("no live session")
	}
	if slug == "system" {
		return nil, nil, errSystemSession
	}
	var tenantID int64
	if err := s.Reg.SystemDB().QueryRow(
		"SELECT id FROM tenants WHERE slug = ?", slug,
	).Scan(&tenantID); err != nil {
		return nil, nil, fmt.Errorf("look up tenant %q: %w", slug, err)
	}
	lim, err := limits.For(s.Reg.SystemDB(), tenantID)
	if err != nil {
		return nil, nil, err
	}
	return store.NewStore(tenantDB, lim), tenantDB, nil
}

// currentDraft returns the user's latest draft invoice id in their own
// branch, creating one when create is true and none exists. It returns
// 0 (and no error) when none exists and create is false.
//
// Branch choice (D3): the draft carries the creator's branch —
// sessionBranchID(user), i.e. users.branch_id resolved at session
// resolution (NULL already resolved to the default branch 1 there).
// A branches.cross / management user drafts into their assigned branch
// too: cross widens what they can SEE (sessionBranchScope), it does not
// move creation to branch 1 or to "all branches" — the same rule the
// other create paths use (assets, employees, purchase orders). Passing
// branch 0 here used to default every draft to branch 1, so a branch-2
// user's order never appeared in branch 2. The reuse lookup is scoped
// to that branch as well, so a draft left in another branch (created
// before this fix, or before a reassignment) is not silently reused
// into the wrong branch; a fresh draft starts in the creator's branch.
func (s *Server) currentDraft(ctx context.Context, st *store.Store, sqldb *sql.DB, user *auth.User, create bool) (int64, error) {
	branchID := sessionBranchID(user)
	var id int64
	err := sqldb.QueryRowContext(ctx,
		"SELECT id FROM invoices WHERE created_by = ? AND status = ? AND branch_id = ? ORDER BY id DESC LIMIT 1",
		user.ID, store.InvoiceStatusDraft, branchID,
	).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("read current draft: %w", err)
	}
	if !create {
		return 0, nil
	}
	inv, err := st.CreateDraft(ctx, user.ID, branchID)
	if err != nil {
		return 0, err
	}
	return inv.ID, nil
}

// renderWorkOrder loads the catalog + draft lines/totals and renders the
// page at status. A draftID of 0 renders an empty draft.
func (s *Server) renderWorkOrder(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, draftID int64, status int, errMsg, notice, suggestion, warning string) {
	page := woPage{
		Error: errMsg, Notice: notice, Suggestion: suggestion, Warning: warning,
		LaserMaterials: laserMaterials, Gross: "0.00", Discount: "0.00",
		Subtotal: "0.00", VAT: "0.00", Grand: "0.00",
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page.CSRFToken = token
	// Fail closed like the reports export link: a permission lookup
	// error hides the form, the POST re-checks anyway.
	if canCreate, err := auth.HasPermission(sqldb, UserFromContext(r), "invoices", "create"); err == nil && canCreate {
		page.CanEditDraft = true
	}
	if page.Papers, err = st.ListPapers(r.Context()); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if page.Machines, err = listMachines(r.Context(), sqldb); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if page.Finishing, err = listFinishing(r.Context(), sqldb); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Customer names load only for a draft editor: a denied viewer
	// gets neither the picker nor any customer name (fail closed —
	// CanEditDraft is already false on a permission lookup error).
	if page.CanEditDraft && draftID > 0 {
		var customerID sql.NullInt64
		var customerName sql.NullString
		err := sqldb.QueryRowContext(r.Context(),
			`SELECT i.customer_id, c.name FROM invoices i
			 LEFT JOIN customers c ON c.id = i.customer_id WHERE i.id = ?`, draftID,
		).Scan(&customerID, &customerName)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page.CustomerID = customerID.Int64
		page.CustomerName = customerName.String
	}
	if page.CanEditDraft {
		if page.SizedProducts, err = st.ListPOSProducts(r.Context(),
			store.BranchScope{BranchID: sessionBranchID(UserFromContext(r))}, ""); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page.CustomerLevel = store.PriceLevelLabel(st.CustomerPriceLevel(r.Context(), page.CustomerID))
		if page.Customers, err = listCustomerOptions(r.Context(), sqldb, page.CustomerID, page.CustomerName); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	if draftID > 0 {
		lines, err := listDraftLines(r.Context(), sqldb, draftID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page.Lines = lines
		totals, err := st.InvoiceTotalsDetailed(r.Context(), draftID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page.Gross = totals.Gross.String()
		page.Discount = totals.Discount.String()
		page.DiscountPct = totals.DiscountPct
		page.Subtotal, page.VAT, page.Grand = totals.Net.String(), totals.VAT.String(), totals.Grand.String()
		if totals.Fee > 0 {
			page.Fee = totals.Fee.String()
		}
		if len(lines) > 0 {
			if canFinalise, err := auth.HasPermission(sqldb, UserFromContext(r), "invoices", "finalise"); err == nil && canFinalise {
				var publicID string
				if err := sqldb.QueryRowContext(r.Context(),
					`SELECT public_id FROM invoices WHERE id = ?`, draftID,
				).Scan(&publicID); err != nil {
					http.Error(w, "internal error", http.StatusInternalServerError)
					return
				}
				page.InvoicePath = "/invoices/" + publicID
				page.FinaliseAction = page.InvoicePath + "/finalise"
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = workOrderTemplate.Execute(w, page)
}

func listMachines(ctx context.Context, sqldb *sql.DB) ([]woMachine, error) {
	rows, err := sqldb.QueryContext(ctx,
		"SELECT id, name, plate_price, impression_price FROM machines ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("list machines: %w", err)
	}
	defer rows.Close()
	var machines []woMachine
	for rows.Next() {
		var m woMachine
		var plate, impression int64
		if err := rows.Scan(&m.ID, &m.Name, &plate, &impression); err != nil {
			return nil, fmt.Errorf("scan machine: %w", err)
		}
		m.PlatePrice, m.ImpressionPrice = money.Piaster(plate), money.Piaster(impression)
		machines = append(machines, m)
	}
	return machines, rows.Err()
}

func listFinishing(ctx context.Context, sqldb *sql.DB) ([]woFinishing, error) {
	rows, err := sqldb.QueryContext(ctx,
		"SELECT id, label, basis, rate FROM finishing_services ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("list finishing: %w", err)
	}
	defer rows.Close()
	var services []woFinishing
	for rows.Next() {
		var f woFinishing
		var rate int64
		if err := rows.Scan(&f.ID, &f.Label, &f.Basis, &rate); err != nil {
			return nil, fmt.Errorf("scan finishing: %w", err)
		}
		f.Rate = money.Piaster(rate)
		f.BasisLabel = basisLabel(f.Basis)
		services = append(services, f)
	}
	return services, rows.Err()
}

func basisLabel(basis string) string {
	switch basis {
	case "per_piece":
		return "للنسخة"
	case "per_sheet":
		return "للفرخ"
	case "per_face":
		return "للفرخ/وجه"
	case "flat":
		return "مرة واحدة"
	default:
		return basis
	}
}

// listDraftLines reads the draft's stored lines. Cost/after-profit and
// the real job quantity come from pricing_json (the calculator record);
// lines without it fall back to the stored qty/total. The cost shown
// is the TRUE cost: for an external line that is
// external_cost_piasters (what was paid outside) — historical records
// stored cost_piasters already inflated by the margin, and the margin
// is profit, never cost, so it is derived back out here with no
// backfill (same rule as store pricingJSONCost / ListExternalCosts).
func listDraftLines(ctx context.Context, sqldb *sql.DB, draftID int64) ([]woLine, error) {
	rows, err := sqldb.QueryContext(ctx,
		`SELECT id, label, qty, line_total, pricing_json FROM invoice_lines
		 WHERE invoice_id = ? ORDER BY id`, draftID)
	if err != nil {
		return nil, fmt.Errorf("list draft lines: %w", err)
	}
	defer rows.Close()
	var lines []woLine
	for rows.Next() {
		var label, pricingJSON string
		var lineID int64
		var qty int
		var lineTotal int64
		if err := rows.Scan(&lineID, &label, &qty, &lineTotal, &pricingJSON); err != nil {
			return nil, fmt.Errorf("scan draft line: %w", err)
		}
		line := woLine{
			ID: lineID, Label: label, Qty: qty,
			Cost: money.Piaster(lineTotal).String(), AfterProfit: money.Piaster(lineTotal).String(),
		}
		var record struct {
			Tab                  string `json:"tab"`
			Qty                  int    `json:"qty"`
			CostPiasters         int64  `json:"cost_piasters"`
			ExternalCostPiasters *int64 `json:"external_cost_piasters"`
			AfterProfitPiastr    int64  `json:"after_profit_piasters"`
		}
		if err := json.Unmarshal([]byte(pricingJSON), &record); err == nil && record.Qty > 0 {
			line.Qty = record.Qty
			line.Cost = money.Piaster(record.CostPiasters).String()
			if record.Tab == "external" && record.ExternalCostPiasters != nil &&
				*record.ExternalCostPiasters >= 0 {
				line.Cost = money.Piaster(*record.ExternalCostPiasters).String()
			}
			line.AfterProfit = money.Piaster(record.AfterProfitPiastr).String()
		}
		lines = append(lines, line)
	}
	return lines, rows.Err()
}

// maxWorkOrderCost caps one line's cost at 1e14 piasters (1e12 EGP) —
// far above any real print job, far below int64 overflow. The input
// caps alone compose badly (digital tier price ~1e11 piasters ×
// 10,000,000 sheets ≈ 1e18 cost, then pricing.Total multiplies cost ×
// profitPct up to 1000 and wraps int64, possibly to a silently stored
// positive). With cost ≤ maxWorkOrderCost, cost × profitPct ≤ 1e17
// and after-profit ≤ 1.1e15, so Total can never wrap.
const maxWorkOrderCost = money.Piaster(100_000_000_000_000)

const tooLargeMsg = "الأرقام كبيرة زيادة عن اللزوم — راجع الكمية والسعر ونسبة الربح وحاول تاني"

// pricingErrMsg maps a pricing-package error to its user message:
// overflow (pricing.ErrOverflow, PR #283) is a too-large problem, never
// the negative-profit or bad-offset wording the other errors carry.
func pricingErrMsg(err error, fallback string) string {
	if errors.Is(err, pricing.ErrOverflow) {
		return tooLargeMsg
	}
	return fallback
}

// rateExceedsCap reports whether rate × multiplier alone would exceed
// maxWorkOrderCost, decided by division so the check itself cannot
// overflow. It runs BEFORE the pricing package multiplies, so no
// intermediate product can wrap either. Non-positive rates/multipliers
// are the pricing package's validation errors, not this bound's.
func rateExceedsCap(rate money.Piaster, multiplier int) bool {
	if rate <= 0 || multiplier <= 0 {
		return false
	}
	return int64(rate) > int64(maxWorkOrderCost)/int64(multiplier)
}

// finishingExceedsCap applies rateExceedsCap to each selected finishing
// service at its basis multiplier (per_piece × qty, per_sheet/per_face
// × sheets, flat × 1). Unknown bases fall through to the pricing
// package's error.
func finishingExceedsCap(finishing []pricing.FinishingService, qty, sheets int) bool {
	for _, f := range finishing {
		multiplier := 0
		switch f.Basis {
		case "per_piece":
			multiplier = qty
		case "per_sheet", "per_face":
			multiplier = sheets
		case "flat":
			multiplier = 1
		}
		if rateExceedsCap(f.Rate, multiplier) {
			return true
		}
	}
	return false
}

// costExceedsCap is the post-pricing backstop: components each within
// the cap can still sum past it (and a negative cost can only mean a
// wrapped product).
func costExceedsCap(cost money.Piaster) bool {
	return cost < 0 || cost > maxWorkOrderCost
}

// pricedLine is one validated, server-priced job ready for AddLine.
type pricedLine struct {
	label       string
	afterProfit money.Piaster
	pricingJSON string
	suggestion  string
	warning     string
}

// priceWorkOrderLine parses and validates one tab's form and prices it.
// It returns a non-empty Egyptian Arabic validation message (for HTTP
// 422) instead of a priced line on any bad input — including the
// audit's accepted qty −100 and profit −50%, which must now fail.
// Label, qty and profit % are common to all 11 tabs; finishing is an
// offset/digital input only, loaded inside those branches so a
// finishing_id sent to another tab is never silently priced in.
func priceWorkOrderLine(r *http.Request, sqldb *sql.DB, st *store.Store, level string, branchID int64) (pricedLine, string) {
	label := strings.TrimSpace(r.FormValue("label"))
	if label == "" {
		return pricedLine{}, "اسم الشغلانة مطلوب"
	}
	qty, ok := parseIntField(r.FormValue("qty"))
	if !ok || qty <= 0 || qty > 10_000_000 {
		return pricedLine{}, "الكمية لازم تكون رقم أكبر من صفر"
	}
	profitPct, ok := parseIntField(r.FormValue("profit_pct"))
	if !ok || profitPct < 0 || profitPct > 1000 {
		return pricedLine{}, "نسبة الربح لازم تكون صفر أو أكتر — الربح السالب مش مقبول"
	}
	switch r.FormValue("tab") {
	case "offset", "digital":
		finishing, msg := selectedFinishing(r, sqldb)
		if msg != "" {
			return pricedLine{}, msg
		}
		if r.FormValue("tab") == "offset" {
			return priceOffsetLine(r, sqldb, label, qty, profitPct, finishing, branchID)
		}
		return priceDigitalLine(r, label, qty, profitPct, finishing)
	case "outdoor":
		return priceOutdoorLine(r, label, qty, profitPct)
	case "sized":
		return priceSizedLine(r, st, label, qty, profitPct, level, branchID)
	case "silkscreen":
		return priceSilkscreenLine(r, label, qty, profitPct)
	case "laser":
		return priceLaserLine(r, label, qty, profitPct)
	case "carton":
		return priceCartonLine(r, label, qty, profitPct)
	case "external":
		return priceExternalLine(r, label, qty, profitPct)
	case "direct":
		return priceDirectLine(r, label, qty, profitPct)
	case "services":
		return priceServicesLine(r, label, qty, profitPct)
	case "ncr":
		return priceNCRLine(r, label, qty, profitPct)
	case "books":
		return priceBooksLine(r, label, qty, profitPct)
	default:
		return pricedLine{}, "نوع الشغلانة مش معروف"
	}
}

// finishBasisLine runs one Stage 4 basis cost through the shared
// pipeline: the Task 16 overflow cap BEFORE pricing.Total multiplies
// cost × profitPct (the basis functions guard their own composition
// against int64 wrap, but a fitting cost can still exceed the cap),
// then Total, then the pricing_json record stamped as basis pricing
// pending verification. The caller fills record with the tab's inputs.
// Here the basis IS the true cost, so cost_piasters records it as-is.
func finishBasisLine(tab, label string, qty, profitPct int, cost money.Piaster, record map[string]any) (pricedLine, string) {
	return finishBasisLineWithTrueCost(tab, label, qty, profitPct, cost, cost, record)
}

// finishBasisLineWithTrueCost is finishBasisLine for a tab whose
// selling basis already carries a markup over the true cost (the
// external tab: bought-in cost + margin). pricing.Total still runs on
// the basis, so the line total/after-profit keep the markup, but
// cost_piasters records the TRUE cost only — the margin is profit,
// and storing it as cost made the draft «التكلفة» column, reports'
// known cost and job profitability all read cost+margin.
func finishBasisLineWithTrueCost(tab, label string, qty, profitPct int, basis, trueCost money.Piaster, record map[string]any) (pricedLine, string) {
	if costExceedsCap(basis) || costExceedsCap(trueCost) {
		return pricedLine{}, tooLargeMsg
	}
	afterProfit, _, _, _, err := pricing.Total(basis, profitPct, 0, 0)
	if err != nil {
		return pricedLine{}, pricingErrMsg(err, "نسبة الربح لازم تكون صفر أو أكتر — الربح السالب مش مقبول")
	}
	record["tab"] = tab
	record["label"] = label
	record["qty"] = qty
	record["profit_pct"] = profitPct
	if _, ok := record["pricing_basis"]; !ok {
		record["pricing_basis"] = "basis_pending_verification"
	}
	record["cost_piasters"] = int64(trueCost)
	record["after_profit_piasters"] = int64(afterProfit)
	return pricedLine{label: label, afterProfit: afterProfit, pricingJSON: marshalRecord(record)}, ""
}

// moneyField parses a required EGP money input (strict grammar, never
// negative — parseMoneyEGP has no sign) into piasters.
func moneyField(r *http.Request, field, name string) (money.Piaster, string) {
	amount, ok := parseMoneyEGP(r.FormValue(field))
	if !ok {
		return 0, name + " لازم يكون مبلغ بالجنيه صفر أو أكتر — السعر السالب مش مقبول"
	}
	return amount, ""
}

// intField parses a required integer input bounded to [min, max].
func intField(r *http.Request, field, name string, min, max int) (int, string) {
	n, ok := parseIntField(r.FormValue(field))
	if !ok || n < min || n > max {
		return 0, name + " لازم يكون رقم صحيح في حدود معقولة"
	}
	return n, ""
}

// decimalField parses a required positive decimal input (metres,
// minutes — physical quantities, never money), capped like parseDim.
func decimalField(r *http.Request, field, name string) (float64, string) {
	dim, ok := parsePositiveDecimal(strings.TrimSpace(r.FormValue(field)))
	if !ok {
		return 0, name + " لازم يكون رقم أكبر من صفر"
	}
	return dim, ""
}

func priceOutdoorLine(r *http.Request, label string, qty, profitPct int) (pricedLine, string) {
	widthM, msg := decimalField(r, "width_m", "العرض بالمتر")
	if msg != "" {
		return pricedLine{}, msg
	}
	heightM, msg := decimalField(r, "height_m", "الطول بالمتر")
	if msg != "" {
		return pricedLine{}, msg
	}
	pricePerSqM, msg := moneyField(r, "price_per_sqm", "سعر المتر المربع")
	if msg != "" {
		return pricedLine{}, msg
	}
	// Inputs are pre-validated, so a pricing error here is the
	// overflow guard — report it as too-large, never wrap.
	cost, err := pricing.OutdoorCost(widthM, heightM, pricePerSqM, qty)
	if err != nil {
		return pricedLine{}, tooLargeMsg
	}
	return finishBasisLine("outdoor", label, qty, profitPct, cost, map[string]any{
		"width_m": widthM, "height_m": heightM, "price_per_sqm_piasters": int64(pricePerSqM),
	})
}

func priceSilkscreenLine(r *http.Request, label string, qty, profitPct int) (pricedLine, string) {
	colours, msg := intField(r, "colours", "عدد الألوان", 1, 100)
	if msg != "" {
		return pricedLine{}, msg
	}
	pricePerColour, msg := moneyField(r, "price_per_colour", "سعر اللون")
	if msg != "" {
		return pricedLine{}, msg
	}
	cost, err := pricing.SilkscreenCost(colours, qty, pricePerColour)
	if err != nil {
		return pricedLine{}, tooLargeMsg
	}
	return finishBasisLine("silkscreen", label, qty, profitPct, cost, map[string]any{
		"colours": colours, "price_per_colour_piasters": int64(pricePerColour),
	})
}

func priceLaserLine(r *http.Request, label string, qty, profitPct int) (pricedLine, string) {
	// Minutes are the job's total laser time (the basis formula has no
	// per-piece term); qty is recorded as the piece count.
	minutes, msg := decimalField(r, "minutes", "دقايق الليزر")
	if msg != "" {
		return pricedLine{}, msg
	}
	pricePerMinute, msg := moneyField(r, "price_per_minute", "سعر الدقيقة")
	if msg != "" {
		return pricedLine{}, msg
	}
	material := strings.TrimSpace(r.FormValue("material"))
	known := false
	for _, m := range laserMaterials {
		if material == m {
			known = true
			break
		}
	}
	if !known {
		return pricedLine{}, "اختار الخامة من القايمة: " + strings.Join(laserMaterials, "، ")
	}
	cost, err := pricing.LaserCost(minutes, pricePerMinute, material)
	if err != nil {
		return pricedLine{}, tooLargeMsg
	}
	return finishBasisLine("laser", label, qty, profitPct, cost, map[string]any{
		"minutes": minutes, "price_per_minute_piasters": int64(pricePerMinute), "material": material,
	})
}

func priceCartonLine(r *http.Request, label string, qty, profitPct int) (pricedLine, string) {
	unitPrice, msg := moneyField(r, "unit_price", "سعر العلبة")
	if msg != "" {
		return pricedLine{}, msg
	}
	cost, err := pricing.CartonCost(qty, unitPrice)
	if err != nil {
		return pricedLine{}, tooLargeMsg
	}
	return finishBasisLine("carton", label, qty, profitPct, cost, map[string]any{
		"unit_price_piasters": int64(unitPrice),
	})
}

func priceExternalLine(r *http.Request, label string, qty, profitPct int) (pricedLine, string) {
	// external_cost is the total bought-in cost of the job — the TRUE
	// cost. The margin on top of it is profit, so cost+margin is only
	// the selling basis, never the recorded cost. profit_pct still
	// applies on top of that basis via Total (the form defaults it to
	// 0 so margin is not double-counted unless the user asks for both).
	externalCost, msg := moneyField(r, "external_cost", "تكلفة الشغل الخارجي")
	if msg != "" {
		return pricedLine{}, msg
	}
	marginPct, msg := intField(r, "margin_pct", "نسبة الهامش", 0, 1000)
	if msg != "" {
		return pricedLine{}, msg
	}
	basis, err := pricing.ExternalCost(externalCost, marginPct)
	if err != nil {
		return pricedLine{}, tooLargeMsg
	}
	return finishBasisLineWithTrueCost("external", label, qty, profitPct, basis, externalCost, map[string]any{
		"external_cost_piasters": int64(externalCost), "margin_pct": marginPct,
	})
}

func priceDirectLine(r *http.Request, label string, qty, profitPct int) (pricedLine, string) {
	// Tier rows parsed strictly (Task 21): a row is all-or-nothing,
	// except max may be left empty for the open-ended top tier
	// (DirectSaleCost's MaxSheets == 0, which then requires min >= 1).
	var tiers []pricing.PriceTier
	var tierRecord []map[string]any
	for i := 1; i <= 3; i++ {
		minS := strings.TrimSpace(r.FormValue(fmt.Sprintf("tier_min_%d", i)))
		maxS := strings.TrimSpace(r.FormValue(fmt.Sprintf("tier_max_%d", i)))
		priceS := strings.TrimSpace(r.FormValue(fmt.Sprintf("tier_price_%d", i)))
		if minS == "" && maxS == "" && priceS == "" {
			continue
		}
		minQty, okMin := parseIntField(minS)
		maxQty, okMax := 0, true
		if maxS != "" {
			maxQty, okMax = parseIntField(maxS)
		}
		price, okPrice := parseMoneyEGP(priceS)
		if !okMin || !okMax || !okPrice ||
			minQty < 0 || minQty > 10_000_000 || maxQty < 0 || maxQty > 10_000_000 ||
			(maxQty == 0 && minQty < 1) || (maxQty != 0 && maxQty < minQty) {
			return pricedLine{}, "شريحة السعر مش صح — راجع من/لحد والسعر (سيب «لحد» فاضية لآخر شريحة مفتوحة، والسعر بالجنيه وماينفعش يكون سالب)"
		}
		tiers = append(tiers, pricing.PriceTier{MinSheets: minQty, MaxSheets: maxQty, PricePerSheet: price})
		tierRecord = append(tierRecord, map[string]any{
			"min_qty": minQty, "max_qty": maxQty, "unit_price_piasters": int64(price),
		})
	}
	if len(tiers) == 0 {
		return pricedLine{}, "اكتب شريحة سعر واحدة على الأقل لسعر الوحدة"
	}
	cost, err := pricing.DirectSaleCost(qty, tiers)
	if err != nil {
		// Tiers are pre-validated, so this is an uncovered quantity or
		// the overflow guard; the tier message covers the common case
		// and the cap check in finishBasisLine covers the rest. An
		// overflow-scale covered tier still lands here, so name both.
		return pricedLine{}, "مفيش شريحة سعر بتغطي الكمية دي — راجع الشرائح، أو الأرقام كبيرة زيادة عن اللزوم"
	}
	return finishBasisLine("direct", label, qty, profitPct, cost, map[string]any{
		"tiers": tierRecord,
	})
}

// priceServicesLine is paper prints & services: an honest services
// line, qty × unit price, both validated server-side. There is no
// pricing function for this tab and none is invented.
func priceServicesLine(r *http.Request, label string, qty, profitPct int) (pricedLine, string) {
	unitPrice, msg := moneyField(r, "unit_price", "سعر الوحدة")
	if msg != "" {
		return pricedLine{}, msg
	}
	if rateExceedsCap(unitPrice, qty) {
		return pricedLine{}, tooLargeMsg
	}
	cost := money.Piaster(int64(unitPrice) * int64(qty))
	return finishBasisLine("services", label, qty, profitPct, cost, map[string]any{
		"unit_price_piasters": int64(unitPrice),
	})
}

func priceNCRLine(r *http.Request, label string, qty, profitPct int) (pricedLine, string) {
	copies, msg := intField(r, "copies", "عدد النسخ (أصل وصور)", 1, 100)
	if msg != "" {
		return pricedLine{}, msg
	}
	colours, msg := intField(r, "colours", "عدد الألوان", 1, 100)
	if msg != "" {
		return pricedLine{}, msg
	}
	unitPrice, msg := moneyField(r, "unit_price", "سعر الوحدة")
	if msg != "" {
		return pricedLine{}, msg
	}
	cost, err := pricing.NCRCost(copies, colours, qty, unitPrice)
	if err != nil {
		return pricedLine{}, tooLargeMsg
	}
	return finishBasisLine("ncr", label, qty, profitPct, cost, map[string]any{
		"copies": copies, "colours": colours, "unit_price_piasters": int64(unitPrice),
	})
}

func priceBooksLine(r *http.Request, label string, qty, profitPct int) (pricedLine, string) {
	pages, msg := intField(r, "pages", "عدد الصفحات", 1, 100_000)
	if msg != "" {
		return pricedLine{}, msg
	}
	bindingPrice, msg := moneyField(r, "binding_price", "سعر التجليد للصفحة")
	if msg != "" {
		return pricedLine{}, msg
	}
	cost, err := pricing.BooksCost(pages, qty, bindingPrice)
	if err != nil {
		return pricedLine{}, tooLargeMsg
	}
	return finishBasisLine("books", label, qty, profitPct, cost, map[string]any{
		"pages": pages, "binding_price_piasters": int64(bindingPrice),
	})
}

func priceOffsetLine(r *http.Request, sqldb *sql.DB, label string, qty, profitPct int, finishing []pricing.FinishingService, branchID int64) (pricedLine, string) {
	paperID, ok := parseIntField(r.FormValue("paper_id"))
	if !ok {
		return pricedLine{}, "اختار الورق من الكتالوج"
	}
	var paperKind, paperUnit string
	var paperPrice int64
	var paperGSM, paperWidthMM, paperHeightMM, paperStock int
	// Branch stock rides along for the zero/insufficient-stock
	// warning below (branch_stock is the real per-branch balance;
	// papers.stock_sheets is a display total only).
	err := sqldb.QueryRowContext(r.Context(),
		`SELECT kind, gsm, price_per_sheet, width_mm, height_mm, unit,
		        COALESCE((SELECT qty FROM branch_stock WHERE paper_id = papers.id AND branch_id = ?), 0)
		 FROM papers WHERE id = ?`, branchID, paperID,
	).Scan(&paperKind, &paperGSM, &paperPrice, &paperWidthMM, &paperHeightMM, &paperUnit, &paperStock)
	if err != nil {
		return pricedLine{}, "الورق المختار مش موجود في الكتالوج"
	}
	machineID, ok := parseIntField(r.FormValue("machine_id"))
	if !ok {
		return pricedLine{}, "اختار الماكينة"
	}
	var machineName string
	var platePrice, impressionPrice int64
	err = sqldb.QueryRowContext(r.Context(),
		"SELECT name, plate_price, impression_price FROM machines WHERE id = ?", machineID,
	).Scan(&machineName, &platePrice, &impressionPrice)
	if err != nil {
		return pricedLine{}, "الماكينة المختارة مش موجودة"
	}
	colours, ok := parseIntField(r.FormValue("colours"))
	if !ok || colours <= 0 || colours > 100 {
		return pricedLine{}, "عدد الألوان لازم يكون أكبر من صفر"
	}
	waste, ok := parseIntField(r.FormValue("waste_sheets"))
	if !ok || waste < 0 || waste > 1_000_000 {
		return pricedLine{}, "الهالك لازم يكون صفر أو أكتر"
	}
	// Optional item size drives the pieces-per-sheet suggestion and the
	// 1-per-sheet trap warning (Task 13 semantics; this branch predates
	// pricing.SuggestPieces, so the identical Imposition fit is used).
	itemW, itemH, hasItem, msg := optionalItemSize(r)
	if msg != "" {
		return pricedLine{}, msg
	}
	suggested := 0
	if hasItem {
		suggested = pricing.Imposition(itemW, itemH, float64(paperWidthMM)/10, float64(paperHeightMM)/10)
	}
	pieces := 0
	if strings.TrimSpace(r.FormValue("pieces_per_sheet")) == "" {
		pieces = suggested
		if pieces <= 0 {
			return pricedLine{}, "اكتب النسخ في الفرخ، أو اكتب مقاس الشغلانة وهنقترحها"
		}
	} else {
		var ok bool
		pieces, ok = parseIntField(r.FormValue("pieces_per_sheet"))
		if !ok || pieces <= 0 || pieces > 100_000 {
			return pricedLine{}, "النسخ في الفرخ لازم تكون أكبر من صفر"
		}
	}
	// Bound the cost composition before any multiplication can wrap
	// (catalog prices × sheets/colours, then Total's cost × profit).
	sheets := (qty+pieces-1)/pieces + waste
	if rateExceedsCap(money.Piaster(paperPrice), sheets) ||
		rateExceedsCap(money.Piaster(platePrice), colours) ||
		rateExceedsCap(money.Piaster(impressionPrice), colours) ||
		finishingExceedsCap(finishing, qty, sheets) {
		return pricedLine{}, tooLargeMsg
	}
	breakdown, err := pricing.OffsetCost(pricing.OffsetInput{
		Qty: qty, PiecesPerSheet: pieces, WasteSheets: waste, Colours: colours,
		PaperPrice: money.Piaster(paperPrice), PlatePrice: money.Piaster(platePrice),
		ImpressionPrice: money.Piaster(impressionPrice), Finishing: finishing,
	})
	if err != nil {
		return pricedLine{}, pricingErrMsg(err, "فيه قيمة مش صح في حساب الأوفست — راجع الأرقام وحاول تاني")
	}
	if costExceedsCap(breakdown.TotalCost) {
		return pricedLine{}, tooLargeMsg
	}
	afterProfit, _, _, _, err := pricing.Total(breakdown.TotalCost, profitPct, 0, 0)
	if err != nil {
		return pricedLine{}, pricingErrMsg(err, "نسبة الربح لازم تكون صفر أو أكتر — الربح السالب مش مقبول")
	}
	record := map[string]any{
		"tab": "offset", "label": label, "qty": qty, "profit_pct": profitPct,
		"paper_id": paperID, "paper_kind": paperKind, "paper_price_piasters": paperPrice,
		"machine_id": machineID, "machine_name": machineName,
		"plate_price_piasters": platePrice, "impression_price_piasters": impressionPrice,
		"colours": colours, "pieces_per_sheet": pieces, "waste_sheets": waste,
		"finishing": finishingRecord(finishing),
		"pulls":     breakdown.Pulls, "sheets": breakdown.Sheets,
		"paper_cost_piasters": int64(breakdown.PaperCost), "print_cost_piasters": int64(breakdown.PrintCost),
		"finishing_cost_piasters": int64(breakdown.FinishingCost),
		"cost_piasters":           int64(breakdown.TotalCost), "after_profit_piasters": int64(afterProfit),
	}
	if hasItem {
		record["item_w_cm"], record["item_h_cm"] = itemW, itemH
		record["suggested_pieces_per_sheet"] = suggested
	}
	priced := pricedLine{label: label, afterProfit: afterProfit, pricingJSON: marshalRecord(record)}
	if suggested > 0 {
		priced.suggestion = fmt.Sprintf("المقترح لمقاس الشغلانة على الفرخ ده: %s في الفرخ", arabicCountLabel(suggested, "نسخة", "نسختان", "نسخ"))
	}
	if pieces == 1 && suggested >= 4 {
		priced.warning = fmt.Sprintf("تحذير: كاتب نسخة واحدة في الفرخ، والمقاس يركب %s في الفرخ — راجع قبل ما تكمل عشان ما تحرقش ورق على الفاضي", arabicCountLabel(suggested, "نسخة", "نسختان", "نسخ"))
	}
	// Zero/insufficient paper stock warns but never blocks saving
	// the draft: the paper may be bought before production, but
	// the user must see it now, not at finalise. Sheets compare
	// directly only when the paper is counted in sheets; another
	// unit (ream/roll/…) still warns at zero, where the unit
	// cannot change the meaning.
	if stockWarning := paperStockWarning(paperKind, paperGSM, paperUnit, paperStock, breakdown.Sheets); stockWarning != "" {
		if priced.warning != "" {
			priced.warning += " — "
		}
		priced.warning += stockWarning
	}
	return priced, ""
}

// paperStockWarning renders the warn-not-block stock message for
// an offset line needing sheets of the selected paper, or "" when
// the branch stock covers it (or cannot be compared: a non-sheet
// unit with stock on hand).
func paperStockWarning(kind string, gsm int, unit string, stock, sheets int) string {
	label := fmt.Sprintf("%s %d جرام", kind, gsm)
	if stock <= 0 {
		return fmt.Sprintf("تحذير: مخزون الورق المختار (%s) في فرعك صفر — الشغلانة محتاجة %d فرخ. المسودة اتحفظت زي ما هي، بس اتأكد إن الورق هيتوفر قبل التنفيذ", label, sheets)
	}
	if (unit == "" || unit == store.UnitSheet) && stock < sheets {
		return fmt.Sprintf("تحذير: مخزون الورق المختار (%s) في فرعك %d فرخ بس — الشغلانة محتاجة %d فرخ. المسودة اتحفظت زي ما هي، بس اتأكد إن الورق هيتوفر قبل التنفيذ", label, stock, sheets)
	}
	return ""
}

func priceDigitalLine(r *http.Request, label string, qty, profitPct int, finishing []pricing.FinishingService) (pricedLine, string) {
	itemW, msg := requiredDim(r, "item_w_cm", "عرض الشغلانة")
	if msg != "" {
		return pricedLine{}, msg
	}
	itemH, msg := requiredDim(r, "item_h_cm", "طول الشغلانة")
	if msg != "" {
		return pricedLine{}, msg
	}
	paperW, msg := requiredDim(r, "paper_w_cm", "عرض الورق")
	if msg != "" {
		return pricedLine{}, msg
	}
	paperH, msg := requiredDim(r, "paper_h_cm", "طول الورق")
	if msg != "" {
		return pricedLine{}, msg
	}
	var tiers []pricing.PriceTier
	var tierRecord []map[string]any
	for i := 1; i <= 3; i++ {
		minS := strings.TrimSpace(r.FormValue(fmt.Sprintf("tier_min_%d", i)))
		maxS := strings.TrimSpace(r.FormValue(fmt.Sprintf("tier_max_%d", i)))
		priceS := strings.TrimSpace(r.FormValue(fmt.Sprintf("tier_price_%d", i)))
		if minS == "" && maxS == "" && priceS == "" {
			continue
		}
		minSheets, okMin := parseIntField(minS)
		maxSheets, okMax := parseIntField(maxS)
		price, okPrice := parseMoneyEGP(priceS)
		if !okMin || !okMax || !okPrice || minSheets < 0 || maxSheets < minSheets || maxSheets > 10_000_000 {
			return pricedLine{}, "شريحة السعر مش صح — راجع من/لحد والسعر (السعر بالجنيه وماينفعش يكون سالب)"
		}
		tiers = append(tiers, pricing.PriceTier{MinSheets: minSheets, MaxSheets: maxSheets, PricePerSheet: price})
		tierRecord = append(tierRecord, map[string]any{
			"min_sheets": minSheets, "max_sheets": maxSheets, "price_piasters": int64(price),
		})
	}
	if len(tiers) == 0 {
		return pricedLine{}, "اكتب شريحة سعر واحدة على الأقل لسعر الفرخ"
	}
	// Bound the cost composition before any multiplication can wrap:
	// tier price × sheets (then Total's cost × profit) is exactly the
	// composition that used to overflow int64 at the input caps. Only
	// the tier that would apply (first covering the sheet count, as
	// DigitalCost picks) is bounded; a non-fitting item or uncovered
	// sheet count keeps DigitalCost's own error below.
	if pieces := pricing.Imposition(itemW, itemH, paperW, paperH); pieces > 0 {
		sheets := (qty + pieces - 1) / pieces
		for _, tier := range tiers {
			if sheets >= tier.MinSheets && sheets <= tier.MaxSheets {
				if rateExceedsCap(tier.PricePerSheet, sheets) {
					return pricedLine{}, tooLargeMsg
				}
				break
			}
		}
		if finishingExceedsCap(finishing, qty, sheets) {
			return pricedLine{}, tooLargeMsg
		}
	}
	breakdown, err := pricing.DigitalCost(pricing.DigitalInput{
		Qty: qty, ItemW: itemW, ItemH: itemH, PaperW: paperW, PaperH: paperH,
		Tiers: tiers, Finishing: finishing,
	})
	if err != nil {
		return pricedLine{}, "الحساب مش راكب — اتأكد إن مقاس الشغلانة يركب على الورق وإن فيه شريحة سعر بتغطي عدد الفروخ"
	}
	if costExceedsCap(breakdown.Total) {
		return pricedLine{}, tooLargeMsg
	}
	afterProfit, _, _, _, err := pricing.Total(breakdown.Total, profitPct, 0, 0)
	if err != nil {
		return pricedLine{}, pricingErrMsg(err, "نسبة الربح لازم تكون صفر أو أكتر — الربح السالب مش مقبول")
	}
	record := map[string]any{
		"tab": "digital", "label": label, "qty": qty, "profit_pct": profitPct,
		"item_w_cm": itemW, "item_h_cm": itemH, "paper_w_cm": paperW, "paper_h_cm": paperH,
		"tiers": tierRecord, "finishing": finishingRecord(finishing),
		"pieces_per_sheet": breakdown.PiecesPerSheet, "sheets": breakdown.Sheets,
		"price_per_sheet_piasters": int64(breakdown.PricePerSheet),
		"finishing_cost_piasters":  int64(breakdown.FinishingCost),
		"cost_piasters":            int64(breakdown.Total), "after_profit_piasters": int64(afterProfit),
	}
	return pricedLine{
		label: label, afterProfit: afterProfit, pricingJSON: marshalRecord(record),
		suggestion: fmt.Sprintf("التركيب: %s في الفرخ، والشغلانة محتاجة %s", arabicCountLabel(breakdown.PiecesPerSheet, "نسخة", "نسختان", "نسخ"), arabicCountLabel(breakdown.Sheets, "فرخ", "فرخان", "أفرخ")),
	}, ""
}

// selectedFinishing loads the checked finishing services from the catalog
// by id — labels, bases and rates come from the DB, never the form. An
// unknown id is a validation error, not a silent skip.
func selectedFinishing(r *http.Request, sqldb *sql.DB) ([]pricing.FinishingService, string) {
	var services []pricing.FinishingService
	seen := map[int]bool{}
	for _, raw := range r.Form["finishing_id"] {
		id, ok := parseIntField(raw)
		if !ok || seen[id] {
			if !ok {
				return nil, "خدمة التشطيب المختارة مش موجودة"
			}
			continue
		}
		seen[id] = true
		var label, basis string
		var rate int64
		err := sqldb.QueryRowContext(r.Context(),
			"SELECT label, basis, rate FROM finishing_services WHERE id = ?", id,
		).Scan(&label, &basis, &rate)
		if err != nil {
			return nil, "خدمة التشطيب المختارة مش موجودة"
		}
		services = append(services, pricing.FinishingService{
			Label: label, Basis: basis, Rate: money.Piaster(rate),
		})
	}
	return services, ""
}

func finishingRecord(finishing []pricing.FinishingService) []map[string]any {
	record := make([]map[string]any, 0, len(finishing))
	for _, f := range finishing {
		record = append(record, map[string]any{
			"label": f.Label, "basis": f.Basis, "rate_piasters": int64(f.Rate),
		})
	}
	return record
}

func marshalRecord(record map[string]any) string {
	encoded, err := json.Marshal(record)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

// optionalItemSize parses the offset item size: both dimensions or
// neither. Dimensions are centimetres (sizes, not money).
func optionalItemSize(r *http.Request) (w, h float64, present bool, msg string) {
	wRaw := strings.TrimSpace(r.FormValue("item_w_cm"))
	hRaw := strings.TrimSpace(r.FormValue("item_h_cm"))
	if wRaw == "" && hRaw == "" {
		return 0, 0, false, ""
	}
	if wRaw == "" || hRaw == "" {
		return 0, 0, false, "اكتب مقاس الشغلانة كامل (العرض والطول بالسم) أو سيبه فاضي"
	}
	w, okW := parseDim(wRaw)
	h, okH := parseDim(hRaw)
	if !okW || !okH {
		return 0, 0, false, "مقاس الشغلانة لازم يكون أرقام أكبر من صفر (بالسم)"
	}
	return w, h, true, ""
}

func requiredDim(r *http.Request, field, name string) (float64, string) {
	dim, ok := parseDim(strings.TrimSpace(r.FormValue(field)))
	if !ok {
		return 0, name + " لازم يكون رقم أكبر من صفر (بالسم)"
	}
	return dim, ""
}

// parseDim parses a centimetre dimension.
func parseDim(raw string) (float64, bool) {
	return parsePositiveDecimal(raw)
}

// parsePositiveDecimal parses a physical quantity (cm, metres,
// minutes): a plain positive decimal, no NaN/Inf, no exponent tricks
// beyond ParseFloat's grammar checks, capped at 10,000.
func parsePositiveDecimal(raw string) (float64, bool) {
	if raw == "" || strings.ContainsAny(raw, ",eE") {
		return 0, false
	}
	dim, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(dim) || math.IsInf(dim, 0) || dim <= 0 || dim > 10_000 {
		return 0, false
	}
	return dim, true
}

// parseIntField parses a strict base-10 integer (sign allowed so that
// qty −100 and profit −50 reach the range checks and get their Arabic
// messages instead of a generic parse failure).
func parseIntField(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return n, true
}

// parseMoneyEGP parses an EGP amount to piasters with a strict grammar:
// digits with an optional 1–2 digit fraction ("6", "6.5", "6.00"). No
// sign, no commas, no exponent, never a float.
func parseMoneyEGP(raw string) (money.Piaster, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	whole, frac, hasFrac := strings.Cut(raw, ".")
	if whole == "" || len(whole) > 9 || !allDigits(whole) {
		return 0, false
	}
	piasters, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return 0, false
	}
	piasters *= 100
	if hasFrac {
		if len(frac) < 1 || len(frac) > 2 || !allDigits(frac) {
			return 0, false
		}
		fracValue, err := strconv.ParseInt(frac, 10, 64)
		if err != nil {
			return 0, false
		}
		if len(frac) == 1 {
			fracValue *= 10
		}
		piasters += fracValue
	}
	return money.Piaster(piasters), true
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return len(s) > 0
}

// parseDiscountPct parses the totals form's discount_pct field: an
// integer percent in [0, 100]. Empty means 0 (clearing the field
// clears the discount); anything else — negative, over 100, decimal,
// non-numeric — is a validation message mentioning الخصم, and the
// stored discount is left untouched. The store re-validates
// (SetInvoiceDiscount) and the column CHECKs it: this is the first of
// three lines of defence, never the only one.
func parseDiscountPct(r *http.Request) (int, string) {
	raw := strings.TrimSpace(r.FormValue("discount_pct"))
	if raw == "" {
		return 0, ""
	}
	pct, ok := parseIntField(raw)
	if !ok || pct < 0 || pct > 100 {
		return 0, "نسبة الخصم لازم تكون رقم صحيح من 0 لـ 100"
	}
	return pct, ""
}

// WorkOrderSetDiscount serves POST /work-orders/new/discount: it
// stores the discount percent on the user's current draft invoice
// (D5), so the totals form can enter the audit variant the pricing
// pipeline always supported. Same gates as adding a line (auth,
// CSRF, invoices.create — editing draft totals is pricing authority);
// validation runs before any draft creation, so a refused percent
// neither changes the draft nor burns an invoices/month slot. A
// successful set writes its activity entry in the store
// transaction (actor, invoice, old->new percent).
func (s *Server) WorkOrderSetDiscount(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if err := r.ParseForm(); err != nil {
			renderForbidden403(w)
			return
		}
		storedToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
			renderForbidden403(w)
			return
		}
		st, sqldb, err := s.workOrderStore(r)
		if errors.Is(err, errSystemSession) {
			http.Error(w, "صفحة أوامر الشغل للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !requirePermission(w, r, sqldb, "invoices", "create", "مش مسموح لك تعدل خصم الفواتير") {
			return
		}
		pct, validationErr := parseDiscountPct(r)
		if validationErr != "" {
			draftID, err := s.currentDraft(r.Context(), st, sqldb, user, false)
			if err != nil {
				s.renderWorkOrderStoreError(w, r, st, sqldb, 0, err)
				return
			}
			s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusUnprocessableEntity, validationErr, "", "", "")
			return
		}
		draftID, err := s.currentDraft(r.Context(), st, sqldb, user, true)
		if err != nil {
			s.renderWorkOrderStoreError(w, r, st, sqldb, 0, err)
			return
		}
		if err := st.SetInvoiceDiscount(r.Context(), draftID, pct, user.ID); err != nil {
			if errors.Is(err, store.ErrDiscountOutOfRange) || errors.Is(err, store.ErrInvoiceDiscountLocked) || errors.Is(err, store.ErrStorefrontState) {
				s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusUnprocessableEntity, err.Error(), "", "", "")
				return
			}
			s.renderWorkOrderStoreError(w, r, st, sqldb, draftID, err)
			return
		}
		s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusOK, "",
			"اتسجل الخصم على المسودة", "", "")
	})(w, r)
}

// listCustomerOptions loads the picker options: every customer of the
// tenant, name order. Customers are tenant-shared (migration 019, no
// branch_id), so there is deliberately no branch filter — a branch-2
// draft may link the same customer a branch-1 draft does, and the
// readers (debt/statement/portal) scope by the invoice's branch.
// The 500 cap mirrors the quotations picker (the default plan's
// customer limit); the draft's current customer is always included
// even past the cap, so the selected option can never vanish.
// Known limit: past 500 customers, anyone beyond the first 500 by
// name cannot be picked here (no search/pagination yet) — raising
// the plan's customer limit means revisiting this picker.
func listCustomerOptions(ctx context.Context, sqldb *sql.DB, currentID int64, currentName string) ([]woCustomerOption, error) {
	rows, err := sqldb.QueryContext(ctx,
		"SELECT id, name FROM customers ORDER BY name, id LIMIT 500")
	if err != nil {
		return nil, fmt.Errorf("list customers for picker: %w", err)
	}
	defer rows.Close()
	var options []woCustomerOption
	found := currentID == 0
	for rows.Next() {
		var option woCustomerOption
		if err := rows.Scan(&option.ID, &option.Name); err != nil {
			return nil, fmt.Errorf("scan customer option: %w", err)
		}
		if option.ID == currentID {
			found = true
		}
		options = append(options, option)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		options = append([]woCustomerOption{{ID: currentID, Name: currentName}}, options...)
	}
	return options, nil
}

// parseCustomerPicker parses the picker's customer_id field: empty
// (or "0") is walk-in — no customer — and anything else must be a
// positive integer id. Existence is the store's check
// (SetInvoiceCustomer); this is only the shape.
func parseCustomerPicker(r *http.Request) (int64, string) {
	raw := strings.TrimSpace(r.FormValue("customer_id"))
	if raw == "" || raw == "0" {
		return 0, ""
	}
	id, ok := parseIntField(raw)
	if !ok || id <= 0 {
		return 0, "اختار العميل من القايمة، أو سيبه «من غير عميل» لو الزبون عابر"
	}
	return int64(id), ""
}

// WorkOrderSetCustomer serves POST /work-orders/new/customer: it
// links the user's current draft invoice to the picked customer (or
// clears the link for a walk-in), so the finalised invoice drives
// the portal, debt, statement and follow-ups. Same gates as adding a
// line (auth, CSRF, invoices.create — editing the draft); the
// picker and its customer names render only behind that same gate. Validation — shape and
// existence — runs before any draft creation, so a refused pick
// neither changes the draft nor burns an invoices/month slot; the
// store re-checks existence and the draft lock in its transaction.
func (s *Server) WorkOrderSetCustomer(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if err := r.ParseForm(); err != nil {
			renderForbidden403(w)
			return
		}
		storedToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
			renderForbidden403(w)
			return
		}
		st, sqldb, err := s.workOrderStore(r)
		if errors.Is(err, errSystemSession) {
			http.Error(w, "صفحة أوامر الشغل للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !requirePermission(w, r, sqldb, "invoices", "create", "مش مسموح لك تعدل عميل الفواتير") {
			return
		}
		customerID, validationErr := parseCustomerPicker(r)
		if validationErr == "" && customerID > 0 {
			var exists int
			err := sqldb.QueryRowContext(r.Context(),
				"SELECT COUNT(*) FROM customers WHERE id = ?", customerID,
			).Scan(&exists)
			if err != nil {
				log.Printf("work order customer lookup: %v", err)
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if exists == 0 {
				validationErr = store.ErrInvoiceCustomerNotFound.Error()
			}
		}
		if validationErr != "" {
			draftID, err := s.currentDraft(r.Context(), st, sqldb, user, false)
			if err != nil {
				s.renderWorkOrderStoreError(w, r, st, sqldb, 0, err)
				return
			}
			s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusUnprocessableEntity, validationErr, "", "", "")
			return
		}
		draftID, err := s.currentDraft(r.Context(), st, sqldb, user, true)
		if err != nil {
			s.renderWorkOrderStoreError(w, r, st, sqldb, 0, err)
			return
		}
		if err := st.SetInvoiceCustomer(r.Context(), draftID, customerID, user.ID); err != nil {
			if errors.Is(err, store.ErrInvoiceCustomerNotFound) || errors.Is(err, store.ErrInvoiceCustomerLocked) || errors.Is(err, store.ErrStorefrontState) {
				s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusUnprocessableEntity, err.Error(), "", "", "")
				return
			}
			s.renderWorkOrderStoreError(w, r, st, sqldb, draftID, err)
			return
		}
		notice := "اتسجل العميل على المسودة"
		if customerID == 0 {
			notice = "المسودة بقت من غير عميل (زبون عابر)"
		}
		s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusOK, "", notice, "", "")
	})(w, r)
}

// priceSizedLine is the by-size section (EgyPrint item 3): a toggle
// between area (length x width cm, price/m²) and linear metre
// (length cm, price/linear-m), optional minimum billable area. With
// a catalog product picked, the price resolves server-side at the
// draft customer's price level and any posted unit_price is ignored,
// and the product min-area is a floor (effective min = max(posted,
// product min)); without one, the entered rate is the calculator
// input (outdoor precedent). Totals reuse pricing.AreaCost/
// LinearCost + Total.
func priceSizedLine(r *http.Request, st *store.Store, label string, qty, profitPct int, level string, branchID int64) (pricedLine, string) {
	mode := strings.TrimSpace(r.FormValue("mode"))
	if mode != store.SizedModeArea && mode != store.SizedModeLinear {
		return pricedLine{}, "اختار التسعير بالمساحة أو بالمتر الطولي"
	}
	lengthCm, msg := decimalField(r, "length_cm", "الطول بالسم")
	if msg != "" {
		return pricedLine{}, msg
	}
	var widthCm float64
	if mode == store.SizedModeArea {
		widthCm, msg = decimalField(r, "width_cm", "العرض بالسم")
		if msg != "" {
			return pricedLine{}, msg
		}
	}
	var minArea float64
	if raw := strings.TrimSpace(r.FormValue("min_area_m2")); raw != "" {
		parsed, ok := parsePositiveDecimal(raw)
		if !ok {
			return pricedLine{}, "الحد الأدنى للمساحة لازم يكون رقم أكبر من صفر أو سيبه فاضي"
		}
		minArea = parsed
	}
	var unitPrice money.Piaster
	record := map[string]any{
		"mode": mode, "length_cm": lengthCm, "width_cm": widthCm,
		"min_area_m2": minArea, "price_level": level,
		"pricing_basis": "sized_exact",
	}
	if raw := strings.TrimSpace(r.FormValue("product")); raw != "" {
		source, publicID, found := strings.Cut(raw, "|")
		if !found || publicID == "" {
			return pricedLine{}, "اختار المنتج من القايمة"
		}
		resolved, err := st.ResolveCatalogPrice(r.Context(), source, publicID, level, branchID)
		if err != nil {
			return pricedLine{}, "المنتج المختار مش موجود في الكتالوج"
		}
		if resolved.Kind != mode {
			return pricedLine{}, "المنتج المختار مش بيتسعر بالطريقة دي — غيّر طريقة التسعير أو المنتج"
		}
		unitPrice = resolved.Price
		minArea = math.Max(minArea, resolved.MinAreaM2)
		record["min_area_m2"] = minArea
		record["product_source"] = source
		record["product_public_id"] = publicID
		record["product_name"] = resolved.Name
	} else {
		price, msg := moneyField(r, "unit_price", "سعر المتر")
		if msg != "" {
			return pricedLine{}, msg
		}
		unitPrice = price
	}
	record["unit_price_piasters"] = int64(unitPrice)
	var cost money.Piaster
	var err error
	if mode == store.SizedModeArea {
		cost, err = pricing.AreaCost(lengthCm, widthCm, unitPrice, qty, minArea)
	} else {
		cost, err = pricing.LinearCost(lengthCm, unitPrice, qty)
	}
	if err != nil {
		return pricedLine{}, tooLargeMsg
	}
	return finishBasisLine("sized", label, qty, profitPct, cost, record)
}
