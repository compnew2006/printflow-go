// Suppliers page (Stage 5, Task 24): GET /suppliers (list + total
// owed), POST /suppliers (create). Same patterns as customers
// (Task 23): session store, CSRF, 422 Arabic, PRG, and the opening
// balance is never bound from the create form — a UI-created supplier
// starts at 0; store.AddSupplier keeps the field for seeding/import
// only. Positive balance = amount owed TO the supplier.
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

	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var suppliersTemplate = template.Must(template.New("suppliers").Parse(templates.SuppliersHTML))

const suppliersPageSize = 20

type supplierRow struct {
	PublicID string
	Name     string
	Phone    string
	Balance  string
	// PaymentOpen/AdjustmentOpen reopen this supplier's form
	// after a validation error (Instinct #258/#259), with the
	// entered values preserved and Focus naming the field to fix
	// ("payment-amount", "payment-wallet", "adjustment-amount",
	// "adjustment-note").
	PaymentOpen      bool
	AdjustmentOpen   bool
	Focus            string
	PaymentAmount    string
	PaymentWallet    string
	PaymentMethod    string
	PaymentReference string
	PaymentNote      string
	AdjustmentKind   string
	AdjustmentAmount string
	AdjustmentNote   string
}

// supplierOpenAction carries a failed payment/adjustment POST back
// into the re-render so the same supplier's same <details> form
// reopens with its entered values instead of collapsing shut.
type supplierOpenAction struct {
	SupplierID string
	Action     string // "payment" or "adjustment"
	Focus      string
	Amount     string
	Wallet     string
	Method     string
	Reference  string
	Note       string
	Kind       string
}

type supplierTxnRow struct {
	SupplierName string
	KindLabel    string
	NoteNumber   string
	Amount       string
	Note         string
	CreatedAt    string
}

type suppliersPage struct {
	Error  string
	Notice string
	// AnnounceError puts role="alert" on the top error summary.
	// It is set on every error path EXCEPT the wallet-focus
	// payment error, whose in-form copy already carries
	// role="alert" as the wallet picker's aria-describedby
	// target — exactly one copy announces (and, via the
	// role-scoped pf-alert-in selector, animates) per path.
	AnnounceError bool
	Query         string
	Suppliers     []supplierRow
	Total         int
	TotalOwed     string
	Page          int
	PrevURL       string
	NextURL       string
	CSRFToken     string
	FormName      string
	FormPhone     string
	// Wallets feeds the payment wallet picker (only for users who
	// may move treasury money); Transactions is the recent
	// payments/adjustment-notes ledger (053).
	Wallets      []walletRow
	Transactions []supplierTxnRow
}

// sectionStore builds the tenant store for the session, writing the
// error response itself (403 with the section's Arabic message for a
// system session, 500 otherwise). It reuses workOrderStore — the one
// session→tenant→limits resolution — so these pages can never drift
// from the other tenant pages.
func (s *Server) sectionStore(w http.ResponseWriter, r *http.Request, systemMsg string) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, systemMsg, http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("section store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// SuppliersList serves GET /suppliers?page= (suppliers.view).
func (s *Server) SuppliersList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.sectionStore(w, r, "الموردين للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "suppliers", "view", "مش مسموح لك تشوف الموردين") {
			return
		}
		s.renderSuppliers(w, r, st, sqldb, http.StatusOK, "", "", "", nil)
	})(w, r)
}

// SupplierCreate serves POST /suppliers. Only name and phone are read
// from the form — an opening-balance field, if posted, is ignored.
func (s *Server) SupplierCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.sectionStore(w, r, "الموردين للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "suppliers", "create", "مش مسموح لك تضيف موردين") {
			return
		}
		name := r.FormValue("name")
		phone := r.FormValue("phone")
		if _, err := st.AddSupplier(r.Context(), store.Supplier{Name: name, Phone: phone}); err != nil {
			if errors.Is(err, store.ErrValidation) {
				s.renderSuppliers(w, r, st, sqldb, http.StatusUnprocessableEntity, err.Error(), name, phone, nil)
				return
			}
			log.Printf("create supplier: %v", err)
			s.renderSuppliers(w, r, st, sqldb, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", name, phone, nil)
			return
		}
		http.Redirect(w, r, "/suppliers?msg=created", http.StatusSeeOther)
	})(w, r)
}

