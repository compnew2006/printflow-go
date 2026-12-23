package handler

import (
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

// Sales gaps (EgyPrint gap audit 2026-12-14): customer edit
// (company fields + credit limit), customer merge, payment
// allocation across open invoices, and the invoice list with tabs
// + collection KPIs. Permissions reuse existing switches —
// customers.edit for edit, customers.delete for merge (it deletes
// the source record), invoices.payment for allocation,
// invoices.view for the list — each POST CSRF-checked like the
// other customer POSTs. No new permission keys, so role defaults
// keep working untouched.

var invoicesListTemplate = template.Must(template.New("invoices").Parse(templates.InvoicesHTML))

type customerQuoteRow struct {
	Number     string
	Status     string
	Total      string
	ValidUntil string
}

type customerPaymentRow struct {
	PaidAt        string
	InvoiceNumber string
	InvoiceURL    string
	Amount        string
	Method        string
}

type customerJobRow struct {
	InvoiceNumber string
	InvoiceURL    string
	Stage         string
	DueDate       string
	CreatedAt     string
}

type customerOption struct {
	PublicID string
	Name     string
	Phone    string
}

// customerTab resolves ?tab= to a known profile tab (default
// overview; anything unknown is overview, never an error page).
func customerTab(r *http.Request) string {
	switch r.URL.Query().Get("tab") {
	case "quotes", "invoices", "payments", "jobs":
		return r.URL.Query().Get("tab")
	default:
		return "overview"
	}
}

// CustomerEdit serves POST /customers/{publicID}/edit
// (customers.edit + CSRF): name/phone + company fields + credit
// limit. PRG back to the profile.
func (s *Server) CustomerEdit(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.customerStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "customers", "edit", "مش مسموح لك تعدل بيانات العملاء") {
			return
		}
		publicID := r.PathValue("publicID")
		var credit money.Piaster
		if raw := strings.TrimSpace(r.FormValue("credit_limit")); raw != "" {
			parsed, ok := parseMoneyEGP(raw)
			if !ok {
				s.renderProfileError(w, r, st, sqldb, http.StatusUnprocessableEntity,
					"حد الائتمان مش صالح — اكتبه زي 5000 أو 5000.50")
				return
			}
			credit = parsed
		}
		_, err := st.UpdateCustomerDetails(r.Context(), publicID, store.Customer{
			Name:          r.FormValue("name"),
			Phone:         r.FormValue("phone"),
			CreditLimit:   credit,
			TaxNumber:     r.FormValue("tax_number"),
			CommercialReg: r.FormValue("commercial_reg"),
			Address:       r.FormValue("address"),
			Email:         r.FormValue("email"),
			WhatsApp:      r.FormValue("whatsapp"),
			Notes:         r.FormValue("notes"),
		}, user.ID, sessionBranchID(user))
		s.customerActionResult(w, r, st, sqldb, err, "/customers/"+publicID)
	})(w, r)
}

// CustomerMerge serves POST /customers/{publicID}/merge
// (customers.delete + CSRF + explicit confirm): folds this customer
// into the chosen target and deletes this record. PRG to target.
func (s *Server) CustomerMerge(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.customerStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "customers", "delete", "مش مسموح لك تدمج عملاء") {
			return
		}
		publicID := r.PathValue("publicID")
		target := strings.TrimSpace(r.FormValue("target"))
		if target == "" {
			s.renderProfileError(w, r, st, sqldb, http.StatusUnprocessableEntity,
				"اختار العميل اللي هتدمج فيه الأول")
			return
		}
		if r.FormValue("confirm") != "1" {
			s.renderProfileError(w, r, st, sqldb, http.StatusUnprocessableEntity,
				"علّم على تأكيد الدمج الأول — الدمج ما بيترجعش فيه")
			return
		}
		_, err := st.MergeCustomers(r.Context(), publicID, target, user.ID, sessionBranchID(user))
		s.customerActionResult(w, r, st, sqldb, err, "/customers/"+target)
	})(w, r)
}

// CustomerAllocatePayment serves POST
// /customers/{publicID}/allocate-payment (invoices.payment + CSRF):
// one base-currency payment split oldest-first across the
// customer's open invoices in the viewer's branch scope.
func (s *Server) CustomerAllocatePayment(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.customerStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "invoices", "payment", "مش مسموح لك تسجل دفعات") {
			return
		}
		cust, ok := s.loadViewableCustomer(w, r, st, sqldb)
		if !ok {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		amount, parsed := parseMoneyEGP(r.FormValue("amount"))
		if !parsed || amount <= 0 {
			s.renderCustomerProfile(w, r, st, sqldb, cust, http.StatusUnprocessableEntity,
				"مبلغ الدفعة مش صالح — اكتبه زي 250 أو 250.50")
			return
		}
		var walletID int64
		if walletPublicID := strings.TrimSpace(r.FormValue("wallet")); walletPublicID != "" {
			wallet, err := st.WalletByPublicID(r.Context(), walletPublicID)
			if errors.Is(err, store.ErrWalletNotFound) {
				s.renderCustomerProfile(w, r, st, sqldb, cust, http.StatusUnprocessableEntity,
					"المحفظة المختارة مش موجودة")
				return
			}
			if err != nil {
				log.Printf("allocate wallet lookup: %v", err)
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			walletID = wallet.ID
		}
		_, err := st.AllocatePayment(r.Context(), store.AllocatePaymentInput{
			CustomerID: cust.ID,
			Amount:     amount,
			Method:     strings.TrimSpace(r.FormValue("method")),
			WalletID:   walletID,
			Scope:      sc,
			ActorID:    user.ID,
		})
		if err != nil {
			var validationErr *store.ValidationError
			if errors.As(err, &validationErr) || errors.Is(err, store.ErrOverpayment) {
				s.renderCustomerProfile(w, r, st, sqldb, cust, http.StatusUnprocessableEntity, err.Error())
				return
			}
			log.Printf("allocate payment: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/customers/"+cust.PublicID+"?tab=payments", http.StatusSeeOther)
	})(w, r)
}

