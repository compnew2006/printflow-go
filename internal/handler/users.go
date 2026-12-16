// Users + server-enforced permissions pages (Stage 7, Task 32):
// GET /users (users.view — revoking it blocks the page itself, the
// audit High fix), POST /users (create, admin/owner + users.create),
// POST /users/{publicID}/permissions (admin/owner + users.permissions,
// persists the screen + operation switches (18 + 44 at time of writing)), POST
// /users/{publicID}/branch (admin/owner + users.assign: branch +
// employee link). Enforcement is server-side on every request via
// auth.HasPermission; hiding a form here is never the enforcement.
//
// Owner protection (documented decisions): an owner's switches are
// fixed (all on, deny rows cannot lock the owner out), only an owner
// may create another owner, and only an owner may reassign an
// owner's branch/link. An admin may edit their own switches —
// revoking their own users.view blocks GET /users for them, and the
// admin-only permissions POST (not gated on users.view) restores it.
// Lockout guard (review-32): a change leaving zero users capable of
// users.permissions is refused 422 (store.ErrLastPermissionAdmin);
// together with the tenant creator being seeded as owner, user
// administration can never lock itself out permanently.
package handler

import (
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
	"printflow-go/internal/middleware"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var usersTemplate = template.Must(template.New("users").Parse(templates.UsersHTML))

// requirePermission enforces one catalogue key server-side, writing
// 403 (Arabic msg) or 500 itself. This is the one gate every gated
// surface uses, so a persisted deny takes effect on the next request
// everywhere, not just on the users page.
func requirePermission(w http.ResponseWriter, r *http.Request, sqldb *sql.DB, screen, op, msg string) bool {
	ok, err := auth.HasPermission(sqldb, UserFromContext(r), screen, op)
	if err != nil {
		log.Printf("permission check %s.%s: %v", screen, op, err)
		middleware.WriteErrorPage(w, http.StatusInternalServerError)
		return false
	}
	if !ok {
		http.Error(w, msg, http.StatusForbidden)
		return false
	}
	return true
}

type switchRow struct {
	Key     string
	Label   string
	Note    string
	Allowed bool
}

type userSection struct {
	PublicID          string
	Login             string
	Name              string
	Role              string
	RoleLabel         string
	BranchID          int64
	BranchName        string
	EmployeeName      string
	EmployeePublicID  string
	MustChange        bool
	IsOwner           bool
	ScreenSwitches    []switchRow
	OperationSwitches []switchRow
}

type roleOption struct {
	Value    string
	Label    string
	Selected bool
}

type employeeOption struct {
	PublicID    string
	Name        string
	LinkedLogin string
}

type usersPage struct {
	Error          string
	Query          string
	Users          []userSection
	Branches       []store.Branch
	Employees      []employeeOption
	Roles          []roleOption
	CanAdminister  bool
	ScreenCount    int
	OperationCount int
	CSRFToken      string
	FormLogin      string
	FormName       string
}

func roleLabel(role string) string {
	switch role {
	case "owner":
		return "المالك"
	case "admin":
		return "أدمن"
	case "management":
		return "إدارة"
	case "employee":
		return "موظف"
	case "workshop":
		return "ورشة"
	case "designer":
		return "مصمم"
	default:
		return role
	}
}

// usersStore builds the tenant store for the session (403 Arabic for a
// system session — user administration is per-tenant, a super-admin
// never sees a tenant's users), returning the tenant DB too because
// permission checks read rows from it.
func (s *Server) usersStore(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "المستخدمين للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("users store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// UsersList serves GET /users. It requires users.view: turning that
// switch off blocks this page itself on the next request.
func (s *Server) UsersList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.usersStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "users", "view", "مش مسموح لك تفتح صفحة المستخدمين") {
			return
		}
		s.renderUsers(w, r, st, sqldb, http.StatusOK, "", "", "")
	})(w, r)
}

