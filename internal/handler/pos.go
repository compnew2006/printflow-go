// POS cashier (EgyPrint item 1): the /pos surface.
//
//	GET  /pos                                  grid + cart + shift (pos.view)
//	GET  /pos/shifts/{id}, GET /pos/reports    detail tabs + reports (pos_detail_reports.go)
//	POST /pos/terminals|methods|products       settings (pos.manage)
//	POST /pos/bom, /pos/bom/{id}/delete|edit|toggle  product BOM (pos.manage)
//	POST /pos/shifts/open                      open shift (pos.shift)
//	POST /pos/shifts/{id}/lines|clear|checkout sell (pos.sell)
//	POST /pos/shifts/{id}/customer             link cart customer (pos.sell)
//	POST /pos/shifts/{id}/refund               refund (pos.refund)
//	POST /pos/shifts/{id}/close                close + reconcile (pos.shift)
//
// Everything money-shaped is reused: the cart is a draft invoice, a
// sale is a finalised invoice + payment + treasury movement, the grid
// lists the existing catalog next to POS products (store/pos.go).
// CSRF on every POST (checkCustomerCSRF; router-wide RequireCSRF is
// defence in depth), permission checked before any lookup, branch
// scope is the session branch unless branches.cross — a foreign
// shift/terminal/method is a generic refusal, never a leak. Prices
// are read server-side from the DB; only a custom line's price comes
// from the form. /static/pos.js (same-origin, CSP-safe) only adds
// F2/F9, the tendered numpad and modal dimension/returns dialogs
// over the same server forms — search/category chips are GET links
// and every form still works without JS (dialogs render open).
package handler

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
	"printflow-go/internal/middleware"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var posTemplate = template.Must(template.New("pos").Parse(templates.POSHTML))

type posProductRow struct {
	PublicID string
	Source   string
	Name     string
	Price    string // retail
	// EffectivePrice is the server-computed selling price at the
	// page's effective level (linked cart customer's level, else
	// the ?level= preview, else retail) — shown before adding.
	EffectivePrice string
	Area           bool
	Linear         bool
	Levels         string // "تجاري X · جملة Y" when set, else ""
}

// posCustomerOption is one row of the cart customer picker.
type posCustomerOption struct {
	ID         int64
	Name       string
	LevelLabel string
	Selected   bool
}

type posMethodRow struct {
	PublicID string
	Name     string
	Kind     string
	FeeLabel string
	// WalletName/WalletPublicID name the linked treasury wallet
	// ("" when unlinked — sales by this method write no treasury
	// movement, so the page warns and settings offer the link).
	WalletName     string
	WalletPublicID string
	Unlinked       bool
	// CashBankMismatch flags a cash-kind method linked to a
	// non-cash (bank) wallet — a pre-fix auto-link. Settings show
	// it as a danger badge, the page banners it, and checkout
	// refuses cash sales until it is re-linked to a cash drawer.
	CashBankMismatch bool
	// kindCode is the raw method kind (Kind is the Arabic label),
	// for the auto-link-pending decision below.
	kindCode string
	// Default marks a seeded كاش/كارت/تحويل method, which the
	// shift-open POST auto-links; AutoLinkPending is set at
	// render time while no shift is open, so the page shows an
	// informational note instead of the manual-link error.
	Default         bool
	AutoLinkPending bool
}

type posSaleRow struct {
	PublicID      string
	InvoiceNumber string
	Date          string
	ShiftLabel    string
	MethodName    string
	Caption       string
	KindLabel     string
	Amount        string
	FeeAmount     string
	Refunded      string
	Remaining     string
	CanRefund     bool
}

type posClosedRow struct {
	PublicID     string
	TerminalName string
	ClosedAt     string
	ExpectedCash string
	ActualCash   string
	VarianceCash string
	ExpectedCard string
	ActualCard   string
	VarianceCard string
	ExpectedTr   string
	ActualTr     string
	VarianceTr   string
}

type posBOMRow struct {
	PublicID      string
	ProductName   string
	PaperLabel    string
	PaperPublicID string
	Basis         string
	BasisLabel    string
	Qty           string
	WastePct      int
	Active        bool
}

// posCategoryChip is one grid filter chip. Categories are derived
// from what a grid row already is (POS product / catalog paper /
// catalog finishing / per-metre), so no category column exists.
type posCategoryChip struct {
	Key    string
	Label  string
	Active bool
}

type posPage struct {
	Error       string
	Notice      string
	Query       string
	Category    string
	Categories  []posCategoryChip
	RefundQuery string
	CSRF        string
	CanSell     bool
	CanShift    bool
	CanRefund   bool
	CanManage   bool

	Terminals []store.POSTerminal
	// FreeTerminals are session-branch terminals with no open
	// shift — the open-shift form shows while one exists, or
	// while the branch has no terminals at all (fresh branch:
	// defaults are created by the explicit shift-open POST).
	FreeTerminals []store.POSTerminal
	Methods       []posMethodRow
	Wallets       []invoiceWalletOption
	OpenShifts    []store.POSShift
	Closed        []posClosedRow
	// SettingsMethods are the session branch's methods for the
	// manage section (Methods may swap to an open shift's branch
	// at checkout); UnlinkedMethods names checkout methods with
	// no treasury wallet, for the warning banner.
	SettingsMethods []posMethodRow
	UnlinkedMethods string
	// MismatchedMethods names cash methods linked to a bank
	// wallet, for the warning banner.
	MismatchedMethods string
	// AutoLinkMethods names seeded default methods still
	// unlinked only because no shift has been opened yet — the
	// shift-open POST links them, so this is a note, not the
	// manual-link error above.
	AutoLinkMethods string

	// Current shift ("" = none open / none picked).
	ShiftID      string
	TerminalName string
	OpeningFloat string
	// Effective price level for the grid preview + its label; a
	// linked cart customer wins over the ?level= preview pick.
	Level            string
	LevelLabel       string
	CustomerQuery    string
	CartCustomerID   int64
	CartCustomerName string
	Customers        []posCustomerOption
	Products         []posProductRow
	Cart             []store.POSCartLine
	CartGross        string
	CartVAT          string
	CartGrand        string
	Sales            []posSaleRow
	Refundable       []posSaleRow
	ExpectedCash     string
	ExpectedCard     string
	ExpectedTr       string
	// BOM (EgyPrint item 4), CanManage only: session-branch POS
	// products + tenant papers as form options, existing lines.
	BOMProducts []posProductRow
	BOMPapers   []posProductRow
	BOMLines    []posBOMRow
}

