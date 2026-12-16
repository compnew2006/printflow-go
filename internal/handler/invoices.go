// Invoice save/print view + finalise (Stage 3, Task 17; print copy
// route Task 36, see export.go):
// GET /invoices/{publicID} renders the print-friendly invoice — lines
// with the real quantity read from pricing_json (Task 16 storage:
// qty=1 × after-profit, real qty in pricing_json), totals recomputed
// from the stored lines — and POST /invoices/{publicID}/finalise locks
// the draft, assigns its number, and writes the activity_log entry
// (store.Finalise, one transaction).
//
// Access (audit IDOR fix + MT7 branch delta + Task 32 decision): the
// invoice is visible to its creator, or to a management viewer
// (management.approve or management.pricing.view — admin/owner hold
// both by default, explicit deny rows remove them), and only in the
// session user's branch unless the user holds branches.cross.
// branches.cross bypasses the branch rule, never the
// creator/management rule; invoices.view is required of everyone
// (workshop/designer hold neither it nor a management key, so prices
// never reach them). An unknown public ID is 404; a known one the
// user may not see is 403.
package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/barcode"
	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var invoiceTemplate = template.Must(template.New("invoice").Parse(templates.InvoiceHTML))

// invoiceLine is one line of the customer print view: label, real
// quantity, line total — deliberately no cost/profit fields, so the
// shop's internal numbers cannot be re-exposed by a template edit
// (Task 17 review). The work-order page keeps its own woLine.
type invoiceLine struct {
	Label string
	Qty   int
	Total string
}

type invoicePaymentRow struct {
	PaidAt string
	Amount string
	Method string
}

type currencyOption struct {
	Code   string
	Label  string
	Symbol string
}

type invoiceWalletOption struct {
	PublicID string
	Name     string
}

type invoicePage struct {
	orgHeader
	PublicID  string
	Error     string
	Number    string
	Status    string
	Finalised bool
	CreatedAt string
	Lines     []invoiceLine
	// Totals (D5): Gross before discount, Discount amount at
	// DiscountPct, Subtotal = net after discount (taxable base).
	Gross       string
	Discount    string
	DiscountPct int
	Subtotal    string
	VAT         string
	VATPercent  string
	// Fee is the stored POS surcharge, "" when none (the template
	// shows the row only then).
	Fee   string
	Grand string
	// DiscountAction renders the discount form while the invoice is
	// a draft AND the viewer holds invoices.create (the POST's own
	// gate — a viewer without it never sees a form that would 403;
	// never on the print copy, never once finalised).
	DiscountAction string
	// CustomerName is the linked customer's name ("" = walk-in, the
	// template says «من غير عميل»). CustomerAction/Customers render
	// the picker while the invoice is a draft (never on the print
	// copy, never once finalised — the link locks at finalise).
	CustomerName   string
	CustomerID     int64
	CustomerAction string
	Customers      []woCustomerOption
	// Payment state (Task F4), finalised invoices only: what was
	// paid, what remains, the derived pay-status label, the payment
	// rows, and — for an invoices.payment holder with a balance
	// left — the record-payment form (PaymentAction + the invoice
	// branch's wallets). The print copy never carries the form.
	// PayCode is the scan-to-pay code (Task F9), finalised invoices
	// only — a draft is not payable yet. It is the code string
	// itself; the QR image is a documented follow-up (no QR library
	// is vendored — see internal/barcode).
	PayCode       string
	Paid          string
	Balance       string
	PayStatus     string
	Payments      []invoicePaymentRow
	PaymentAction string
	Wallets       []invoiceWalletOption
	// FinaliseAction/CSRFToken render the finalise form while the
	// invoice is still a draft; a finalised invoice shows no form.
	FinaliseAction string
	CSRFToken      string
	// Multi-currency (migration 052): invoice currency code (""
	// = base), base-equivalent grand + base symbol for foreign
	// invoices, currency picker (draft) and payment currencies.
	CurrencyCode   string
	BaseGrand      string
	BaseSymbol     string
	CurrencyAction string
	Currencies     []currencyOption
	PayCurrencies  []currencyOption
	PaidSymbol     string
}

// sessionBranchID is the branch the session user belongs to:
// users.branch_id resolved at session resolution (migration 026; a
// legacy NULL already resolved to the default branch 1 there). A nil
// user or a super-admin (BranchID 0, no tenant) falls back to 1 —
// tenant handlers refuse system sessions before scope matters.
func sessionBranchID(user *auth.User) int64 {
	if user == nil || user.BranchID <= 0 {
		return 1
	}
	return user.BranchID
}