// UserCreate serves POST /users: admin/owner + users.create, bcrypt
// cost 12, must_change at first login, users limit + duplicate login
// are 422 Arabic. Only an owner may create another owner.
func (s *Server) UserCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		actor := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.usersStore(w, r)
		if !ok {
			return
		}
		if !auth.CanAdministerUsers(actor.Role) {
			http.Error(w, "إضافة المستخدمين للأدمن أو المالك بس", http.StatusForbidden)
			return
		}
		if !requirePermission(w, r, sqldb, "users", "create", "مش مسموح لك تضيف مستخدمين") {
			return
		}
		login := strings.TrimSpace(r.FormValue("login"))
		name := strings.TrimSpace(r.FormValue("name"))
		role := strings.TrimSpace(r.FormValue("role"))
		password := r.FormValue("password")
		branchID, branchErr := strconv.ParseInt(strings.TrimSpace(r.FormValue("branch_id")), 10, 64)

		fail := func(status int, msg string) {
			s.renderUsers(w, r, st, sqldb, status, msg, login, name)
		}
		if branchErr != nil || branchID <= 0 {
			fail(http.StatusUnprocessableEntity, "اختار فرع موجود من القايمة")
			return
		}
		if role == "owner" && !auth.IsOwnerRole(actor.Role) {
			http.Error(w, "إنشاء مالك تاني للمالك بس", http.StatusForbidden)
			return
		}
		switch {
		case login == "":
			fail(http.StatusUnprocessableEntity, "اسم الدخول مطلوب")
			return
		case name == "":
			fail(http.StatusUnprocessableEntity, "اسم المستخدم مطلوب")
			return
		case !auth.ValidRole(role):
			fail(http.StatusUnprocessableEntity, "اختار دور صحيح من القايمة")
			return
		case len(password) > 72:
			fail(http.StatusUnprocessableEntity, "كلمة المرور المؤقتة طويلة جدًا")
			return
		case utf8.RuneCountInString(password) < 8:
			fail(http.StatusUnprocessableEntity, "كلمة المرور المؤقتة لازم تكون 8 حروف على الأقل")
			return
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			log.Printf("hash new user password: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		_, err = st.CreateUser(r.Context(), store.NewUser{
			Login: login, Name: name, Role: role, PasswordHash: hash,
			BranchID: branchID, ActorID: actor.ID, ActorBranchID: sessionBranchID(actor),
		})
		if err != nil {
			if errors.Is(err, store.ErrDuplicateLogin) || errors.Is(err, limits.ErrUsersLimit) ||
				errors.Is(err, store.ErrValidation) {
				fail(http.StatusUnprocessableEntity, err.Error())
				return
			}
			log.Printf("create user: %v", err)
			fail(http.StatusInternalServerError, "حصلت مشكلة من عندنا — حاول تاني بعد شوية")
			return
		}
		http.Redirect(w, r, "/users", http.StatusSeeOther)
	})(w, r)
}

