// External-work costs page (Stage 7, Task 33): GET
// /costs?from=&to= — the external-work invoice lines (pricing_json
// tab=external) on finalised invoices in the selected period
// (default: current month), with the exact total and the clean
// empty state «لا توجد تكاليف شغل خارجي» + 0.00, keeping the
// original's own empty message «لا توجد فواتير بها بنود يدوية في
// الفترة المحددة» under it. The source definition is documented
// in store/assets.go (producer: the work-order external tab on
// main); there is no separate external-costs table. Lines with no
// recorded cost are labelled «غير معروف» and excluded from the
// total, with a note saying so.
//
// Gate: external_costs.view (Task 32 catalogue, wired now).
// Branch-scoped unless branches.cross. Bad dates are 422 Arabic
// with the form echoed (reports pattern). Styling is
// body.costs-page in /static/style.css: no inline style/script.
package handler

import (
	"errors"
	"html/template"
	"log"
	"net/http"
	"time"

	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var costsTemplate = template.Must(template.New("costs").Parse(templates.CostsHTML))

type costRow struct {
	Label  string
	Qty    int
	Amount string
	Date   string
}

type costsPage struct {
	Error        string
	From         string
	To           string
	Costs        []costRow
	Total        string
	UnknownCount int
	UnknownLabel string
}

// CostsList serves GET /costs (external_costs.view).
func (s *Server) CostsList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.pageStore(w, r, "تكاليف الشغل الخارجي للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "external_costs", "view", "مش مسموح لك تشوف تكاليف الشغل الخارجي") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		from, to := reportPeriodParams(r, time.Now())
		costs, total, err := st.ListExternalCosts(r.Context(), sc, from, to)
		if err != nil {
			// Date validation errors carry store.ErrValidation;
			// anything else is ours. The store validates the period
			// before querying, so a bad period never reaches the
			// database.
			if isArabicUserError(err) {
				s.renderCosts(w, http.StatusUnprocessableEntity, costsPage{
					Error: err.Error(), From: from, To: to, Total: "0.00",
				})
				return
			}
			log.Printf("list external costs: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page := costsPage{From: from, To: to, Total: total.String()}
		for _, c := range costs {
			amount := c.Amount.String()
			if c.Unknown {
				amount = "غير معروف"
				page.UnknownCount++
			}
			page.Costs = append(page.Costs, costRow{
				Label:  c.Label,
				Qty:    c.Qty,
				Amount: amount,
				Date:   formatInvoiceDate(c.Date),
			})
		}
		page.UnknownLabel = arabicCountLabel(page.UnknownCount, "بند", "بندان", "بنود")
		s.renderCosts(w, http.StatusOK, page)
	})(w, r)
}

// isArabicUserError reports whether err is one of the store's
// date-validation refusals (422), as opposed to an internal failure
// (500) — the isTreasuryUserError pattern: typed sentinel only,
// never the Arabic message text.
func isArabicUserError(err error) bool {
	return errors.Is(err, store.ErrValidation)
}

func (s *Server) renderCosts(w http.ResponseWriter, status int, page costsPage) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = costsTemplate.Execute(w, page)
}
