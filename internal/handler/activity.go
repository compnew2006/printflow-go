package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"printflow-go/internal/store"
	"printflow-go/internal/templates"
	"printflow-go/internal/workshop"
)

// Activity log page (Stage 7, Task 31): GET /activity with
// from/to/user/action/table/q filters, all applied server-side by
// store.ListActivity (parameter-bound, LIKE escaped), 50/page,
// newest first, pagination links preserving every filter.
//
// Gate (documented choice): CanSeePricing — the same management gate
// as reports. The log reveals who did what across the shop (finalised
// invoices, expenses, logins), so workshop/designer get 403 and no
// rows; anonymous is RequireAuth's 302 to /login. Branch-scoped
// unless branches.cross (activity_log carries branch_id, 018).
//
// Bad dates or a non-numeric/negative user are a 422 with the form
// echoed (reports pattern — never a silent default period).

var activityTemplate = template.Must(template.New("activity").Parse(templates.ActivityHTML))

// activityActionLabels translates stable action codes for display;
// unknown codes show as stored.
var activityActionLabels = map[string]string{
	"invoice.finalise":         "قفّل فاتورة",
	"invoice.customer":         "عدّل عميل فاتورة",
	"invoice.line_delete":      "حذف سطر من مسودة فاتورة",
	"customer.create":          "أضاف عميل",
	"customer.delete":          "مسح عميل",
	"wallet.create":            "أضاف محفظة",
	"treasury.movement.create": "حركة خزينة",
	"treasury.transfer":        "حوّل بين محافظ الخزينة",
	"supplier.payment":         "دفع لمورد",
	"supplier.adjustment":      "إشعار تسوية مورد",
	"expense.create":           "سجّل مصروف",
	"obligation.pay":           "دفع التزام متكرر",
	"quotation.create":         "عمل عرض سعر",
	"quotation.convert":        "حوّل عرض سعر",
	"quotation.delete":         "مسح عرض سعر",
	"employee.create":          "أضاف موظف",
	"counter.record":           "سجّل قراءة عداد",
	"order.stage":              "نقل مرحلة أمر شغل",
	"auth.login":               "دخول",
	"auth.logout":              "خروج",
	"user.create":              "أضاف مستخدم",
	"user.permissions":         "عدّل صلاحيات مستخدم",
	"user.assign":              "عيّن فرع / ربط موظف بمستخدم",
	"asset.create":             "سجّل أصل ثابت",
	"proof.submit":             "رفع بروفة",
	"proof.approve":            "العميل اعتمد البروفة",
	"proof.reject":             "العميل رفض البروفة",
	"pos.sale":                 "بيع نقطة بيع",
	"pos.refund":               "استرداد نقطة بيع",
	"pos.shift.open":           "فتح وردية كاشير",
	"pos.shift.close":          "قفل وردية كاشير",
	"pos.terminal.create":      "أضاف نقطة بيع",
	"pos.method.create":        "أضاف وسيلة دفع",
	"pos.method.wallet":        "ربط وسيلة دفع بمحفظة خزينة",
	"pos.product.create":       "أضاف منتج نقطة بيع",
	"bom.create":               "ربط خامة بمنتج (BOM)",
	"bom.delete":               "حذف خامة منتج (BOM)",
	"settings.appearance":      "غيّر المظهر الافتراضي",
	"settings.primary_color":   "غيّر اللون الأساسي",
	// Group A polish: codes that showed raw English beside (and
	// duplicated as) the label now have Arabic display labels;
	// the stored code stays in the cell's title attribute.
	"storefront.create":                 "وصل طلب متجر",
	"storefront.token_issue":            "أصدر رابط متابعة طلب متجر",
	"storefront.price_approve":          "العميل اعتمد سعر طلب متجر",
	"customer.price_level":              "غيّر مستوى أسعار عميل",
	"currency.upsert":                   "عدّل عملة",
	"org_settings.logo":                 "غيّر شعار المؤسسة",
	"org_settings.update":               "عدّل إعدادات المؤسسة",
	"settings.branch.create":            "أضاف فرع",
	"settings.branch.update":            "عدّل فرع",
	"settings.branch.delete":            "مسح فرع",
	"settings.numbering":                "عدّل ترقيم المستندات",
	"settings.whatsapp_template.create": "أضاف قالب واتساب",
	"settings.whatsapp_template.update": "عدّل قالب واتساب",
	"settings.whatsapp_template.delete": "مسح قالب واتساب",
	"upload.create":                     "رفع ملف",
	"upload.delete":                     "مسح ملف",
	"seed.demo":                         "زرع بيانات تجريبية",
}

