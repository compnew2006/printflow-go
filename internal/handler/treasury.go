// Treasury page (Stage 5, Task 25): GET /treasury (wallets with
// computed balances + total, movements paginated 100/page),
// POST /treasury/wallets, POST /treasury/movements. Same patterns as
// suppliers/expenses (Task 24): session store, CSRF, strict EGP
// parser, 422 Arabic, PRG.
//
// Branch scoping (MT7): wallets and movements are listed for the
// session branch only, unless the user holds branches.cross (checked
// via auth.HasPermission, the Task 17 pattern). A wallet created here
// belongs to the session branch; a movement's wallet must be inside
// the caller's scope — a wallet from another branch is refused as
// "غير موجودة" so its existence is not leaked. Balances are computed
// by the store from movement rows; nothing here fakes a total.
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

	"printflow-go/internal/auth"
	"printflow-go/internal/middleware"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var treasuryTemplate = template.Must(template.New("treasury").Parse(templates.TreasuryHTML))

const treasuryMovementsPageSize = 100

type walletRow struct {
	PublicID string
	Name     string
	Kind     string
	Balance  string
}

type movementRow struct {
	WalletName string
	Kind       string
	Amount     string
	Label      string
	CreatedAt  string
}

type treasuryPage struct {
	Error        string
	Notice       string
	Query        string
	Wallets      []walletRow
	TotalBalance string
	Movements    []movementRow
	Total        int
	Page         int
	PrevURL      string
	NextURL      string
	CSRFToken    string
	// Form echoes, so a 422 never loses what the user typed.
	FormWalletName     string
	FormWalletKind     string
	FormOpeningBalance string
	FormMovementWallet string
	FormMovementKind   string
	FormMovementAmount string
	FormMovementLabel  string
	FormTransferFrom   string
	FormTransferTo     string
	FormTransferAmount string
	FormTransferLabel  string
}

// treasuryStore builds the tenant store for the session (403 Arabic
// for a system session, 500 otherwise), returning the tenant DB too
// because the branches.cross check reads permissions from it. Same
// session→tenant resolution as every other tenant page.
func (s *Server) treasuryStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "الخزينة للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("treasury store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// sessionBranchScope is the branch scope for the session user: their
// own branch, or every branch when they hold branches.cross. Shared
// by the treasury (Task 25) and tracking (Task 26) pages.
func sessionBranchScope(w http.ResponseWriter, r *http.Request, sqldb *sql.DB) (store.BranchScope, bool) {
	user := UserFromContext(r)
	cross, err := auth.HasPermission(sqldb, user, "branches", "cross")
	if err != nil {
		log.Printf("branches.cross check: %v", err)
		middleware.WriteErrorPage(w, http.StatusInternalServerError)
		return store.BranchScope{}, false
	}
	return store.BranchScope{BranchID: sessionBranchID(user), CrossBranch: cross}, true
}

// walletKindLabel renders a stored wallet kind in Arabic; an unknown
// kind (seeded/imported) is shown as stored.
func walletKindLabel(kind string) string {
	switch kind {
	case "cash":
		return "نقدي"
	case "bank":
		return "بنك"
	case "ewallet":
		return "محفظة إلكترونية"
	default:
		return kind
	}
}

// scopedWallet resolves a wallet public id from a form and enforces
// the caller's branch scope: a wallet outside the scope is reported
// exactly like an unknown one.
func scopedWallet(r *http.Request, st *store.Store, sc store.BranchScope, publicID string) (store.Wallet, error) {
	wallet, err := st.WalletByPublicID(r.Context(), publicID)
	if err != nil {
		return store.Wallet{}, err
	}
	if !sc.CrossBranch && wallet.BranchID != sc.BranchID {
		return store.Wallet{}, store.ErrWalletNotFound
	}
	return wallet, nil
}

// isTreasuryUserError reports whether err is one of the store's Arabic
// user-facing refusals (422), as opposed to an internal failure (500).
func isTreasuryUserError(err error) bool {
	// Typed sentinels only (Task 38): validation refusals carry
	// store.ErrValidation, so rewording an Arabic message cannot
	// silently reclassify a 422 as a 500.
	return errors.Is(err, store.ErrWalletNotFound) ||
		errors.Is(err, store.ErrInsufficientWalletBalance) ||
		errors.Is(err, store.ErrValidation)
}

// TreasuryList serves GET /treasury?page= (treasury.view).
func (s *Server) TreasuryList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.treasuryStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "treasury", "view", "مش مسموح لك تشوف الخزينة") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		s.renderTreasury(w, r, st, sc, http.StatusOK, "", treasuryPage{})
	})(w, r)
}

