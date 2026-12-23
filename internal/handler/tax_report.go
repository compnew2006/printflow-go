package handler

import (
	"database/sql"
	"encoding/csv"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
	"printflow-go/internal/workshop"
)

// VAT report page + CSV (Stage 10, Task F7):
// GET /reports/vat?from=&to= and GET /reports/vat.csv?from=&to=.
//
// One computation (store.VATReport) for the period and its
// equal-length comparison period (ComparisonPeriod, audit B6) —
// page and CSV never diverge. Gates are the reports page gates
// (CanSeePricing role rule + reports.view +
// management.pricing.view, branch scope unless branches.cross);
// the CSV adds reports.export, exactly like /reports/export.csv.
// Dates follow the reports convention: missing bound defaults to
// the current month, bad dates / from after to are 422 Arabic, and
// the CSV additionally caps the period (validateExportPeriod).

var vatReportTemplate = template.Must(template.New("vat_report").Parse(templates.VATReportHTML))

type vatReportPage struct {
	CurrencySymbol string
	Error          string
	From           string
	To             string
	PrevFrom       string
	PrevTo         string
	HasSummary     bool
	CanExport      bool
	ExportURL      string
	Rows           []reportRow
	// Wallet-less recorded input VAT excluded in branch scope.
	InputNoWalletCount int
	InputNoWalletLabel string
	InputNoWalletVAT   string
	ShowNoWalletNote   bool
}

// reportsGate applies the shared reports gates. export adds
// reports.export. Returns the store, DB and branch scope.
func (s *Server) reportsGate(w http.ResponseWriter, r *http.Request, export bool) (*store.Store, *sql.DB, store.BranchScope, bool) {
	user := UserFromContext(r)
	st, sqldb, ok := s.reportsStore(w, r)
	if !ok {
		return nil, nil, store.BranchScope{}, false
	}
	if !workshop.CanSeePricing(user.Role) {
		http.Error(w, "التقارير للإدارة بس — فيها أسعار وأرباح", http.StatusForbidden)
		return nil, nil, store.BranchScope{}, false
	}
	if !requirePermission(w, r, sqldb, "reports", "view", "مش مسموح لك تشوف التقارير") {
		return nil, nil, store.BranchScope{}, false
	}
	if !requirePermission(w, r, sqldb, "management", "pricing.view", "مش مسموح لك تشوف الأسعار والأرباح") {
		return nil, nil, store.BranchScope{}, false
	}
	if export && !requirePermission(w, r, sqldb, "reports", "export", "مش مسموح لك تصدّر التقارير") {
		return nil, nil, store.BranchScope{}, false
	}
	sc, ok := sessionBranchScope(w, r, sqldb)
	if !ok {
		return nil, nil, store.BranchScope{}, false
	}
	return st, sqldb, sc, true
}

// vatPeriods resolves from/to + the equal-length comparison period.
func vatPeriods(r *http.Request) (from, to, prevFrom, prevTo string, err error) {
	from, to = reportPeriodParams(r, time.Now())
	prevFrom, prevTo, err = store.ComparisonPeriod(from, to)
	return from, to, prevFrom, prevTo, err
}

func vatRows(cur, prev store.VATSummary, currencySymbol string) []reportRow {
	moneyRow := func(label string, c, p money.Piaster) reportRow {
		return reportRow{
			Label: label + " (" + currencySymbol + ")", Current: c.String(), Previous: p.String(),
			Change: percentChange(int64(c), int64(p)),
		}
	}
	return []reportRow{
		{
			Label:   "عدد الفواتير المقفولة",
			Current: fmt.Sprint(cur.InvoiceCount), Previous: fmt.Sprint(prev.InvoiceCount),
			Change: percentChange(int64(cur.InvoiceCount), int64(prev.InvoiceCount)),
		},
		moneyRow("المبيعات قبل الضريبة", cur.SalesSubtotal, prev.SalesSubtotal),
		moneyRow("ضريبة المخرجات", cur.OutputVAT, prev.OutputVAT),
		{
			Label:   "مصروفات ضريبتها مسجلة",
			Current: fmt.Sprint(cur.VATBearingCount), Previous: fmt.Sprint(prev.VATBearingCount),
			Change: percentChange(int64(cur.VATBearingCount), int64(prev.VATBearingCount)),
		},
		moneyRow("ضريبة المدخلات المسجلة", cur.InputVAT, prev.InputVAT),
		moneyRow("الصافي المستحق", cur.NetVAT, prev.NetVAT),
	}
}

