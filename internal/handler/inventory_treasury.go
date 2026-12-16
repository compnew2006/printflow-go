package handler

// Inventory/treasury gap handlers (EgyPrint gap audit 2026-12-14,
// migration 053): manual stock movements on the catalog page,
// supplier payments + adjustment notes, wallet-to-wallet treasury
// transfer, and expense-category creation. Each reuses the page's
// existing permission switch (inventory.view catalogue precedent,
// suppliers.create, treasury.movement.create, expenses.create),
// CSRF, branch scope and 422-Arabic/PRG patterns.

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"printflow-go/internal/auth"
	"printflow-go/internal/store"
)

// CatalogStockMovementCreate serves
// POST /catalog/papers/{publicID}/stock-movement with kind
// (in/out/adjustment), qty and a required reason. in/out take a
// positive qty; adjustment takes a signed qty (جرد +/-). The
// movement lands in the session branch only.
func (s *Server) CatalogStockMovementCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, uc.sqldb, "inventory", "view", "مش مسموح لك تعدّل مخزون الكتالوج") {
			return
		}
		paper, err := uc.st.PaperByPublicID(r.Context(), r.PathValue("publicID"))
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "الصنف غير موجود في الكتالوج", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("stock movement paper lookup: %v", err)
			s.renderCatalog(w, r, uc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية")
			return
		}
		kind := strings.TrimSpace(r.FormValue("kind"))
		qty, qerr := strconv.Atoi(strings.TrimSpace(r.FormValue("qty")))
		if qerr != nil || qty == 0 || qty > 10_000_000 || qty < -10_000_000 {
			s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity,
				"اكتب كمية حركة المخزون رقم صحيح غير صفر")
			return
		}
		delta := qty
		switch kind {
		case store.StockIn:
			if qty < 0 {
				s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, "كمية الإضافة لازم تكون أكبر من صفر")
				return
			}
		case store.StockOut:
			if qty < 0 {
				s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, "كمية الصرف لازم تكون أكبر من صفر")
				return
			}
			delta = -qty
		case store.StockAdjustment:
			// Signed as typed.
		default:
			s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity,
				"نوع حركة المخزون لازم يكون إضافة أو صرف أو تسوية جرد")
			return
		}
		if _, err := uc.st.RecordStockMovement(r.Context(), store.StockMovement{
			PaperID: paper.ID, BranchID: sessionBranchID(user), Kind: kind,
			Delta: delta, Reason: r.FormValue("reason"), CreatedBy: user.ID,
		}); err != nil {
			if errors.Is(err, store.ErrValidation) {
				s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, err.Error())
				return
			}
			log.Printf("record stock movement: %v", err)
			s.renderCatalog(w, r, uc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية")
			return
		}
		http.Redirect(w, r, "/catalog/papers", http.StatusSeeOther)
	})(w, r)
}

