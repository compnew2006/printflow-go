// Expenses page (Stage 5, Task 24): GET /expenses (list + total),
// POST /expenses (create). Same patterns as customers (Task 23):
// session store, CSRF, 422 Arabic, PRG. The amount is parsed strictly
// EGP→piasters via parseMoneyEGP (no sign, no commas, no float); zero
// is refused by the store.
//
// No wallet is chosen or checked yet: wallets land in Task 25, which
// wires wallet existence + sufficient balance + the wallet movement
// in one transaction. Until then expenses.wallet_id stays NULL —
// never fake a balance check against a nonexistent table.
package handler

import (
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"

	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var expensesTemplate = template.Must(template.New("expenses").Parse(templates.ExpensesHTML))

const expensesPageSize = 20

type expenseRow struct {
	Label   string
	Amount  string
	SpentAt string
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
}

// ExpensesList serves GET /expenses?page=.
func (s *Server) ExpensesList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, ok := s.sectionStore(w, r, "المصروفات للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		s.renderExpenses(w, r, st, http.StatusOK, "", "", "")
	})(w, r)
}

// ExpenseCreate serves POST /expenses with label + amount (EGP).
func (s *Server) ExpenseCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, ok := s.sectionStore(w, r, "المصروفات للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		label := r.FormValue("label")
		amountRaw := r.FormValue("amount")
		amount, ok := parseMoneyEGP(amountRaw)
		if !ok {
			s.renderExpenses(w, r, st, http.StatusUnprocessableEntity,
				"اكتب مبلغ المصروف بالجنيه صح — أرقام بس، زي 1500 أو 1500.50", label, amountRaw)
			return
		}
		if _, err := st.AddExpense(r.Context(), store.Expense{
			Label: label, Amount: amount, CreatedBy: user.ID,
		}); err != nil {
			// The user-facing failures — blank label, amount <= 0 —
			// already carry Egyptian Arabic messages.
			if strings.Contains(err.Error(), "مطلوب") || strings.Contains(err.Error(), "أكبر من صفر") {
				s.renderExpenses(w, r, st, http.StatusUnprocessableEntity, err.Error(), label, amountRaw)
				return
			}
			log.Printf("create expense: %v", err)
			s.renderExpenses(w, r, st, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", label, amountRaw)
			return
		}
		http.Redirect(w, r, "/expenses", http.StatusSeeOther)
	})(w, r)
}

// renderExpenses renders the list at status with pagination.
func (s *Server) renderExpenses(w http.ResponseWriter, r *http.Request, st *store.Store, status int, errMsg, formLabel, formAmount string) {
	page := 1
	if n, err := strconv.Atoi(r.FormValue("page")); err == nil && n > 0 {
		page = n
	}
	expenses, total, spent, err := st.ListExpenses(r.Context(), expensesPageSize, (page-1)*expensesPageSize)
	if err != nil {
		log.Printf("list expenses: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := expensesPage{
		Error:      errMsg,
		Total:      total,
		TotalSpent: spent.String(),
		Page:       page,
		CSRFToken:  token,
		FormLabel:  formLabel,
		FormAmount: formAmount,
	}
	for _, e := range expenses {
		data.Expenses = append(data.Expenses, expenseRow{
			Label:   e.Label,
			Amount:  e.Amount.String(),
			SpentAt: formatInvoiceDate(e.SpentAt),
		})
	}
	if page > 1 {
		data.PrevURL = "/expenses?page=" + strconv.Itoa(page-1)
	}
	if page*expensesPageSize < total {
		data.NextURL = "/expenses?page=" + strconv.Itoa(page+1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = expensesTemplate.Execute(w, data)
}