// VATReportPage serves GET /reports/vat?from=&to=.
func (s *Server) VATReportPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		st, sqldb, sc, ok := s.reportsGate(w, r, false)
		if !ok {
			return
		}
		from, to, prevFrom, prevTo, err := vatPeriods(r)
		if err != nil {
			s.renderVATReport(w, http.StatusUnprocessableEntity, vatReportPage{
				Error: err.Error(), From: from, To: to,
			})
			return
		}
		current, err := st.VATReport(r.Context(), sc, from, to)
		if err != nil {
			log.Printf("vat report: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		previous, err := st.VATReport(r.Context(), sc, prevFrom, prevTo)
		if err != nil {
			log.Printf("vat report comparison: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page := vatReportPage{
			CurrencySymbol: currencySymbolFor(r, st),
			From:           from, To: to, PrevFrom: prevFrom, PrevTo: prevTo,
			HasSummary:         true,
			Rows:               vatRows(current, previous, currencySymbolFor(r, st)),
			InputNoWalletCount: current.InputNoWalletCount,
			InputNoWalletLabel: arabicCountLabel(current.InputNoWalletCount, "مصروف", "مصروفان", "مصروفات"),
			InputNoWalletVAT:   current.InputNoWalletVAT.String(),
			ShowNoWalletNote:   !sc.CrossBranch && current.InputNoWalletCount > 0,
		}
		if canExport, err := auth.HasPermission(sqldb, user, "reports", "export"); err == nil && canExport {
			page.CanExport = true
			page.ExportURL = "/reports/vat.csv?from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)
		}
		s.renderVATReport(w, http.StatusOK, page)
	})(w, r)
}

func (s *Server) renderVATReport(w http.ResponseWriter, status int, page vatReportPage) {
	if page.CurrencySymbol == "" {
		page.CurrencySymbol = store.DefaultCurrencySymbol
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = vatReportTemplate.Execute(w, page)
}

// VATReportCSV serves GET /reports/vat.csv?from=&to= — same tidy
// table shape as /reports/export.csv (BOM, formula-neutralised text
// cells, numeric amounts via money.Piaster.String).
func (s *Server) VATReportCSV(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, _, sc, ok := s.reportsGate(w, r, true)
		if !ok {
			return
		}
		from, to := reportPeriodParams(r, time.Now())
		if err := validateExportPeriod(from, to); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		prevFrom, prevTo, err := store.ComparisonPeriod(from, to)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		current, err := st.VATReport(r.Context(), sc, from, to)
		if err != nil {
			log.Printf("vat csv: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		previous, err := st.VATReport(r.Context(), sc, prevFrom, prevTo)
		if err != nil {
			log.Printf("vat csv comparison: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/csv; charset=utf-8")
		h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="vat-%s-%s.csv"`, from, to))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
		cw := csv.NewWriter(w)
		rows := [][]string{
			{"القسم", "البند", "العدد", "المبلغ/القيمة", "فترة المقارنة", "التغير %"},
		}
		countRow := func(label string, c, p int) []string {
			return []string{"ضريبة القيمة المضافة", csvTextCell(label), fmt.Sprint(c),
				fmt.Sprint(c), fmt.Sprint(p), csvChange(int64(c), int64(p))}
		}
		moneyRow := func(label string, c, p money.Piaster) []string {
			return []string{"ضريبة القيمة المضافة", csvTextCell(label), "",
				c.String(), p.String(), csvChange(int64(c), int64(p))}
		}
		rows = append(rows,
			countRow("عدد الفواتير المقفولة", current.InvoiceCount, previous.InvoiceCount),
			moneyRow("المبيعات قبل الضريبة", current.SalesSubtotal, previous.SalesSubtotal),
			moneyRow("ضريبة المخرجات", current.OutputVAT, previous.OutputVAT),
			countRow("مصروفات ضريبتها مسجلة", current.VATBearingCount, previous.VATBearingCount),
			moneyRow("ضريبة المدخلات المسجلة", current.InputVAT, previous.InputVAT),
			moneyRow("الصافي المستحق", current.NetVAT, previous.NetVAT),
		)
		for _, row := range rows {
			if err := cw.Write(row); err != nil {
				log.Printf("vat csv write: %v", err)
				return
			}
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			log.Printf("vat csv flush: %v", err)
		}
	})(w, r)
}
