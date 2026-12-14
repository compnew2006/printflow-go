package handler

// EgyPrint item 6: simple mode + hide-amounts (per-user display
// prefs, POST /preferences from the dashboard), installation
// calendar (GET /installation-calendar, POST .../{orderPublicID}),
// recurring obligations (GET/POST /obligations, pay, delete). The
// setup checklist and obligation reminders render on the dashboard
// (dashboard.go). No new permission switches: calendar reuses
// tracking.view, obligations reuse expenses.view/create (paying
// records an expense), prefs are the user's own display choice.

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
	"unicode"

	"printflow-go/internal/auth"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var (
	obligationsTemplate  = template.Must(template.New("obligations").Parse(templates.ObligationsHTML))
	installationTemplate = template.Must(template.New("installation").Parse(templates.InstallationCalendarHTML))
)

// PreferencesUpdate serves POST /preferences (CSRF): saves the
// session user's simple-mode / hide-amounts toggles, PRG back to
// the page the toggle was flipped on (the app shell's top bar
// sends its path as next; validated same-site below, anything else
// falls back to / — the dashboard prefs bar sends no next).
func (s *Server) PreferencesUpdate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, _, ok := s.pageStore(w, r, "الإعدادات دي للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		user := UserFromContext(r)
		cur, _ := st.GetUserPrefs(r.Context(), user.ID)
		theme := r.FormValue("theme")
		if theme != "dark" && theme != "light" {
			theme = cur.Theme
		}
		favs := cur.Favorites
		if v := r.FormValue("favorites"); v != "" {
			favs = v
		}
		err := st.SetUserPrefs(r.Context(), user.ID, store.UserPrefs{
			SimpleMode:  r.FormValue("simple_mode") == "1",
			HideAmounts: r.FormValue("hide_amounts") == "1",
			Theme:       theme, Favorites: favs,
		})
		if err != nil {
			log.Printf("set prefs: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		next := r.FormValue("next")
		if !validSameSiteNext(next) {
			next = "/"
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
	})(w, r)
}

// validSameSiteNext reports whether next is a same-site path safe
// to redirect to. Anything with a scheme or host is refused, as is
// any tab/control/space: browsers strip tabs and newlines from
// URLs, so "/\t/evil.com" would collapse to the protocol-relative
// "//evil.com" and leave the site. Backslashes are refused for
// the same reason (some browsers treat them as slashes).
func validSameSiteNext(next string) bool {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.Contains(next, "\\") {
		return false
	}
	for _, c := range next {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			return false
		}
	}
	u, err := url.Parse(next)
	return err == nil && u.Scheme == "" && u.Host == "" && u.Opaque == ""
}

type obligationRow struct {
	PublicID    string
	Label       string
	Amount      string
	PeriodLabel string
	NextDue     string
	DueSoon     bool
	Overdue     bool
}

type obligationsPage struct {
	// CanCreate gates the add/pay/delete controls: a view-only
	// user (expenses.view without expenses.create) sees the list
	// only — the server refuses those POSTs anyway.
	CanCreate   bool
	Error       string
	CSRFToken   string
	Rows        []obligationRow
	FormLabel   string
	FormAmount  string
	FormNextDue string
}

func periodLabel(period string) string {
	switch period {
	case "weekly":
		return "أسبوعي"
	case "quarterly":
		return "ربع سنوي"
	case "yearly":
		return "سنوي"
	default:
		return "شهري"
	}
}

func (s *Server) renderObligations(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, page obligationsPage) {
	user := UserFromContext(r)
	if _, sqldb, err := s.workOrderStore(r); err == nil {
		if ok, err := auth.HasPermission(sqldb, user, "expenses", "create"); err == nil && ok {
			page.CanCreate = true
		}
	}
	prefs, _ := st.GetUserPrefs(r.Context(), user.ID)
	list, err := st.ListObligations(r.Context(), sc, time.Now())
	if err != nil {
		log.Printf("list obligations: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	for _, o := range list {
		amount := o.Amount.String()
		if prefs.HideAmounts {
			amount = "•••"
		}
		page.Rows = append(page.Rows, obligationRow{
			PublicID: o.PublicID, Label: o.Label, Amount: amount,
			PeriodLabel: periodLabel(o.Period), NextDue: o.NextDue,
			DueSoon: o.DueSoon, Overdue: o.Overdue,
		})
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page.CSRFToken = token
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = obligationsTemplate.Execute(w, page)
}

// obligationsGate resolves store+scope and enforces one expenses key.
func (s *Server) obligationsGate(w http.ResponseWriter, r *http.Request, op string) (*store.Store, store.BranchScope, bool) {
	st, sqldb, ok := s.pageStore(w, r, "الالتزامات المتكررة للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
	if !ok {
		return nil, store.BranchScope{}, false
	}
	if !requirePermission(w, r, sqldb, "expenses", op, "مش مسموح لك تدير الالتزامات المتكررة") {
		return nil, store.BranchScope{}, false
	}
	sc, ok := sessionBranchScope(w, r, sqldb)
	return st, sc, ok
}

// ObligationsPage serves GET /obligations (expenses.view).
func (s *Server) ObligationsPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sc, ok := s.obligationsGate(w, r, "view")
		if !ok {
			return
		}
		s.renderObligations(w, r, st, sc, http.StatusOK, obligationsPage{})
	})(w, r)
}

