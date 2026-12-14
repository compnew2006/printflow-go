// Organization settings page (owner order 2026-12-14):
// GET /settings + POST /settings (identity fields + optional logo
// upload, multipart) and inline logo serving for the three surfaces
// that show the shop identity — staff invoice (/settings/logo,
// session tenant), public storefront (/shop/{slug}/logo, slug
// tenant) and customer portal (/p/{token}/logo, token tenant).
//
// Gate: settings.view to open, settings.manage to save (management /
// admin / owner by default). CSRF via checkCustomerCSRF (multipart
// forms parse through ParseMultipartForm inside ParseForm).
//
// Logo: PNG/JPG only, magic-checked with the shared upload validator
// (internal/upload.ValidateBytes — same allowlist/magic rules as
// every upload), capped at 512 KB, stored as a blob (migration 050)
// and served inline with nosniff. SVG is refused: a user SVG is
// never inlined (uploads.go rule), and a logo does not need it.
package handler

import (
	"errors"
	"html/template"
	"io"
	"log"
	"net/http"

	"printflow-go/internal/store"
	"printflow-go/internal/templates"
	"printflow-go/internal/upload"
)

var orgSettingsTemplate = template.Must(template.New("org_settings").Parse(templates.OrgSettingsHTML))

const orgLogoMaxBytes = 512 << 10

// orgHeader is the shop-identity block embedded in invoice, print,
// shop and portal pages. LogoURL is surface-specific (each surface
// resolves the tenant differently); empty fields render nothing.
type orgHeader struct {
	OrgName      string
	OrgTaxNumber string
	OrgPhone     string
	OrgMobile    string
	OrgAddress   string
	OrgLogoURL   string
}

func orgHeaderFor(o store.OrgSettings, logoURL string) orgHeader {
	h := orgHeader{
		OrgName: o.Name, OrgTaxNumber: o.TaxNumber, OrgPhone: o.Phone,
		OrgMobile: o.Mobile, OrgAddress: o.Address,
	}
	if o.HasLogo {
		h.OrgLogoURL = logoURL
	}
	return h
}

// loadOrgHeader reads the tenant identity for a page render; a read
// failure degrades to no header (identity is decoration on those
// pages, never a reason to 500 an invoice) and is logged.
func loadOrgHeader(r *http.Request, st *store.Store, logoURL string) orgHeader {
	o, err := st.OrgSettings(r.Context())
	if err != nil {
		log.Printf("org settings load: %v", err)
		return orgHeader{}
	}
	return orgHeaderFor(o, logoURL)
}

type orgSettingsPage struct {
	Error     string
	Saved     bool
	Name      string
	TaxNumber string
	Phone     string
	Mobile    string
	Address   string
	HasLogo   bool
	CSRFToken string
}

func (s *Server) renderOrgSettings(w http.ResponseWriter, r *http.Request, st *store.Store, status int, errMsg string, form *orgSettingsPage) {
	page := orgSettingsPage{Error: errMsg}
	if form != nil {
		page = *form
		page.Error = errMsg
	} else if o, err := st.OrgSettings(r.Context()); err == nil {
		page.Name, page.TaxNumber, page.Phone = o.Name, o.TaxNumber, o.Phone
		page.Mobile, page.Address, page.HasLogo = o.Mobile, o.Address, o.HasLogo
	} else {
		log.Printf("org settings page load: %v", err)
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		log.Printf("org settings csrf: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page.CSRFToken = token
	page.Saved = r.URL.Query().Get("saved") == "1" && errMsg == ""
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = orgSettingsTemplate.Execute(w, page)
}

// OrgSettingsPage serves GET /settings (settings.view).
func (s *Server) OrgSettingsPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.pageStore(w, r, "إعدادات المنظمة للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "settings", "view", "مش مسموح لك تشوف إعدادات المنظمة") {
			return
		}
		s.renderOrgSettings(w, r, st, http.StatusOK, "", nil)
	})(w, r)
}

// OrgSettingsUpdate serves POST /settings (settings.manage, CSRF):
// identity fields plus an optional logo file in the same form.
func (s *Server) OrgSettingsUpdate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.pageStore(w, r, "إعدادات المنظمة للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "settings", "manage", "مش مسموح لك تعدّل إعدادات المنظمة") {
			return
		}
		form := orgSettingsPage{
			Name: r.FormValue("name"), TaxNumber: r.FormValue("tax_number"),
			Phone: r.FormValue("phone"), Mobile: r.FormValue("mobile"),
			Address: r.FormValue("address"),
		}
		fail := func(msg string) {
			s.renderOrgSettings(w, r, st, http.StatusUnprocessableEntity, msg, &form)
		}
		// Validate the logo BEFORE saving anything, so a bad file
		// never leaves half the form applied.
		var logoData []byte
		var logoType string
		if file, header, err := r.FormFile("logo"); err == nil {
			defer file.Close()
			data, err := io.ReadAll(io.LimitReader(file, orgLogoMaxBytes+1))
			if err != nil {
				fail("حصلت مشكلة في قراءة ملف الشعار — حاول تاني")
				return
			}
			ext, err := upload.ValidateBytes(data, header.Filename, orgLogoMaxBytes)
			if err != nil || (ext != ".png" && ext != ".jpg" && ext != ".jpeg") {
				fail("الشعار لازم يكون صورة PNG أو JPG سليمة وحجمها أقل من 512 كيلوبايت")
				return
			}
			logoData, logoType = data, upload.ContentType(ext)
		} else if !errors.Is(err, http.ErrMissingFile) && !errors.Is(err, http.ErrNotMultipart) {
			fail("حصلت مشكلة في ملف الشعار — حاول تاني")
			return
		}
		err := st.SaveOrgSettings(r.Context(), store.OrgSettings{
			Name: form.Name, TaxNumber: form.TaxNumber, Phone: form.Phone,
			Mobile: form.Mobile, Address: form.Address,
		}, user.ID)
		if err != nil {
			if errors.Is(err, store.ErrValidation) {
				fail(err.Error())
				return
			}
			log.Printf("org settings save: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if logoData != nil {
			if err := st.SaveOrgLogo(r.Context(), logoData, logoType, user.ID); err != nil {
				log.Printf("org logo save: %v", err)
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
		}
		http.Redirect(w, r, "/settings?saved=1", http.StatusSeeOther)
	})(w, r)
}

func serveOrgLogo(w http.ResponseWriter, r *http.Request, st *store.Store) {
	data, ct, err := st.OrgLogo(r.Context())
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=300")
	_, _ = w.Write(data)
}

// OrgLogoImage serves GET /settings/logo for the session tenant
// (invoice view/print header).
func (s *Server) OrgLogoImage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, _, ok := s.pageStore(w, r, "الشعار للمطبعات بس")
		if !ok {
			return
		}
		serveOrgLogo(w, r, st)
	})(w, r)
}

// ShopLogoImage serves GET /shop/{slug}/logo (public storefront).
func (s *Server) ShopLogoImage(w http.ResponseWriter, r *http.Request) {
	uc, _, _, ok := s.resolveShopTenant(w, r)
	if !ok {
		return
	}
	serveOrgLogo(w, r, uc.st)
}

// PortalLogoImage serves GET /p/{token}/logo (customer portal).
func (s *Server) PortalLogoImage(w http.ResponseWriter, r *http.Request) {
	st, _, _, _, _, ok := s.resolvePortalToken(w, r)
	if !ok {
		return
	}
	setPortalHeaders(w)
	serveOrgLogo(w, r, st)
}
