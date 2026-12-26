// Customers pages (Stage 5, Task 23): GET /customers (search +
// pagination + total debt), POST /customers (create), GET
// /customers/{publicID} (IDOR-safe profile), POST
// /customers/{publicID}/delete (guarded delete).
//
// Audit fixes: B2 — the search term is preserved in the input, in the
// pagination URLs, and across the create redirect, so a search never
// silently resets; IDOR — customers are addressed by public ID only,
// an unknown (or numeric row) ID is 404 with no customer data in the
// body. Permissions (Task 32): list/profile require customers.view,
// create requires customers.create, and delete requires its OWN
// customers.delete — not customers.view — so a view-only user cannot
// delete and a delete-granted user is not blocked by a revoked view.
//
// Money: balances are int64 piasters, formatted via money.Piaster.
// The opening balance is never bound from the create form — a
// UI-created customer starts at 0; store.AddCustomer keeps the field
// for seeding/import only. List row balances and the total debt are
// reconciled in the viewer's branch scope (opening + finalised
// invoice grands − payments), matching the profile header
// (profile reconciled in PR #95).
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
	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var (
	customersTemplate       = template.Must(template.New("customers").Parse(templates.CustomersHTML))
	customerProfileTemplate = template.Must(template.New("customer_profile").Parse(templates.CustomerProfileHTML))
)

const customersPageSize = 20

type customerRow struct {
	Name       string
	Phone      string
	Balance    string
	PriceLevel string
	ProfileURL string
}

type customersPage struct {
	Error     string
	Notice    string
	Query     string
	Customers []customerRow
	Total     int
	TotalDebt string
	Page      int
	PrevURL   string
	NextURL   string
	CSRFToken string
	FormName  string
	FormPhone string
}

type customerInvoiceRow struct {
	Number    string
	Status    string
	CreatedAt string
	URL       string
}

type customerStatementRow struct {
	At             string
	Label          string
	Debit          string
	Credit         string
	RunningBalance string
}

type customerProfilePage struct {
	Error string
	Name  string
	Phone string
	// Balance is the reconciled header balance: the opening balance
	// (customers.balance, which invoices/payments never update) plus
	// the statement's final running balance in the viewer's branch
	// scope. BalanceNote states that scope/composition in Arabic.
	Balance      string
	BalanceNote  string
	CreatedAt    string
	Invoices     []customerInvoiceRow
	DeleteAction string
	CSRFToken    string
	// Portal section (Task F1): rendered only for a customers.portal
	// holder; issue/revoke enforce the switch server-side regardless.
	CanPortal    bool
	PortalTokens []portalTokenRow
	// PortalOtherScopeLive: a live portal link exists outside the
	// viewer's branch scope (existence only, no detail) — the
	// profile warns that revoking it needs branches.cross.
	PortalOtherScopeLive bool
	PortalIssueAction    string
	// Statement (Task F4): chronological invoices/payments with a
	// running balance, in the viewer's branch scope.
	Statement []customerStatementRow
	// Price level (EgyPrint item 3): current level + edit form gated
	// by customers.edit (now enforced by this endpoint).
	PriceLevel      string
	PriceLevelLabel string
	CanEditLevel    bool
	LevelAction     string
	// Sales tabs + company fields (EgyPrint audit 2026-12-14):
	// overview/quotes/invoices/payments/jobs, all branch-scoped.
	PublicID        string
	Tab             string
	Quotes          []customerQuoteRow
	Payments        []customerPaymentRow
	Jobs            []customerJobRow
	CreditLimit     string
	HasCreditLimit  bool
	OverCredit      bool
	TaxNumber       string
	CommercialReg   string
	Address         string
	Email           string
	WhatsApp        string
	Notes           string
	AvailableCredit string
	EditAction      string
	CanMerge        bool
	MergeAction     string
	MergeTargets    []customerOption
	CanAllocate     bool
	AllocateAction  string
	Wallets         []invoiceWalletOption
}

// customerStore builds the tenant store for the session, writing the
// error response itself (403 system session, 500 otherwise). It reuses
// workOrderStore — the one session→tenant→limits resolution — so the
// customers pages can never drift from the other tenant pages.
func (s *Server) customerStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "العملاء للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("customers store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// checkCustomerCSRF validates the per-session CSRF token on a POST
// form, writing 403 (or 500) itself. Same primitive as the invoice
// finalise POST; the router-wide RequireCSRF is defence in depth.
func (s *Server) checkCustomerCSRF(w http.ResponseWriter, r *http.Request) bool {
	if err := r.ParseForm(); err != nil {
		renderForbidden403(w)
		return false
	}
	storedToken, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return false
	}
	if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
		renderForbidden403(w)
		return false
	}
	return true
}