// ObligationCreate serves POST /obligations (CSRF + expenses.create).
func (s *Server) ObligationCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sc, ok := s.obligationsGate(w, r, "create")
		if !ok {
			return
		}
		page := obligationsPage{
			FormLabel:   strings.TrimSpace(r.FormValue("label")),
			FormAmount:  r.FormValue("amount"),
			FormNextDue: r.FormValue("next_due"),
		}
		amount, valid := parseMoneyEGP(page.FormAmount)
		if !valid {
			page.Error = "المبلغ لازم يكون رقم بالجنيه (زي 5000 أو 5000.50)"
			s.renderObligations(w, r, st, sc, http.StatusUnprocessableEntity, page)
			return
		}
		remind := 7
		if raw := strings.TrimSpace(r.FormValue("remind_days")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil {
				page.Error = "التنبيه قبل الاستحقاق لازم يكون عدد أيام صحيح"
				s.renderObligations(w, r, st, sc, http.StatusUnprocessableEntity, page)
				return
			}
			remind = parsed
		}
		user := UserFromContext(r)
		_, err := st.CreateObligation(r.Context(), store.Obligation{
			Label: page.FormLabel, Amount: amount, Period: r.FormValue("period"),
			NextDue: page.FormNextDue, RemindDays: remind,
			BranchID: sessionBranchID(user), CreatedBy: user.ID,
		})
		if err != nil {
			if errors.Is(err, store.ErrValidation) {
				page.Error = err.Error()
				s.renderObligations(w, r, st, sc, http.StatusUnprocessableEntity, page)
				return
			}
			log.Printf("create obligation: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/obligations", http.StatusSeeOther)
	})(w, r)
}

// ObligationPay serves POST /obligations/{publicID}/pay (CSRF +
// expenses.create): records the branch-visible expense, writes the
// activity log, and advances one period. The form carries
// expected_due (the next_due it was rendered with) as the
// idempotency/due guard: a double-click/replay of the same period
// is refused 422 with the store's Arabic already-paid error and
// records nothing.
func (s *Server) ObligationPay(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sc, ok := s.obligationsGate(w, r, "create")
		if !ok {
			return
		}
		_, err := st.PayObligation(r.Context(), sc, r.PathValue("publicID"), r.FormValue("expected_due"), UserFromContext(r).ID)
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "الالتزام مش موجود", http.StatusNotFound)
			return
		}
		if errors.Is(err, store.ErrObligationAlreadyPaid) || errors.Is(err, store.ErrValidation) {
			s.renderObligations(w, r, st, sc, http.StatusUnprocessableEntity, obligationsPage{Error: err.Error()})
			return
		}
		if err != nil {
			log.Printf("pay obligation: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/obligations", http.StatusSeeOther)
	})(w, r)
}

// ObligationDelete serves POST /obligations/{publicID}/delete.
func (s *Server) ObligationDelete(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sc, ok := s.obligationsGate(w, r, "create")
		if !ok {
			return
		}
		err := st.DeleteObligation(r.Context(), sc, r.PathValue("publicID"))
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "الالتزام مش موجود", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("delete obligation: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/obligations", http.StatusSeeOther)
	})(w, r)
}

type installationPage struct {
	Error       string
	CSRFToken   string
	Month       string
	PrevMonth   string
	NextMonth   string
	Scheduled   []store.InstallationEntry
	Unscheduled []store.InstallationEntry
}

// InstallationCalendarPage serves GET /installation-calendar?month=
// YYYY-MM (tracking.view; default the current month).
func (s *Server) InstallationCalendarPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.pageStore(w, r, "تقويم التركيب للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "tracking", "view", "مش مسموح لك تشوف تقويم التركيب") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		month := r.URL.Query().Get("month")
		parsed, err := time.Parse("2006-01", month)
		if err != nil {
			now := time.Now()
			parsed = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
			month = parsed.Format("2006-01")
		}
		scheduled, err := st.ListInstallations(r.Context(), sc, month)
		if err != nil {
			log.Printf("list installations: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		unscheduled, err := st.UnscheduledInstallations(r.Context(), sc)
		if err != nil {
			log.Printf("unscheduled installations: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		token, err := s.sessionCSRFToken(r)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = installationTemplate.Execute(w, installationPage{
			CSRFToken: token, Month: month,
			PrevMonth:   parsed.AddDate(0, -1, 0).Format("2006-01"),
			NextMonth:   parsed.AddDate(0, 1, 0).Format("2006-01"),
			Scheduled:   scheduled,
			Unscheduled: unscheduled,
		})
	})(w, r)
}

// InstallationDateSet serves POST /installation-calendar/{publicID}
// (CSRF + tracking.view): set or clear (empty date) the order's
// installation date, PRG back to the month.
func (s *Server) InstallationDateSet(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.pageStore(w, r, "تقويم التركيب للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "tracking", "view", "مش مسموح لك تجدول تركيب") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		err := st.SetInstallationDate(r.Context(), sc, r.PathValue("publicID"), r.FormValue("installation_date"))
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "أمر الشغل مش موجود", http.StatusNotFound)
			return
		}
		if errors.Is(err, store.ErrValidation) {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if err != nil {
			log.Printf("set installation date: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		target := "/installation-calendar"
		if month := r.FormValue("month"); month != "" {
			if _, err := time.Parse("2006-01", month); err == nil {
				target += "?month=" + month
			}
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	})(w, r)
}