// posGate resolves store + scope and enforces one pos.* key before
// any lookup.
func (s *Server) posGate(w http.ResponseWriter, r *http.Request, op, msg string) (*store.Store, *sql.DB, store.BranchScope, bool) {
	st, sqldb, ok := s.sectionStore(w, r, "نقطة البيع للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
	if !ok {
		return nil, nil, store.BranchScope{}, false
	}
	if !requirePermission(w, r, sqldb, "pos", op, msg) {
		return nil, nil, store.BranchScope{}, false
	}
	sc, ok := sessionBranchScope(w, r, sqldb)
	if !ok {
		return nil, nil, store.BranchScope{}, false
	}
	return st, sqldb, sc, true
}

// POSPage serves GET /pos?q=&shift=&msg= (pos.view).
func (s *Server) POSPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, sc, ok := s.posGate(w, r, "view", "مش مسموح لك تشوف نقطة البيع")
		if !ok {
			return
		}
		s.renderPOS(w, r, st, sqldb, sc, http.StatusOK, "")
	})(w, r)
}

func posNotice(code, invoice, change string) string {
	switch code {
	case "opened":
		return "الوردية اتفتحت — بيع براحتك"
	case "sold":
		msg := "البيع تم"
		if invoice != "" {
			msg += " — فاتورة رقم " + invoice
		}
		if change != "" && change != "0.00" {
			msg += " — الباقي للعميل " + change + " جنيه"
		}
		return msg
	case "refunded":
		return "الاسترداد اتسجل"
	case "closed":
		return "الوردية اتقفلت والمطابقة تحت"
	case "saved":
		return "اتحفظ"
	case "cleared":
		return "السلة اتمسحت"
	case "customer":
		return "العميل اتربط بالسلة — الأسعار اللي جاية بمستوى سعره"
	case "walkin":
		return "السلة بقت من غير عميل — الأسعار قطاعي"
	default:
		return ""
	}
}

// posLoadError is the one failure shape for POS data loads: the
// storage detail goes to the server log only and the cashier gets
// the styled Arabic 500 page — never a partial POS page with
// silently empty cart/shift panels, and never the raw error.
func posLoadError(w http.ResponseWriter, what string, err error) {
	log.Printf("pos %s: %v", what, err)
	middleware.WriteErrorPage(w, http.StatusInternalServerError)
}