// loadAccessibleInvoice resolves the {publicID} path value to an
// invoice the session user may see, writing the error response itself
// (404 unknown, 403 not owner / other branch without branches.cross,
// 403 system session, 500 otherwise) and returning ok=false.
func (s *Server) loadAccessibleInvoice(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, *store.Invoice, bool) {
	user := UserFromContext(r)
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "الفواتير للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, nil, false
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, nil, false
	}
	inv, err := st.InvoiceByPublicID(r.Context(), r.PathValue("publicID"))
	if errors.Is(err, store.ErrInvoiceNotFound) {
		http.Error(w, "الفاتورة غير موجودة", http.StatusNotFound)
		return nil, nil, nil, false
	}
	if err != nil {
		log.Printf("invoice lookup: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, nil, false
	}
	if !requirePermission(w, r, sqldb, "invoices", "view", "مش مسموح لك تشوف الفواتير") {
		return nil, nil, nil, false
	}
	if inv.CreatedBy != user.ID && !canViewAnyInvoice(sqldb, user) {
		http.Error(w, "الفاتورة دي مش بتاعتك", http.StatusForbidden)
		return nil, nil, nil, false
	}
	if inv.BranchID != sessionBranchID(user) {
		cross, err := auth.HasPermission(sqldb, user, "branches", "cross")
		if err != nil {
			log.Printf("branches.cross check: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return nil, nil, nil, false
		}
		if !cross {
			http.Error(w, "الفاتورة دي من فرع تاني", http.StatusForbidden)
			return nil, nil, nil, false
		}
	}
	return st, sqldb, &inv, true
}

// canViewAnyInvoice reports whether user is a management viewer of
// invoices (Task 32 decision): management.approve or
// management.pricing.view. Management/admin/owner hold both by
// default; explicit deny rows remove the privilege; workshop and
// designer hold neither. Branch scope still applies on top.
func canViewAnyInvoice(sqldb *sql.DB, user *auth.User) bool {
	for _, key := range [][2]string{{"management", "approve"}, {"management", "pricing.view"}} {
		ok, err := auth.HasPermission(sqldb, user, key[0], key[1])
		if err == nil && ok {
			return true
		}
	}
	return false
}

// InvoiceView serves GET /invoices/{publicID}.
func (s *Server) InvoiceView(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, inv, ok := s.loadAccessibleInvoice(w, r)
		if !ok {
			return
		}
		s.renderInvoice(w, r, st, sqldb, inv, http.StatusOK, "", false)
	})(w, r)
}

// InvoiceFinalise serves POST /invoices/{publicID}/finalise.
// Intended (review-32, confirmed): management holds invoices.finalise
// by default alongside management.approve, so a management user may
// finalise another user's invoice — management approval authority
// covers closing others' invoices, not just viewing them.
func (s *Server) InvoiceFinalise(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if err := r.ParseForm(); err != nil {
			renderForbidden403(w)
			return
		}
		// Inline CSRF check, same primitive as the work-order POST (the
		// router-wide RequireCSRF is defence in depth on top).
		storedToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
			renderForbidden403(w)
			return
		}
		st, sqldb, inv, ok := s.loadAccessibleInvoice(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "invoices", "finalise", "مش مسموح لك تقفل فواتير") {
			return
		}
		finalised, err := st.Finalise(r.Context(), inv.ID, user.ID)
		if err != nil {
			if errors.Is(err, store.ErrInvoiceAlreadyFinalised) || errors.Is(err, store.ErrInvoiceEmpty) || errors.Is(err, store.ErrStorefrontState) || errors.Is(err, store.ErrValidation) || limits.IsLimitError(err) {
				s.renderInvoice(w, r, st, sqldb, inv, http.StatusUnprocessableEntity, err.Error(), false)
				return
			}
			log.Printf("invoice finalise: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		// Customer notification (Task F3): the issued invoice is
		// messaged to the customer after the finalise committed; a
		// send failure is logged inside and never blocks the issue.
		s.notifyInvoiceIssued(r.Context(), st, finalised, user.ID)
		// Post/Redirect/Get: a reload of the result page never re-posts
		// the finalise.
		http.Redirect(w, r, "/invoices/"+inv.PublicID, http.StatusSeeOther)
	})(w, r)
}

