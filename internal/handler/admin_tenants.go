// Super-admin tenant management (MT6): list tenants, create a tenant,
// set per-key limit overrides, and suspend a tenant.
//
// All four routes are super-admin only: the session must carry the
// reserved slug "system" and resolve to a super_admin row. Any tenant
// session gets 403; no session at all redirects to /login. Every POST
// validates the per-session CSRF token stored on the session row (the
// same primitive as POST /logout) before doing anything.
//
// Tenant deletion is out of scope for MT6 (suspension only).
package handler

import (
	"database/sql"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
	"printflow-go/internal/templates"
	"printflow-go/internal/tenant"
)

// adminTenantsTemplate is the embedded tenant-management page (RTL,
// Egyptian Arabic).
var adminTenantsTemplate = template.Must(template.New("admin_tenants").Parse(templates.AdminTenantsHTML))

// limitKeys are the eight override keys, in form order. They are the
// plan column names (MT4 ruling); any other key is rejected, never
// silently ignored.
var limitKeys = []string{
	"max_users", "max_customers", "max_work_orders_month", "max_invoices_month",
	"max_branches", "max_employees", "max_storage_bytes", "max_file_bytes",
}

func isLimitKey(key string) bool {
	for _, k := range limitKeys {
		if k == key {
			return true
		}
	}
	return false
}

// adminTenantRow is one tenant on the management page, with its
// effective limits (plan defaults plus overrides) for the limits form.
type adminTenantRow struct {
	ID     int64
	Slug   string
	Name   string
	Plan   string
	Status string
	Limits limits.Limits
}

// adminTenantsPageData is the template data for the management page.
type planOption struct{ Value, Label string }

// planLabel/statusLabel keep raw English ids out of the Arabic UI
// (owner audit 2026-12-14); unknown values pass through unchanged.
func planLabel(name string) string {
	if name == "default" {
		return "الافتراضية"
	}
	return name
}
func (row adminTenantRow) PlanLabel() string { return planLabel(row.Plan) }
func (row adminTenantRow) StatusLabel() string {
	switch row.Status {
	case "active":
		return "شغالة"
	case "suspended":
		return "موقوفة"
	}
	return row.Status
}

type adminTenantsPageData struct {
	Error     string
	CSRFToken string
	Plans     []planOption
	Tenants   []adminTenantRow
}

// requireSuperAdmin allows only a live super-admin session (slug
// "system") through to next: a tenant session gets 403, no live
// session redirects to /login. The session slug is checked from the
// session row (via SessionDB), not from any request field, and the
// user is then resolved against the system DB. A super-admin whose
// password must change (the bootstrapped first admin) is redirected
// to /change-password, exactly as RequireAuth does for every other
// protected page, so no super-admin route is reachable before the
// forced change.
func (s *Server) requireSuperAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Reg == nil {
			renderForbidden403(w)
			return
		}
		c, err := r.Cookie(auth.SessionCookieName)
		if err != nil || c.Value == "" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		_, slug, err := s.Reg.SessionDB(c.Value)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if slug == "" {
			// No live session: back to login.
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if slug != "system" {
			renderForbidden403(w)
			return
		}
		user, err := auth.SuperAdminFromRequest(r, s.Reg.SystemDB())
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if user == nil {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if user.MustChange {
			http.Redirect(w, r, "/change-password", http.StatusFound)
			return
		}
		// App shell (2026-12-14): platform menu only (shell.go).
		s.serveWithShell(w, r.WithContext(auth.WithUser(r.Context(), user)), user, next)
	}
}

// AdminTenants serves GET /admin/tenants (the tenant list + create
// form) and POST /admin/tenants (create a tenant via Provision).
func (s *Server) AdminTenants(w http.ResponseWriter, r *http.Request) {
	s.requireSuperAdmin(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			s.renderAdminTenants(w, r, "", http.StatusOK)
		case http.MethodPost:
			s.createTenant(w, r)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})(w, r)
}

