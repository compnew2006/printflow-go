// Expenses page (Stage 5, Tasks 24–25): GET /expenses (list + total),
// POST /expenses (create). Same patterns as customers (Task 23):
// session store, CSRF, 422 Arabic, PRG. The amount is parsed strictly
// EGP→piasters via parseMoneyEGP (no sign, no commas, no float); zero
// is refused by the store.
//
// Task 25 adds the wallet picker: choosing a wallet makes
// the store check existence + sufficient computed balance and write
// the 'out' movement in the same transaction as the expense; leaving
// it empty keeps the no-wallet behaviour (NULL wallet, no movement)
// for branches.cross only — a branch user without a wallet is
// refused 422, since a wallet-less expense is tenant-level and
// would be invisible in their own list.
// The picker offers only wallets inside the caller's branch scope
// (session branch, or every branch with branches.cross), and a posted
// wallet outside that scope is refused as غير موجودة. The list itself
// is scoped the same way (store.ListExpenses): a wallet expense shows
// only in its wallet's branch, a wallet-less one only cross-branch,
// and the count/total cover the visible set only — the same rule as
// the reports expense total.
package handler

import (
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"

	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var expensesTemplate = template.Must(template.New("expenses").Parse(templates.ExpensesHTML))

const expensesPageSize = 20

type expenseRow struct {
	Label    string
	Category string
	Amount   string
	VAT      string
	SpentAt  string
}

type expenseCategoryRow struct {
	PublicID string
	Name     string
}

type expensesPage struct {
	Error      string
	Expenses   []expenseRow
	Total      int
	TotalSpent string
	Page       int
	PrevURL    string
	NextURL    string
	CSRFToken  string
	FormLabel  string
	FormAmount string
	// FormVAT echoes the optional recorded input-VAT portion
	// (Stage 10 F7) after a 422.
	FormVAT string
	// Wallets feeds the optional wallet picker; FormWallet is the
	// selected wallet public id echoed back after a 422.
	Wallets    []walletRow
	FormWallet string
	// Categories feeds the create picker + filter (053);
	// FilterCategory echoes the active ?category= filter
	// ('' = all, 'none' = uncategorized, else a public id).
	Categories     []expenseCategoryRow
	FilterCategory string
	FormCategory   string
}

// expenseStore builds the tenant store for the session (403 Arabic
// for a system session, 500 otherwise), returning the tenant DB too
// because the branches.cross check reads permissions from it.
func (s *Server) expenseStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "المصروفات للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("expenses store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// ExpensesList serves GET /expenses?page= (expenses.view).
func (s *Server) ExpensesList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.expenseStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "expenses", "view", "مش مسموح لك تشوف المصروفات") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		s.renderExpenses(w, r, st, sc, http.StatusOK, "", "", "", "", "")
	})(w, r)
}

// ExpenseCreate serves POST /expenses with label + amount (EGP) and a
// wallet (public id; empty = no wallet, branches.cross only).
func (s *Server) ExpenseCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.expenseStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "expenses", "create", "مش مسموح لك تضيف مصروفات") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		label := r.FormValue("label")
		amountRaw := r.FormValue("amount")
		vatRaw := strings.TrimSpace(r.FormValue("vat_amount"))
		walletPublicID := strings.TrimSpace(r.FormValue("wallet"))
		amount, ok := parseMoneyEGP(amountRaw)
		if !ok {
			s.renderExpenses(w, r, st, sc, http.StatusUnprocessableEntity,
				"اكتب مبلغ المصروف بالجنيه صح — أرقام بس، زي 1500 أو 1500.50", label, amountRaw, walletPublicID, vatRaw)
			return
		}
		// Optional recorded input VAT (F7): empty = none recorded
		// (0), never derived from the amount by a rate. The store
		// refuses a portion above the amount itself.
		var vatAmount money.Piaster
		if vatRaw != "" {
			vat, ok := parseMoneyEGP(vatRaw)
			if !ok {
				s.renderExpenses(w, r, st, sc, http.StatusUnprocessableEntity,
					"اكتب ضريبة القيمة المضافة اللي في المصروف بالجنيه صح — أرقام بس، زي 140 أو 140.50، أو سيبها فاضية لو مش مسجلة", label, amountRaw, walletPublicID, vatRaw)
				return
			}
			vatAmount = vat
		}
		// A wallet-less expense is tenant-level (visible only
		// cross-branch), so only branches.cross may create one;
		// a branch user must pick a wallet or the record would
		// vanish from their own list.
		if walletPublicID == "" && !sc.CrossBranch {
			s.renderExpenses(w, r, st, sc, http.StatusUnprocessableEntity,
				"اختار محفظة للمصروف — المصروف من غير محفظة بيظهر للإدارة العامة بس", label, amountRaw, walletPublicID, vatRaw)
			return
		}
		var categoryID int64
		if categoryPublicID := strings.TrimSpace(r.FormValue("category")); categoryPublicID != "" {
			category, err := st.ExpenseCategoryByPublicID(r.Context(), categoryPublicID)
			if err != nil {
				s.renderExpenses(w, r, st, sc, http.StatusUnprocessableEntity,
					"تصنيف المصروف غير موجود — اختار تصنيف من القائمة", label, amountRaw, walletPublicID, vatRaw)
				return
			}
			categoryID = category.ID
		}
		var walletID int64
		walletBranchID := sessionBranchID(user)
		if walletPublicID != "" {
			wallet, err := scopedWallet(r, st, sc, walletPublicID)
			if err != nil {
				if isTreasuryUserError(err) {
					s.renderExpenses(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), label, amountRaw, walletPublicID, vatRaw)
					return
				}
				log.Printf("expense wallet lookup: %v", err)
				s.renderExpenses(w, r, st, sc, http.StatusInternalServerError,
					"حصلت مشكلة من عندنا — حاول تاني بعد شوية", label, amountRaw, walletPublicID, vatRaw)
				return
			}
			walletID = wallet.ID
			walletBranchID = wallet.BranchID
		}
		_, err := st.AddExpense(r.Context(), store.Expense{
			Label: label, Amount: amount, VATAmount: vatAmount, WalletID: walletID, CategoryID: categoryID, CreatedBy: user.ID,
			ActorBranchID: walletBranchID,
		})
		if err != nil {
			// The user-facing failures — blank label, amount <= 0,
			// unknown wallet, insufficient balance — already carry
			// Egyptian Arabic messages.
			if isTreasuryUserError(err) {
				s.renderExpenses(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), label, amountRaw, walletPublicID, vatRaw)
				return
			}
			log.Printf("create expense: %v", err)
			s.renderExpenses(w, r, st, sc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", label, amountRaw, walletPublicID, vatRaw)
			return
		}
		http.Redirect(w, r, "/expenses", http.StatusSeeOther)
	})(w, r)
}

