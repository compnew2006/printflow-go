package handler

import (
	"encoding/csv"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strings"
	"time"

	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
	"printflow-go/internal/workshop"
)

// Print + export (Stage 8, Task 36).
//
// GET /invoices/{publicID}/print is the customer print copy of the
// Task 17 invoice view: same access rule (loadAccessibleInvoice),
// same lines (real qty from pricing_json) and recomputed totals, but
// a dedicated template with no nav or form — polish D adds one
// screen-only print/back toolbar (hidden by the print CSS) wired
// by the same-origin live.js; the only <link>s are the stylesheet
// carrying the scoped print CSS + the tenant primary colour.
// invoiceLine has no cost/profit fields, so internal numbers cannot
// reach the printed page.
//
// GET /reports/export.csv?from=&to= exports the reports summary as
// CSV. It is the SAME computation as the reports page —
// store.MonthlySummary for the period and its equal-days comparison
// period — never a second, divergent one: recomputed totals ignoring
// stored line_total, unknown cost excluded and counted, B8 named
// collection components. Gates are the reports page gates
// (CanSeePricing role rule + reports.view + management.pricing.view,
// branch scope unless branches.cross) PLUS reports.export, which this
// endpoint now enforces for real (catalogue flip in
// internal/auth/permissions.go).
//
// CSV format: one tidy table, Arabic header
// القسم,البند,العدد,المبلغ/القيمة,فترة المقارنة,التغير %
// Amounts are piasters formatted by money.Piaster.String ("1234.51",
// no float anywhere). A UTF-8 BOM prefixes the file so Excel renders
// the Arabic headers instead of mojibake (documented choice; parsers
// that dislike BOMs can strip three bytes). encoding/csv does all
// quoting. Text cells are formula-injection neutralised (csvTextCell);
// numeric cells stay numeric, negative amounts included.
//
// Period: from/to inclusive YYYY-MM-DD, strict (round-trip format
// check, so 2026-2-3 is rejected), from <= to, at most 366 days;
// a missing bound defaults to the current month like the page.
// Invalid is 422 with an Arabic message — never a silent default
// period and never an unbounded export.

var invoicePrintTemplate = template.Must(template.New("invoice_print").Parse(templates.InvoicePrintHTML))

// InvoicePrintView serves GET /invoices/{publicID}/print.
func (s *Server) InvoicePrintView(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, inv, ok := s.loadAccessibleInvoice(w, r)
		if !ok {
			return
		}
		s.renderInvoice(w, r, st, sqldb, inv, http.StatusOK, "", true)
	})(w, r)
}

// maxExportDays bounds one export (a leap year). The reports page
// itself stays unbounded; only the file download is capped.
const maxExportDays = 366