// renderProfileError re-renders the profile at status with msg for
// a customers.view holder; without view it is a plain error, so
// edit/merge endpoints never leak profile data past the switch.
func (s *Server) renderProfileError(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, status int, msg string) {
	cust, err := st.CustomerByPublicID(r.Context(), r.PathValue("publicID"))
	if err == nil {
		if canView, verr := auth.HasPermission(sqldb, UserFromContext(r), "customers", "view"); verr == nil && canView {
			s.renderCustomerProfile(w, r, st, sqldb, cust, status, msg)
			return
		}
	}
	http.Error(w, msg, status)
}

// customerActionResult maps a store error from edit/merge to the
// response: PRG on success, 404 unknown, 422 validation (profile
// re-render for view holders), 500 otherwise.
func (s *Server) customerActionResult(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, err error, redirect string) {
	switch {
	case err == nil:
		http.Redirect(w, r, redirect, http.StatusSeeOther)
	case errors.Is(err, store.ErrCustomerNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, store.ErrValidation):
		s.renderProfileError(w, r, st, sqldb, http.StatusUnprocessableEntity, err.Error())
	default:
		log.Printf("customer action: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

type invoiceListRow struct {
	Number       string
	URL          string
	CustomerName string
	Status       string
	PayStatus    string
	IssuedAt     string
	Grand        string
	Paid         string
	Balance      string
}

type invoicesListPage struct {
	Tab          string
	Query        string
	Rows         []invoiceListRow
	Total        int
	Page         int
	PrevURL      string
	NextURL      string
	Receivable   string
	Collected    string
	OpenCount    int
	Overdue      string
	OverdueCount int
	// CollectionRate is collected / (collected + receivable) as a
	// whole percent, "" when both are zero.
	CollectionRate string
	// CurrencySymbol is the tenant's configured symbol, shown
	// beside the KPI amounts and in the money column headers
	// (never a hardcoded جنيه).
	CurrencySymbol string
}

const invoicesPageSize = 20

// InvoicesList serves GET /invoices?tab=all|open|paid|draft|overdue
// &q=&page= (invoices.view). Access mirrors the invoice page: a
// management viewer sees every invoice in branch scope, anyone else
// only their own created invoices — the list can never widen what
// the detail page would show. Header KPIs are the collection
// figures for the same scope (store.InvoiceCollectionKPIs).
func (s *Server) InvoicesList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		st, sqldb, ok := s.customerStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "invoices", "view", "مش مسموح لك تشوف الفواتير") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		var creatorID int64
		if !canViewAnyInvoice(sqldb, user) {
			creatorID = user.ID
		}
		tab := r.URL.Query().Get("tab")
		switch tab {
		case "open", "paid", "draft", "overdue":
		default:
			tab = "all"
		}
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		page := 1
		if n, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && n > 0 {
			page = n
		}
		now := time.Now()
		rows, total, err := st.ListInvoices(r.Context(), sc, tab, q, creatorID, now,
			invoicesPageSize, (page-1)*invoicesPageSize)
		if err != nil {
			log.Printf("list invoices: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		kpi, err := st.InvoiceCollectionKPIs(r.Context(), sc, creatorID, now)
		if err != nil {
			log.Printf("invoice kpis: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		data := invoicesListPage{
			Tab: tab, Query: q, Total: total, Page: page,
			Receivable: kpi.Receivable.String(), Collected: kpi.Collected.String(),
			OpenCount: kpi.OpenCount, Overdue: kpi.Overdue.String(),
			OverdueCount:   kpi.OverdueCount,
			CurrencySymbol: currencySymbolFor(r, st),
		}
		if denom := kpi.Collected + kpi.Receivable; denom > 0 {
			data.CollectionRate = strconv.FormatInt(int64(kpi.Collected)*100/int64(denom), 10) + "%"
		}
		for _, row := range rows {
			out := invoiceListRow{
				Number: row.Number, URL: "/invoices/" + row.PublicID,
				CustomerName: row.CustomerName, IssuedAt: formatInvoiceDate(row.IssuedAt),
				Grand: row.Grand.String(), Paid: row.Paid.String(), Balance: row.Balance.String(),
			}
			if row.Status == store.InvoiceStatusFinalised {
				out.Status = "مقفولة"
				out.PayStatus = store.PayStatusLabel(row.PayStatus)
			} else {
				out.Status = "مسودة"
				out.PayStatus = "—"
				if out.Number == "" {
					out.Number = "مسودة — لسه مفيش رقم"
				}
			}
			if out.CustomerName == "" {
				out.CustomerName = "من غير عميل"
			}
			data.Rows = append(data.Rows, out)
		}
		pageURL := func(p int) string {
			values := url.Values{}
			values.Set("tab", tab)
			if q != "" {
				values.Set("q", q)
			}
			values.Set("page", strconv.Itoa(p))
			return "/invoices?" + values.Encode()
		}
		if page > 1 {
			data.PrevURL = pageURL(page - 1)
		}
		if page*invoicesPageSize < total {
			data.NextURL = pageURL(page + 1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = invoicesListTemplate.Execute(w, data)
	})(w, r)
}