// listInvoiceLines reads the invoice's stored lines for the customer
// print view: label, the real quantity from pricing_json (Task 16
// storage), and the stored line total. Cost/profit are never read
// here, so they cannot reach the printed page.
func listInvoiceLines(ctx context.Context, sqldb *sql.DB, invoiceID int64) ([]invoiceLine, error) {
	rows, err := sqldb.QueryContext(ctx,
		`SELECT label, qty, line_total, pricing_json FROM invoice_lines
		 WHERE invoice_id = ? ORDER BY id`, invoiceID)
	if err != nil {
		return nil, fmt.Errorf("list invoice lines: %w", err)
	}
	defer rows.Close()
	var lines []invoiceLine
	for rows.Next() {
		var label, pricingJSON string
		var qty int
		var lineTotal int64
		if err := rows.Scan(&label, &qty, &lineTotal, &pricingJSON); err != nil {
			return nil, fmt.Errorf("scan invoice line: %w", err)
		}
		line := invoiceLine{Label: label, Qty: qty, Total: money.Piaster(lineTotal).String()}
		var record struct {
			Qty int `json:"qty"`
		}
		if err := json.Unmarshal([]byte(pricingJSON), &record); err == nil && record.Qty > 0 {
			line.Qty = record.Qty
		}
		lines = append(lines, line)
	}
	return lines, rows.Err()
}

// formatInvoiceDate renders a stored UTC timestamp
// (strftime '%Y-%m-%dT%H:%M:%fZ') for display in the server-local
// timezone (time.Local — there is no per-tenant timezone setting;
// storage stays UTC, only display converts, matching the reports'
// date(..., 'localtime') calendar convention). An unparseable or
// date-only value is shown as stored.
func formatInvoiceDate(createdAt string) string {
	t, err := time.Parse("2006-01-02T15:04:05.999Z07:00", createdAt)
	if err != nil {
		return createdAt
	}
	return t.In(time.Local).Format("2006-01-02 15:04")
}

