package handler

import (
	"fmt"
	"html/template"
	"math"
	"net/http"
	"strconv"
	"strings"

	"printflow-go/internal/pricing"
	"printflow-go/internal/templates"
)

// Sheet-cut calculator (EgyPrint item 5): GET+POST
// /sheet-cut-calculator. Stateless — nothing is stored; the POST
// recomputes and re-renders the form with the result and a
// server-rendered SVG layout (no JavaScript, no inline style, so CSP
// default-src 'self' is satisfied; styling is body.sheetcut-page in
// /static/style.css).
//
// Gate: the existing catalog screen permission, inventory.view (the
// same switch that gates /catalog/papers) — no new catalogue switch
// for a calculator over catalog sheet sizes and prices. Management
// holds it by default; employee/workshop/designer do not.

var sheetCutTemplate = template.Must(template.New("sheetcut").Parse(templates.SheetCutHTML))

// Input bounds mirror pricing.SheetCut's (the authoritative check):
// sheet/piece dimensions are centimetres, 0.1 cm (1 mm — below that
// a piece is not a print piece and cols*rows could overflow) to
// 1,000 cm; kerf at most 50 mm; qty at most 10,000,000 pieces; and
// the layout itself is capped in pricing (cols/rows/pieces). The
// messages name the caps.
const (
	minSheetCutDimCM = pricing.MinSheetCutDimCM
	maxSheetCutDimCM = pricing.MaxSheetCutDimCM
	maxSheetCutKerf  = pricing.MaxSheetCutKerfMM
	maxSheetCutQty   = pricing.MaxSheetCutQty
	// maxSheetCutRects caps individually drawn SVG piece rects.
	// Denser layouts draw the same grid as an SVG pattern instead of
	// thousands of rect elements.
	maxSheetCutRects = 2500
)

type sheetCutPage struct {
	Error     string
	CSRFToken string
	// Form echoes, so a 422 (and the result) never loses the input.
	FormSheetW        string
	FormSheetH        string
	FormPieceW        string
	FormPieceH        string
	FormKerfMM        string
	FormQty           string
	FormSheetPrice    string
	FormAllowRotation bool

	HasResult    bool
	Result       pricing.SheetCutResult
	PiecesLabel  string // e.g. "4 قطع" — Arabic count form
	ColsLabel    string // e.g. "4 أعمدة" — Arabic count form
	RowsLabel    string // e.g. "12 صف" — Arabic count form
	WastePct     string // e.g. "3.3"
	TotalCost    string // EGP, e.g. "300.00"
	CostPerPiece string // EGP, e.g. "15.00"
	LayoutSVG    template.HTML
}

// SheetCutCalculatorPage serves GET /sheet-cut-calculator
// (inventory.view).
func (s *Server) SheetCutCalculatorPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		_, sqldb, ok := s.pageStore(w, r, "حاسبة تقطيع الفرخ للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "inventory", "view", "مش مسموح لك تستخدم حاسبة تقطيع الفرخ") {
			return
		}
		s.renderSheetCut(w, r, http.StatusOK, sheetCutPage{FormAllowRotation: true})
	})(w, r)
}

// SheetCutCalculator serves POST /sheet-cut-calculator (CSRF +
// inventory.view): validate, calculate, re-render with the result.
// Invalid input is a 422 Arabic message with the form echoes kept.
func (s *Server) SheetCutCalculator(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		_, sqldb, ok := s.pageStore(w, r, "حاسبة تقطيع الفرخ للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "inventory", "view", "مش مسموح لك تستخدم حاسبة تقطيع الفرخ") {
			return
		}
		page := sheetCutPage{
			FormSheetW:        r.FormValue("sheet_w"),
			FormSheetH:        r.FormValue("sheet_h"),
			FormPieceW:        r.FormValue("piece_w"),
			FormPieceH:        r.FormValue("piece_h"),
			FormKerfMM:        r.FormValue("kerf_mm"),
			FormQty:           r.FormValue("qty"),
			FormSheetPrice:    r.FormValue("sheet_price"),
			FormAllowRotation: r.FormValue("allow_rotation") == "1",
		}
		fail := func(msg string) {
			page.Error = msg
			s.renderSheetCut(w, r, http.StatusUnprocessableEntity, page)
		}

		sheetW, okW := parseSheetCutDim(page.FormSheetW)
		sheetH, okH := parseSheetCutDim(page.FormSheetH)
		if !okW || !okH {
			fail("مقاس الفرخ لازم يكون أرقام من 0.1 لحد 1000 سم")
			return
		}
		pieceW, okW := parseSheetCutDim(page.FormPieceW)
		pieceH, okH := parseSheetCutDim(page.FormPieceH)
		if !okW || !okH {
			fail("مقاس القطعة لازم يكون أرقام من 0.1 لحد 1000 سم")
			return
		}
		kerfMM := 0.0
		if strings.TrimSpace(page.FormKerfMM) != "" {
			parsed, ok := parseNonNegativeDecimal(page.FormKerfMM)
			if !ok || parsed > maxSheetCutKerf {
				fail("سمك القص لازم يكون رقم من 0 لحد 50 مم")
				return
			}
			kerfMM = parsed
		}
		qty, ok := parseIntField(page.FormQty)
		if !ok || qty <= 0 || qty > maxSheetCutQty {
			fail("الكمية لازم تكون رقم صحيح أكبر من صفر ولحد 10,000,000")
			return
		}
		sheetPrice, ok := parseMoneyEGP(page.FormSheetPrice)
		if !ok {
			fail("سعر الفرخ لازم يكون رقم بالجنيه (زي 300 أو 300.50)")
			return
		}

		res, err := pricing.SheetCut(pricing.SheetCutInput{
			SheetW: sheetW, SheetH: sheetH,
			PieceW: pieceW, PieceH: pieceH,
			KerfMM: kerfMM, Qty: qty, SheetPrice: sheetPrice,
			AllowRotation: page.FormAllowRotation,
		})
		if err != nil {
			fail("القطعة بالمقاس ده مش هتركب على الفرخ، أو صغيرة زيادة وعددها في الفرخ فوق الحد — راجع المقاسات")
			return
		}
		page.HasResult = true
		page.Result = res
		page.PiecesLabel = arabicCountLabel(res.PiecesPerSheet, "قطعة", "قطعتان", "قطع")
		page.ColsLabel = arabicCountLabel(res.Cols, "عمود", "عمودان", "أعمدة")
		page.RowsLabel = arabicCountLabel(res.Rows, "صف", "صفان", "صفوف")
		page.WastePct = fmt.Sprintf("%d.%d", res.WastePctTenths/10, res.WastePctTenths%10)
		page.TotalCost = res.TotalCost.String()
		page.CostPerPiece = res.CostPerPiece.String()
		page.LayoutSVG = sheetCutLayoutSVG(sheetW, sheetH, kerfMM/10, res)
		s.renderSheetCut(w, r, http.StatusOK, page)
	})(w, r)
}

