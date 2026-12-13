package handler

import (
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strings"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

// Quotations page (Stage 7, Task 29): GET /quotations?status=
// (all|open|converted|expired) with the computed open count/total
// header, POST /quotations create, POST /quotations/{publicID}/
// convert, POST /quotations/{publicID}/delete. Audit B7: expiry is
// computed from valid_until (store predicate), so the header, the
// filters and each row's label always agree — an expired quote is
// never counted as open. Branch-scoped unless branches.cross.
//
// Delete authorisation: management.approve + confirm=1 + CSRF
// (Task 32 decision: quotation delete stays on management.approve —
// there is deliberately no separate quotations.delete switch, and an
// explicit deny of management.approve removes it).

var quotationsTemplate = template.Must(template.New("quotations").Parse(templates.QuotationsHTML))

type quotationRow struct {
	PublicID      string
	Number        string
	CustomerName  string
	Total         string
	ValidUntil    string
	DisplayStatus string
	CanConvert    bool
}

type quotationsPage struct {
	Error            string
	Filter           string
	OpenCount        int
	OpenTotal        string
	Quotations       []quotationRow
	Customers        []store.Customer
	CanDelete        bool
	CSRFToken        string
	FormCustomerID   int64
	FormCustomerName string
	FormTotal        string
	FormValidUntil   string
}

func (s *Server) quotationsStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "عروض الأسعار للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("quotations store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// canDeleteQuotation: management/admin only, via management.approve
// (see the deviation note at the top of this file).
func canDeleteQuotation(sqldb *sql.DB, user *auth.User) bool {
	ok, err := auth.HasPermission(sqldb, user, "management", "approve")
	return err == nil && ok
}

func quotationFilter(r *http.Request) string {
	switch r.URL.Query().Get("status") {
	case "open", "converted", "expired":
		return r.URL.Query().Get("status")
	default:
		return "all"
	}
}

// QuotationsList serves GET /quotations?status= (quotations.view).
func (s *Server) QuotationsList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.quotationsStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "quotations", "view", "مش مسموح لك تشوف عروض الأسعار") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		s.renderQuotations(w, r, st, sqldb, sc, http.StatusOK, "", quotationsPage{})
	})(w, r)
}

// QuotationCreate serves POST /quotations: customer picker (or a
// walk-in name), total via the strict EGP parser, valid_until date.
func (s *Server) QuotationCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.quotationsStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "quotations", "create", "مش مسموح لك تضيف عروض أسعار") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		form := quotationsPage{
			FormCustomerName: r.FormValue("customer_name"),
			FormTotal:        r.FormValue("total"),
			FormValidUntil:   r.FormValue("valid_until"),
		}
		var customerID int64
		if raw := strings.TrimSpace(r.FormValue("customer_id")); raw != "" {
			parsed, ok := parseIntField(raw)
			if !ok || parsed <= 0 {
				s.renderQuotations(w, r, st, sqldb, sc, http.StatusUnprocessableEntity,
					"اختار العميل من القايمة", form)
				return
			}
			customerID = int64(parsed)
			form.FormCustomerID = customerID
		}
		total, ok := parseMoneyEGP(form.FormTotal)
		if !ok {
			s.renderQuotations(w, r, st, sqldb, sc, http.StatusUnprocessableEntity,
				"إجمالي عرض السعر لازم يكون مبلغ صحيح بالجنيه (زي 1250 أو 1250.50)", form)
			return
		}
		_, err := st.AddQuotation(r.Context(), store.Quotation{
			CustomerID:   customerID,
			CustomerName: form.FormCustomerName,
			Total:        total,
			ValidUntil:   form.FormValidUntil,
			BranchID:     sessionBranchID(user),
			CreatedBy:    user.ID,
		})
		if err != nil {
			if isQuotationUserError(err) {
				s.renderQuotations(w, r, st, sqldb, sc, http.StatusUnprocessableEntity, err.Error(), form)
				return
			}
			log.Printf("create quotation: %v", err)
			s.renderQuotations(w, r, st, sqldb, sc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", form)
			return
		}
		http.Redirect(w, r, "/quotations", http.StatusSeeOther)
	})(w, r)
}