func (s *Server) renderPOS(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, sc store.BranchScope, status int, errMsg string) {
	user := UserFromContext(r)
	// Rendering NEVER provisions: no terminal/method/wallet is
	// created and no method is wallet-linked here, on GET or on a
	// 422 refusal re-render — otherwise a checkout refusal for an
	// unlinked cash method would silently fix itself and defeat
	// the refusal/retry flow. Provisioning happens only on the
	// explicit shift-open POST (POSShiftOpen). EVERY load failure
	// below (permission checks, terminals, wallets, methods,
	// open/closed shifts, cart customer, customer picker,
	// products, cart, sales, refundable sales, shift totals, BOM
	// lists) surfaces as the styled Arabic 500 via posLoadError,
	// never a silently half-empty page. Legitimately empty data
	// (walk-in cart, no sales yet, no closed shifts) is a nil
	// error from the store and renders normally.
	csrf, err := s.sessionCSRFToken(r)
	if err != nil {
		posLoadError(w, "session csrf", err)
		return
	}
	page := posPage{
		Error:         errMsg,
		Query:         strings.TrimSpace(r.URL.Query().Get("q")),
		Category:      posCategory(r.URL.Query().Get("cat")),
		RefundQuery:   strings.TrimSpace(r.URL.Query().Get("rq")),
		CustomerQuery: strings.TrimSpace(r.URL.Query().Get("cq")),
		CSRF:          csrf,
		Level:         store.PriceLevelRetail,
	}
	// ?level= preview pick; on a refused add-line POST (422
	// re-render, no query) the posted level stands in, so a
	// walk-in sale does not fall back to retail. A linked cart
	// customer still wins over both below.
	level := strings.TrimSpace(r.URL.Query().Get("level"))
	if level == "" {
		level = strings.TrimSpace(r.FormValue("price_level"))
	}
	if store.ValidPriceLevel(level) && level != "" {
		page.Level = level
	}
	if errMsg == "" {
		page.Notice = posNotice(r.URL.Query().Get("msg"),
			r.URL.Query().Get("invoice"), r.URL.Query().Get("change"))
	}
	for _, chip := range []posCategoryChip{
		{Key: "all", Label: "الكل"},
		{Key: "product", Label: "منتجات نقطة البيع"},
		{Key: "paper", Label: "ورق"},
		{Key: "finishing", Label: "تشطيبات"},
		{Key: "meter", Label: "بالمتر"},
	} {
		chip.Active = chip.Key == page.Category
		page.Categories = append(page.Categories, chip)
	}
	for _, gate := range []struct {
		op  string
		dst *bool
	}{
		{"sell", &page.CanSell}, {"shift", &page.CanShift},
		{"refund", &page.CanRefund}, {"manage", &page.CanManage},
	} {
		ok, err := auth.HasPermission(sqldb, user, "pos", gate.op)
		if err != nil {
			posLoadError(w, "permission "+gate.op, err)
			return
		}
		*gate.dst = ok
	}
	// Dropdown options stay in the session branch even for a
	// branches.cross user: terminal/method/wallet picks feed
	// session-branch creates (and a session-branch shift's
	// checkout), which refuse foreign rows — offering them would
	// only dead-end. Cross-branch open/closed shifts still list.
	sessionScope := store.BranchScope{BranchID: sessionBranchID(user)}
	var loadErr error
	if page.Terminals, loadErr = st.ListPOSTerminals(r.Context(), sessionScope); loadErr != nil {
		posLoadError(w, "terminals", loadErr)
		return
	}
	walletByID := map[int64]invoiceWalletOption{}
	walletKindByID := map[int64]string{}
	cashWallets := 0
	wallets, _, err := st.ListWallets(r.Context(), sessionScope)
	if err != nil {
		posLoadError(w, "wallets", err)
		return
	}
	for _, wallet := range wallets {
		opt := invoiceWalletOption{PublicID: wallet.PublicID, Name: wallet.Name}
		page.Wallets = append(page.Wallets, opt)
		walletByID[wallet.ID] = opt
		walletKindByID[wallet.ID] = wallet.Kind
		if wallet.Kind == "cash" {
			cashWallets++
		}
	}
	methodRows := func(methods []store.POSPaymentMethod) []posMethodRow {
		rows := make([]posMethodRow, 0, len(methods))
		for _, m := range methods {
			row := posMethodRow{
				PublicID: m.PublicID, Name: m.Name, Kind: m.KindLabel(), FeeLabel: m.FeeLabel(),
				Unlinked:         m.WalletID == 0,
				CashBankMismatch: m.Kind == store.POSMethodCash && m.WalletID != 0 && walletKindByID[m.WalletID] != "cash",
				Default:          store.IsPOSDefaultMethod(m.Name, m.Kind),
				kindCode:         m.Kind,
			}
			if opt, ok := walletByID[m.WalletID]; ok {
				row.WalletName, row.WalletPublicID = opt.Name, opt.PublicID
			}
			rows = append(rows, row)
		}
		return rows
	}
	methods, err := st.ListPOSPaymentMethods(r.Context(), sessionScope)
	if err != nil {
		posLoadError(w, "methods", err)
		return
	}
	page.Methods = methodRows(methods)
	page.SettingsMethods = page.Methods
	if page.OpenShifts, err = st.ListOpenPOSShifts(r.Context(), sc); err != nil {
		posLoadError(w, "open shifts", err)
		return
	}
	busyTerminals := map[int64]bool{}
	for _, sh := range page.OpenShifts {
		busyTerminals[sh.TerminalID] = true
	}
	for _, terminal := range page.Terminals {
		if !busyTerminals[terminal.ID] {
			page.FreeTerminals = append(page.FreeTerminals, terminal)
		}
	}
	closed, err := st.ListClosedPOSShifts(r.Context(), sc, 10)
	if err != nil {
		posLoadError(w, "closed shifts", err)
		return
	}
	for _, sh := range closed {
		page.Closed = append(page.Closed, posClosedRow{
			PublicID:     sh.PublicID,
			TerminalName: sh.TerminalName, ClosedAt: formatInvoiceDate(sh.ClosedAt),
			ExpectedCash: sh.ExpectedCash.String(), ActualCash: sh.ActualCash.String(), VarianceCash: sh.VarianceCash().String(),
			ExpectedCard: sh.ExpectedCard.String(), ActualCard: sh.ActualCard.String(), VarianceCard: sh.VarianceCard().String(),
			ExpectedTr: sh.ExpectedTransfer.String(), ActualTr: sh.ActualTransfer.String(), VarianceTr: sh.VarianceTransfer().String(),
		})
	}

	// Current shift: the acted-on shift first (POST error
	// re-renders carry it in the path — a refusal must show that
	// shift's cart, not another open shift's), then the ?shift=
	// pick, else the first open shift.
	shiftID := strings.TrimSpace(r.PathValue("shiftID"))
	if shiftID == "" {
		shiftID = strings.TrimSpace(r.URL.Query().Get("shift"))
	}
	var current *store.POSShift
	for i := range page.OpenShifts {
		if shiftID == "" || page.OpenShifts[i].PublicID == shiftID {
			current = &page.OpenShifts[i]
			break
		}
	}
	if current != nil {
		page.ShiftID = current.PublicID
		page.TerminalName = current.TerminalName
		page.OpeningFloat = current.OpeningFloat.String()
		// Methods of the shift's own branch only at checkout.
		if current.BranchID != sessionBranchID(user) {
			branchMethods, err := st.ListPOSPaymentMethods(r.Context(), store.BranchScope{BranchID: current.BranchID})
			if err != nil {
				posLoadError(w, "shift branch methods", err)
				return
			}
			page.Methods = methodRows(branchMethods)
		}
		// Linked cart customer wins over the ?level= preview pick,
		// exactly like line pricing (posResolveLine). A walk-in
		// cart is a zero ID with a nil error, not a failure.
		cartCustomer, err := st.POSCartCustomer(r.Context(), current.PublicID, sc)
		if err != nil {
			posLoadError(w, "cart customer", err)
			return
		}
		if cartCustomer.ID > 0 {
			page.CartCustomerID = cartCustomer.ID
			page.CartCustomerName = cartCustomer.Name
			page.Level = cartCustomer.PriceLevel
		}
		// Customer picker (pos.sell only — customer names stay
		// behind the same gate as the POST): customers search,
		// current customer always offered even past the search page.
		if page.CanSell {
			found := page.CartCustomerID == 0
			customers, _, err := st.SearchCustomers(r.Context(), sc, page.CustomerQuery, 20, 0)
			if err != nil {
				posLoadError(w, "customer search", err)
				return
			}
			for _, c := range customers {
				if c.ID == page.CartCustomerID {
					found = true
				}
				page.Customers = append(page.Customers, posCustomerOption{
					ID: c.ID, Name: c.Name,
					LevelLabel: store.PriceLevelLabel(c.PriceLevel),
					Selected:   c.ID == page.CartCustomerID,
				})
			}
			if !found {
				page.Customers = append([]posCustomerOption{{
					ID: page.CartCustomerID, Name: page.CartCustomerName,
					LevelLabel: store.PriceLevelLabel(page.Level), Selected: true,
				}}, page.Customers...)
			}
		}
		products, err := st.ListPOSProducts(r.Context(), store.BranchScope{BranchID: current.BranchID}, page.Query)
		if err != nil {
			posLoadError(w, "products", err)
			return
		}
		for _, p := range products {
			if !posInCategory(page.Category, p) {
				continue
			}
			row := posProductRow{
				PublicID: p.PublicID, Source: p.Source, Name: p.Name,
				Price: p.Price.String(), Area: p.Kind == store.POSProductArea,
				Linear:         p.Kind == store.POSProductLinear,
				EffectivePrice: store.ResolveLevelPrice(p.Price, p.PriceTrade, p.PriceWholesale, page.Level).String(),
			}
			var levels []string
			if p.PriceTrade != nil {
				levels = append(levels, "تجاري "+p.PriceTrade.String())
			}
			if p.PriceWholesale != nil {
				levels = append(levels, "جملة "+p.PriceWholesale.String())
			}
			row.Levels = strings.Join(levels, " · ")
			page.Products = append(page.Products, row)
		}
		cart, totals, err := st.POSCart(r.Context(), current.PublicID, sc)
		if err != nil {
			posLoadError(w, "cart", err)
			return
		}
		page.Cart = cart
		page.CartGross, page.CartVAT, page.CartGrand = totals.Gross.String(), totals.VAT.String(), totals.Grand.String()
		sales, err := st.ListPOSSales(r.Context(), current.PublicID, sc)
		if err != nil {
			posLoadError(w, "sales", err)
			return
		}
		for _, sale := range sales {
			row := posSaleRow{
				PublicID: sale.PublicID, InvoiceNumber: sale.InvoiceNumber,
				MethodName: sale.MethodName, Amount: sale.Amount.String(),
				FeeAmount: sale.FeeAmount.String(), Refunded: sale.Refunded.String(),
			}
			if sale.Kind == store.POSSaleRefund {
				row.KindLabel = "استرداد"
			} else {
				row.KindLabel = "بيع"
				row.Remaining = (sale.Amount - sale.Refunded).String()
			}
			page.Sales = append(page.Sales, row)
		}
		// Refundable sales across shifts (this branch only, prior
		// shifts included) — pos.refund holders only; the refund
		// itself posts against this open shift (POSRefund).
		if page.CanRefund {
			refundable, err := st.ListPOSRefundableSales(r.Context(), current.PublicID, sc, page.RefundQuery, 50)
			if err != nil {
				posLoadError(w, "refundable sales", err)
				return
			}
			for _, sale := range refundable {
				shiftLabel := "وردية سابقة"
				if sale.ShiftID == current.ID {
					shiftLabel = "الوردية دي"
				}
				page.Refundable = append(page.Refundable, posSaleRow{
					PublicID: sale.PublicID, InvoiceNumber: sale.InvoiceNumber,
					Date: formatInvoiceDate(sale.CreatedAt), ShiftLabel: shiftLabel,
					MethodName: sale.MethodName, Amount: sale.Amount.String(),
					FeeAmount: sale.FeeAmount.String(), Refunded: sale.Refunded.String(),
					Remaining: (sale.Amount - sale.Refunded).String(), CanRefund: true,
				})
			}
		}
		shiftTotals, err := st.POSShiftTotals(r.Context(), current.PublicID, sc)
		if err != nil {
			posLoadError(w, "shift totals", err)
			return
		}
		page.ExpectedCash = shiftTotals.ExpectedCash.String()
		page.ExpectedCard = shiftTotals.ExpectedCard.String()
		page.ExpectedTr = shiftTotals.ExpectedTransfer.String()
	}

	// Seeded defaults unlinked while no shift is open are not an
	// owner action: the explicit shift-open POST provisions and
	// links them (rendering never does — #242), so they get an
	// informational note. The manual-link error is only for
	// custom methods, or a default unlinked mid-shift (its sale
	// would be refused right now). Cash is the exception: it
	// auto-links only to an unambiguous cash drawer (exactly one
	// cash wallet, or none at all yet — shift-open seeds it), so
	// with only bank wallets or several cash wallets the owner
	// must choose explicitly and the warning shows instead of a
	// false auto-link promise (Instinct v0.6.3).
	autoLinkable := func(m *posMethodRow) bool {
		if !m.Unlinked || !m.Default || page.ShiftID != "" {
			return false
		}
		if m.kindCode == store.POSMethodCash {
			return len(wallets) == 0 || cashWallets == 1
		}
		return true
	}
	var unlinked, autoLink, mismatched []string
	for i := range page.Methods {
		m := &page.Methods[i]
		if m.CashBankMismatch {
			mismatched = append(mismatched, m.Name)
		}
		if !m.Unlinked {
			continue
		}
		if autoLinkable(m) {
			m.AutoLinkPending = true
			autoLink = append(autoLink, m.Name)
		} else {
			unlinked = append(unlinked, m.Name)
		}
	}
	for i := range page.SettingsMethods {
		m := &page.SettingsMethods[i]
		m.AutoLinkPending = autoLinkable(m)
	}
	page.UnlinkedMethods = strings.Join(unlinked, "، ")
	page.AutoLinkMethods = strings.Join(autoLink, "، ")
	page.MismatchedMethods = strings.Join(mismatched, "، ")
	page.LevelLabel = store.PriceLevelLabel(page.Level)
	if page.CanManage {
		products, err := st.ListPOSProducts(r.Context(), sessionScope, "")
		if err != nil {
			posLoadError(w, "bom products", err)
			return
		}
		for _, prod := range products {
			if prod.Source == store.POSSourceProduct {
				page.BOMProducts = append(page.BOMProducts, posProductRow{PublicID: prod.PublicID, Name: prod.Name})
			}
		}
		papers, err := st.ListPapers(r.Context())
		if err != nil {
			posLoadError(w, "bom papers", err)
			return
		}
		for _, paper := range papers {
			page.BOMPapers = append(page.BOMPapers, posProductRow{
				PublicID: paper.PublicID,
				Name:     fmt.Sprintf("%s %d جرام (%d×%d مم)", paper.Kind, paper.GSM, paper.WidthMM, paper.HeightMM),
			})
		}
		lines, err := st.ListBOMLines(r.Context(), sessionScope)
		if err != nil {
			posLoadError(w, "bom lines", err)
			return
		}
		for _, line := range lines {
			page.BOMLines = append(page.BOMLines, posBOMRow{
				PublicID: line.PublicID, ProductName: line.ProductName,
				PaperLabel: line.PaperLabel, PaperPublicID: line.PaperPublicID,
				Basis: line.Basis, BasisLabel: store.BOMBasisLabel(line.Basis), Active: line.Active,
				Qty:      strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.4f", line.Qty()), "0"), "."),
				WastePct: line.WastePct,
			})
		}
	}
	// Render into a buffer first: a template failure must not
	// leave a half-written POS page under a 200/422 status.
	var buf bytes.Buffer
	if err := posTemplate.Execute(&buf, page); err != nil {
		posLoadError(w, "render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// posError re-renders the page at 422 for a user-facing refusal
// (validation / limit / not-found), 500 otherwise.
func (s *Server) posError(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, sc store.BranchScope, err error) {
	if errors.Is(err, store.ErrValidation) || errors.Is(err, store.ErrPOSNotFound) ||
		errors.Is(err, store.ErrWalletNotFound) || errors.Is(err, store.ErrInvoiceCustomerNotFound) ||
		errors.Is(err, store.ErrInvoiceCustomerLocked) || limits.IsLimitError(err) {
		s.renderPOS(w, r, st, sqldb, sc, http.StatusUnprocessableEntity, err.Error())
		return
	}
	posLoadError(w, "action", err)
}

func posRedirect(w http.ResponseWriter, r *http.Request, shiftID, msg string) {
	target := "/pos?msg=" + msg
	if shiftID != "" {
		target += "&shift=" + shiftID
	}
	// Carry the walk-in level across the PRG redirect: with no
	// linked customer nothing else remembers it, and dropping it
	// repriced the grid (and the next line) at retail. Whitelist
	// values only; a linked customer wins on render anyway.
	if level := strings.TrimSpace(r.FormValue("price_level")); level != "" && store.ValidPriceLevel(level) {
		target += "&level=" + level
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// POSTerminalCreate serves POST /pos/terminals (pos.manage).
func (s *Server) POSTerminalCreate(w http.ResponseWriter, r *http.Request) {
	s.posManage(w, r, func(st *store.Store, sc store.BranchScope, user *auth.User) error {
		_, err := st.CreatePOSTerminal(r.Context(), r.FormValue("name"), sessionBranchID(user), user.ID)
		return err
	})
}

// POSMethodCreate serves POST /pos/methods (pos.manage): name, kind,
// fee_pct (percent text, optional), wallet (public id, optional).
func (s *Server) POSMethodCreate(w http.ResponseWriter, r *http.Request) {
	s.posManage(w, r, func(st *store.Store, sc store.BranchScope, user *auth.User) error {
		feeBps, ok := parsePercentBps(r.FormValue("fee_pct"))
		if !ok {
			return fmt.Errorf("%w: نسبة الرسوم لازم تكون رقم زي 2.5", store.ErrValidation)
		}
		var walletID int64
		if walletPublicID := strings.TrimSpace(r.FormValue("wallet")); walletPublicID != "" {
			wallet, err := scopedWallet(r, st, sc, walletPublicID)
			if err != nil {
				return err
			}
			walletID = wallet.ID
		}
		_, err := st.CreatePOSPaymentMethod(r.Context(), store.POSPaymentMethod{
			Name: r.FormValue("name"), Kind: strings.TrimSpace(r.FormValue("kind")),
			FeeBps: feeBps, WalletID: walletID, BranchID: sessionBranchID(user),
		}, user.ID)
		return err
	})
}

// POSMethodWallet serves POST /pos/methods/{methodID}/wallet
// (pos.manage): (re)link a method to a treasury wallet of the
// session branch, so its sales land in the treasury.
func (s *Server) POSMethodWallet(w http.ResponseWriter, r *http.Request) {
	s.posManage(w, r, func(st *store.Store, sc store.BranchScope, user *auth.User) error {
		walletPublicID := strings.TrimSpace(r.FormValue("wallet"))
		if walletPublicID == "" {
			return fmt.Errorf("%w: اختار محفظة الخزينة اللي هتتربط بيها وسيلة الدفع", store.ErrValidation)
		}
		wallet, err := scopedWallet(r, st, sc, walletPublicID)
		if err != nil {
			return err
		}
		_, err = st.SetPOSPaymentMethodWallet(r.Context(), r.PathValue("methodID"), wallet.ID,
			store.BranchScope{BranchID: sessionBranchID(user)}, user.ID)
		return err
	})
}

// POSProductCreate serves POST /pos/products (pos.manage): name, kind
// unit/area, price EGP (per piece, or per m² for area).
func (s *Server) POSProductCreate(w http.ResponseWriter, r *http.Request) {
	s.posManage(w, r, func(st *store.Store, sc store.BranchScope, user *auth.User) error {
		price, ok := parseMoneyEGP(r.FormValue("price"))
		if !ok {
			return fmt.Errorf("%w: اكتب السعر بالجنيه زي 10 أو 10.50", store.ErrValidation)
		}
		prod := store.POSProduct{
			Name: r.FormValue("name"), Kind: strings.TrimSpace(r.FormValue("kind")),
			Price: price, BranchID: sessionBranchID(user),
		}
		for _, field := range []struct {
			name string
			dst  **money.Piaster
		}{{"price_trade", &prod.PriceTrade}, {"price_wholesale", &prod.PriceWholesale}} {
			if raw := strings.TrimSpace(r.FormValue(field.name)); raw != "" {
				parsed, ok := parseMoneyEGP(raw)
				if !ok {
					return fmt.Errorf("%w: اكتب سعر المستوى بالجنيه زي 10 أو 10.50 أو سيبه فاضي", store.ErrValidation)
				}
				*field.dst = &parsed
			}
		}
		if raw := strings.TrimSpace(r.FormValue("min_area_m2")); raw != "" {
			parsed, ok := parsePositiveDecimal(raw)
			if !ok {
				return fmt.Errorf("%w: الحد الأدنى للمساحة لازم يكون رقم أكبر من صفر أو سيبه فاضي", store.ErrValidation)
			}
			prod.MinAreaM2 = parsed
		}
		_, err := st.CreatePOSProduct(r.Context(), prod, user.ID)
		return err
	})
}

// POSBOMCreate serves POST /pos/bom (pos.manage): product + paper +
// basis + qty (sheets per basis unit, fractions allowed) + waste %.
func (s *Server) POSBOMCreate(w http.ResponseWriter, r *http.Request) {
	s.posManage(w, r, func(st *store.Store, sc store.BranchScope, user *auth.User) error {
		qty, ok := parsePositiveDecimal(strings.TrimSpace(r.FormValue("qty")))
		if !ok {
			return fmt.Errorf("%w: اكتب كمية الخامة بالفرخ زي 1 أو 0.5", store.ErrValidation)
		}
		waste := 0
		if raw := strings.TrimSpace(r.FormValue("waste_pct")); raw != "" {
			parsed, ok := parseIntField(raw)
			if !ok {
				return fmt.Errorf("%w: نسبة الهالك لازم تكون رقم صحيح", store.ErrValidation)
			}
			waste = parsed
		}
		_, err := st.CreateBOMLine(r.Context(), store.BOMLineInput{
			ProductPublicID: strings.TrimSpace(r.FormValue("product")),
			PaperPublicID:   strings.TrimSpace(r.FormValue("paper")),
			Basis:           strings.TrimSpace(r.FormValue("basis")),
			Qty:             qty, WastePct: waste,
		}, store.BranchScope{BranchID: sessionBranchID(user)}, user.ID)
		return err
	})
}

// POSBOMDelete serves POST /pos/bom/{bomID}/delete (pos.manage).
func (s *Server) POSBOMDelete(w http.ResponseWriter, r *http.Request) {
	s.posManage(w, r, func(st *store.Store, sc store.BranchScope, user *auth.User) error {
		return st.DeleteBOMLine(r.Context(), r.PathValue("bomID"),
			store.BranchScope{BranchID: sessionBranchID(user)}, user.ID)
	})
}

// bomFormValues parses the shared qty/waste fields of create/edit.
func bomFormValues(r *http.Request) (float64, int, error) {
	qty, ok := parsePositiveDecimal(strings.TrimSpace(r.FormValue("qty")))
	if !ok {
		return 0, 0, fmt.Errorf("%w: اكتب كمية الخامة بالفرخ زي 1 أو 0.5", store.ErrValidation)
	}
	waste := 0
	if raw := strings.TrimSpace(r.FormValue("waste_pct")); raw != "" {
		parsed, ok := parseIntField(raw)
		if !ok {
			return 0, 0, fmt.Errorf("%w: نسبة الهالك لازم تكون رقم صحيح", store.ErrValidation)
		}
		waste = parsed
	}
	return qty, waste, nil
}

// POSBOMUpdate serves POST /pos/bom/{bomID}/edit (pos.manage):
// paper + basis + qty + waste for future jobs (used lines included;
// frozen recipes of finalised jobs never change).
func (s *Server) POSBOMUpdate(w http.ResponseWriter, r *http.Request) {
	s.posManage(w, r, func(st *store.Store, sc store.BranchScope, user *auth.User) error {
		qty, waste, err := bomFormValues(r)
		if err != nil {
			return err
		}
		_, err = st.UpdateBOMLine(r.Context(), r.PathValue("bomID"), store.BOMLineInput{
			PaperPublicID: strings.TrimSpace(r.FormValue("paper")),
			Basis:         strings.TrimSpace(r.FormValue("basis")),
			Qty:           qty, WastePct: waste,
		}, store.BranchScope{BranchID: sessionBranchID(user)}, user.ID)
		return err
	})
}

// POSBOMToggle serves POST /pos/bom/{bomID}/toggle (pos.manage):
// active=1 enables, anything else disables, for future jobs.
func (s *Server) POSBOMToggle(w http.ResponseWriter, r *http.Request) {
	s.posManage(w, r, func(st *store.Store, sc store.BranchScope, user *auth.User) error {
		return st.SetBOMLineActive(r.Context(), r.PathValue("bomID"),
			r.FormValue("active") == "1",
			store.BranchScope{BranchID: sessionBranchID(user)}, user.ID)
	})
}

// posManage is the shared settings POST shape: CSRF, pos.manage,
// run, PRG or 422.
func (s *Server) posManage(w http.ResponseWriter, r *http.Request, run func(*store.Store, store.BranchScope, *auth.User) error) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, sc, ok := s.posGate(w, r, "manage", "مش مسموح لك تعدل إعدادات نقطة البيع")
		if !ok {
			return
		}
		if err := run(st, sc, UserFromContext(r)); err != nil {
			s.posError(w, r, st, sqldb, sc, err)
			return
		}
		posRedirect(w, r, "", "saved")
	})(w, r)
}

// POSShiftOpen serves POST /pos/shifts/open (pos.shift): terminal +
// opening float EGP (empty = 0).
func (s *Server) POSShiftOpen(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, sc, ok := s.posGate(w, r, "shift", "مش مسموح لك تفتح وردية")
		if !ok {
			return
		}
		var float money.Piaster
		if raw := strings.TrimSpace(r.FormValue("opening_float")); raw != "" {
			parsed, ok := parseMoneyEGP(raw)
			if !ok {
				s.renderPOS(w, r, st, sqldb, sc, http.StatusUnprocessableEntity,
					"اكتب العهدة الافتتاحية بالجنيه زي 100 أو 100.50")
				return
			}
			float = parsed
		}
		// Validate the terminal choice BEFORE provisioning: a
		// refused pick (unknown/inactive/foreign/occupied, or an
		// ambiguous or occupied empty pick) must create nothing —
		// no default terminal/method/wallet and no cash wallet
		// link as a side effect of the refused POST. Picks are
		// session-branch only, matching the form's dropdown (even
		// for a branches.cross user) and the branch provisioning
		// below. OpenPOSShift's one-open-per-terminal UNIQUE
		// guard remains the race backstop.
		sessionScope := store.BranchScope{BranchID: sessionBranchID(user)}
		terminals, err := st.ListPOSTerminals(r.Context(), sessionScope)
		if err != nil {
			posLoadError(w, "terminals", err)
			return
		}
		openShifts, err := st.ListOpenPOSShifts(r.Context(), sessionScope)
		if err != nil {
			posLoadError(w, "open shifts", err)
			return
		}
		busy := map[int64]bool{}
		for _, open := range openShifts {
			busy[open.TerminalID] = true
		}
		// The ONLY provisioning point: defaults (terminal,
		// methods, the cash method's treasury wallet link) are
		// created here, on the explicit shift-open POST — never
		// by rendering the page. They must exist before any sale,
		// even if the shift is opened without rendering first.
		provisioned := false
		provision := func() bool {
			if err := st.EnsurePOSDefaults(r.Context(), sessionBranchID(user)); err != nil {
				posLoadError(w, "defaults", err)
				return false
			}
			provisioned = true
			return true
		}
		terminalID := strings.TrimSpace(r.FormValue("terminal"))
		switch {
		case terminalID != "":
			var picked *store.POSTerminal
			for i := range terminals {
				if terminals[i].PublicID == terminalID {
					picked = &terminals[i]
					break
				}
			}
			if picked == nil {
				s.posError(w, r, st, sqldb, sc, store.ErrPOSNotFound)
				return
			}
			if busy[picked.ID] {
				s.renderPOS(w, r, st, sqldb, sc, http.StatusUnprocessableEntity,
					"نقطة البيع دي عليها وردية مفتوحة أصلًا — اقفلها الأول")
				return
			}
		case len(terminals) == 1 && !busy[terminals[0].ID]:
			// Empty pick auto-picks ONLY when the branch has a
			// single active terminal and it is free. One free
			// terminal among busy ones still requires an
			// explicit choice (default refusal below).
			terminalID = terminals[0].PublicID
		case len(terminals) == 0:
			// Fresh-branch form posts no terminal (none existed
			// at render). Provisioning must happen first ONLY
			// when the branch has no terminals at all, to create
			// the default to open on; terminals that are all
			// inactive are a refusal that provisions nothing.
			total, err := st.CountPOSTerminals(r.Context(), sessionBranchID(user))
			if err != nil {
				posLoadError(w, "terminals", err)
				return
			}
			if total > 0 {
				s.renderPOS(w, r, st, sqldb, sc, http.StatusUnprocessableEntity,
					"اختار نقطة البيع اللي هتفتح عليها الوردية")
				return
			}
			if !provision() {
				return
			}
			terminals, err = st.ListPOSTerminals(r.Context(), sessionScope)
			if err != nil {
				posLoadError(w, "terminals", err)
				return
			}
			if len(terminals) != 1 {
				posLoadError(w, "terminals", fmt.Errorf("fresh branch has %d terminals after provisioning, want 1", len(terminals)))
				return
			}
			terminalID = terminals[0].PublicID
		default:
			// Ambiguous (multiple terminals) or sole occupied:
			// Arabic refusal — never silently open a second
			// shift or guess a terminal, and provision nothing.
			s.renderPOS(w, r, st, sqldb, sc, http.StatusUnprocessableEntity,
				"اختار نقطة البيع اللي هتفتح عليها الوردية")
			return
		}
		if !provisioned && !provision() {
			return
		}
		shift, err := st.OpenPOSShift(r.Context(), terminalID, sc, float, user.ID)
		if err != nil {
			s.posError(w, r, st, sqldb, sc, err)
			return
		}
		posRedirect(w, r, shift.PublicID, "opened")
	})(w, r)
}

