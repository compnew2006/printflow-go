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
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

// Reports index (EgyPrint gap audit: "reports index grouped with
// uniform pattern"): GET /reports carries the grouped index —
// sales / customers / inventory / finance / production — above the
// existing summary, linking the existing reports (summary itself,
// VAT, follow-ups) and the operational reports
// (store.OperationalReport). Each operational report is one uniform
// page + CSV:
//
//	GET /reports/{slug}?from=&to=          (period slugs)
//	GET /reports/{slug}                    (snapshot slugs)
//	GET /reports/{slug}/export.csv?...
//
// Gates are exactly the reports gates (reportsGate: CanSeePricing
// role rule + reports.view + management.pricing.view, branch scope
// unless branches.cross); the CSV adds reports.export. No journal
// or chart of accounts — operational tables from existing rows
// only. The literal routes /reports/vat and /reports/export.csv
// stay more specific than {slug} in the mux and keep their own
// handlers.

var reportDetailTemplate = template.Must(template.New("report_detail").Parse(templates.ReportDetailHTML))

// reportDef is one index entry. Slug reports are served by
// ReportDetailPage/CSV; existing-screen entries carry a fixed href
// (period appended when Period is set) and the permission that
// screen itself requires, so the index never links a viewer into a
// 403 they could not open anyway.
type reportDef struct {
	Slug  string // operational slug; empty for existing screens
	Title string
	Desc  string
	Href  string // existing screens only
	// PermScreen/PermOp gate an existing-screen link's visibility;
	// empty means the reports gates already cover it.
	PermScreen string
	PermOp     string
}

type reportGroup struct {
	Title string
	Defs  []reportDef
}

// reportGroups is the index, in display order.
var reportGroups = []reportGroup{
	{Title: "المبيعات", Defs: []reportDef{
		{Title: "ملخص المبيعات والأرباح وربحية الشغلانات", Desc: "الملخص العام تحت في نفس الصفحة: مبيعات وربح ومصروفات وتحصيلات ومقارنة بنفس عدد الأيام.", Href: "/reports"},
		{Slug: "top-products", Title: "أعلى المنتجات والخدمات", Desc: "كل بنود الفواتير المقفولة في الفترة مرتبة بالمبلغ، بالكمية وعدد البنود."},
		{Slug: "pos-summary", Title: "ملخص نقطة البيع", Desc: "بيع واسترداد الكاشير في الفترة مقسم بطريقة الدفع، مع رسوم الدفع والصافي."},
		{Slug: "sales-by-day", Title: "المبيعات باليوم", Desc: "عدد الفواتير المقفولة وإجمالي المبيعات لكل يوم في الفترة."},
		{Slug: "sales-by-user", Title: "مبيعات المستخدمين", Desc: "مبيعات كل مستخدم أنشأ فواتير في الفترة، والمدفوع والمتبقي منها."},
	}},
	{Title: "العملاء", Defs: []reportDef{
		{Slug: "customer-balances", Title: "أرصدة العملاء وتقادم المستحقات", Desc: "رصيد كل عميل الحالي، وبواقي الفواتير مقسمة بعمرها من تاريخ الإقفال."},
		{Title: "متابعة التحصيل", Desc: "عروض ساكتة وفواتير متأخرة مرتبة بالقيمة مع إرسال تذكير واتساب.", Href: "/follow-ups", PermScreen: "followups", PermOp: "view"},
	}},
	{Title: "المخزون", Defs: []reportDef{
		{Slug: "low-stock", Title: "أقل مخزون ورق", Desc: "مخزون الورق لكل فرع مرتب من الأقل، واللي نفد باين بصفر."},
		{Slug: "purchases-summary", Title: "المشتريات حسب المورد", Desc: "أوامر شراء الفترة لكل مورد: قيمة المطلوب والمستلم واللي لسه ما استلمش."},
	}},
	{Title: "المالية", Defs: []reportDef{
		{Title: "ضريبة القيمة المضافة", Desc: "ضريبة المخرجات ناقص المدخلات المسجلة على المصروفات، مع مقارنة بنفس عدد الأيام.", Href: "/reports/vat"},
		{Slug: "expenses-summary", Title: "المصروفات حسب البند", Desc: "مصروفات الفترة مجمعة بالبند مع ضريبة المدخلات المسجلة."},
		{Slug: "payments-summary", Title: "المدفوعات المستلمة حسب الطريقة", Desc: "دفعات العملاء المستلمة في الفترة مقسمة كاش وكارت وتحويل وغيره."},
		{Slug: "supplier-balances", Title: "أرصدة الموردين وأوامر الشراء المفتوحة", Desc: "الرصيد المسجل لكل مورد وقيمة اللي لسه ما استلمش من أوامر الشراء."},
		{Title: "التكاليف الخارجية", Desc: "شغل بره المطبعة وتكلفته وهامشه.", Href: "/costs", PermScreen: "external_costs", PermOp: "view"},
	}},
	{Title: "الإنتاج", Defs: []reportDef{
		{Slug: "stage-counts", Title: "أوامر الشغل حسب المرحلة", Desc: "عدد الشغلانات في كل مرحلة إنتاج والمتأخر منها."},
		{Title: "متابعة الإنتاج", Desc: "قائمة أوامر الشغل بمراحلها ومواعيد تسليمها.", Href: "/work-orders", PermScreen: "tracking", PermOp: "view"},
	}},
}