// QuotationConvert serves POST /quotations/{publicID}/convert:
// guarded saved -> converted (status flip + activity log only; no
// invoice is invented). Double convert is 422 Arabic.
func (s *Server) QuotationConvert(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.quotationsStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "quotations", "convert", "مش مسموح لك تحوّل عروض أسعار") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		err := st.ConvertQuotation(r.Context(), r.PathValue("publicID"), user.ID, sc)
		switch {
		case err == nil:
			http.Redirect(w, r, "/quotations", http.StatusSeeOther)
		case errors.Is(err, store.ErrQuotationNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, store.ErrQuotationAlreadyConverted), errors.Is(err, store.ErrStorefrontState):
			s.renderQuotations(w, r, st, sqldb, sc, http.StatusUnprocessableEntity, err.Error(), quotationsPage{})
		default:
			log.Printf("convert quotation: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	})(w, r)
}

// QuotationDelete serves POST /quotations/{publicID}/delete:
// management/admin (management.approve) + confirm=1 + CSRF. The
// plan's manager password re-check has no infrastructure yet —
// role+confirm is the honest equivalent until Task 32 (see file
// header); no password check is faked.
func (s *Server) QuotationDelete(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.quotationsStore(w, r)
		if !ok {
			return
		}
		if !canDeleteQuotation(sqldb, user) {
			http.Error(w, "حذف عروض الأسعار للإدارة بس", http.StatusForbidden)
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		if r.FormValue("confirm") != "1" {
			s.renderQuotations(w, r, st, sqldb, sc, http.StatusUnprocessableEntity,
				"علّم على تأكيد الحذف الأول عشان نمسح عرض السعر", quotationsPage{})
			return
		}
		err := st.DeleteQuotation(r.Context(), r.PathValue("publicID"), user.ID, sc)
		switch {
		case err == nil:
			http.Redirect(w, r, "/quotations", http.StatusSeeOther)
		case errors.Is(err, store.ErrQuotationNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, store.ErrStorefrontState):
			s.renderQuotations(w, r, st, sqldb, sc, http.StatusUnprocessableEntity, err.Error(), quotationsPage{})
		default:
			log.Printf("delete quotation: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	})(w, r)
}

// isQuotationUserError reports whether err is one of the store's
// user-facing refusals (422), as opposed to an internal failure
// (500) — typed sentinel only, never the Arabic message text.
func isQuotationUserError(err error) bool {
	return errors.Is(err, store.ErrValidation)
}

func (s *Server) renderQuotations(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, sc store.BranchScope, status int, errMsg string, form quotationsPage) {
	user := UserFromContext(r)
	today := time.Now().Format("2006-01-02")
	filter := quotationFilter(r)
	quotations, err := st.ListQuotations(r.Context(), sc, filter, today)
	if err != nil {
		log.Printf("list quotations: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	openCount, err := st.OpenQuotationCount(r.Context(), sc, today)
	if err != nil {
		log.Printf("open quotation count: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	openTotal, err := st.OpenQuotationTotal(r.Context(), sc, today)
	if err != nil {
		log.Printf("open quotation total: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	customers, _, err := st.SearchCustomers(r.Context(), sc, "", 500, 0)
	if err != nil {
		log.Printf("list customers for quotations: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := form
	data.Error = errMsg
	data.Filter = filter
	data.OpenCount = openCount
	data.OpenTotal = openTotal.String()
	data.Customers = customers
	data.CanDelete = canDeleteQuotation(sqldb, user)
	data.CSRFToken = token
	for _, q := range quotations {
		data.Quotations = append(data.Quotations, quotationRow{
			PublicID:      q.PublicID,
			Number:        q.Number,
			CustomerName:  q.CustomerName,
			Total:         q.Total.String(),
			ValidUntil:    q.ValidUntil,
			DisplayStatus: q.DisplayStatus(today),
			CanConvert:    q.Status == store.QuotationStatusSaved,
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = quotationsTemplate.Execute(w, data)
}