// UserPermissionsUpdate serves POST /users/{publicID}/permissions:
// admin/owner + users.permissions + CSRF. The form submits every
// switch as a hidden "seen" field plus a "perm" checkbox when on, so
// unchecked = revoked; a partial submit (seen subset, or explicit
// "deny" fields) touches only the switches it names. Unknown keys
// are 422. Persisted rows are enforced on the target's next request.
func (s *Server) UserPermissionsUpdate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		actor := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.usersStore(w, r)
		if !ok {
			return
		}
		if !auth.CanAdministerUsers(actor.Role) {
			http.Error(w, "تعديل الصلاحيات للأدمن أو المالك بس", http.StatusForbidden)
			return
		}
		if !requirePermission(w, r, sqldb, "users", "permissions", "مش مسموح لك تعدّل الصلاحيات") {
			return
		}
		target, err := st.UserByPublicID(r.Context(), r.PathValue("publicID"))
		if errors.Is(err, store.ErrUserNotFound) {
			http.Error(w, "المستخدم غير موجود", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("permissions target lookup: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if auth.IsOwnerRole(target.Role) {
			s.renderUsers(w, r, st, sqldb, http.StatusUnprocessableEntity,
				"صلاحيات المالك ثابتة ومش بتتعدّل", "", "")
			return
		}
		switches, ok := parseSwitchForm(w, r)
		if !ok {
			return
		}
		if len(switches) == 0 {
			s.renderUsers(w, r, st, sqldb, http.StatusUnprocessableEntity,
				"مفيش مفاتيح صلاحيات في الطلب", "", "")
			return
		}
		if err := st.SetUserPermissions(r.Context(), actor.ID, sessionBranchID(actor),
			target.PublicID, switches); err != nil {
			if errors.Is(err, store.ErrLastPermissionAdmin) {
				s.renderUsers(w, r, st, sqldb, http.StatusUnprocessableEntity, err.Error(), "", "")
				return
			}
			if errors.Is(err, store.ErrValidation) {
				s.renderUsers(w, r, st, sqldb, http.StatusUnprocessableEntity, err.Error(), "", "")
				return
			}
			log.Printf("set user permissions: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/users", http.StatusSeeOther)
	})(w, r)
}

// parseSwitchForm reads seen/perm/deny fields into a switch map,
// writing 422 itself on an unknown key.
func parseSwitchForm(w http.ResponseWriter, r *http.Request) (map[string]bool, bool) {
	switches := map[string]bool{}
	valid := func(key string) bool {
		screen, op, found := strings.Cut(key, ".")
		return found && auth.IsCatalogueKey(screen, op)
	}
	for _, key := range r.Form["seen"] {
		if !valid(key) {
			http.Error(w, "مفتاح صلاحية غير معروف: "+key, http.StatusUnprocessableEntity)
			return nil, false
		}
		switches[key] = false
	}
	for _, key := range r.Form["perm"] {
		if !valid(key) {
			http.Error(w, "مفتاح صلاحية غير معروف: "+key, http.StatusUnprocessableEntity)
			return nil, false
		}
		switches[key] = true
	}
	for _, key := range r.Form["deny"] {
		if !valid(key) {
			http.Error(w, "مفتاح صلاحية غير معروف: "+key, http.StatusUnprocessableEntity)
			return nil, false
		}
		switches[key] = false
	}
	return switches, true
}

// UserBranchAssign serves POST /users/{publicID}/branch: admin/owner
// + users.assign + CSRF. Sets the user's branch and employee link
// (employees.user_id) together; an empty employee selection unlinks.
func (s *Server) UserBranchAssign(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		actor := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.usersStore(w, r)
		if !ok {
			return
		}
		if !auth.CanAdministerUsers(actor.Role) {
			http.Error(w, "تعيين الفرع وربط الموظف للأدمن أو المالك بس", http.StatusForbidden)
			return
		}
		if !requirePermission(w, r, sqldb, "users", "assign", "مش مسموح لك تعيّن فروع أو تربط موظفين") {
			return
		}
		target, err := st.UserByPublicID(r.Context(), r.PathValue("publicID"))
		if errors.Is(err, store.ErrUserNotFound) {
			http.Error(w, "المستخدم غير موجود", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("branch assign target lookup: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if auth.IsOwnerRole(target.Role) && !auth.IsOwnerRole(actor.Role) {
			http.Error(w, "تعيين فرع المالك للمالك بس", http.StatusForbidden)
			return
		}
		branchID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("branch_id")), 10, 64)
		if err != nil || branchID <= 0 {
			s.renderUsers(w, r, st, sqldb, http.StatusUnprocessableEntity,
				"اختار فرع موجود من القايمة", "", "")
			return
		}
		if err := st.AssignUserBranch(r.Context(), actor.ID, sessionBranchID(actor),
			target.PublicID, branchID, r.FormValue("employee_public_id")); err != nil {
			// ErrUserNotFound keeps its old 422 (its message used to
			// match the «غير موجود» substring); the validation
			// refusals carry store.ErrValidation.
			if errors.Is(err, store.ErrValidation) || errors.Is(err, store.ErrUserNotFound) {
				s.renderUsers(w, r, st, sqldb, http.StatusUnprocessableEntity, err.Error(), "", "")
				return
			}
			log.Printf("assign user branch: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/users", http.StatusSeeOther)
	})(w, r)
}