// AdminTenantLimits serves POST /admin/tenants/{slug}/limits: set
// per-key limit overrides for one tenant in tenant_limits.
func (s *Server) AdminTenantLimits(w http.ResponseWriter, r *http.Request) {
	s.requireSuperAdmin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s.setTenantLimits(w, r)
	})(w, r)
}

// AdminTenantSuspend serves POST /admin/tenants/{slug}/suspend: set
// the tenant's status to 'suspended'. Login for that tenant then fails
// with the generic login message (Registry.DB only resolves 'active'
// tenants, and SessionDB only scans active tenants, so existing
// sessions stop resolving too — the suspension takes effect
// immediately, with nothing about it leaking to the tenant).
func (s *Server) AdminTenantSuspend(w http.ResponseWriter, r *http.Request) {
	s.requireSuperAdmin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s.suspendTenant(w, r)
	})(w, r)
}

// renderAdminTenants renders the management page with errMsg (empty
// for a plain page) at the given status. The limits shown are the
// effective limits per tenant (limits.For); a tenant whose overrides
// cannot resolve fails the whole page closed with 500 rather than
// showing wrong numbers.
func (s *Server) renderAdminTenants(w http.ResponseWriter, r *http.Request, errMsg string, status int) {
	sysdb := s.Reg.SystemDB()
	rows, err := sysdb.Query("SELECT id, slug, name, plan, status FROM tenants ORDER BY slug")
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	var tenants []adminTenantRow
	for rows.Next() {
		var row adminTenantRow
		if err := rows.Scan(&row.ID, &row.Slug, &row.Name, &row.Plan, &row.Status); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		lim, err := limits.For(sysdb, row.ID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		row.Limits = lim
		tenants = append(tenants, row)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	planRows, err := sysdb.Query("SELECT name FROM plans ORDER BY name")
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer planRows.Close()
	var plans []planOption
	for planRows.Next() {
		var name string
		if err := planRows.Scan(&name); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		plans = append(plans, planOption{Value: name, Label: planLabel(name)})
	}
	if err := planRows.Err(); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	csrfToken, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = adminTenantsTemplate.Execute(w, adminTenantsPageData{
		Error:     errMsg,
		CSRFToken: csrfToken,
		Plans:     plans,
		Tenants:   tenants,
	})
}

// validateAdminCSRF validates the submitted per-session CSRF token
// against the token stored on the session row. It reports whether the
// request may proceed; on a lookup error it has already answered 500.
func (s *Server) validateAdminCSRF(w http.ResponseWriter, r *http.Request) bool {
	stored, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return false
	}
	if !auth.ValidateCSRF(stored, r.FormValue(auth.CSRFFormField)) {
		renderForbidden403(w)
		return false
	}
	return true
}

// createTenant handles POST /admin/tenants: validate the form (all
// fields required — empty fields are rejected here, never hashed and
// seeded by Provision, per the MT2 deferred minor), validate the plan
// exists, then create the tenant via tenant.Provision. On success it
// redirects to the list; on failure it re-renders the page with an
// Arabic error. The admin password is never rendered back in any
// response.
func (s *Server) createTenant(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderAdminTenants(w, r, "تعذّر قراءة البيانات — حاول تاني", http.StatusBadRequest)
		return
	}
	if !s.validateAdminCSRF(w, r) {
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	slug := strings.TrimSpace(r.FormValue("slug"))
	plan := strings.TrimSpace(r.FormValue("plan"))
	adminLogin := strings.TrimSpace(r.FormValue("admin_login"))
	adminPassword := r.FormValue("admin_password")
	if adminPassword != "" && r.FormValue("admin_password_confirm") != adminPassword {
		s.renderAdminTenants(w, r, "كلمتا المرور مش متطابقة — اكتبهما زي بعض بالظبط", http.StatusBadRequest)
		return
	}
	if name == "" || slug == "" || plan == "" || adminLogin == "" || adminPassword == "" {
		s.renderAdminTenants(w, r, "كل الحقول مطلوبة — املأ الاسم ومعرّف المطبعة والخطة وبيانات الأدمن", http.StatusBadRequest)
		return
	}
	// bcrypt silently truncates past 72 bytes, so an over-long password
	// can never be a real password.
	if len(adminPassword) > 72 {
		s.renderAdminTenants(w, r, "كلمة المرور طويلة جدًا — 72 حرف كحد أقصى", http.StatusBadRequest)
		return
	}
	// The plan must exist, so a typo cannot create a tenant whose
	// limits can never resolve.
	var planCount int
	if err := s.Reg.SystemDB().QueryRow(
		"SELECT COUNT(*) FROM plans WHERE name = ?", plan,
	).Scan(&planCount); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if planCount == 0 {
		s.renderAdminTenants(w, r, "الخطة مش موجودة — اختار خطة من القايمة", http.StatusBadRequest)
		return
	}
	if _, err := tenant.Provision(s.Reg.SystemDB(), s.Reg.DataDir(), name, slug, plan, adminLogin, adminPassword); err != nil {
		s.renderAdminTenants(w, r, "تعذّر إنشاء المطبعة — "+provisionErrorMessage(err), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/admin/tenants", http.StatusFound)
}

// provisionErrorMessage maps a Provision failure to an Arabic message
// for the super-admin. Provision's own errors name the slug, never the
// password, so they are safe to inspect — but the page shows the Arabic
// mapping, not the raw error.
func provisionErrorMessage(err error) string {
	switch {
	case errors.Is(err, tenant.ErrTenantSlugExists):
		return "المعرّف ده مستخدَم قبل كده — اختار معرّف تاني"
	case errors.Is(err, tenant.ErrInvalidTenantSlug):
		return "معرّف المطبعة لازم يكون حروف إنجليزية صغيرة وأرقام و`-` بس، من حرفين لـ 32 حرف، ومش system"
	default:
		return "حاول تاني"
	}
}

// setTenantLimits handles POST /admin/tenants/{slug}/limits: every
// submitted key must be one of the eight known override keys with a
// non-negative integer value. All keys are validated BEFORE any write,
// so a rejected form never partially applies. Overrides are upserted
// into tenant_limits in one transaction.
func (s *Server) setTenantLimits(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if err := r.ParseForm(); err != nil {
		s.renderAdminTenants(w, r, "تعذّر قراءة البيانات — حاول تاني", http.StatusBadRequest)
		return
	}
	if !s.validateAdminCSRF(w, r) {
		return
	}
	var tenantID int64
	err := s.Reg.SystemDB().QueryRow(
		"SELECT id FROM tenants WHERE slug = ?", slug,
	).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	overrides := make(map[string]int64, len(limitKeys))
	for key := range r.Form {
		if key == auth.CSRFFormField {
			continue
		}
		if !isLimitKey(key) {
			s.renderAdminTenants(w, r, "مفتاح حد غير معروف: "+key, http.StatusBadRequest)
			return
		}
		value, err := strconv.ParseInt(strings.TrimSpace(r.FormValue(key)), 10, 64)
		if err != nil || value < 0 {
			s.renderAdminTenants(w, r, "قيمة الحد لازم تكون رقم صحيح موجب", http.StatusBadRequest)
			return
		}
		overrides[key] = value
	}
	sysdb := s.Reg.SystemDB()
	tx, err := sysdb.Begin()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	for key, value := range overrides {
		// "key" is a SQLite keyword: it must be quoted in every query.
		if _, err := tx.Exec(
			`INSERT INTO tenant_limits (tenant_id, "key", value) VALUES (?, ?, ?)
			 ON CONFLICT(tenant_id, "key") DO UPDATE SET value = excluded.value`,
			tenantID, key, value,
		); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/tenants", http.StatusFound)
}

// suspendTenant handles POST /admin/tenants/{slug}/suspend: set the
// tenant's status to 'suspended'. Unknown slugs are 404.
func (s *Server) suspendTenant(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !s.validateAdminCSRF(w, r) {
		return
	}
	var id int64
	err := s.Reg.SystemDB().QueryRow(
		"SELECT id FROM tenants WHERE slug = ?", slug,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if _, err := s.Reg.SystemDB().Exec(
		"UPDATE tenants SET status = 'suspended' WHERE id = ?", id,
	); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/tenants", http.StatusFound)
}