// supplierForAction resolves the supplier named by the path, writing
// 404 for an unknown public id.
func supplierForAction(w http.ResponseWriter, r *http.Request, st *store.Store) (store.Supplier, bool) {
	sup, err := st.SupplierByPublicID(r.Context(), r.PathValue("publicID"))
	if errors.Is(err, store.ErrSupplierNotFound) {
		http.Error(w, "المورد غير موجود", http.StatusNotFound)
		return store.Supplier{}, false
	}
	if err != nil {
		log.Printf("supplier lookup: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return store.Supplier{}, false
	}
	return sup, true
}

// SupplierPaymentCreate serves POST /suppliers/{publicID}/payment
// with amount (EGP), optional wallet (public id), payment_method,
// reference and note. Paying from a wallet additionally requires
// treasury.movement.create and the wallet inside the caller's
// branch scope — a wallet the caller may not move money from is
// refused exactly like an unknown one.
func (s *Server) SupplierPaymentCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.sectionStore(w, r, "الموردين للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "suppliers", "create", "مش مسموح لك تسجّل دفعات للموردين") {
			return
		}
		sup, ok := supplierForAction(w, r, st)
		if !ok {
			return
		}
		open := &supplierOpenAction{
			SupplierID: sup.PublicID, Action: "payment", Focus: "payment-amount",
			Amount: r.FormValue("amount"), Wallet: strings.TrimSpace(r.FormValue("wallet")),
			Method:    strings.TrimSpace(r.FormValue("payment_method")),
			Reference: r.FormValue("reference"), Note: r.FormValue("note"),
		}
		amount, parsed := parseMoneyEGP(r.FormValue("amount"))
		if !parsed {
			s.renderSuppliers(w, r, st, sqldb, http.StatusUnprocessableEntity,
				"اكتب مبلغ الدفعة بالجنيه صح — أرقام بس، زي 500 أو 500.50", "", "", open)
			return
		}
		var walletID int64
		branchID := sessionBranchID(user)
		if walletPublicID := strings.TrimSpace(r.FormValue("wallet")); walletPublicID != "" {
			if !requirePermission(w, r, sqldb, "treasury", "movement.create", "مش مسموح لك تدفع من محافظ الخزينة") {
				return
			}
			sc, ok := sessionBranchScope(w, r, sqldb)
			if !ok {
				return
			}
			wallet, err := scopedWallet(r, st, sc, walletPublicID)
			if err != nil {
				if isTreasuryUserError(err) {
					open.Focus = "payment-wallet"
					s.renderSuppliers(w, r, st, sqldb, http.StatusUnprocessableEntity, err.Error(), "", "", open)
					return
				}
				log.Printf("supplier payment wallet lookup: %v", err)
				s.renderSuppliers(w, r, st, sqldb, http.StatusInternalServerError,
					"حصلت مشكلة من عندنا — حاول تاني بعد شوية", "", "", open)
				return
			}
			walletID = wallet.ID
			branchID = wallet.BranchID
		}
		if _, err := st.PaySupplier(r.Context(), store.SupplierPayment{
			SupplierID: sup.ID, Amount: amount, WalletID: walletID,
			Note: r.FormValue("note"), PaymentMethod: strings.TrimSpace(r.FormValue("payment_method")),
			Reference: r.FormValue("reference"), BranchID: branchID, CreatedBy: user.ID,
		}); err != nil {
			if errors.Is(err, store.ErrWalletNotFound) || errors.Is(err, store.ErrInsufficientWalletBalance) {
				open.Focus = "payment-wallet"
			}
			if isTreasuryUserError(err) || errors.Is(err, store.ErrSupplierNotFound) {
				s.renderSuppliers(w, r, st, sqldb, http.StatusUnprocessableEntity, err.Error(), "", "", open)
				return
			}
			log.Printf("pay supplier: %v", err)
			s.renderSuppliers(w, r, st, sqldb, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", "", "", open)
			return
		}
		http.Redirect(w, r, "/suppliers", http.StatusSeeOther)
	})(w, r)
}

// SupplierAdjustmentCreate serves POST /suppliers/{publicID}/adjustment
// with kind (credit_note/debit_note), amount (EGP) and a required note.
func (s *Server) SupplierAdjustmentCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.sectionStore(w, r, "الموردين للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "suppliers", "create", "مش مسموح لك تسجّل إشعارات للموردين") {
			return
		}
		sup, ok := supplierForAction(w, r, st)
		if !ok {
			return
		}
		open := &supplierOpenAction{
			SupplierID: sup.PublicID, Action: "adjustment", Focus: "adjustment-amount",
			Amount: r.FormValue("amount"), Note: r.FormValue("note"),
			Kind: strings.TrimSpace(r.FormValue("kind")),
		}
		if strings.TrimSpace(open.Note) == "" {
			open.Focus = "adjustment-note"
		}
		amount, parsed := parseMoneyEGP(r.FormValue("amount"))
		if !parsed {
			open.Focus = "adjustment-amount"
			s.renderSuppliers(w, r, st, sqldb, http.StatusUnprocessableEntity,
				"اكتب مبلغ الإشعار بالجنيه صح — أرقام بس، زي 500 أو 500.50", "", "", open)
			return
		}
		if _, err := st.AddSupplierAdjustment(r.Context(), store.SupplierAdjustment{
			SupplierID: sup.ID, Kind: strings.TrimSpace(r.FormValue("kind")),
			Amount: amount, Note: r.FormValue("note"),
			BranchID: sessionBranchID(user), CreatedBy: user.ID,
		}); err != nil {
			if errors.Is(err, store.ErrValidation) || errors.Is(err, store.ErrSupplierNotFound) {
				s.renderSuppliers(w, r, st, sqldb, http.StatusUnprocessableEntity, err.Error(), "", "", open)
				return
			}
			log.Printf("supplier adjustment: %v", err)
			s.renderSuppliers(w, r, st, sqldb, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", "", "", open)
			return
		}
		http.Redirect(w, r, "/suppliers", http.StatusSeeOther)
	})(w, r)
}