// ReportsExportCSV serves GET /reports/export.csv?from=&to=.
func (s *Server) ReportsExportCSV(w http.ResponseWriter, r *http.Request) {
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
		if !requirePermission(w, r, sqldb, "management", "pricing.view", "مش مسموح لك تشوف الأسعار والأرباح") {
			return
		}
		if !requirePermission(w, r, sqldb, "reports", "export", "مش مسموح لك تصدّر التقارير") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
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
		current, err := st.MonthlySummary(r.Context(), sc, from, to)
		if err != nil {
			log.Printf("export summary: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		previous, err := st.MonthlySummary(r.Context(), sc, prevFrom, prevTo)
		if err != nil {
			log.Printf("export comparison summary: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}

		// from/to are validated YYYY-MM-DD here, so the filename is
		// safe by construction (digits and dashes only).
		h := w.Header()
		h.Set("Content-Type", "text/csv; charset=utf-8")
		h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="reports-%s-%s.csv"`, from, to))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusOK)
		// UTF-8 BOM for Excel + Arabic (see file comment).
		_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
		cw := csv.NewWriter(w)
		for _, row := range exportCSVRows(current, previous, prevFrom, prevTo, currencySymbolFor(r, st)) {
			if err := cw.Write(row); err != nil {
				log.Printf("export csv write: %v", err)
				return
			}
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			log.Printf("export csv flush: %v", err)
		}
	})(w, r)
}

// validateExportPeriod enforces strict YYYY-MM-DD dates (the parsed
// value must round-trip, rejecting 2026-2-3 and 2026-02-30 alike),
// from <= to, and the 366-day cap.
func validateExportPeriod(from, to string) error {
	f, err := time.Parse("2006-01-02", from)
	if err != nil || f.Format("2006-01-02") != from {
		return fmt.Errorf("تاريخ البداية مش صح — اكتبه بصيغة سنة-شهر-يوم")
	}
	t, err := time.Parse("2006-01-02", to)
	if err != nil || t.Format("2006-01-02") != to {
		return fmt.Errorf("تاريخ النهاية مش صح — اكتبه بصيغة سنة-شهر-يوم")
	}
	if t.Before(f) {
		return fmt.Errorf("تاريخ البداية لازم يكون قبل تاريخ النهاية أو زيّه")
	}
	if days := int(t.Sub(f).Hours()/24) + 1; days > maxExportDays {
		return fmt.Errorf("الفترة أطول من %s — قسّم التصدير على فترات أصغر", arabicCountLabel(maxExportDays, "يوم", "يومان", "أيام"))
	}
	return nil
}

// csvTextCell neutralises spreadsheet formula injection in a text
// cell: a leading =, +, -, @, tab or CR (after any leading spaces,
// which some spreadsheets trim before evaluating) gets an apostrophe
// prefix, so the cell displays as text. Numeric cells never pass
// through here — a negative amount stays a number.
func csvTextCell(s string) string {
	trimmed := strings.TrimLeft(s, " ")
	if trimmed == "" {
		return s
	}
	switch trimmed[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// csvChange formats the % change as a plain signed number ("100.0",
// "-50.0") for the التغير % column — no leading +, no % sign, so the
// cell is numeric. Empty when the previous value is not positive
// (same honesty rule as the page's —).
func csvChange(cur, prev int64) string {
	tenths, ok := percentChangeTenths(cur, prev)
	if !ok {
		return ""
	}
	sign := ""
	if tenths < 0 {
		sign = "-"
		tenths = -tenths
	}
	return fmt.Sprintf("%s%d.%d", sign, tenths/10, tenths%10)
}

// exportCSVRows flattens the two summaries into the tidy CSV table.
// Labels match the reports page rows so the file and the page read
// the same; every figure comes from the summaries, nothing is
// recomputed here.
func exportCSVRows(cur, prev store.MonthlySummary, prevFrom, prevTo, currencySymbol string) [][]string {
	rows := [][]string{
		{"القسم", "البند", "العدد", "المبلغ/القيمة", "فترة المقارنة", "التغير %"},
	}
	text := func(section, item, count, amount, previous, change string) {
		rows = append(rows, []string{csvTextCell(section), csvTextCell(item), count, amount, previous, change})
	}
	moneyRow := func(section, label string, c, p money.Piaster) {
		text(section, label, "", c.String(), p.String(), csvChange(int64(c), int64(p)))
	}

	text("الفترة", "من", "", cur.From, "", "")
	text("الفترة", "إلى", "", cur.To, "", "")
	text("الفترة", "فترة المقارنة من", "", prevFrom, "", "")
	text("الفترة", "فترة المقارنة إلى", "", prevTo, "", "")
	text("الفترة", "العملة", "", currencySymbol, "", "")

	text("الملخص", "عدد الفواتير المقفولة",
		fmt.Sprint(cur.InvoiceCount), "", fmt.Sprint(prev.InvoiceCount),
		csvChange(int64(cur.InvoiceCount), int64(prev.InvoiceCount)))
	moneyRow("الملخص", "الخصم", cur.SalesDiscount, prev.SalesDiscount)
	moneyRow("الملخص", "المبيعات قبل الضريبة", cur.SalesSubtotal, prev.SalesSubtotal)
	moneyRow("الملخص", "ضريبة القيمة المضافة", cur.VAT, prev.VAT)
	moneyRow("الملخص", "إجمالي المبيعات", cur.SalesGrand, prev.SalesGrand)
	moneyRow("الملخص", "متوسط الفاتورة", cur.AvgOrder, prev.AvgOrder)
	moneyRow("الملخص", "التكلفة المعروفة", cur.CostKnown, prev.CostKnown)
	moneyRow("الملخص", "مجمل الربح (بنود معروفة التكلفة)", cur.GrossProfit, prev.GrossProfit)
	moneyRow("الملخص", "المصروفات", cur.ExpensesTotal, prev.ExpensesTotal)
	moneyRow("الملخص", "الصافي بعد المصروفات", cur.NetAfterExpenses, prev.NetAfterExpenses)
	moneyRow("الملخص", "صافي التحصيلات (حركات المحافظ)", cur.CollectionsTotal, prev.CollectionsTotal)

	// B8 named components (signed, summing to the net), each with its
	// comparison-period amount matched by component name.
	prevCollections := map[string]money.Piaster{}
	for _, c := range prev.Collections {
		prevCollections[c.Name] = c.Amount
	}
	for _, c := range cur.Collections {
		p := prevCollections[c.Name]
		text("التحصيلات", c.Name, fmt.Sprint(c.Count), c.Amount.String(), p.String(),
			csvChange(int64(c.Amount), int64(p)))
	}
	text("التحصيلات", "الصافي", "", cur.CollectionsTotal.String(), prev.CollectionsTotal.String(),
		csvChange(int64(cur.CollectionsTotal), int64(prev.CollectionsTotal)))

	for _, wal := range cur.Wallets {
		fields := []struct {
			label  string
			amount money.Piaster
		}{
			{"الرصيد الافتتاحي", wal.Opening},
			{"رصيد أول الفترة", wal.StartBalance},
			{"وارد الفترة", wal.PeriodIn},
			{"صادر الفترة", wal.PeriodOut},
			{"رصيد آخر الفترة", wal.EndBalance},
			{"الرصيد الحالي", wal.CurrentBalance},
		}
		for _, f := range fields {
			text("تسوية المحافظ", wal.Name+" — "+f.label, "", f.amount.String(), "", "")
		}
	}
	for _, top := range cur.TopCustomers {
		text("أعلى العملاء", top.Name, fmt.Sprint(top.InvoiceCount), top.Grand.String(), "", "")
	}
	for _, top := range cur.TopServices {
		text("أعلى الخدمات", top.Label, fmt.Sprint(top.LineCount), top.Amount.String(), "", "")
	}
	for _, emp := range cur.Employees {
		// Unlinked employee: empty count, never a coinciding user id's
		// orders (the page shows —; the CSV leaves the cell empty).
		count := ""
		if emp.Linked {
			count = fmt.Sprint(emp.OrderCount)
		}
		text("الموظفون", emp.Name, count, "", "", "")
	}
	for _, a := range cur.Assignees {
		text("المسندون", a.Name, fmt.Sprint(a.OrderCount), "", "", "")
	}

	text("ملاحظات", "بنود تكلفتها مش معروفة (مستبعدة من الربح)",
		fmt.Sprint(cur.CostUnknownLines), cur.CostUnknownSubtotal.String(), "", "")
	text("ملاحظات", "مصروفات من غير محفظة",
		fmt.Sprint(cur.ExpensesNoWalletCount), cur.ExpensesNoWalletTotal.String(), "", "")
	return rows
}