var activityEntityLabels = map[string]string{
	"invoice":              "فاتورة",
	"customer":             "عميل",
	"wallet":               "محفظة",
	"expense":              "مصروف",
	"recurring_obligation": "التزام متكرر",
	"quotation":            "عرض سعر",
	"employee":             "موظف",
	"counter":              "عداد ماكينة",
	"order":                "أمر شغل",
	"user":                 "مستخدم",
	"asset":                "أصل ثابت",
	"proof":                "بروفة",
	"product_bom_line":     "خامة منتج",
	"org_settings":         "إعدادات المنظمة",
	"storefront_request":   "طلب متجر",
	"pos_payment_method":   "وسيلة دفع كاشير",
	"pos_product":          "منتج كاشير",
	"pos_shift":            "وردية كاشير",
	"pos_terminal":         "نقطة بيع",
	"branch":               "فرع",
	"currencies":           "عملات",
	"uploads":              "ملفات مرفوعة",
	"whatsapp_template":    "قالب واتساب",
}

func activityLabel(labels map[string]string, code string) string {
	if label, ok := labels[code]; ok {
		return label
	}
	// Discount sets carry old->new percent in the action code
	// ("invoice.discount:10->0", store.SetInvoiceDiscount — the log
	// has no details column); translate the prefix, keep the percents.
	if pcts, ok := strings.CutPrefix(code, "invoice.discount:"); ok {
		return "عدّل خصم فاتورة (" + pcts + "%)"
	}
	return code
}

type activityOption struct {
	Value    string
	Label    string
	Selected bool
}

type activityUserOption struct {
	ID       int64
	Name     string
	Selected bool
}

type activityRow struct {
	CreatedAt      string
	UserName       string
	Action         string
	ActionLabel    string
	Entity         string
	EntityLabel    string
	EntityPublicID string
	BranchID       int64
}

type activityPage struct {
	Error    string
	From     string
	To       string
	Q        string
	Users    []activityUserOption
	Actions  []activityOption
	Tables   []activityOption
	Rows     []activityRow
	Total    int
	Page     int
	Pages    int
	PageSize int
	PrevURL  string
	NextURL  string
}

func (s *Server) activityStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "سجل النشاط للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("activity store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// Audited creates write their activity row inside the store
// transaction (LogTx — see store/activity.go for the failure policy);
// there is deliberately no log-after-commit helper left. Only auth
// login/logout log outside a transaction (LogActivityDB in auth.go).

// ActivityPage serves GET /activity?from=&to=&user=&action=&table=&q=&page=.
// Gate (Task 32): the pricing role rule AND the activity.view switch.
func (s *Server) ActivityPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		st, sqldb, ok := s.activityStore(w, r)
		if !ok {
			return
		}
		if !workshop.CanSeePricing(user.Role) {
			http.Error(w, "سجل النشاط للإدارة بس", http.StatusForbidden)
			return
		}
		if !requirePermission(w, r, sqldb, "activity", "view", "مش مسموح لك تشوف سجل النشاط") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		q := r.URL.Query()
		filter := store.ActivityFilter{
			From:   strings.TrimSpace(q.Get("from")),
			To:     strings.TrimSpace(q.Get("to")),
			Action: strings.TrimSpace(q.Get("action")),
			Table:  strings.TrimSpace(q.Get("table")),
			Q:      strings.TrimSpace(q.Get("q")),
			Page:   1,
		}
		if raw := strings.TrimSpace(q.Get("user")); raw != "" {
			id, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || id <= 0 {
				s.renderActivity(w, r, st, sc, http.StatusUnprocessableEntity,
					"اختار المستخدم من القايمة", filter)
				return
			}
			filter.UserID = id
		}
		if n, err := strconv.Atoi(q.Get("page")); err == nil && n > 0 {
			filter.Page = n
		}
		s.renderActivity(w, r, st, sc, http.StatusOK, "", filter)
	})(w, r)
}

