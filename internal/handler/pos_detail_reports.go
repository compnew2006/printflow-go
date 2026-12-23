// POS shift detail + POS reports (EgyPrint gap audit 2026-12-14):
//
//	GET /pos/shifts/{shiftID}?tab=ops|methods|recon  shift detail (pos.view)
//	GET /pos/reports?from=&to=                       sales aggregates (pos.view)
//
// Both are read-only views over the existing pos_sales/shift data
// (store.POSSalesReport, ListPOSSales, POSShiftTotals) — no new
// tables, no parallel accounting. Same posGate as the cashier page:
// permission before lookup, branch scope from the session, a
// foreign/unknown shift is a plain 404.
package handler

import (
	"bytes"
	"errors"
	"html/template"
	"net/http"
	"sort"
	"strings"

	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var (
	posShiftTemplate   = template.Must(template.New("pos_shift").Parse(templates.POSShiftHTML))
	posReportsTemplate = template.Must(template.New("pos_reports").Parse(templates.POSReportsHTML))
)

type posReportRowView struct {
	Label      string
	KindLabel  string
	SalesCount int
	Sales      string
	Refunds    string
	Fees       string
	Net        string
}

func posReportRows(rows []store.POSReportRow) []posReportRowView {
	out := make([]posReportRowView, 0, len(rows))
	for _, row := range rows {
		out = append(out, posReportRowView{
			Label: row.Label, KindLabel: store.POSMethodKindLabel(row.Kind),
			SalesCount: row.SalesCount, Sales: row.Sales.String(),
			Refunds: row.Refunds.String(), Fees: row.Fees.String(), Net: row.Net.String(),
		})
	}
	return out
}

type posShiftDetailPage struct {
	ShiftID      string
	TerminalName string
	StatusLabel  string
	OpenedAt     string
	ClosedAt     string
	OpeningFloat string
	Tab          string
	Sales        []posSaleRow
	ByMethod     []posReportRowView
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

// POSShiftDetail serves GET /pos/shifts/{shiftID} (pos.view): one
// shift — open or closed — with operations / by-method /
// reconciliation tabs (server-side ?tab=, works without JS).
func (s *Server) POSShiftDetail(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, _, sc, ok := s.posGate(w, r, "view", "مش مسموح لك تشوف نقطة البيع")
		if !ok {
			return
		}
		shift, err := st.POSShiftByPublicID(r.Context(), r.PathValue("shiftID"), sc)
		if errors.Is(err, store.ErrPOSNotFound) {
			http.Error(w, "الوردية غير موجودة", http.StatusNotFound)
			return
		}
		if err != nil {
			posLoadError(w, "shift detail", err)
			return
		}
		page := posShiftDetailPage{
			ShiftID: shift.PublicID, TerminalName: shift.TerminalName,
			OpenedAt: formatInvoiceDate(shift.OpenedAt), OpeningFloat: shift.OpeningFloat.String(),
			Tab: strings.TrimSpace(r.URL.Query().Get("tab")),
		}
		if page.Tab != "methods" && page.Tab != "recon" {
			page.Tab = "ops"
		}
		if shift.Status == store.POSShiftClosed {
			page.StatusLabel = "مقفولة"
			page.ClosedAt = formatInvoiceDate(shift.ClosedAt)
			page.ExpectedCash, page.ActualCash, page.VarianceCash = shift.ExpectedCash.String(), shift.ActualCash.String(), shift.VarianceCash().String()
			page.ExpectedCard, page.ActualCard, page.VarianceCard = shift.ExpectedCard.String(), shift.ActualCard.String(), shift.VarianceCard().String()
			page.ExpectedTr, page.ActualTr, page.VarianceTr = shift.ExpectedTransfer.String(), shift.ActualTransfer.String(), shift.VarianceTransfer().String()
		} else {
			page.StatusLabel = "مفتوحة"
			page.ActualCash, page.VarianceCash = "—", "—"
			page.ActualCard, page.VarianceCard = "—", "—"
			page.ActualTr, page.VarianceTr = "—", "—"
			totals, err := st.POSShiftTotals(r.Context(), shift.PublicID, sc)
			if err != nil {
				posLoadError(w, "shift detail totals", err)
				return
			}
			page.ExpectedCash = totals.ExpectedCash.String()
			page.ExpectedCard = totals.ExpectedCard.String()
			page.ExpectedTr = totals.ExpectedTransfer.String()
		}
		sales, err := st.ListPOSSales(r.Context(), shift.PublicID, sc)
		if err != nil {
			posLoadError(w, "shift detail sales", err)
			return
		}
		byMethod := map[string]*store.POSReportRow{}
		for _, sale := range sales {
			row := posSaleRow{
				PublicID: sale.PublicID, InvoiceNumber: sale.InvoiceNumber,
				MethodName: sale.MethodName, Caption: sale.Caption, Amount: sale.Amount.String(),
				FeeAmount: sale.FeeAmount.String(), Refunded: sale.Refunded.String(),
			}
			agg := byMethod[sale.MethodName]
			if agg == nil {
				agg = &store.POSReportRow{Label: sale.MethodName, Kind: sale.MethodKind}
				byMethod[sale.MethodName] = agg
			}
			agg.Fees += sale.FeeAmount
			if sale.Kind == store.POSSaleRefund {
				row.KindLabel = "استرداد"
				agg.Refunds += sale.Amount
			} else {
				row.KindLabel = "بيع"
				row.Remaining = (sale.Amount - sale.Refunded).String()
				agg.SalesCount++
				agg.Sales += sale.Amount
			}
			page.Sales = append(page.Sales, row)
		}
		var methodRows []store.POSReportRow
		for _, agg := range byMethod {
			agg.Net = agg.Sales - agg.Refunds
			methodRows = append(methodRows, *agg)
		}
		sort.Slice(methodRows, func(i, j int) bool {
			if methodRows[i].Sales != methodRows[j].Sales {
				return methodRows[i].Sales > methodRows[j].Sales
			}
			return methodRows[i].Label < methodRows[j].Label
		})
		page.ByMethod = posReportRows(methodRows)
		var buf bytes.Buffer
		if err := posShiftTemplate.Execute(&buf, page); err != nil {
			posLoadError(w, "render shift detail", err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(buf.Bytes())
	})(w, r)
}

type posReportsPage struct {
	Error string
	From  string
	To    string
	// PeriodLabel states the period actually shown: empty bounds
	// mean all time, which the empty filter inputs alone never
	// said (inner tour 2026-12-23). Empty on a rejected period —
	// nothing was shown, so no label renders beside the error.
	PeriodLabel string
	ByMethod    []posReportRowView
	ByTerminal  []posReportRowView
	ByDay       []posReportRowView
}

// posReportPeriodLabel renders the shown period in Arabic for any
// from/to combination (both empty = all time).
func posReportPeriodLabel(from, to string) string {
	switch {
	case from == "" && to == "":
		return "كل الفترة"
	case from != "" && to != "":
		return "من " + from + " لحد " + to
	case from != "":
		return "من " + from + " لآخر يوم"
	default:
		return "من أول يوم لحد " + to
	}
}

// POSReportsPage serves GET /pos/reports?from=&to= (pos.view):
// sales/refunds/fees/net by payment method, terminal and day over
// an inclusive period (empty bounds = all time). Bad dates are a
// 422 with the form echoed, never a silently wrong period.
func (s *Server) POSReportsPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, _, sc, ok := s.posGate(w, r, "view", "مش مسموح لك تشوف نقطة البيع")
		if !ok {
			return
		}
		page := posReportsPage{
			From: strings.TrimSpace(r.URL.Query().Get("from")),
			To:   strings.TrimSpace(r.URL.Query().Get("to")),
		}
		status := http.StatusOK
		report, err := st.POSSalesReport(r.Context(), sc, page.From, page.To)
		if err != nil {
			if errors.Is(err, store.ErrValidation) {
				// No PeriodLabel: the bounds were rejected, so
				// echoing them as the shown period beside the
				// 422 would claim a period that never rendered.
				page.Error = err.Error()
				status = http.StatusUnprocessableEntity
			} else {
				posLoadError(w, "reports", err)
				return
			}
		} else {
			page.PeriodLabel = posReportPeriodLabel(page.From, page.To)
			page.ByMethod = posReportRows(report.ByMethod)
			page.ByTerminal = posReportRows(report.ByTerminal)
			page.ByDay = posReportRows(report.ByDay)
		}
		var buf bytes.Buffer
		if err := posReportsTemplate.Execute(&buf, page); err != nil {
			posLoadError(w, "render reports", err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write(buf.Bytes())
	})(w, r)
}