// arabicCountLabel renders "N <noun>" with the Arabic count form:
// singular for 1 (1 عمود), dual for 2 (2 عمودان), plural for 3-10
// (4 أعمدة), singular again for 11+ (12 صف). one is both the 1 and
// the 11+ form for the nouns used here (عمود/صف/قطعة).
func arabicCountLabel(n int, one, two, few string) string {
	switch {
	case n == 2:
		return fmt.Sprintf("%d %s", n, two)
	case n >= 3 && n <= 10:
		return fmt.Sprintf("%d %s", n, few)
	default: // 1 and 11+
		return fmt.Sprintf("%d %s", n, one)
	}
}

func (s *Server) renderSheetCut(w http.ResponseWriter, r *http.Request, status int, page sheetCutPage) {
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page.CSRFToken = token
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = sheetCutTemplate.Execute(w, page)
}

// parseSheetCutDim parses a centimetre dimension for the calculator:
// the shared positive-decimal grammar plus the calculator's bounds
// (0.1-1,000 cm; the minimum rejects tiny pieces whose layout count
// would overflow).
func parseSheetCutDim(raw string) (float64, bool) {
	dim, ok := parseDim(strings.TrimSpace(raw))
	if !ok || dim < minSheetCutDimCM || dim > maxSheetCutDimCM {
		return 0, false
	}
	return dim, true
}

// parseNonNegativeDecimal is parsePositiveDecimal's grammar with zero
// allowed (kerf may be 0): plain decimal, no commas/exponents, no
// NaN/Inf.
func parseNonNegativeDecimal(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, ",eE") {
		return 0, false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

// sheetCutLayoutSVG draws the layout to scale: the sheet outline and
// one rect per piece (class sheet-cut-piece, styled in style.css),
// spaced by the kerf. Coordinates are centimetres in the viewBox, so
// the drawing is proportional whatever the sheet size. Every value
// interpolated is a formatted number derived from validated inputs —
// no user text reaches the SVG — so template.HTML is safe here.
// Layouts denser than maxSheetCutRects draw the identical grid as an
// SVG pattern over the used area instead of thousands of rects.
func sheetCutLayoutSVG(sheetW, sheetH, kerfCM float64, res pricing.SheetCutResult) template.HTML {
	num := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="sheet-cut-layout" viewBox="0 0 %s %s" role="img" aria-label="شكل التقطيع: %s في الفرخ">`,
		num(sheetW), num(sheetH), arabicCountLabel(res.PiecesPerSheet, "قطعة", "قطعتان", "قطع"))
	fmt.Fprintf(&b, `<rect class="sheet-cut-sheet" x="0" y="0" width="%s" height="%s"></rect>`,
		num(sheetW), num(sheetH))
	stepX := res.PieceW + kerfCM
	stepY := res.PieceH + kerfCM
	if res.PiecesPerSheet <= maxSheetCutRects {
		for row := 0; row < res.Rows; row++ {
			for col := 0; col < res.Cols; col++ {
				fmt.Fprintf(&b, `<rect class="sheet-cut-piece" x="%s" y="%s" width="%s" height="%s"></rect>`,
					num(float64(col)*stepX), num(float64(row)*stepY),
					num(res.PieceW), num(res.PieceH))
			}
		}
	} else {
		usedW := float64(res.Cols)*stepX - kerfCM
		usedH := float64(res.Rows)*stepY - kerfCM
		fmt.Fprintf(&b, `<defs><pattern id="sheet-cut-grid" width="%s" height="%s" patternUnits="userSpaceOnUse">`+
			`<rect class="sheet-cut-piece" x="0" y="0" width="%s" height="%s"></rect></pattern></defs>`+
			`<rect class="sheet-cut-fill" x="0" y="0" width="%s" height="%s" fill="url(#sheet-cut-grid)"></rect>`,
			num(stepX), num(stepY), num(res.PieceW), num(res.PieceH), num(usedW), num(usedH))
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}
