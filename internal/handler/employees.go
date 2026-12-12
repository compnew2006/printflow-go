// Employees page (Stage 6, Task 27): GET /employees (list with
// computed hourly rate; the assigned-order column shows — until an
// employee is linked to a user account, FIX-EMP-COUNT), POST /employees
// (create), POST /employees/attendance (import stub). Same patterns
// as treasury (Task 25): session store, CSRF, strict EGP parser, 422
// Arabic, PRG. The list is branch-scoped unless branches.cross; a
// created employee belongs to the session branch — a posted branch is
// never bound.
package handler

import (
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var employeesTemplate = template.Must(template.New("employees").Parse(templates.EmployeesHTML))

// attendanceMaxBytes caps the attendance stub upload at the plan's
// default max file size (20 MB). Full upload validation (content
// sniffing, per-tenant max_file_bytes, storage quota) is Stage 8; the
// stub only checks presence, extension and this size cap, and stores
// nothing.
const attendanceMaxBytes = 20 << 20

type employeeRow struct {
	Name         string
	Salary       string
	HourlyRate   string
	WorkStart    string
	WorkEnd      string
	FridayOff    bool
	OvertimeX15  bool
	GraceMinutes int
	// OrderCount is the count through the employees.user_id link, or
	// — when the employee is not linked to a login user (Task 32).
	OrderCount string
}

type employeesPage struct {
	Error     string
	Notice    string
	Employees []employeeRow
	CSRFToken string
	// Form echoes, so a 422 never loses what the user typed. Defaults
	// are the audit payroll settings: 09:00-17:00, Friday off,
	// overtime x1.5, grace 15.
	FormName         string
	FormSalary       string
	FormWorkStart    string
	FormWorkEnd      string
	FormFridayOff    bool
	FormOvertimeX15  bool
	FormGraceMinutes string
}

func defaultEmployeesForm() employeesPage {
	return employeesPage{
		FormWorkStart:    "09:00",
		FormWorkEnd:      "17:00",
		FormFridayOff:    true,
		FormOvertimeX15:  true,
		FormGraceMinutes: "15",
	}
}

// employeesStore builds the tenant store for the session (403 Arabic
// for a system session, 500 otherwise), returning the tenant DB too
// because the branches.cross check reads permissions from it.
func (s *Server) employeesStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "الموظفين للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("employees store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// EmployeesList serves GET /employees (employees.view).
func (s *Server) EmployeesList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.employeesStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "employees", "view", "مش مسموح لك تشوف الموظفين") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		s.renderEmployees(w, r, st, sc, http.StatusOK, "", "", defaultEmployeesForm())
	})(w, r)
}

// EmployeeCreate serves POST /employees. Salary is EGP parsed strictly
// to piasters; work times must be HH:MM (empty = audit defaults);
// grace is a bounded integer (empty = 15).
func (s *Server) EmployeeCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.employeesStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "employees", "create", "مش مسموح لك تضيف موظفين") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		form := employeesPage{
			FormName:         r.FormValue("name"),
			FormSalary:       r.FormValue("salary"),
			FormWorkStart:    r.FormValue("work_start"),
			FormWorkEnd:      r.FormValue("work_end"),
			FormFridayOff:    r.FormValue("friday_off") != "",
			FormOvertimeX15:  r.FormValue("overtime_x1_5") != "",
			FormGraceMinutes: r.FormValue("grace_minutes"),
		}
		salary, ok := parseMoneyEGP(form.FormSalary)
		if !ok {
			s.renderEmployees(w, r, st, sc, http.StatusUnprocessableEntity,
				"اكتب المرتب بالجنيه صح — أرقام بس، زي 7000 أو 7000.50", "", form)
			return
		}
		grace := 15
		if strings.TrimSpace(form.FormGraceMinutes) != "" {
			parsed, ok := parseIntField(form.FormGraceMinutes)
			if !ok || parsed < 0 || parsed > 120 {
				s.renderEmployees(w, r, st, sc, http.StatusUnprocessableEntity,
					"دقايق السماح لازم تكون رقم من 0 لـ 120", "", form)
				return
			}
			grace = parsed
		}
		createdEmployee, err := st.AddEmployee(r.Context(), store.Employee{
			Name:         form.FormName,
			Salary:       salary,
			WorkStart:    form.FormWorkStart,
			WorkEnd:      form.FormWorkEnd,
			FridayOff:    form.FormFridayOff,
			OvertimeX15:  form.FormOvertimeX15,
			GraceMinutes: grace,
			BranchID:     sessionBranchID(user),
		})
		if err != nil {
			if isEmployeeUserError(err) {
				s.renderEmployees(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), "", form)
				return
			}
			log.Printf("create employee: %v", err)
			s.renderEmployees(w, r, st, sc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", "", form)
			return
		}
		logActivityAfter(r, st, user.ID, "employee.create", "employee", createdEmployee.PublicID, createdEmployee.BranchID)
		http.Redirect(w, r, "/employees", http.StatusSeeOther)
	})(w, r)
}