// POSLineAdd serves POST /pos/shifts/{shiftID}/lines (pos.sell): a
// grid product (source + product + qty, area adds width_m/height_m)
// or a custom line (custom_label + custom_price + qty).
func (s *Server) POSLineAdd(w http.ResponseWriter, r *http.Request) {
	s.posShiftAction(w, r, "sell", "مش مسموح لك تبيع من نقطة البيع",
		func(st *store.Store, sc store.BranchScope, user *auth.User, shiftID string) (string, error) {
			qty, ok := parseIntField(r.FormValue("qty"))
			if !ok || qty <= 0 || qty > 10_000_000 {
				return "", fmt.Errorf("%w: الكمية لازم تكون رقم أكبر من صفر", store.ErrValidation)
			}
			in := store.POSLineInput{
				Source:          strings.TrimSpace(r.FormValue("source")),
				ProductPublicID: strings.TrimSpace(r.FormValue("product")),
				Qty:             qty,
				PriceLevel:      strings.TrimSpace(r.FormValue("price_level")),
			}
			if in.ProductPublicID == "" {
				price, ok := parseMoneyEGP(r.FormValue("custom_price"))
				if !ok {
					return "", fmt.Errorf("%w: اكتب سعر البند بالجنيه زي 10 أو 10.50", store.ErrValidation)
				}
				in.CustomLabel = r.FormValue("custom_label")
				in.CustomUnitPrice = price
			} else {
				if raw := strings.TrimSpace(r.FormValue("width_m")); raw != "" {
					dim, ok := parsePositiveDecimal(raw)
					if !ok {
						return "", fmt.Errorf("%w: العرض بالمتر لازم يكون رقم أكبر من صفر", store.ErrValidation)
					}
					in.WidthM = dim
				}
				if raw := strings.TrimSpace(r.FormValue("height_m")); raw != "" {
					dim, ok := parsePositiveDecimal(raw)
					if !ok {
						return "", fmt.Errorf("%w: الطول بالمتر لازم يكون رقم أكبر من صفر", store.ErrValidation)
					}
					in.HeightM = dim
				}
			}
			return "saved", st.POSAddLine(r.Context(), shiftID, sc, in, user.ID)
		})
}