// CustomersList serves GET /customers?q=&page= (customers.view).
func (s *Server) CustomersList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.customerStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "customers", "view", "مش مسموح لك تشوف العملاء") {
			return
		}
		s.renderCustomers(w, r, st, sqldb, http.StatusOK, "", "", "")
	})(w, r)
}

// CustomerCreate serves POST /customers (customers.create). Only
// name, phone and price_level are read from the form — an
// opening-balance field, if posted, is ignored. A non-retail
// price_level additionally requires customers.edit (the same gate
// as the profile price-level update): without it the create is 403
// and nothing is stored, so customers.create alone can never mint
// a trade/wholesale customer; retail/empty needs create only.
func (s *Server) CustomerCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.customerStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "customers", "create", "مش مسموح لك تضيف عملاء") {
			return
		}
		priceLevel := strings.TrimSpace(r.FormValue("price_level"))
		if priceLevel != "" && priceLevel != store.PriceLevelRetail {
			if !requirePermission(w, r, sqldb, "customers", "edit", "مش مسموح لك تعدل مستوى سعر العميل") {
				return
			}
		}
		name := r.FormValue("name")
		phone := r.FormValue("phone")
		var credit money.Piaster
		if raw := strings.TrimSpace(r.FormValue("credit_limit")); raw != "" {
			// Setting a credit limit is an edit act (like a non-retail
			// price level): customers.create alone cannot mint one.
			if !requirePermission(w, r, sqldb, "customers", "edit", "مش مسموح لك تحدد حد ائتمان للعميل") {
				return
			}
			parsed, ok := parseMoneyEGP(raw)
			if !ok {
				s.renderCustomers(w, r, st, sqldb, http.StatusUnprocessableEntity,
					"حد الائتمان مش صالح — اكتبه زي 5000 أو 5000.50", name, phone)
				return
			}
			credit = parsed
		}
		_, err := st.AddCustomer(r.Context(), store.Customer{
			Name: name, Phone: phone, PriceLevel: priceLevel,
			CreditLimit: credit, TaxNumber: r.FormValue("tax_number"),
			CommercialReg: r.FormValue("commercial_reg"), Address: r.FormValue("address"),
			Email: r.FormValue("email"), WhatsApp: r.FormValue("whatsapp"),
			ActorID: user.ID, ActorBranchID: sessionBranchID(user),
		})
		if err != nil {
			// The user-facing failures — blank name and the customers
			// limit — already carry Egyptian Arabic messages; anything
			// else is logged and shown generic, never raw.
			if errors.Is(err, store.ErrValidation) || limits.IsLimitError(err) {
				s.renderCustomers(w, r, st, sqldb, http.StatusUnprocessableEntity, err.Error(), name, phone)
				return
			}
			log.Printf("create customer: %v", err)
			s.renderCustomers(w, r, st, sqldb, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", name, phone)
			return
		}
		// Post/Redirect/Get back to the list, keeping the search the
		// user was looking at (B2) when there was one, with the
		// success notice code (inner tour 2026-12-23: creating
		// landed silently).
		target := "/customers?msg=created"
		if q := strings.TrimSpace(r.FormValue("q")); q != "" {
			target = "/customers?q=" + url.QueryEscape(q) + "&msg=created"
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	})(w, r)
}

// CustomerProfile serves GET /customers/{publicID}.
func (s *Server) CustomerProfile(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.customerStore(w, r)
		if !ok {
			return
		}
		cust, ok := s.loadViewableCustomer(w, r, st, sqldb)
		if !ok {
			return
		}
		s.renderCustomerProfile(w, r, st, sqldb, cust, http.StatusOK, "")
	})(w, r)
}

