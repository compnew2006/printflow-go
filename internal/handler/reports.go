package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
	"printflow-go/internal/workshop"
)

// Reports page (Stage 7, Task 30): GET /reports?from=&to= — summary
// table with an equal-days previous-period comparison column (audit
// B6), named collections components summing to their total (B8),
// wallet reconciliation, top customers/services, employee counts
// (through the employees.user_id link) and assignee (user) counts.
//
// The report contains profit, so it is gated to CanSeePricing roles
// (management/admin/super_admin/owner): workshop and designer get
// 403 and no numbers. Anonymous is RequireAuth's 302 to /login.
// Branch-scoped unless branches.cross. GET only, so CSRF is n/a.
//
// Dates: from/to are inclusive YYYY-MM-DD; a missing one defaults to
// the current month's first/last day. Bad dates or from after to are
// a 422 with an Arabic message and the form echoed (documented
// choice — never a silent default that would show the wrong period).
//
// Bars are server-rendered SVG rects whose width attribute carries
// the scale, and all styling lives in /static/style.css
// (body.reports-page): no inline style or script anywhere, so CSP
// default-src 'self' is satisfied.

var reportsTemplate = template.Must(template.New("reports").Parse(templates.ReportsHTML))

// reportRow is one comparison line: current period, equal-days
// previous period, % change ("—" when the previous value is not
// positive — a percentage against zero or a negative base would
// mislead), and the two SVG bar widths (0-200px, scaled per row;
// negative values draw no bar).
type reportRow struct {
	Label       string
	Current     string
	Previous    string
	Change      string
	CurrentBar  int
	PreviousBar int
}

type reportCollectionRow struct {
	Name   string
	Count  int
	Amount string
}

type reportWalletRow struct {
	Name           string
	Opening        string
	StartBalance   string
	PeriodIn       string
	PeriodOut      string
	EndBalance     string
	CurrentBalance string
}

type reportTopRow struct {
	Name   string
	Count  int
	Amount string
}

type reportEmployeeRow struct {
	Name string
	// OrderCount is the linked count, or — for an employee not
	// linked to a login user (employees.user_id, Task 32).
	OrderCount string
}

// reportAssigneeRow is one login user's assigned-order count — a
// user-account figure, not an employee figure (FIX-EMP-COUNT).
type reportAssigneeRow struct {
	Name       string
	OrderCount int
}

type reportJobRow struct {
	Number         string
	Customer       string
	Revenue        string
	Refunds        string
	MaterialCost   string
	OtherCost      string
	Profit         string
	ConsumedSheets int64
	// Unknown is the excluded unknown-cost lines of this job
	// ("1 بند — 50.00"), or — when every line's cost is known.
	Unknown string
}

type reportsPage struct {
	CurrencySymbol string
	// Index is the grouped reports index above the summary
	// (reports_index.go), period carried into period reports.
	Index      []reportIndexGroup
	Error      string
	From       string
	To         string
	PrevFrom   string
	PrevTo     string
	HasSummary bool
	// CanExport/ExportURL render the CSV export link (Task 36) only
	// for holders of reports.export; the endpoint re-checks anyway.
	CanExport   bool
	ExportURL   string
	Rows        []reportRow
	Collections []reportCollectionRow
	// CollectionsTotal is the signed net the components sum to.
	CollectionsTotal string
	Wallets          []reportWalletRow
	TopCustomers     []reportTopRow
	TopServices      []reportTopRow
	Employees        []reportEmployeeRow
	Assignees        []reportAssigneeRow
	// Honesty notes, shown only when they bite.
	CostUnknownLines      int
	CostUnknownLabel      string
	CostUnknownSubtotal   string
	ExpensesNoWalletCount int
	ExpensesNoWalletLabel string
	ExpensesNoWalletTotal string
	ShowNoWalletNote      bool
	// Job profitability (EgyPrint item 4): per finalised job in the
	// same period/scope, on MonthlySummary's cost-known basis —
	// unknown-cost lines are excluded from revenue/refunds/profit
	// and shown in the unknown column, never at zero cost.
	Jobs                []reportJobRow
	JobsRevenue         string
	JobsRefunds         string
	JobsMaterial        string
	JobsOther           string
	JobsProfit          string
	JobsUnknownLines    int
	JobsUnknownLabel    string
	JobsUnknownSubtotal string
}