// isEmployeeUserError reports whether err is one of the store's Arabic
// user-facing refusals (422), as opposed to an internal failure (500).
func isEmployeeUserError(err error) bool {
	if limits.IsLimitError(err) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "مطلوب") || strings.Contains(msg, "بالسالب") ||
		strings.Contains(msg, "وقت الشغل") || strings.Contains(msg, "دقايق السماح")
}

// AttendanceImportStub serves POST /employees/attendance. It is a stub:
// it validates that a file was uploaded, that its extension is
// .xlsx/.xls, and that it fits the size cap — then stores NOTHING and
// says so («استيراد الحضور قريبًا — الصيغة لسه بتتأكد»). Parsing,
// content validation and storage land in Stage 8.
//
// Multipart + CSRF: the token travels inside the multipart body, so
// the body must be parsed before the token can be checked.
// RequireCSRF parses multipart bodies router-wide; this handler parses
// again defensively (a no-op once parsed) so it stays protected even
// if the middleware is ever unwired. The body is capped before
// parsing, and any temp files the parser spilled are removed.
func (s *Server) AttendanceImportStub(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if r.MultipartForm == nil {
			r.Body = http.MaxBytesReader(w, r.Body, attendanceMaxBytes+(1<<20))
			// 1 MB maxMemory like RequireCSRF: spill to temp files
			// (removed by the defer below), never buffer the whole
			// body in RAM.
			if err := r.ParseMultipartForm(1 << 20); err != nil &&
				!errors.Is(err, http.ErrNotMultipart) {
				// Unparseable or oversized body: the CSRF token cannot
				// be trusted to be readable — fail closed like
				// RequireCSRF.
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.employeesStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "employees", "attendance", "مش مسموح لك تستورد الحضور") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			s.renderEmployees(w, r, st, sc, http.StatusUnprocessableEntity,
				"اختار ملف الحضور الأول — لازم يكون xlsx أو xls", "", defaultEmployeesForm())
			return
		}
		defer file.Close()
		ext := strings.ToLower(filepath.Ext(header.Filename))
		if ext != ".xlsx" && ext != ".xls" {
			s.renderEmployees(w, r, st, sc, http.StatusUnprocessableEntity,
				"ملف الحضور لازم يكون xlsx أو xls", "", defaultEmployeesForm())
			return
		}
		if header.Size <= 0 || header.Size > attendanceMaxBytes {
			s.renderEmployees(w, r, st, sc, http.StatusUnprocessableEntity,
				"حجم ملف الحضور لازم يكون أكبر من صفر وأقل من 20 ميجا", "", defaultEmployeesForm())
			return
		}
		// Deliberately no read, no parse, no store: the format is not
		// confirmed yet (Stage 8).
		s.renderEmployees(w, r, st, sc, http.StatusOK, "",
			"استيراد الحضور قريبًا — الصيغة لسه بتتأكد", defaultEmployeesForm())
	})(w, r)
}

// renderEmployees renders the list at status, with an optional error
// or notice and the create-form echoes.
func (s *Server) renderEmployees(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, errMsg, notice string, form employeesPage) {
	employees, err := st.ListEmployees(r.Context(), sc)
	if err != nil {
		log.Printf("list employees: %v", err)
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
	data.Notice = notice
	data.CSRFToken = token
	for _, emp := range employees {
		orderCount := "—"
		if emp.UserID != 0 {
			orderCount = strconv.Itoa(emp.OrderCount)
		}
		data.Employees = append(data.Employees, employeeRow{
			Name:         emp.Name,
			Salary:       emp.Salary.String(),
			HourlyRate:   emp.HourlyRate.String(),
			WorkStart:    emp.WorkStart,
			WorkEnd:      emp.WorkEnd,
			FridayOff:    emp.FridayOff,
			OvertimeX15:  emp.OvertimeX15,
			GraceMinutes: emp.GraceMinutes,
			OrderCount:   orderCount,
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = employeesTemplate.Execute(w, data)
}
