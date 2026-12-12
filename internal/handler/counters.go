package handler

import (
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strings"

	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

// Machine counters page (Stage 6, Task 28): GET /counters (record
// form with the catalog machines dropdown + readings table with
// delta), POST /counters (record one reading). Audit B4: the original
// dropdown had zero options — here it is populated from
// store.Machines (the 4 seeded catalog machines), never empty while
// machines exist. Same patterns as employees (Task 27): session
// store, CSRF, 422 Arabic, PRG. The list is branch-scoped unless
// branches.cross; a reading belongs to the session branch — a posted
// branch is never bound. The machine is chosen by id from the
// dropdown and validated server-side (must exist; the counter must
// not go backwards).

var countersTemplate = template.Must(template.New("counters").Parse(templates.CountersHTML))

// Bounds for the posted integers: a counter reading and a waste count
// are non-negative and sanity-capped so a typo cannot store an absurd
// value that then blocks every future (monotonic) reading. The caps
// are part of the documented behaviour (HANDOFF/README): counter
// value at most 2,000,000,000, waste at most 10,000,000 sheets; the
// validation messages below name them so a refusal is self-explaining.
const (
	maxCounterValue = 2_000_000_000
	maxWasteSheets  = 10_000_000
)

type countersPage struct {
	Error     string
	Machines  []store.Machine
	Readings  []store.CounterReading
	CSRFToken string
	// Form echoes, so a 422 never loses what the user typed.
	FormMachineID int64
	FormValue     string
	FormWaste     string
}

// countersStore builds the tenant store for the session (403 Arabic
// for a system session, 500 otherwise), returning the tenant DB too
// because the branches.cross check reads permissions from it.
func (s *Server) countersStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "عدادات الماكينات للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("counters store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// CountersList serves GET /counters (counters.view).
func (s *Server) CountersList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.countersStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "counters", "view", "مش مسموح لك تشوف عدادات الماكينات") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		s.renderCounters(w, r, st, sc, http.StatusOK, "", countersPage{FormWaste: "0"})
	})(w, r)
}

// CounterCreate serves POST /counters. machine_id comes from the
// dropdown and is validated server-side; counter_value and
// waste_sheets are bounded non-negative integers (waste empty = 0).
func (s *Server) CounterCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.countersStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "counters", "record", "مش مسموح لك تسجل قراءات عداد") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		form := countersPage{
			FormValue: r.FormValue("counter_value"),
			FormWaste: r.FormValue("waste_sheets"),
		}
		machineID, ok := parseIntField(r.FormValue("machine_id"))
		if !ok || machineID <= 0 {
			s.renderCounters(w, r, st, sc, http.StatusUnprocessableEntity,
				"اختار الماكينة من القايمة الأول", form)
			return
		}
		form.FormMachineID = int64(machineID)
		value, ok := parseIntField(form.FormValue)
		if !ok || value < 0 || value > maxCounterValue {
			s.renderCounters(w, r, st, sc, http.StatusUnprocessableEntity,
				"قراءة العداد لازم تكون رقم صحيح من 0 لحد 2,000,000,000", form)
			return
		}
		waste := 0
		if strings.TrimSpace(form.FormWaste) != "" {
			parsed, ok := parseIntField(form.FormWaste)
			if !ok || parsed < 0 || parsed > maxWasteSheets {
				s.renderCounters(w, r, st, sc, http.StatusUnprocessableEntity,
					"الهالك لازم يكون رقم صحيح من 0 لحد 10,000,000", form)
				return
			}
			waste = parsed
		}
		reading, err := st.RecordCounter(r.Context(), int64(machineID), int64(value),
			int64(waste), user.ID, sessionBranchID(user))
		if err != nil {
			if isCounterUserError(err) {
				s.renderCounters(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), form)
				return
			}
			log.Printf("record counter: %v", err)
			s.renderCounters(w, r, st, sc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", form)
			return
		}
		logActivityAfter(r, st, user.ID, "counter.record", "counter", reading.PublicID, reading.BranchID)
		http.Redirect(w, r, "/counters", http.StatusSeeOther)
	})(w, r)
}

// isCounterUserError reports whether err is one of the store's Arabic
// user-facing refusals (422), as opposed to an internal failure (500).
func isCounterUserError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "الماكينة دي مش موجودة") ||
		strings.Contains(msg, "ما بيرجعش لورا") ||
		strings.Contains(msg, "بالسالب")
}

// renderCounters renders the page at status, with an optional error
// and the form echoes. The dropdown always comes from the catalog
// machines (audit B4) and the readings list is branch-scoped.
func (s *Server) renderCounters(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, errMsg string, form countersPage) {
	machines, err := st.Machines(r.Context(), sc)
	if err != nil {
		log.Printf("list machines: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	readings, err := st.ListCounters(r.Context(), sc, 0)
	if err != nil {
		log.Printf("list counters: %v", err)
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
	data.Machines = machines
	data.Readings = readings
	data.CSRFToken = token
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = countersTemplate.Execute(w, data)
}