// POSCartCustomerSet serves POST /pos/shifts/{shiftID}/customer
// (pos.sell): link the cart to the picked customer (empty = walk-in)
// so grid preview + new lines price at that customer's level and
// the finalised invoice carries the customer.
func (s *Server) POSCartCustomerSet(w http.ResponseWriter, r *http.Request) {
	s.posShiftAction(w, r, "sell", "مش مسموح لك تبيع من نقطة البيع",
		func(st *store.Store, sc store.BranchScope, user *auth.User, shiftID string) (string, error) {
			customerID, validationErr := parseCustomerPicker(r)
			if validationErr != "" {
				return "", fmt.Errorf("%w: %s", store.ErrValidation, validationErr)
			}
			if err := st.POSSetCartCustomer(r.Context(), shiftID, sc, customerID, user.ID); err != nil {
				return "", err
			}
			if customerID == 0 {
				return "walkin", nil
			}
			return "customer", nil
		})
}

// POSCartClear serves POST /pos/shifts/{shiftID}/clear (pos.sell).
func (s *Server) POSCartClear(w http.ResponseWriter, r *http.Request) {
	s.posShiftAction(w, r, "sell", "مش مسموح لك تبيع من نقطة البيع",
		func(st *store.Store, sc store.BranchScope, user *auth.User, shiftID string) (string, error) {
			return "cleared", st.POSClearCart(r.Context(), shiftID, sc, user.ID)
		})
}