// renderUsers renders the users page at status: the user list (role,
// branch, linked employee), the create form and per-user branch/link
// + switch forms for an administering actor, read-only switches
// otherwise.
func (s *Server) renderUsers(w http.ResponseWriter, r *http.Request, st *store.Store, sqldb *sql.DB, status int, errMsg, formLogin, formName string) {
	actor := UserFromContext(r)
	users, err := st.ListUsers(r.Context())
	if err != nil {
		log.Printf("list users: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	branches, err := st.ListBranches(r.Context())
	if err != nil {
		log.Printf("list branches for users: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	employees, err := st.ListEmployees(r.Context(), store.BranchScope{CrossBranch: true})
	if err != nil {
		log.Printf("list employees for users: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	loginByID := map[int64]string{}
	for _, u := range users {
		loginByID[u.ID] = u.Login
	}
	employeePublicByUser := map[int64]string{}
	q := strings.TrimSpace(r.FormValue("q"))
	data := usersPage{
		Error:          errMsg,
		Query:          q,
		Branches:       branches,
		CanAdminister:  auth.CanAdministerUsers(actor.Role),
		ScreenCount:    len(auth.ScreenSwitches),
		OperationCount: len(auth.OperationSwitches),
		CSRFToken:      token,
		FormLogin:      formLogin,
		FormName:       formName,
	}
	for _, role := range auth.Roles {
		data.Roles = append(data.Roles, roleOption{
			Value: role, Label: roleLabel(role), Selected: role == "employee",
		})
	}
	for _, emp := range employees {
		opt := employeeOption{PublicID: emp.PublicID, Name: emp.Name}
		if emp.UserID != 0 {
			opt.LinkedLogin = loginByID[emp.UserID]
			employeePublicByUser[emp.UserID] = emp.PublicID
		}
		data.Employees = append(data.Employees, opt)
	}
	for _, u := range users {
		if q != "" && !strings.Contains(strings.ToLower(u.Name+" "+u.Login+" "+roleLabel(u.Role)), strings.ToLower(q)) {
			continue
		}
		effective, err := auth.EffectivePermissions(sqldb,
			&auth.User{ID: u.ID, Login: u.Login, Role: u.Role})
		if err != nil {
			log.Printf("effective permissions for %s: %v", u.Login, err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		section := userSection{
			PublicID: u.PublicID, Login: u.Login, Name: u.Name,
			Role: u.Role, RoleLabel: roleLabel(u.Role),
			BranchID: u.BranchID, BranchName: u.BranchName,
			EmployeeName: u.EmployeeName, EmployeePublicID: employeePublicByUser[u.ID],
			MustChange: u.MustChange, IsOwner: auth.IsOwnerRole(u.Role),
		}
		for _, sw := range auth.ScreenSwitches {
			section.ScreenSwitches = append(section.ScreenSwitches, switchRow{
				Key: sw.Key(), Label: sw.Label, Note: sw.Note, Allowed: effective[sw.Key()],
			})
		}
		for _, sw := range auth.OperationSwitches {
			section.OperationSwitches = append(section.OperationSwitches, switchRow{
				Key: sw.Key(), Label: sw.Label, Note: sw.Note, Allowed: effective[sw.Key()],
			})
		}
		data.Users = append(data.Users, section)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = usersTemplate.Execute(w, data)
}
