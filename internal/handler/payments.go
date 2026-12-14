// Partial payments (Stage 10, Task F4): POST
// /invoices/{publicID}/payments records one payment against a
// finalised invoice from the invoice page.
//
// Access is the invoice page's own rule (loadAccessibleInvoice:
// invoices.view + creator-or-management + branch scope unless
// branches.cross) PLUS the invoices.payment switch — management by
// default, not employee/workshop/designer, because recording money
// received is a management act. CSRF is checked inline like the
// finalise POST (router-wide RequireCSRF is defence in depth).
// Amount is EGP text parsed to int64 piasters server-side
// (parseMoneyEGP, never a float); the store refuses amount <= 0,
// overpayment, draft invoices, unknown methods and cross-branch
// wallets — each refusal re-renders the invoice at 422 with the
// Arabic reason and stores nothing. A named wallet gets the
// matching treasury 'in' movement in the same transaction.
package handler

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"printflow-go/internal/auth"
	"printflow-go/internal/store"
)

// InvoicePaymentCreate serves POST /invoices/{publicID}/payments.
func (s *Server) InvoicePaymentCreate(w http.ResponseWriter, r *http.Request) {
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
		if !requirePermission(w, r, sqldb, "invoices", "payment", "مش مسموح لك تسجل دفعات") {
			return
		}
		amount, parsed := parseMoneyEGP(r.FormValue("amount"))
		if !parsed || amount <= 0 {
			s.renderInvoice(w, r, st, sqldb, inv, http.StatusUnprocessableEntity,
				"مبلغ الدفعة مش صالح — اكتبه زي 250 أو 250.50", false)
			return
		}
		var walletID int64
		if walletPublicID := strings.TrimSpace(r.FormValue("wallet")); walletPublicID != "" {
			wallet, err := st.WalletByPublicID(r.Context(), walletPublicID)
			if errors.Is(err, store.ErrWalletNotFound) {
				s.renderInvoice(w, r, st, sqldb, inv, http.StatusUnprocessableEntity,
					"المحفظة المختارة مش موجودة", false)
				return
			}
			if err != nil {
				log.Printf("payment wallet lookup: %v", err)
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			walletID = wallet.ID
		}
		if _, _, err := st.RecordPaymentWith(r.Context(), store.RecordPaymentInput{
			InvoiceID:    inv.ID,
			Amount:       amount,
			CurrencyCode: strings.TrimSpace(r.FormValue("currency_code")),
			Method:       strings.TrimSpace(r.FormValue("method")),
			WalletID:     walletID,
			ActorID:      user.ID,
		}); err != nil {
			var validationErr *store.ValidationError
			if errors.Is(err, store.ErrOverpayment) || errors.Is(err, store.ErrCurrencyNotFound) || errors.As(err, &validationErr) {
				s.renderInvoice(w, r, st, sqldb, inv, http.StatusUnprocessableEntity, err.Error(), false)
				return
			}
			log.Printf("record payment: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		// Post/Redirect/Get: a reload never re-posts the payment.
		http.Redirect(w, r, "/invoices/"+inv.PublicID, http.StatusSeeOther)
	})(w, r)
}