// POSCheckout serves POST /pos/shifts/{shiftID}/checkout (pos.sell):
// method + tendered EGP (empty = exact) + optional installation_date
// (YYYY-MM-DD) stamped on the sale's work order + optional
// sale_caption statement (بيان, max 80 chars) on the invoice.
func (s *Server) POSCheckout(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, sc, ok := s.posGate(w, r, "sell", "مش مسموح لك تبيع من نقطة البيع")
		if !ok {
			return
		}
		shiftID := r.PathValue("shiftID")
		var tendered money.Piaster
		if raw := strings.TrimSpace(r.FormValue("tendered")); raw != "" {
			parsed, ok := parseMoneyEGP(raw)
			if !ok {
				s.renderPOS(w, r, st, sqldb, sc, http.StatusUnprocessableEntity,
					"اكتب المبلغ المستلم بالجنيه زي 200 أو 200.50")
				return
			}
			tendered = parsed
		}
		sale, change, err := st.POSCheckoutDetails(r.Context(), shiftID, sc,
			strings.TrimSpace(r.FormValue("method")), tendered,
			r.FormValue("installation_date"), r.FormValue("sale_caption"), user.ID)
		if err != nil {
			s.posError(w, r, st, sqldb, sc, err)
			return
		}
		http.Redirect(w, r, "/pos?msg=sold&shift="+shiftID+
			"&invoice="+sale.InvoiceNumber+"&change="+change.String(), http.StatusSeeOther)
	})(w, r)
}