// renderSuppliers renders the list at status with pagination.
func (s *Server) renderSuppliers(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, status int, errMsg, formName, formPhone string, open *supplierOpenAction) {
	page := 1
	if n, err := strconv.Atoi(r.FormValue("page")); err == nil && n > 0 {
		page = n
	}
	q := r.FormValue("q")
	suppliers, total, owed, err := st.SearchSuppliers(r.Context(), q, suppliersPageSize, (page-1)*suppliersPageSize)
	if err != nil {
		log.Printf("list suppliers: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := suppliersPage{
		Error:     errMsg,
		Notice:    createdNotice(r, errMsg, "اتضاف المورد بنجاح."),
		Query:     q,
		Total:     total,
		TotalOwed: owed.String(),
		Page:      page,
		CSRFToken: token,
		FormName:  formName,
		FormPhone: formPhone,
	}
	for _, sup := range suppliers {
		data.Suppliers = append(data.Suppliers, supplierRow{
			PublicID: sup.PublicID,
			Name:     sup.Name,
			Phone:    sup.Phone,
			Balance:  sup.Balance.String(),
		})
	}
	if open != nil {
		found := false
		for i := range data.Suppliers {
			if data.Suppliers[i].PublicID == open.SupplierID {
				applySupplierOpen(&data.Suppliers[i], open)
				found = true
			}
		}
		if !found {
			// The failed supplier is not on this page/search
			// slice (the POST carries no page/q): append its row
			// so the reopened form is actually on the page.
			if sup, err := st.SupplierByPublicID(r.Context(), open.SupplierID); err == nil {
				row := supplierRow{
					PublicID: sup.PublicID, Name: sup.Name,
					Phone: sup.Phone, Balance: sup.Balance.String(),
				}
				applySupplierOpen(&row, open)
				data.Suppliers = append(data.Suppliers, row)
			}
		}
	}
	if errMsg != "" {
		data.AnnounceError = true
		for _, row := range data.Suppliers {
			if row.PaymentOpen && row.Focus == "payment-wallet" {
				// In-form copy announces; top stays bare.
				data.AnnounceError = false
			}
		}
	}
	if hasTreasuryMovementPermission(r, sqldb) {
		if sc, ok := quietBranchScope(r, sqldb); ok {
			if wallets, _, err := st.ListWallets(r.Context(), sc); err == nil {
				for _, wallet := range wallets {
					data.Wallets = append(data.Wallets, walletRow{
						PublicID: wallet.PublicID, Name: wallet.Name,
						Kind: walletKindLabel(wallet.Kind), Balance: wallet.Balance.String(),
					})
				}
			}
		}
	}
	if txns, err := st.ListSupplierTransactions(r.Context(), 20); err == nil {
		for _, txn := range txns {
			data.Transactions = append(data.Transactions, supplierTxnRow{
				SupplierName: txn.SupplierName,
				KindLabel:    store.SupplierTransactionKindLabel(txn.Kind),
				NoteNumber:   txn.NoteNumber,
				Amount:       txn.Amount.String(),
				Note:         txn.Note,
				CreatedAt:    formatInvoiceDate(txn.CreatedAt),
			})
		}
	}
	pageURL := func(p int) string {
		values := url.Values{}
		if strings.TrimSpace(q) != "" {
			values.Set("q", q)
		}
		values.Set("page", strconv.Itoa(p))
		return "/suppliers?" + values.Encode()
	}
	if page > 1 {
		data.PrevURL = pageURL(page - 1)
	}
	if page*suppliersPageSize < total {
		data.NextURL = pageURL(page + 1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = suppliersTemplate.Execute(w, data)
}

func applySupplierOpen(row *supplierRow, open *supplierOpenAction) {
	row.Focus = open.Focus
	if open.Action == "adjustment" {
		row.AdjustmentOpen = true
		row.AdjustmentKind = open.Kind
		row.AdjustmentAmount = open.Amount
		row.AdjustmentNote = open.Note
		return
	}
	row.PaymentOpen = true
	row.PaymentAmount = open.Amount
	row.PaymentWallet = open.Wallet
	row.PaymentMethod = open.Method
	row.PaymentReference = open.Reference
	row.PaymentNote = open.Note
}