// reportDefBySlug finds an operational report definition.
func reportDefBySlug(slug string) (reportDef, bool) {
	for _, group := range reportGroups {
		for _, def := range group.Defs {
			if def.Slug != "" && def.Slug == slug {
				return def, true
			}
		}
	}
	return reportDef{}, false
}

// reportIndexLink / reportIndexGroup are the rendered index.
type reportIndexLink struct {
	Title string
	Desc  string
	Href  string
}

type reportIndexGroup struct {
	Title string
	Links []reportIndexLink
}

// buildReportsIndex renders the grouped index for the period,
// carrying from/to into period reports and hiding existing-screen
// links the viewer cannot open (fail closed on a permission error).
func buildReportsIndex(sqldb *sql.DB, user *auth.User, from, to string) []reportIndexGroup {
	period := "?from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)
	var groups []reportIndexGroup
	for _, group := range reportGroups {
		rendered := reportIndexGroup{Title: group.Title}
		for _, def := range group.Defs {
			if def.PermScreen != "" {
				if ok, err := auth.HasPermission(sqldb, user, def.PermScreen, def.PermOp); err != nil || !ok {
					continue
				}
			}
			href := def.Href
			if def.Slug != "" {
				href = "/reports/" + def.Slug
			}
			// Existing summary/VAT and period slugs carry the
			// period; snapshots and fixed screens do not.
			if def.Slug != "" {
				if store.IsOperationalPeriodReport(def.Slug) {
					href += period
				}
			} else if def.Href == "/reports" || def.Href == "/reports/vat" {
				href += period
			}
			rendered.Links = append(rendered.Links, reportIndexLink{
				Title: def.Title, Desc: def.Desc, Href: href,
			})
		}
		if len(rendered.Links) > 0 {
			groups = append(groups, rendered)
		}
	}
	return groups
}

type reportDetailCell struct {
	Text    string
	Numeric bool
}

type reportDetailTable struct {
	Title   string
	Headers []reportDetailCell
	Rows    [][]reportDetailCell
	Total   []reportDetailCell
	Empty   string
}

type reportDetailPage struct {
	CurrencySymbol string
	Slug           string
	Title          string
	Desc           string
	Period         bool
	Error          string
	From           string
	To             string
	HasReport      bool
	CanExport      bool
	ExportURL      string
	Tables         []reportDetailTable
	Notes          []string
}

func detailCells(cells []string, numeric []bool) []reportDetailCell {
	out := make([]reportDetailCell, len(cells))
	for i, cell := range cells {
		out[i] = reportDetailCell{Text: cell, Numeric: i < len(numeric) && numeric[i]}
	}
	return out
}

func detailTables(tables []store.ReportTable) []reportDetailTable {
	out := make([]reportDetailTable, 0, len(tables))
	for _, table := range tables {
		rendered := reportDetailTable{
			Title:   table.Title,
			Headers: detailCells(table.Headers, table.Numeric),
			Empty:   table.Empty,
		}
		for _, row := range table.Rows {
			rendered.Rows = append(rendered.Rows, detailCells(row, table.Numeric))
		}
		if table.Total != nil {
			rendered.Total = detailCells(table.Total, table.Numeric)
		}
		out = append(out, rendered)
	}
	return out
}