// renderExpenses renders the list at status with pagination and the
// wallet picker options inside sc.
func (s *Server) renderExpenses(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, errMsg, formLabel, formAmount, formWallet, formVAT string) {
	page := 1
	if n, err := strconv.Atoi(r.FormValue("page")); err == nil && n > 0 {
		page = n
	}
	// Category filter (053) applies to GET only — the create form
	// posts its own category field, and a 422 re-render must not
	// silently filter the list by it.
	filterCategory := ""
	if r.Method == http.MethodGet {
		filterCategory = strings.TrimSpace(r.FormValue("category"))
	}
	var expenses []store.Expense
	var total int
	var spent money.Piaster
	var err error
	switch {
	case filterCategory == "":
		expenses, total, spent, err = st.ListExpenses(r.Context(), sc, expensesPageSize, (page-1)*expensesPageSize)
	case filterCategory == "none":
		expenses, total, spent, err = st.ListExpensesByCategory(r.Context(), sc, 0, expensesPageSize, (page-1)*expensesPageSize)
	default:
		category, cerr := st.ExpenseCategoryByPublicID(r.Context(), filterCategory)
		if cerr != nil {
			s.renderExpensesUnknownCategory(w, r, st, sc)
			return
		}
		expenses, total, spent, err = st.ListExpensesByCategory(r.Context(), sc, category.ID, expensesPageSize, (page-1)*expensesPageSize)
	}
	if err != nil {
		log.Printf("list expenses: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	wallets, _, err := st.ListWallets(r.Context(), sc)
	if err != nil {
		log.Printf("list wallets for expense picker: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := expensesPage{
		Error:          errMsg,
		Total:          total,
		TotalSpent:     spent.String(),
		Page:           page,
		CSRFToken:      token,
		FormLabel:      formLabel,
		FormAmount:     formAmount,
		FormWallet:     formWallet,
		FormVAT:        formVAT,
		FilterCategory: filterCategory,
		FormCategory:   strings.TrimSpace(r.FormValue("category")),
	}
	if categories, err := st.ListExpenseCategories(r.Context()); err == nil {
		for _, c := range categories {
			if c.IsActive {
				data.Categories = append(data.Categories, expenseCategoryRow{PublicID: c.PublicID, Name: c.Name})
			}
		}
	}
	for _, wallet := range wallets {
		data.Wallets = append(data.Wallets, walletRow{
			PublicID: wallet.PublicID,
			Name:     wallet.Name,
			Kind:     walletKindLabel(wallet.Kind),
			Balance:  wallet.Balance.String(),
		})
	}
	for _, e := range expenses {
		data.Expenses = append(data.Expenses, expenseRow{
			Label:    e.Label,
			Category: e.CategoryName,
			Amount:   e.Amount.String(),
			VAT:      e.VATAmount.String(),
			SpentAt:  formatInvoiceDate(e.SpentAt),
		})
	}
	pageURL := func(p int) string {
		u := "/expenses?page=" + strconv.Itoa(p)
		if filterCategory != "" {
			u += "&category=" + filterCategory
		}
		return u
	}
	if page > 1 {
		data.PrevURL = pageURL(page - 1)
	}
	if page*expensesPageSize < total {
		data.NextURL = pageURL(page + 1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = expensesTemplate.Execute(w, data)
}

// renderExpensesUnknownCategory answers an unknown ?category=
// filter with a 422 plain message rather than silently showing
// every expense under a filter that does not exist.
func (s *Server) renderExpensesUnknownCategory(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope) {
	http.Error(w, "تصنيف المصروف غير موجود", http.StatusUnprocessableEntity)
}