// renderInvoice renders the invoice view at status — the working
// page, or with printView the customer print copy (Task 36: same
// data, print template, never the finalise form). Totals are
// recomputed from the stored lines; line quantities come from
// pricing_json via listInvoiceLines.
func (s *Server) renderInvoice(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, inv *store.Invoice, status int, errMsg string, printView bool) {
	lines, err := listInvoiceLines(r.Context(), sqldb, inv.ID)
	if err != nil {
		log.Printf("invoice lines: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	totals, err := st.InvoiceTotalsDetailed(r.Context(), inv.ID)
	if err != nil {
		log.Printf("invoice totals: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	grand := totals.Grand
	// Fresh customer link (the caller's Invoice may predate a picker
	// POST in the same request): name for display on the working
	// page and the print copy alike.
	var customerID sql.NullInt64
	var customerName sql.NullString
	if err := sqldb.QueryRowContext(r.Context(),
		`SELECT i.customer_id, c.name FROM invoices i
		 LEFT JOIN customers c ON c.id = i.customer_id WHERE i.id = ?`, inv.ID,
	).Scan(&customerID, &customerName); err != nil {
		log.Printf("invoice customer: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page := invoicePage{
		orgHeader:    loadOrgHeader(r, st, "/settings/logo"),
		PublicID:     inv.PublicID,
		Error:        errMsg,
		Number:       inv.Number,
		CreatedAt:    formatInvoiceDate(inv.CreatedAt),
		Lines:        lines,
		Gross:        totals.Gross.String(),
		Discount:     totals.Discount.String(),
		DiscountPct:  totals.DiscountPct,
		Subtotal:     totals.Net.String(),
		VAT:          totals.VAT.String(),
		VATPercent:   vatPercentLabel(totals.VATBps),
		Grand:        totals.Grand.String(),
		CustomerID:   customerID.Int64,
		CustomerName: customerName.String,
	}
	if page.OrgName == "" {
		// Print identity fallback (polish D): org settings may not
		// carry a name yet — the tenant's own name still belongs
		// on the invoice header. Display only.
		page.OrgName = s.shellOrgName(r)
	}
	page.CurrencyCode = inv.CurrencyCode
	page.BaseSymbol = page.CurrencySymbol
	page.PaidSymbol = page.CurrencySymbol
	if currencies, err := st.ListCurrencies(r.Context()); err == nil {
		for _, c := range currencies {
			opt := currencyOption{Code: c.Code, Symbol: c.Symbol, Label: c.Code + " (" + c.Symbol + ")"}
			page.Currencies = append(page.Currencies, opt)
			page.PayCurrencies = append(page.PayCurrencies, opt)
			if c.Code == inv.CurrencyCode {
				page.CurrencySymbol = c.Symbol
			}
		}
	}
	if inv.CurrencyCode != "" {
		page.BaseGrand = money.ConvertMinor(totals.Grand, inv.ExchangeRateMicro).String()
	}
	if totals.Fee > 0 {
		page.Fee = totals.Fee.String()
	}
	if inv.Status == store.InvoiceStatusFinalised {
		page.Status = "مقفولة"
		page.Finalised = true
		page.PayCode = barcode.PayCode(inv.PublicID)
		paid, balance, err := st.InvoiceBalance(r.Context(), inv.ID)
		if err != nil {
			log.Printf("invoice balance: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page.Paid = paid.String()
		page.Balance = balance.String()
		page.PayStatus = store.PayStatusLabel(store.PayStatus(paid, money.ConvertMinor(grand, inv.ExchangeRateMicro)))
		payments, err := st.ListPayments(r.Context(), inv.ID)
		if err != nil {
			log.Printf("invoice payments: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		for _, payment := range payments {
			amountLabel := payment.Amount.String()
			if payment.CurrencyCode != "" {
				amountLabel = payment.AmountCurrency.String() + " " + payment.CurrencyCode +
					" (" + payment.Amount.String() + " " + page.BaseSymbol + ")"
			}
			page.Payments = append(page.Payments, invoicePaymentRow{
				PaidAt: formatInvoiceDate(payment.PaidAt),
				Amount: amountLabel,
				Method: store.PaymentMethodLabel(payment.Method),
			})
		}
		// The record-payment form: management surface only (never
		// the print copy), invoices.payment holders only, and only
		// while money remains. The POST re-checks everything.
		if !printView && balance > 0 {
			canPay, err := auth.HasPermission(sqldb, UserFromContext(r), "invoices", "payment")
			if err != nil {
				log.Printf("invoices.payment check: %v", err)
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			if canPay {
				token, err := s.sessionCSRFToken(r)
				if err != nil {
					http.Error(w, "internal error", http.StatusInternalServerError)
					return
				}
				page.CSRFToken = token
				page.PaymentAction = "/invoices/" + inv.PublicID + "/payments"
				wallets, _, err := st.ListWallets(r.Context(), store.BranchScope{BranchID: inv.BranchID})
				if err != nil {
					log.Printf("invoice wallets: %v", err)
					http.Error(w, "internal error", http.StatusInternalServerError)
					return
				}
				for _, wallet := range wallets {
					page.Wallets = append(page.Wallets, invoiceWalletOption{
						PublicID: wallet.PublicID, Name: wallet.Name,
					})
				}
			}
		}
	} else if printView {
		// Print copy: no finalise form, no CSRF token on paper.
		page.Status = "مسودة"
	} else {
		page.Status = "مسودة"
		token, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		page.CSRFToken = token
		page.FinaliseAction = "/invoices/" + inv.PublicID + "/finalise"
		// Fail closed like the reports export link: a permission
		// lookup error hides the forms, the POSTs re-check anyway.
		// One invoices.create check gates both draft-edit forms and
		// the customer list (names must not render to a denied user).
		if canCreate, err := auth.HasPermission(sqldb, UserFromContext(r), "invoices", "create"); err == nil && canCreate {
			page.DiscountAction = "/invoices/" + inv.PublicID + "/discount"
			page.CurrencyAction = "/invoices/" + inv.PublicID + "/currency"
			page.CustomerAction = "/invoices/" + inv.PublicID + "/customer"
			customers, err := listCustomerOptions(r.Context(), sqldb, page.CustomerID, page.CustomerName)
			if err != nil {
				log.Printf("invoice customers: %v", err)
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			page.Customers = customers
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if printView {
		_ = invoicePrintTemplate.Execute(w, page)
		return
	}
	_ = invoiceTemplate.Execute(w, page)
}

// InvoiceSetDiscount serves POST /invoices/{publicID}/discount: the
// same totals-form discount as the work-order page (D5), on this
// invoice while it is still a draft. Access is the invoice page's
// own rule (loadAccessibleInvoice: creator/management + branch) plus
// invoices.create, the draft-editing permission; a finalised
// invoice's discount is locked (422, nothing stored, nothing
// logged). A successful set writes its activity entry in the
// store transaction (actor, invoice, old->new percent). Success is
// Post/Redirect/Get back to the invoice page.
func (s *Server) InvoiceSetDiscount(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			renderForbidden403(w)
			return
		}
		storedToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
			renderForbidden403(w)
			return
		}
		st, sqldb, inv, ok := s.loadAccessibleInvoice(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "invoices", "create", "مش مسموح لك تعدل خصم الفواتير") {
			return
		}
		pct, validationErr := parseDiscountPct(r)
		if validationErr != "" {
			s.renderInvoice(w, r, st, sqldb, inv, http.StatusUnprocessableEntity, validationErr, false)
			return
		}
		if err := st.SetInvoiceDiscount(r.Context(), inv.ID, pct, UserFromContext(r).ID); err != nil {
			if errors.Is(err, store.ErrDiscountOutOfRange) || errors.Is(err, store.ErrInvoiceDiscountLocked) || errors.Is(err, store.ErrStorefrontState) {
				s.renderInvoice(w, r, st, sqldb, inv, http.StatusUnprocessableEntity, err.Error(), false)
				return
			}
			log.Printf("invoice discount: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/invoices/"+inv.PublicID, http.StatusSeeOther)
	})(w, r)
}

// InvoiceSetCustomer serves POST /invoices/{publicID}/customer: the
// same customer picker as the work-order page, on this invoice while
// it is still a draft (a management viewer can fix the link on
// someone else's draft). Access is the invoice page's own rule
// (loadAccessibleInvoice: creator/management + branch) plus
// invoices.create, the draft-editing permission; customers are
// tenant-shared, so the picked customer needs no branch match. A
// foreign customer id and a finalised invoice are both 422 Arabic
// with the stored link untouched. Success is Post/Redirect/Get.
func (s *Server) InvoiceSetCustomer(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if err := r.ParseForm(); err != nil {
			renderForbidden403(w)
			return
		}
		storedToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
			renderForbidden403(w)
			return
		}
		st, sqldb, inv, ok := s.loadAccessibleInvoice(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "invoices", "create", "مش مسموح لك تعدل عميل الفواتير") {
			return
		}
		customerID, validationErr := parseCustomerPicker(r)
		if validationErr != "" {
			s.renderInvoice(w, r, st, sqldb, inv, http.StatusUnprocessableEntity, validationErr, false)
			return
		}
		if err := st.SetInvoiceCustomer(r.Context(), inv.ID, customerID, user.ID); err != nil {
			if errors.Is(err, store.ErrInvoiceCustomerNotFound) || errors.Is(err, store.ErrInvoiceCustomerLocked) || errors.Is(err, store.ErrStorefrontState) {
				s.renderInvoice(w, r, st, sqldb, inv, http.StatusUnprocessableEntity, err.Error(), false)
				return
			}
			log.Printf("invoice customer: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/invoices/"+inv.PublicID, http.StatusSeeOther)
	})(w, r)
}

// InvoiceSetCurrency serves POST /invoices/{publicID}/currency:
// choose the draft invoice's currency ("" = base), snapshotting the
// exchange rate. Same gate as discount (invoices.create).
func (s *Server) InvoiceSetCurrency(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			renderForbidden403(w)
			return
		}
		storedToken, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !auth.ValidateCSRF(storedToken, r.FormValue(auth.CSRFFormField)) {
			renderForbidden403(w)
			return
		}
		st, sqldb, inv, ok := s.loadAccessibleInvoice(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "invoices", "create", "مش مسموح لك تعدل عملة الفواتير") {
			return
		}
		if err := st.SetInvoiceCurrency(r.Context(), inv.ID, r.FormValue("currency_code"), UserFromContext(r).ID); err != nil {
			if errors.Is(err, store.ErrCurrencyNotFound) || errors.Is(err, store.ErrValidation) || errors.Is(err, store.ErrStorefrontState) {
				s.renderInvoice(w, r, st, sqldb, inv, http.StatusUnprocessableEntity, err.Error(), false)
				return
			}
			log.Printf("invoice currency: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/invoices/"+inv.PublicID, http.StatusSeeOther)
	})(w, r)
}