// CustomerDelete serves POST /customers/{publicID}/delete.
func (s *Server) CustomerDelete(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.customerStore(w, r)
		if !ok {
			return
		}
		// Delete has its own permission (Task 32): customers.delete,
		// checked before resolving the id so existence is not probed,
		// and NOT customers.view.
		if !requirePermission(w, r, sqldb, "customers", "delete", "مش مسموح لك تحذف عملاء") {
			return
		}
		cust, err := st.CustomerByPublicID(r.Context(), r.PathValue("publicID"))
		if errors.Is(err, store.ErrCustomerNotFound) {
			http.Error(w, "العميل غير موجود", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("customer lookup for delete: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		// Error re-renders show the profile only to a customers.view
		// holder; a delete-only user gets the plain Arabic error, so
		// the delete endpoint never leaks profile data past the view
		// switch.
		failDelete := func(status int, msg string) {
			if canView, err := auth.HasPermission(sqldb, user, "customers", "view"); err == nil && canView {
				s.renderCustomerProfile(w, r, st, sqldb, cust, status, msg)
				return
			}
			http.Error(w, msg, status)
		}
		if r.FormValue("confirm") != "1" {
			failDelete(http.StatusUnprocessableEntity,
				"علّم على تأكيد الحذف الأول عشان نمسح العميل")
			return
		}
		err = st.DeleteCustomer(r.Context(), cust.PublicID, user.ID, sessionBranchID(user))
		if errors.Is(err, store.ErrCustomerHasRecords) {
			failDelete(http.StatusUnprocessableEntity, err.Error())
			return
		}
		if errors.Is(err, store.ErrCustomerNotFound) {
			http.Error(w, "العميل غير موجود", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("delete customer: %v", err)
			failDelete(http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية")
			return
		}
		http.Redirect(w, r, "/customers", http.StatusSeeOther)
	})(w, r)
}

// loadViewableCustomer enforces customers.view (inside the handler,
// per the Task 32 wiring rule) and then resolves the {publicID} path
// value. The permission check runs first, so a user without it cannot
// probe which public IDs exist; an unknown ID for a permitted user is
// 404. Neither error body carries customer data.
func (s *Server) loadViewableCustomer(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB) (store.Customer, bool) {
	user := UserFromContext(r)
	canView, err := auth.HasPermission(sqldb, user, "customers", "view")
	if err != nil {
		log.Printf("customers.view check: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return store.Customer{}, false
	}
	if !canView {
		http.Error(w, "مش مسموح لك تشوف ملفات العملاء", http.StatusForbidden)
		return store.Customer{}, false
	}
	cust, err := st.CustomerByPublicID(r.Context(), r.PathValue("publicID"))
	if errors.Is(err, store.ErrCustomerNotFound) {
		http.Error(w, "العميل غير موجود", http.StatusNotFound)
		return store.Customer{}, false
	}
	if err != nil {
		log.Printf("customer lookup: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return store.Customer{}, false
	}
	return cust, true
}

// createdNotice is the shared post-create success confirmation
// (inner tour 2026-12-23): create POSTs redirect with ?msg=created
// and the list page shows the Arabic notice once. Whitelist only —
// any other msg value renders nothing, never an echo; an error
// re-render never shows it.
func createdNotice(r *http.Request, errMsg, text string) string {
	if errMsg == "" && r.URL.Query().Get("msg") == "created" {
		return text
	}
	return ""
}

// renderCustomers renders the list at status, preserving the search
// term from the request (query string on GET, the create form's hidden
// q on a rejected POST) in the input and the pagination URLs. Row
// balances and the total debt are the RECONCILED figures in the
// viewer's branch scope (opening + finalised grands − payments, the
// profile-header formula — profile reconciled in PR #95), so the
// list can never disagree with a profile opened from it.
func (s *Server) renderCustomers(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, status int, errMsg, formName, formPhone string) {
	sc, ok := sessionBranchScope(w, r, sqldb)
	if !ok {
		return
	}
	q := r.FormValue("q")
	page := 1
	if n, err := strconv.Atoi(r.FormValue("page")); err == nil && n > 0 {
		page = n
	}
	customers, total, err := st.SearchCustomers(r.Context(), sc, q, customersPageSize, (page-1)*customersPageSize)
	if err != nil {
		log.Printf("search customers: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	debt, err := st.TotalCustomerDebt(r.Context(), sc)
	if err != nil {
		log.Printf("total customer debt: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := customersPage{
		Error:     errMsg,
		Notice:    createdNotice(r, errMsg, "اتضاف العميل بنجاح."),
		Query:     q,
		Total:     total,
		TotalDebt: debt.String(),
		Page:      page,
		CSRFToken: token,
		FormName:  formName,
		FormPhone: formPhone,
	}
	for _, c := range customers {
		data.Customers = append(data.Customers, customerRow{
			Name:       c.Name,
			Phone:      c.Phone,
			Balance:    c.Balance.String(),
			PriceLevel: store.PriceLevelLabel(c.PriceLevel),
			ProfileURL: "/customers/" + c.PublicID,
		})
	}
	pageURL := func(p int) string {
		values := url.Values{}
		if strings.TrimSpace(q) != "" {
			values.Set("q", q)
		}
		values.Set("page", strconv.Itoa(p))
		return "/customers?" + values.Encode()
	}
	if page > 1 {
		data.PrevURL = pageURL(page - 1)
	}
	if page*customersPageSize < total {
		data.NextURL = pageURL(page + 1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = customersTemplate.Execute(w, data)
}

// renderCustomerProfile renders the profile at status, listing the
// customer's invoices by customer_id in the viewer's branch scope
// (empty state when none in scope). The header balance is
// reconciled with the statement below it:
// customers.balance is the opening balance only (invoices/payments
// never update it) and the statement's running balance starts from
// 0, so header = opening + final running balance in the viewer's
// branch scope (opening alone when the statement is empty).
func (s *Server) renderCustomerProfile(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, cust store.Customer, status int, errMsg string) {
	sc, ok := sessionBranchScope(w, r, sqldb)
	if !ok {
		return
	}
	invoices, err := st.ListCustomerInvoices(r.Context(), sc, cust.ID)
	if err != nil {
		log.Printf("customer invoices: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	statement, err := st.Statement(r.Context(), cust.ID, sc)
	if err != nil {
		log.Printf("customer statement: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	balance := cust.Balance
	if n := len(statement); n > 0 {
		balance += statement[n-1].RunningBalance
	}
	balanceNote := " (الرصيد الافتتاحي + فواتير فرعك المقفولة ناقص دفعاتها)"
	if sc.CrossBranch {
		balanceNote = " (الرصيد الافتتاحي + فواتير كل الفروع المقفولة ناقص دفعاتها)"
	}
	canPortal, portalTokens, portalOtherScopeLive := s.portalProfileSection(r, st, sqldb, cust)
	canEditLevel, err := auth.HasPermission(sqldb, UserFromContext(r), "customers", "edit")
	if err != nil {
		canEditLevel = false
	}
	canMerge, err := auth.HasPermission(sqldb, UserFromContext(r), "customers", "delete")
	if err != nil {
		canMerge = false
	}
	canAllocate, err := auth.HasPermission(sqldb, UserFromContext(r), "invoices", "payment")
	if err != nil {
		canAllocate = false
	}
	quotes, err := st.ListCustomerQuotations(r.Context(), sc, cust.ID)
	if err != nil {
		log.Printf("customer quotations: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	custPayments, err := st.ListCustomerPayments(r.Context(), sc, cust.ID)
	if err != nil {
		log.Printf("customer payments: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	jobs, err := st.ListCustomerJobCards(r.Context(), sc, cust.ID)
	if err != nil {
		log.Printf("customer job cards: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := customerProfilePage{
		CanPortal:            canPortal,
		PortalTokens:         portalTokens,
		PortalOtherScopeLive: portalOtherScopeLive,
		PortalIssueAction:    "/customers/" + cust.PublicID + "/portal-token",
		Error:                errMsg,
		Name:                 cust.Name,
		Phone:                cust.Phone,
		Balance:              balance.String(),
		BalanceNote:          balanceNote,
		CreatedAt:            formatInvoiceDate(cust.CreatedAt),
		DeleteAction:         "/customers/" + cust.PublicID + "/delete",
		CSRFToken:            token,
		PriceLevel:           cust.PriceLevel,
		PriceLevelLabel:      store.PriceLevelLabel(cust.PriceLevel),
		CanEditLevel:         canEditLevel,
		LevelAction:          "/customers/" + cust.PublicID + "/price-level",
		PublicID:             cust.PublicID,
		Tab:                  customerTab(r),
		CreditLimit:          cust.CreditLimit.String(),
		HasCreditLimit:       cust.CreditLimit > 0,
		OverCredit:           cust.CreditLimit > 0 && balance > cust.CreditLimit,
		TaxNumber:            cust.TaxNumber,
		CommercialReg:        cust.CommercialReg,
		Address:              cust.Address,
		Email:                cust.Email,
		WhatsApp:             cust.WhatsApp,
		Notes:                cust.Notes,
		AvailableCredit:      availableCredit(cust.CreditLimit, balance),
		EditAction:           "/customers/" + cust.PublicID + "/edit",
		CanMerge:             canMerge,
		MergeAction:          "/customers/" + cust.PublicID + "/merge",
		CanAllocate:          canAllocate,
		AllocateAction:       "/customers/" + cust.PublicID + "/allocate-payment",
	}
	today := time.Now().Format("2006-01-02")
	for _, q := range quotes {
		data.Quotes = append(data.Quotes, customerQuoteRow{
			Number: q.Number, Status: q.DisplayStatus(today),
			Total: q.Total.String(), ValidUntil: q.ValidUntil,
		})
	}
	for _, pay := range custPayments {
		data.Payments = append(data.Payments, customerPaymentRow{
			PaidAt: formatInvoiceDate(pay.PaidAt), InvoiceNumber: pay.InvoiceNumber,
			InvoiceURL: "/invoices/" + pay.InvoicePublicID,
			Amount:     pay.Amount.String(), Method: store.PaymentMethodLabel(pay.Method),
		})
	}
	for _, job := range jobs {
		data.Jobs = append(data.Jobs, customerJobRow{
			InvoiceNumber: job.InvoiceNumber, InvoiceURL: "/invoices/" + job.InvoicePublicID,
			Stage: job.Stage, DueDate: job.DueDate, CreatedAt: formatInvoiceDate(job.CreatedAt),
		})
	}
	if canMerge {
		others, _, err := st.SearchCustomers(r.Context(), sc, "", 200, 0)
		if err == nil {
			for _, other := range others {
				if other.PublicID != cust.PublicID {
					data.MergeTargets = append(data.MergeTargets, customerOption{
						PublicID: other.PublicID, Name: other.Name, Phone: other.Phone,
					})
				}
			}
		}
	}
	if canAllocate {
		wallets, _, err := st.ListWallets(r.Context(), sc)
		if err == nil {
			for _, wallet := range wallets {
				data.Wallets = append(data.Wallets, invoiceWalletOption{
					PublicID: wallet.PublicID, Name: wallet.Name,
				})
			}
		}
	}
	for _, inv := range invoices {
		row := customerInvoiceRow{
			Number:    inv.Number,
			CreatedAt: formatInvoiceDate(inv.CreatedAt),
			URL:       "/invoices/" + inv.PublicID,
		}
		if inv.Status == store.InvoiceStatusFinalised {
			row.Status = "مقفولة"
		} else {
			row.Status = "مسودة"
			if row.Number == "" {
				row.Number = "مسودة — لسه مفيش رقم"
			}
		}
		data.Invoices = append(data.Invoices, row)
	}
	for _, line := range statement {
		row := customerStatementRow{
			At:             formatInvoiceDate(line.At),
			RunningBalance: line.RunningBalance.String(),
		}
		if line.Kind == store.StatementInvoice {
			row.Label = "فاتورة رقم " + line.InvoiceNumber
			row.Debit = line.Debit.String()
		} else {
			row.Label = "دفعة على فاتورة رقم " + line.InvoiceNumber + " (" + store.PaymentMethodLabel(line.Method) + ")"
			row.Credit = line.Credit.String()
		}
		data.Statement = append(data.Statement, row)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = customerProfileTemplate.Execute(w, data)
}

// CustomerPriceLevelUpdate serves POST /customers/{publicID}/price-level
// (customers.edit + CSRF): sets retail/trade/wholesale, PRG to profile.
func (s *Server) CustomerPriceLevelUpdate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.customerStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "customers", "edit", "مش مسموح لك تعدل مستوى سعر العميل") {
			return
		}
		publicID := r.PathValue("publicID")
		err := st.SetCustomerPriceLevel(r.Context(), publicID,
			strings.TrimSpace(r.FormValue("price_level")), user.ID, sessionBranchID(user))
		switch {
		case err == nil:
			http.Redirect(w, r, "/customers/"+publicID, http.StatusSeeOther)
		case errors.Is(err, store.ErrCustomerNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, store.ErrValidation):
			cust, ok := s.loadViewableCustomer(w, r, st, sqldb)
			if !ok {
				return
			}
			s.renderCustomerProfile(w, r, st, sqldb, cust, http.StatusUnprocessableEntity, err.Error())
		default:
			log.Printf("set customer price level: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	})(w, r)
}

// availableCredit is limit minus reconciled balance, floored at 0
// ("" when no limit recorded) — display only, never a block.
func availableCredit(limit, balance money.Piaster) string {
	if limit <= 0 {
		return ""
	}
	avail := limit - balance
	if avail < 0 {
		avail = 0
	}
	return avail.String()
}