// ReportDetailPage serves GET /reports/{slug}.
func (s *Server) ReportDetailPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		def, ok := reportDefBySlug(r.PathValue("slug"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		user := UserFromContext(r)
		st, sqldb, sc, ok := s.reportsGate(w, r, false)
		if !ok {
			return
		}
		page := reportDetailPage{
			CurrencySymbol: currencySymbolFor(r, st),
			Slug:           def.Slug, Title: def.Title, Desc: def.Desc,
			Period: store.IsOperationalPeriodReport(def.Slug),
		}
		from, to := reportPeriodParams(r, time.Now())
		page.From, page.To = from, to
		rep, found, err := st.OperationalReport(r.Context(), sc, def.Slug, from, to, time.Now())
		if err != nil {
			if page.Period {
				// Bad dates: 422 with the form echoed, the
				// reports convention — never a silent period.
				page.Error = err.Error()
				s.renderReportDetail(w, http.StatusUnprocessableEntity, page)
				return
			}
			log.Printf("report %s: %v", def.Slug, err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		page.HasReport = true
		page.Tables = detailTables(rep.Tables)
		page.Notes = rep.Notes
		if canExport, err := auth.HasPermission(sqldb, user, "reports", "export"); err == nil && canExport {
			page.CanExport = true
			page.ExportURL = "/reports/" + def.Slug + "/export.csv"
			if page.Period {
				page.ExportURL += "?from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)
			}
		}
		s.renderReportDetail(w, http.StatusOK, page)
	})(w, r)
}

func (s *Server) renderReportDetail(w http.ResponseWriter, status int, page reportDetailPage) {
	if page.CurrencySymbol == "" {
		page.CurrencySymbol = store.DefaultCurrencySymbol
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = reportDetailTemplate.Execute(w, page)
}

// ReportDetailCSV serves GET /reports/{slug}/export.csv — the same
// tables as the page, BOM + formula-neutralised text cells, numeric
// cells numeric (the VAT/summary CSV convention). Period exports
// keep the 366-day cap.
func (s *Server) ReportDetailCSV(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		def, ok := reportDefBySlug(r.PathValue("slug"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		st, _, sc, ok := s.reportsGate(w, r, true)
		if !ok {
			return
		}
		period := store.IsOperationalPeriodReport(def.Slug)
		from, to := reportPeriodParams(r, time.Now())
		if period {
			if err := validateExportPeriod(from, to); err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
		}
		rep, found, err := st.OperationalReport(r.Context(), sc, def.Slug, from, to, time.Now())
		if err != nil {
			log.Printf("report %s csv: %v", def.Slug, err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		// Slug is from the registry and from/to are validated
		// YYYY-MM-DD, so the filename is safe by construction.
		filename := "report-" + def.Slug + ".csv"
		if period {
			filename = fmt.Sprintf("report-%s-%s-%s.csv", def.Slug, from, to)
		}
		h := w.Header()
		h.Set("Content-Type", "text/csv; charset=utf-8")
		h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
		cw := csv.NewWriter(w)
		write := func(row []string) bool {
			if err := cw.Write(row); err != nil {
				log.Printf("report %s csv write: %v", def.Slug, err)
				return false
			}
			return true
		}
		for i, table := range rep.Tables {
			if i > 0 && !write([]string{}) {
				return
			}
			if !write([]string{csvTextCell(table.Title)}) {
				return
			}
			headers := make([]string, len(table.Headers))
			for j, header := range table.Headers {
				headers[j] = csvTextCell(header)
			}
			if !write(headers) {
				return
			}
			rows := table.Rows
			if table.Total != nil {
				rows = append(append([][]string{}, rows...), table.Total)
			}
			for _, row := range rows {
				cells := make([]string, len(row))
				for j, cell := range row {
					if j < len(table.Numeric) && table.Numeric[j] {
						cells[j] = cell
					} else {
						cells[j] = csvTextCell(cell)
					}
				}
				if !write(cells) {
					return
				}
			}
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			log.Printf("report %s csv flush: %v", def.Slug, err)
		}
	})(w, r)
}