// TreasuryTransferCreate serves POST /treasury/transfer with
// from_wallet, to_wallet (public ids), amount (EGP) and an optional
// label. Both wallets must be inside the caller's branch scope.
func (s *Server) TreasuryTransferCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.treasuryStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "treasury", "movement.create", "مش مسموح لك تحوّل بين محافظ الخزينة") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		form := treasuryPage{
			FormTransferFrom:   r.FormValue("from_wallet"),
			FormTransferTo:     r.FormValue("to_wallet"),
			FormTransferAmount: r.FormValue("amount"),
			FormTransferLabel:  r.FormValue("label"),
		}
		amount, parsed := parseMoneyEGP(form.FormTransferAmount)
		if !parsed {
			s.renderTreasury(w, r, st, sc, http.StatusUnprocessableEntity,
				"اكتب مبلغ التحويل بالجنيه صح — أرقام بس، زي 500 أو 500.50", form)
			return
		}
		from, err := scopedWallet(r, st, sc, form.FormTransferFrom)
		if err != nil {
			s.renderTreasury(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), form)
			return
		}
		to, err := scopedWallet(r, st, sc, form.FormTransferTo)
		if err != nil {
			s.renderTreasury(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), form)
			return
		}
		if _, err := st.TransferWallet(r.Context(), store.WalletTransfer{
			FromWalletID: from.ID, ToWalletID: to.ID, Amount: amount,
			Label: form.FormTransferLabel, CreatedBy: user.ID,
		}); err != nil {
			if isTreasuryUserError(err) {
				s.renderTreasury(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), form)
				return
			}
			log.Printf("wallet transfer: %v", err)
			s.renderTreasury(w, r, st, sc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", form)
			return
		}
		http.Redirect(w, r, "/treasury", http.StatusSeeOther)
	})(w, r)
}

// ExpenseCategoryCreate serves POST /expenses/categories with name.
func (s *Server) ExpenseCategoryCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.expenseStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "expenses", "create", "مش مسموح لك تضيف تصنيفات مصروفات") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		if _, err := st.AddExpenseCategory(r.Context(), r.FormValue("name")); err != nil {
			if errors.Is(err, store.ErrValidation) {
				s.renderExpenses(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), "", "", "", "")
				return
			}
			log.Printf("create expense category: %v", err)
			s.renderExpenses(w, r, st, sc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", "", "", "", "")
			return
		}
		http.Redirect(w, r, "/expenses", http.StatusSeeOther)
	})(w, r)
}

// hasTreasuryMovementPermission reports (without writing a
// response) whether the user may move treasury money — the
// suppliers page only offers the wallet picker to those users.
func hasTreasuryMovementPermission(r *http.Request, sqldb *sql.DB) bool {
	ok, err := auth.HasPermission(sqldb, UserFromContext(r), "treasury", "movement.create")
	return err == nil && ok
}

// quietBranchScope is sessionBranchScope without writing a
// response, for render paths that only use the scope to offer a
// picker (a failure just hides the picker).
func quietBranchScope(r *http.Request, sqldb *sql.DB) (store.BranchScope, bool) {
	user := UserFromContext(r)
	cross, err := auth.HasPermission(sqldb, user, "branches", "cross")
	if err != nil {
		return store.BranchScope{}, false
	}
	return store.BranchScope{BranchID: sessionBranchID(user), CrossBranch: cross}, true
}