func (s *Server) reportsStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "التقارير للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("reports store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// ReportsPage serves GET /reports?from=&to=. Gate (Task 32): the
// pricing role rule AND the reports.view switch — workshop/designer
// fail the role rule, an explicit reports.view deny blocks even
// management.
func (s *Server) ReportsPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		st, sqldb, ok := s.reportsStore(w, r)
		if !ok {
			return
		}
		if !workshop.CanSeePricing(user.Role) {
			http.Error(w, "التقارير للإدارة بس — فيها أسعار وأرباح", http.StatusForbidden)
			return
		}
		if !requirePermission(w, r, sqldb, "reports", "view", "مش مسموح لك تشوف التقارير") {
			return
		}
		// The report carries profit: a management.pricing.view deny
		// blocks it too, not just the tracking totals.
		if !requirePermission(w, r, sqldb, "management", "pricing.view", "مش مسموح لك تشوف الأسعار والأرباح") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		from, to := reportPeriodParams(r, time.Now())
		index := buildReportsIndex(sqldb, user, from, to)
		prevFrom, prevTo, err := store.ComparisonPeriod(from, to)
		if err != nil {
			s.renderReports(w, http.StatusUnprocessableEntity, reportsPage{
				Index: index, Error: err.Error(), From: from, To: to,
			})
			return
		}
		current, err := st.MonthlySummary(r.Context(), sc, from, to)
		if err != nil {
			log.Printf("report summary: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		previous, err := st.MonthlySummary(r.Context(), sc, prevFrom, prevTo)
		if err != nil {
			log.Printf("report comparison summary: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page := buildReportsPage(current, previous, prevFrom, prevTo, sc, currencySymbolFor(r, st))
		page.Index = index
		jobs, jobTotals, err := st.JobProfitability(r.Context(), sc, from, to)
		if err != nil {
			log.Printf("job profitability: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		for _, j := range jobs {
			profit := j.Profit.String()
			if j.CostKnownLines == 0 && j.OtherUnknownLines > 0 {
				// No cost-known line: the job's profit is unknown
				// and excluded — never a zero-cost 0.00/100% margin.
				profit = "غير معروف — بره الحساب"
			}
			unknown := "—"
			if j.OtherUnknownLines > 0 {
				unknown = arabicCountLabel(j.OtherUnknownLines, "بند", "بندان", "بنود") + " — " + j.UnknownSubtotal.String()
			}
			page.Jobs = append(page.Jobs, reportJobRow{
				Number: j.Number, Customer: j.CustomerName,
				Revenue: j.Revenue.String(), Refunds: j.Refunds.String(), MaterialCost: j.MaterialCost.String(),
				OtherCost: j.OtherCost.String(), Profit: profit,
				ConsumedSheets: j.ConsumedSheets, Unknown: unknown,
			})
		}
		page.JobsRevenue = jobTotals.Revenue.String()
		page.JobsRefunds = jobTotals.Refunds.String()
		page.JobsMaterial = jobTotals.MaterialCost.String()
		page.JobsOther = jobTotals.OtherCost.String()
		page.JobsProfit = jobTotals.Profit.String()
		page.JobsUnknownLines = jobTotals.OtherUnknownLines
		page.JobsUnknownLabel = arabicCountLabel(jobTotals.OtherUnknownLines, "بند", "بندان", "بنود")
		page.JobsUnknownSubtotal = jobTotals.UnknownSubtotal.String()
		// Export link visibility only — fail closed (hide) on error;
		// the export endpoint enforces reports.export itself.
		if canExport, err := auth.HasPermission(sqldb, user, "reports", "export"); err == nil && canExport {
			page.CanExport = true
			page.ExportURL = "/reports/export.csv?from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)
		}
		s.renderReports(w, http.StatusOK, page)
	})(w, r)
}

// reportPeriodParams reads from/to, defaulting a missing one to the
// current month's first/last day (server-local, like the store's
// calendar-day convention).
func reportPeriodParams(r *http.Request, now time.Time) (from, to string) {
	from = strings.TrimSpace(r.URL.Query().Get("from"))
	to = strings.TrimSpace(r.URL.Query().Get("to"))
	if from == "" {
		from = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
	}
	if to == "" {
		to = time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
	}
	return from, to
}

func buildReportsPage(cur, prev store.MonthlySummary, prevFrom, prevTo string, sc store.BranchScope, currencySymbol string) reportsPage {
	page := reportsPage{
		From: cur.From, To: cur.To, PrevFrom: prevFrom, PrevTo: prevTo,
		HasSummary:            true,
		CurrencySymbol:        currencySymbol,
		CollectionsTotal:      cur.CollectionsTotal.String(),
		CostUnknownLines:      cur.CostUnknownLines,
		CostUnknownLabel:      arabicCountLabel(cur.CostUnknownLines, "بند", "بندان", "بنود"),
		CostUnknownSubtotal:   cur.CostUnknownSubtotal.String(),
		ExpensesNoWalletCount: cur.ExpensesNoWalletCount,
		ExpensesNoWalletLabel: arabicCountLabel(cur.ExpensesNoWalletCount, "مصروف", "مصروفان", "مصروفات"),
		ExpensesNoWalletTotal: cur.ExpensesNoWalletTotal.String(),
		// The wallet-less note matters only when those expenses are
		// excluded from the total (branch scope); cross-branch they
		// are already inside it.
		ShowNoWalletNote: !sc.CrossBranch && cur.ExpensesNoWalletCount > 0,
	}
	moneyRow := func(label string, c, p money.Piaster) reportRow {
		return reportRow{
			Label: label + " (" + currencySymbol + ")", Current: c.String(), Previous: p.String(),
			Change:      percentChange(int64(c), int64(p)),
			CurrentBar:  barWidth(int64(c), int64(p), true),
			PreviousBar: barWidth(int64(c), int64(p), false),
		}
	}
	page.Rows = []reportRow{
		{
			Label:   "عدد الفواتير المقفولة",
			Current: fmt.Sprint(cur.InvoiceCount), Previous: fmt.Sprint(prev.InvoiceCount),
			Change:      percentChange(int64(cur.InvoiceCount), int64(prev.InvoiceCount)),
			CurrentBar:  barWidth(int64(cur.InvoiceCount), int64(prev.InvoiceCount), true),
			PreviousBar: barWidth(int64(cur.InvoiceCount), int64(prev.InvoiceCount), false),
		},
		moneyRow("الخصم", cur.SalesDiscount, prev.SalesDiscount),
		moneyRow("المبيعات قبل الضريبة", cur.SalesSubtotal, prev.SalesSubtotal),
		moneyRow("ضريبة القيمة المضافة", cur.VAT, prev.VAT),
		moneyRow("إجمالي المبيعات", cur.SalesGrand, prev.SalesGrand),
		moneyRow("متوسط الفاتورة", cur.AvgOrder, prev.AvgOrder),
		moneyRow("التكلفة المعروفة", cur.CostKnown, prev.CostKnown),
		moneyRow("استردادات نقطة البيع (من غير ضريبة، حصة البنود معروفة التكلفة)", cur.POSRefunds, prev.POSRefunds),
		moneyRow("مجمل الربح (بنود معروفة التكلفة)", cur.GrossProfit, prev.GrossProfit),
		moneyRow("المصروفات", cur.ExpensesTotal, prev.ExpensesTotal),
		moneyRow("الصافي بعد المصروفات", cur.NetAfterExpenses, prev.NetAfterExpenses),
		moneyRow("صافي التحصيلات (حركات المحافظ)", cur.CollectionsTotal, prev.CollectionsTotal),
	}
	for _, c := range cur.Collections {
		page.Collections = append(page.Collections, reportCollectionRow{
			Name: c.Name, Count: c.Count, Amount: c.Amount.String(),
		})
	}
	for _, wal := range cur.Wallets {
		page.Wallets = append(page.Wallets, reportWalletRow{
			Name: wal.Name, Opening: wal.Opening.String(),
			StartBalance: wal.StartBalance.String(), PeriodIn: wal.PeriodIn.String(),
			PeriodOut: wal.PeriodOut.String(), EndBalance: wal.EndBalance.String(),
			CurrentBalance: wal.CurrentBalance.String(),
		})
	}
	for _, top := range cur.TopCustomers {
		page.TopCustomers = append(page.TopCustomers, reportTopRow{
			Name: top.Name, Count: top.InvoiceCount, Amount: top.Grand.String(),
		})
	}
	for _, top := range cur.TopServices {
		page.TopServices = append(page.TopServices, reportTopRow{
			Name: top.Label, Count: top.LineCount, Amount: top.Amount.String(),
		})
	}
	for _, emp := range cur.Employees {
		count := "—"
		if emp.Linked {
			count = fmt.Sprint(emp.OrderCount)
		}
		page.Employees = append(page.Employees, reportEmployeeRow{
			Name: emp.Name, OrderCount: count,
		})
	}
	for _, a := range cur.Assignees {
		page.Assignees = append(page.Assignees, reportAssigneeRow{
			Name: a.Name, OrderCount: a.OrderCount,
		})
	}
	return page
}

// percentChangeTenths is (cur-prev)/prev in tenths of a percent;
// ok=false when prev is not positive (no honest percentage — never a
// divide-by-zero, never a flipped sign).
func percentChangeTenths(cur, prev int64) (int64, bool) {
	if prev <= 0 {
		return 0, false
	}
	return money.RoundHalfUp((cur-prev)*1000, prev), true
}

// percentChange formats percentChangeTenths as a signed one-decimal
// percentage, or — when there is no honest percentage.
func percentChange(cur, prev int64) string {
	tenths, ok := percentChangeTenths(cur, prev)
	if !ok {
		return "—"
	}
	if tenths == 0 {
		return "0.0%"
	}
	sign := "+"
	if tenths < 0 {
		sign = "-"
		tenths = -tenths
	}
	return fmt.Sprintf("%s%d.%d%%", sign, tenths/10, tenths%10)
}

// barWidth scales one side of a row to 0-200px against the row's
// larger positive value. Negative values draw no bar.
func barWidth(cur, prev int64, current bool) int {
	max := cur
	if prev > max {
		max = prev
	}
	if max <= 0 {
		return 0
	}
	value := prev
	if current {
		value = cur
	}
	if value <= 0 {
		return 0
	}
	return int(value * 200 / max)
}

func (s *Server) renderReports(w http.ResponseWriter, status int, page reportsPage) {
	if page.CurrencySymbol == "" {
		page.CurrencySymbol = store.DefaultCurrencySymbol
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = reportsTemplate.Execute(w, page)
}
