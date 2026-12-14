package handler

// Settings center (EgyPrint gap audit 2026-12-14): a hub at
// /settings/center linking the existing org settings (/settings),
// users (/users), activity (/activity) and backup (/admin/backup)
// pages — none of them duplicated — plus the new sections: setup
// wizard checklist (progress from real data), numbering (applied at
// invoice finalise / quotation create), WhatsApp templates CRUD
// (used by follow-ups + automatic notifications), appearance theme
// default (stored; the shell does not read it yet) and branches CRUD
// over the existing branches table + plan limit.
//
// Gates mirror org settings: settings.view to open, settings.manage
// to save, CSRF on every POST. One template renders every section;
// layout/style/shell are untouched.

import (
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var settingsCenterTemplate = template.Must(template.New("settings_center").Parse(templates.SettingsCenterHTML))

type settingsCenterPage struct {
	Section string
	Title   string
	Error   string
	Saved   bool

	Steps        []store.SetupStep
	SetupDone    int
	SetupTotal   int
	SetupPercent int

	Numbering      store.NumberingSettings
	InvoicePreview string
	QuotePreview   string
	Theme          string
	Branches       []store.Branch
	Templates      []store.WhatsAppTemplate

	CSRFToken string
}

var settingsSectionTitles = map[string]string{
	"hub":        "مركز الإعدادات",
	"setup":      "معالج الإعداد",
	"numbering":  "ترقيم الفواتير وعروض الأسعار",
	"templates":  "قوالب واتساب",
	"appearance": "المظهر",
	"branches":   "الفروع",
}

// renderSettingsCenter loads the section's data and renders it.
func (s *Server) renderSettingsCenter(w http.ResponseWriter, r *http.Request, st *store.Store, section string, status int, errMsg string) {
	page := settingsCenterPage{
		Section: section, Title: settingsSectionTitles[section],
		Error: errMsg, Saved: r.URL.Query().Get("saved") == "1" && errMsg == "",
	}
	ctx := r.Context()
	loadErr := error(nil)
	switch section {
	case "hub", "setup":
		page.Steps, loadErr = st.SetupProgress(ctx)
		page.SetupDone, page.SetupTotal, page.SetupPercent = store.SetupProgressSummary(page.Steps)
	case "numbering":
		page.Numbering, loadErr = st.Numbering(ctx)
		page.InvoicePreview = page.Numbering.Preview("invoice")
		page.QuotePreview = page.Numbering.Preview("quote")
	case "appearance":
		page.Theme, loadErr = st.ThemeDefault(ctx)
	case "branches":
		page.Branches, loadErr = st.ListBranches(ctx)
	case "templates":
		page.Templates, loadErr = st.ListWhatsAppTemplates(ctx)
	}
	if loadErr != nil {
		log.Printf("settings center %s load: %v", section, loadErr)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		log.Printf("settings center csrf: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page.CSRFToken = token
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = settingsCenterTemplate.Execute(w, page)
}

// settingsCenterStore resolves the tenant store + permission gate
// shared by every center section.
func (s *Server) settingsCenterStore(w http.ResponseWriter, r *http.Request, op string) (*store.Store, bool) {
	st, sqldb, ok := s.pageStore(w, r, "مركز الإعدادات للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
	if !ok {
		return nil, false
	}
	msg := "مش مسموح لك تشوف الإعدادات"
	if op == "manage" {
		msg = "مش مسموح لك تعدّل الإعدادات"
	}
	if !requirePermission(w, r, sqldb, "settings", op, msg) {
		return nil, false
	}
	return st, true
}

func (s *Server) settingsCenterPage(section string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
			st, ok := s.settingsCenterStore(w, r, "view")
			if !ok {
				return
			}
			s.renderSettingsCenter(w, r, st, section, http.StatusOK, "")
		})(w, r)
	}
}

// SettingsCenterPage serves GET /settings/center (the hub).
func (s *Server) SettingsCenterPage(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPage("hub")(w, r)
}

// SettingsSetupPage serves GET /settings/setup (wizard checklist).
func (s *Server) SettingsSetupPage(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPage("setup")(w, r)
}

// SettingsNumberingPage serves GET /settings/numbering.
func (s *Server) SettingsNumberingPage(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPage("numbering")(w, r)
}

// SettingsAppearancePage serves GET /settings/appearance.
func (s *Server) SettingsAppearancePage(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPage("appearance")(w, r)
}

// SettingsBranchesPage serves GET /settings/branches.
func (s *Server) SettingsBranchesPage(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPage("branches")(w, r)
}

// SettingsWhatsAppTemplatesPage serves GET /settings/whatsapp-templates.
func (s *Server) SettingsWhatsAppTemplatesPage(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPage("templates")(w, r)
}

// settingsCenterPost is the shared POST shape: auth + CSRF +
// settings.manage, run mutate, PRG back to the section on success,
// 422 with the Arabic reason on a validation/limit refusal.
func (s *Server) settingsCenterPost(section, redirect string, mutate func(r *http.Request, st *store.Store, userID int64) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
			user := UserFromContext(r)
			if !s.checkCustomerCSRF(w, r) {
				return
			}
			st, ok := s.settingsCenterStore(w, r, "manage")
			if !ok {
				return
			}
			if err := mutate(r, st, user.ID); err != nil {
				if errors.Is(err, store.ErrValidation) || limits.IsLimitError(err) {
					s.renderSettingsCenter(w, r, st, section, http.StatusUnprocessableEntity, err.Error())
					return
				}
				log.Printf("settings center %s save: %v", section, err)
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			http.Redirect(w, r, redirect, http.StatusSeeOther)
		})(w, r)
	}
}