// POSRefund serves POST /pos/shifts/{shiftID}/refund (pos.refund):
// sale + amount EGP (empty = full remainder).
func (s *Server) POSRefund(w http.ResponseWriter, r *http.Request) {
	s.posShiftAction(w, r, "refund", "مش مسموح لك تعمل استرداد",
		func(st *store.Store, sc store.BranchScope, user *auth.User, shiftID string) (string, error) {
			var amount money.Piaster
			if raw := strings.TrimSpace(r.FormValue("amount")); raw != "" {
				parsed, ok := parseMoneyEGP(raw)
				if !ok || parsed <= 0 {
					return "", fmt.Errorf("%w: اكتب مبلغ الاسترداد بالجنيه أكبر من صفر", store.ErrValidation)
				}
				amount = parsed
			}
			_, err := st.POSRefund(r.Context(), shiftID,
				strings.TrimSpace(r.FormValue("sale")), sc, amount, user.ID)
			return "refunded", err
		})
}

// POSShiftClose serves POST /pos/shifts/{shiftID}/close (pos.shift):
// counted actuals per kind, EGP (empty = 0).
func (s *Server) POSShiftClose(w http.ResponseWriter, r *http.Request) {
	s.posShiftAction(w, r, "shift", "مش مسموح لك تقفل وردية",
		func(st *store.Store, sc store.BranchScope, user *auth.User, shiftID string) (string, error) {
			actuals := make([]money.Piaster, 3)
			for i, field := range []string{"actual_cash", "actual_card", "actual_transfer"} {
				if raw := strings.TrimSpace(r.FormValue(field)); raw != "" {
					parsed, ok := parseMoneyEGP(raw)
					if !ok {
						return "", fmt.Errorf("%w: اكتب المبالغ المعدودة بالجنيه صح", store.ErrValidation)
					}
					actuals[i] = parsed
				}
			}
			_, err := st.ClosePOSShift(r.Context(), shiftID, sc, actuals[0], actuals[1], actuals[2], user.ID)
			return "closed", err
		})
}