// TreasuryWalletCreate serves POST /treasury/wallets with name, kind
// and opening_balance (EGP; empty = 0). The wallet belongs to the
// session branch — a posted branch is never bound.
func (s *Server) TreasuryWalletCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.treasuryStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "treasury", "wallet.create", "مش مسموح لك تضيف محافظ خزينة") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		form := treasuryPage{
			FormWalletName:     r.FormValue("name"),
			FormWalletKind:     r.FormValue("kind"),
			FormOpeningBalance: r.FormValue("opening_balance"),
		}
		var opening money.Piaster
		if strings.TrimSpace(form.FormOpeningBalance) != "" {
			parsed, ok := parseMoneyEGP(form.FormOpeningBalance)
			if !ok {
				s.renderTreasury(w, r, st, sc, http.StatusUnprocessableEntity,
					"اكتب الرصيد الافتتاحي بالجنيه صح — أرقام بس، زي 1000 أو 1000.50", form)
				return
			}
			opening = parsed
		}
		_, err := st.AddWallet(r.Context(), store.Wallet{
			Name:           form.FormWalletName,
			Kind:           form.FormWalletKind,
			OpeningBalance: opening,
			BranchID:       sessionBranchID(user),
			ActorID:        user.ID,
		})
		if err != nil {
			if isTreasuryUserError(err) {
				s.renderTreasury(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), form)
				return
			}
			log.Printf("create wallet: %v", err)
			s.renderTreasury(w, r, st, sc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", form)
			return
		}
		http.Redirect(w, r, "/treasury?msg=created", http.StatusSeeOther)
	})(w, r)
}

// TreasuryMovementCreate serves POST /treasury/movements with wallet
// (public id), kind (in/out), amount (EGP) and label.
func (s *Server) TreasuryMovementCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.treasuryStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "treasury", "movement.create", "مش مسموح لك تعمل حركات خزينة") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		form := treasuryPage{
			FormMovementWallet: r.FormValue("wallet"),
			FormMovementKind:   r.FormValue("kind"),
			FormMovementAmount: r.FormValue("amount"),
			FormMovementLabel:  r.FormValue("label"),
		}
		amount, ok := parseMoneyEGP(form.FormMovementAmount)
		if !ok {
			s.renderTreasury(w, r, st, sc, http.StatusUnprocessableEntity,
				"اكتب مبلغ الحركة بالجنيه صح — أرقام بس، زي 500 أو 500.50", form)
			return
		}
		wallet, err := scopedWallet(r, st, sc, form.FormMovementWallet)
		if err != nil {
			if isTreasuryUserError(err) {
				s.renderTreasury(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), form)
				return
			}
			log.Printf("movement wallet lookup: %v", err)
			s.renderTreasury(w, r, st, sc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", form)
			return
		}
		if _, err := st.AddMovement(r.Context(), wallet.ID, store.Movement{
			Kind:      form.FormMovementKind,
			Amount:    amount,
			Label:     form.FormMovementLabel,
			CreatedBy: user.ID,
		}); err != nil {
			if isTreasuryUserError(err) {
				s.renderTreasury(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), form)
				return
			}
			log.Printf("create movement: %v", err)
			s.renderTreasury(w, r, st, sc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", form)
			return
		}
		// The activity row (treasury.movement.create on the wallet) is
		// written inside AddMovement's transaction.
		http.Redirect(w, r, "/treasury", http.StatusSeeOther)
	})(w, r)
}

// renderTreasury renders wallets + one movements page at status,
// carrying the form echoes from form.
func (s *Server) renderTreasury(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, errMsg string, form treasuryPage) {
	page := 1
	if n, err := strconv.Atoi(r.FormValue("page")); err == nil && n > 0 {
		page = n
	}
	wallets, totalBalance, err := st.ListWallets(r.Context(), sc)
	if err != nil {
		log.Printf("list wallets: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	q := r.FormValue("q")
	movements, total, err := st.SearchMovements(r.Context(), sc, q,
		treasuryMovementsPageSize, (page-1)*treasuryMovementsPageSize)
	if err != nil {
		log.Printf("list movements: %v", err)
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
	data.Notice = createdNotice(r, errMsg, "اتعملت محفظة الخزينة بنجاح.")
	data.Query = q
	data.TotalBalance = totalBalance.String()
	data.Total = total
	data.Page = page
	data.CSRFToken = token
	for _, wallet := range wallets {
		data.Wallets = append(data.Wallets, walletRow{
			PublicID: wallet.PublicID,
			Name:     wallet.Name,
			Kind:     walletKindLabel(wallet.Kind),
			Balance:  wallet.Balance.String(),
		})
	}
	for _, m := range movements {
		kind := "خارج"
		if m.Kind == store.MovementIn {
			kind = "داخل"
		}
		data.Movements = append(data.Movements, movementRow{
			WalletName: m.WalletName,
			Kind:       kind,
			Amount:     m.Amount.String(),
			Label:      m.Label,
			CreatedAt:  formatInvoiceDate(m.CreatedAt),
		})
	}
	pageURL := func(p int) string {
		values := url.Values{}
		if strings.TrimSpace(q) != "" {
			values.Set("q", q)
		}
		values.Set("page", strconv.Itoa(p))
		return "/treasury?" + values.Encode()
	}
	if page > 1 {
		data.PrevURL = pageURL(page - 1)
	}
	if page*treasuryMovementsPageSize < total {
		data.NextURL = pageURL(page + 1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = treasuryTemplate.Execute(w, data)
}
