// Work-order page (Stage 3, Task 16): GET /work-orders/new renders the
// 11-tab shell — offset and digital functional, the other nine tabs
// disabled with «قريبًا» (Stage 4 builds them; no fake forms) — plus the
// current draft's lines and totals recomputed from the stored lines.
// POST /work-orders/new/lines prices one offset or digital job
// SERVER-side via the pricing package and appends it to the draft.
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

// disabledTabs are the nine Stage 4 tabs, in audit order. They render as
// disabled buttons — visible, honest, and not fake forms.
var disabledTabs = []string{
	"أوت دور / إن دور + DTF",
	"سلك سكرين",
	"ليزر",
	"كرتون",
	"شغل خارجي",
	"منتجات بيع مباشر",
	"مطبوعات ورقية وخدمات",
	"دفاتر NCR",
	"كتب ونوتات",
}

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
	Label       string
	Qty         int
	Cost        string
	AfterProfit string
}

type woPage struct {
	Error        string
	Notice       string
	Suggestion   string
	Warning      string
	CSRFToken    string
	DisabledTabs []string
	Papers       []store.Paper
	Machines     []woMachine
	Finishing    []woFinishing
	Lines        []woLine
	Subtotal     string
	VAT          string
	Grand        string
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
		draftID, err := s.currentDraft(r.Context(), st, sqldb, user.ID, true)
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
			http.Error(w, "forbidden", http.StatusForbidden)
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
			http.Error(w, "forbidden", http.StatusForbidden)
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
		// untouched and creates nothing.
		priced, validationErr := priceWorkOrderLine(r, sqldb)
		if validationErr != "" {
			draftID, err := s.currentDraft(r.Context(), st, sqldb, user.ID, false)
			if err != nil {
				s.renderWorkOrderStoreError(w, r, st, sqldb, 0, err)
				return
			}
			s.renderWorkOrder(w, r, st, sqldb, draftID, http.StatusUnprocessableEntity, validationErr, "", "", "")
			return
		}
		draftID, err := s.currentDraft(r.Context(), st, sqldb, user.ID, true)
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

// renderWorkOrderStoreError renders a draft-create/AddLine failure
// without leaking raw internal error text to the page. The one
// user-facing failure — the invoices/month limit, whose message is
// already Egyptian Arabic («الحد الأقصى…») — keeps its message at 422;
// anything else is logged server-side and shown as a generic Arabic
// 500. (AddLine's own Arabic validation errors are unreachable from
// here: label/qty/unit-price are validated before the call.)
func (s *Server) renderWorkOrderStoreError(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, draftID int64, err error) {
	if strings.Contains(err.Error(), "الحد الأقصى") {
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

// currentDraft returns the user's latest draft invoice id, creating one
// when create is true and none exists. It returns 0 (and no error) when
// none exists and create is false.
func (s *Server) currentDraft(ctx context.Context, st *store.Store, sqldb *sql.DB, userID int64, create bool) (int64, error) {
	var id int64
	err := sqldb.QueryRowContext(ctx,
		"SELECT id FROM invoices WHERE created_by = ? AND status = ? ORDER BY id DESC LIMIT 1",
		userID, store.InvoiceStatusDraft,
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
	inv, err := st.CreateDraft(ctx, userID, 0)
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
		DisabledTabs: disabledTabs, Subtotal: "0.00", VAT: "0.00", Grand: "0.00",
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page.CSRFToken = token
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
	if draftID > 0 {
		lines, err := listDraftLines(r.Context(), sqldb, draftID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page.Lines = lines
		subtotal, vat, grand, err := st.InvoiceTotals(r.Context(), draftID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page.Subtotal, page.VAT, page.Grand = subtotal.String(), vat.String(), grand.String()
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
// lines without it fall back to the stored qty/total.
func listDraftLines(ctx context.Context, sqldb *sql.DB, draftID int64) ([]woLine, error) {
	rows, err := sqldb.QueryContext(ctx,
		`SELECT label, qty, line_total, pricing_json FROM invoice_lines
		 WHERE invoice_id = ? ORDER BY id`, draftID)
	if err != nil {
		return nil, fmt.Errorf("list draft lines: %w", err)
	}
	defer rows.Close()
	var lines []woLine
	for rows.Next() {
		var label, pricingJSON string
		var qty int
		var lineTotal int64
		if err := rows.Scan(&label, &qty, &lineTotal, &pricingJSON); err != nil {
			return nil, fmt.Errorf("scan draft line: %w", err)
		}
		line := woLine{
			Label: label, Qty: qty,
			Cost: money.Piaster(lineTotal).String(), AfterProfit: money.Piaster(lineTotal).String(),
		}
		var record struct {
			Qty               int   `json:"qty"`
			CostPiasters      int64 `json:"cost_piasters"`
			AfterProfitPiastr int64 `json:"after_profit_piasters"`
		}
		if err := json.Unmarshal([]byte(pricingJSON), &record); err == nil && record.Qty > 0 {
			line.Qty = record.Qty
			line.Cost = money.Piaster(record.CostPiasters).String()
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

// priceWorkOrderLine parses and validates the offset/digital form and
// prices it. It returns a non-empty Egyptian Arabic validation message
// (for HTTP 422) instead of a priced line on any bad input — including
// the audit's accepted qty −100 and profit −50%, which must now fail.
func priceWorkOrderLine(r *http.Request, sqldb *sql.DB) (pricedLine, string) {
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
	finishing, msg := selectedFinishing(r, sqldb)
	if msg != "" {
		return pricedLine{}, msg
	}
	switch r.FormValue("tab") {
	case "offset":
		return priceOffsetLine(r, sqldb, label, qty, profitPct, finishing)
	case "digital":
		return priceDigitalLine(r, label, qty, profitPct, finishing)
	default:
		return pricedLine{}, "نوع الشغلانة مش معروف"
	}
}

func priceOffsetLine(r *http.Request, sqldb *sql.DB, label string, qty, profitPct int, finishing []pricing.FinishingService) (pricedLine, string) {
	paperID, ok := parseIntField(r.FormValue("paper_id"))
	if !ok {
		return pricedLine{}, "اختار الورق من الكتالوج"
	}
	var paperKind string
	var paperPrice int64
	var paperWidthMM, paperHeightMM int
	err := sqldb.QueryRowContext(r.Context(),
		"SELECT kind, price_per_sheet, width_mm, height_mm FROM papers WHERE id = ?", paperID,
	).Scan(&paperKind, &paperPrice, &paperWidthMM, &paperHeightMM)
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
		return pricedLine{}, "فيه قيمة مش صح في حساب الأوفست — راجع الأرقام وحاول تاني"
	}
	if costExceedsCap(breakdown.TotalCost) {
		return pricedLine{}, tooLargeMsg
	}
	afterProfit, _, _, _, err := pricing.Total(breakdown.TotalCost, profitPct, 0, 0)
	if err != nil {
		return pricedLine{}, "نسبة الربح لازم تكون صفر أو أكتر — الربح السالب مش مقبول"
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
		priced.suggestion = fmt.Sprintf("المقترح لمقاس الشغلانة على الفرخ ده: %d نسخة في الفرخ", suggested)
	}
	if pieces == 1 && suggested >= 4 {
		priced.warning = fmt.Sprintf("تحذير: كاتب نسخة واحدة في الفرخ، والمقاس يركب %d نسخة في الفرخ — راجع قبل ما تكمل عشان ما تحرقش ورق على الفاضي", suggested)
	}
	return priced, ""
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
		return pricedLine{}, "نسبة الربح لازم تكون صفر أو أكتر — الربح السالب مش مقبول"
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
		suggestion: fmt.Sprintf("التركيب: %d نسخة في الفرخ، والشغلانة محتاجة %d فرخ", breakdown.PiecesPerSheet, breakdown.Sheets),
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

// parseDim parses a centimetre dimension: a plain positive decimal, no
// NaN/Inf, no exponent tricks beyond ParseFloat's grammar checks.
func parseDim(raw string) (float64, bool) {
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