// posShiftAction is the shared shift POST shape: CSRF, the pos.*
// gate, run against the {shiftID} path value, PRG back to the shift
// (or the page after close) / 422.
func (s *Server) posShiftAction(w http.ResponseWriter, r *http.Request, op, msg string,
	run func(*store.Store, store.BranchScope, *auth.User, string) (string, error)) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, sc, ok := s.posGate(w, r, op, msg)
		if !ok {
			return
		}
		shiftID := r.PathValue("shiftID")
		notice, err := run(st, sc, UserFromContext(r), shiftID)
		if err != nil {
			s.posError(w, r, st, sqldb, sc, err)
			return
		}
		if notice == "closed" {
			posRedirect(w, r, "", notice)
			return
		}
		posRedirect(w, r, shiftID, notice)
	})(w, r)
}

// posCategory whitelists the ?cat= grid filter (unknown = all).
func posCategory(raw string) string {
	switch strings.TrimSpace(raw) {
	case "product", "paper", "finishing", "meter":
		return strings.TrimSpace(raw)
	default:
		return "all"
	}
}

// posInCategory reports whether a grid row belongs to a chip:
// source for product/paper/finishing, per-metre kind for meter.
func posInCategory(category string, p store.POSProduct) bool {
	switch category {
	case "product":
		return p.Source == store.POSSourceProduct
	case "paper":
		return p.Source == store.POSSourcePaper
	case "finishing":
		return p.Source == store.POSSourceFinishing
	case "meter":
		return p.Kind == store.POSProductArea || p.Kind == store.POSProductLinear
	default:
		return true
	}
}

// parsePercentBps parses a percent text ("2", "2.5", "2.55", empty =
// 0) to integer basis points without floats. More than two decimals
// or a sign is refused.
func parsePercentBps(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, true
	}
	whole, frac, hasDot := strings.Cut(raw, ".")
	if whole == "" || len(whole) > 3 || !allDigits(whole) {
		return 0, false
	}
	wholeN, err := strconv.Atoi(whole)
	if err != nil || wholeN < 0 {
		return 0, false
	}
	fracN := 0
	if hasDot {
		if frac == "" || len(frac) > 2 || !allDigits(frac) {
			return 0, false
		}
		fracN, err = strconv.Atoi(frac)
		if err != nil {
			return 0, false
		}
		if len(frac) == 1 {
			fracN *= 10
		}
	}
	return wholeN*100 + fracN, true
}