// formIntOrZero is formInt for optional numeric fields (padding):
// an omitted/empty value means 0, a malformed one still fails.
func formIntOrZero(r *http.Request, name string) (int64, bool) {
	if strings.TrimSpace(r.FormValue(name)) == "" {
		return 0, true
	}
	return formInt(r, name)
}

func formInt(r *http.Request, name string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(r.FormValue(name)), 10, 64)
	return n, err == nil
}

// SettingsNumberingUpdate serves POST /settings/numbering.
func (s *Server) SettingsNumberingUpdate(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPost("numbering", "/settings/numbering?saved=1",
		func(r *http.Request, st *store.Store, userID int64) error {
			invoiceNext, ok1 := formInt(r, "invoice_next")
			quoteNext, ok2 := formInt(r, "quote_next")
			invoicePadding, ok3 := formIntOrZero(r, "invoice_padding")
			quotePadding, ok4 := formIntOrZero(r, "quote_padding")
			if !ok1 || !ok2 || !ok3 || !ok4 {
				return errSettingsValidation("الأرقام لازم تكون أرقام صحيحة — الرقم الجاي وعدد الأصفار")
			}
			return st.SaveNumbering(r.Context(), store.NumberingSettings{
				InvoicePrefix: r.FormValue("invoice_prefix"), InvoiceNext: invoiceNext,
				InvoicePadding: int(invoicePadding),
				QuotePrefix:    r.FormValue("quote_prefix"), QuoteNext: quoteNext,
				QuotePadding: int(quotePadding),
			}, userID)
		})(w, r)
}

// SettingsAppearanceUpdate serves POST /settings/appearance.
func (s *Server) SettingsAppearanceUpdate(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPost("appearance", "/settings/appearance?saved=1",
		func(r *http.Request, st *store.Store, userID int64) error {
			return st.SaveThemeDefault(r.Context(), r.FormValue("theme_default"), userID)
		})(w, r)
}

func branchForm(r *http.Request) (name, address, phone string) {
	return r.FormValue("name"), r.FormValue("address"), r.FormValue("phone")
}

// SettingsBranchCreate serves POST /settings/branches.
func (s *Server) SettingsBranchCreate(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPost("branches", "/settings/branches?saved=1",
		func(r *http.Request, st *store.Store, userID int64) error {
			name, address, phone := branchForm(r)
			_, err := st.CreateBranchDetails(r.Context(), name, address, phone, userID)
			return err
		})(w, r)
}

// SettingsBranchUpdate serves POST /settings/branches/{publicID}.
func (s *Server) SettingsBranchUpdate(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPost("branches", "/settings/branches?saved=1",
		func(r *http.Request, st *store.Store, userID int64) error {
			name, address, phone := branchForm(r)
			return st.UpdateBranch(r.Context(), r.PathValue("publicID"), name, address, phone, userID)
		})(w, r)
}

// SettingsBranchDelete serves POST /settings/branches/{publicID}/delete.
func (s *Server) SettingsBranchDelete(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPost("branches", "/settings/branches?saved=1",
		func(r *http.Request, st *store.Store, userID int64) error {
			return st.DeleteBranch(r.Context(), r.PathValue("publicID"), userID)
		})(w, r)
}

func whatsAppTemplateForm(r *http.Request) store.WhatsAppTemplate {
	return store.WhatsAppTemplate{
		Code: r.FormValue("code"), Name: r.FormValue("name"),
		Body: r.FormValue("body"), Active: r.FormValue("active") == "1",
	}
}

// SettingsWhatsAppTemplateCreate serves POST /settings/whatsapp-templates.
func (s *Server) SettingsWhatsAppTemplateCreate(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPost("templates", "/settings/whatsapp-templates?saved=1",
		func(r *http.Request, st *store.Store, userID int64) error {
			_, err := st.CreateWhatsAppTemplate(r.Context(), whatsAppTemplateForm(r), userID)
			return err
		})(w, r)
}

// SettingsWhatsAppTemplateUpdate serves POST /settings/whatsapp-templates/{publicID}.
func (s *Server) SettingsWhatsAppTemplateUpdate(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPost("templates", "/settings/whatsapp-templates?saved=1",
		func(r *http.Request, st *store.Store, userID int64) error {
			return st.UpdateWhatsAppTemplate(r.Context(), r.PathValue("publicID"), whatsAppTemplateForm(r), userID)
		})(w, r)
}

// SettingsWhatsAppTemplateDelete serves POST /settings/whatsapp-templates/{publicID}/delete.
func (s *Server) SettingsWhatsAppTemplateDelete(w http.ResponseWriter, r *http.Request) {
	s.settingsCenterPost("templates", "/settings/whatsapp-templates?saved=1",
		func(r *http.Request, st *store.Store, userID int64) error {
			return st.DeleteWhatsAppTemplate(r.Context(), r.PathValue("publicID"), userID)
		})(w, r)
}

// errSettingsValidation wraps a handler-side form refusal as a store
// validation error so settingsCenterPost renders it as 422 Arabic.
type settingsValidationError struct{ msg string }

func (e settingsValidationError) Error() string { return e.msg }
func (e settingsValidationError) Is(target error) bool {
	return target == store.ErrValidation
}

func errSettingsValidation(msg string) error { return settingsValidationError{msg: msg} }