func (s *Server) renderActivity(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, errMsg string, filter store.ActivityFilter) {
	page := activityPage{
		Error: errMsg, From: filter.From, To: filter.To, Q: filter.Q,
		Page: filter.Page, PageSize: store.ActivityPageSize,
	}
	if page.Page < 1 {
		page.Page = 1
	}
	actions, tables, users, err := st.ActivityFacets(r.Context(), sc)
	if err != nil {
		log.Printf("activity facets: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page.Actions = activityOptions(actions, filter.Action, activityActionLabels)
	page.Tables = activityOptions(tables, filter.Table, activityEntityLabels)
	for _, u := range users {
		name := u.Name
		if name == "" {
			name = fmt.Sprintf("مستخدم #%d", u.ID)
		}
		page.Users = append(page.Users, activityUserOption{
			ID: u.ID, Name: name, Selected: u.ID == filter.UserID,
		})
	}
	if filter.UserID > 0 && !containsUser(users, filter.UserID) {
		// Keep an out-of-facets selection visible/preserved.
		page.Users = append(page.Users, activityUserOption{
			ID: filter.UserID, Name: fmt.Sprintf("مستخدم #%d", filter.UserID), Selected: true,
		})
	}

	if errMsg == "" {
		entries, total, err := st.ListActivity(r.Context(), sc, filter)
		if err != nil {
			// The only user-facing ListActivity error is a bad date
			// range (Arabic); anything else is internal.
			if errors.Is(err, store.ErrValidation) {
				page.Error = err.Error()
				status = http.StatusUnprocessableEntity
			} else {
				log.Printf("list activity: %v", err)
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
		} else {
			page.Total = total
			for _, e := range entries {
				name := e.UserName
				if name == "" {
					name = fmt.Sprintf("مستخدم #%d", e.UserID)
				}
				page.Rows = append(page.Rows, activityRow{
					CreatedAt: formatInvoiceDate(e.CreatedAt), UserName: name,
					Action: e.Action, ActionLabel: activityLabel(activityActionLabels, e.Action),
					Entity: e.Entity, EntityLabel: activityLabel(activityEntityLabels, e.Entity),
					EntityPublicID: e.EntityPublicID, BranchID: e.BranchID,
				})
			}
		}
	}
	page.Pages = (page.Total + store.ActivityPageSize - 1) / store.ActivityPageSize
	if page.Pages < 1 {
		page.Pages = 1
	}
	if page.Page > 1 {
		page.PrevURL = activityURL(filter, page.Page-1)
	}
	if page.Page < page.Pages {
		page.NextURL = activityURL(filter, page.Page+1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = activityTemplate.Execute(w, page)
}

// activityOptions builds select options from facet values, adding the
// current selection when it is not among them so the filter is always
// preserved in the form.
func activityOptions(values []string, selected string, labels map[string]string) []activityOption {
	var out []activityOption
	found := false
	for _, v := range values {
		if v == selected {
			found = true
		}
		out = append(out, activityOption{
			Value: v, Label: activityLabel(labels, v), Selected: v == selected,
		})
	}
	if selected != "" && !found {
		out = append(out, activityOption{
			Value: selected, Label: activityLabel(labels, selected), Selected: true,
		})
	}
	return out
}

func containsUser(users []store.ActivityUser, id int64) bool {
	for _, u := range users {
		if u.ID == id {
			return true
		}
	}
	return false
}

// activityURL builds a pagination link carrying every active filter.
func activityURL(f store.ActivityFilter, page int) string {
	v := url.Values{}
	if f.From != "" {
		v.Set("from", f.From)
	}
	if f.To != "" {
		v.Set("to", f.To)
	}
	if f.UserID > 0 {
		v.Set("user", strconv.FormatInt(f.UserID, 10))
	}
	if f.Action != "" {
		v.Set("action", f.Action)
	}
	if f.Table != "" {
		v.Set("table", f.Table)
	}
	if f.Q != "" {
		v.Set("q", f.Q)
	}
	v.Set("page", strconv.Itoa(page))
	return "/activity?" + v.Encode()
}
