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
	"strings"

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
	OrgName        string
	OrgTaxNumber   string
	OrgPhone       string
	OrgMobile      string
	OrgAddress     string
	OrgLogoURL     string
	// PrimaryCSSURL is this surface's tenant colour stylesheet
	// (primary_color.go), derived from the logo URL: every logo
	// surface (/settings/logo, /shop/{slug}/logo, /p/{token}/logo)
	// has a sibling primary.css resolving the tenant the same way.
	PrimaryCSSURL  string
	CurrencySymbol string
}

func orgHeaderFor(o store.OrgSettings, logoURL string) orgHeader {
	h := orgHeader{
		OrgName: o.Name, OrgTaxNumber: o.TaxNumber, OrgPhone: o.Phone,
		OrgMobile: o.Mobile, OrgAddress: o.Address,
		CurrencySymbol: o.CurrencySymbol,
	}
	if h.CurrencySymbol == "" {
		h.CurrencySymbol = store.DefaultCurrencySymbol
	}
	if o.HasLogo {
		h.OrgLogoURL = logoURL
	}
	if strings.HasSuffix(logoURL, "/logo") {
		h.PrimaryCSSURL = strings.TrimSuffix(logoURL, "/logo") + "/primary.css"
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
		return orgHeader{CurrencySymbol: store.DefaultCurrencySymbol}
	}
	return orgHeaderFor(o, logoURL)
}

type currencyRow struct {
	Code   string
	Symbol string
	Rate   string
}

type orgSettingsPage struct {
	Error string
	Saved bool
	Name  string
	// NamePrefilled: Name came from the tenant (shop) name because
	// org settings carried none yet — display only until saved,
	// and the page says so (inner tour 2026-12-23).
	NamePrefilled  bool
	TaxNumber      string
	Phone          string
	Mobile         string
	Address        string
	HasLogo        bool
	Currencies     []currencyRow
	VATPercent     string
	BaseCurrency   string
	CurrencySymbol string
	CSRFToken      string
}

func (s *Server) renderOrgSettings(w http.ResponseWriter, r *http.Request, st *store.Store, status int, errMsg string, form *orgSettingsPage) {
	page := orgSettingsPage{Error: errMsg}
	if form != nil {
		page = *form
		page.Error = errMsg
	} else if o, err := st.OrgSettings(r.Context()); err == nil {
		page.Name, page.TaxNumber, page.Phone = o.Name, o.TaxNumber, o.Phone
		if page.Name == "" {
			// The shop already has a name (the tenant row); an
			// empty org field next to it read as missing data.
			// Prefill for display — saving is still the user's
			// explicit act, and the generic legacy fallback is
			// never prefilled (tenantShopName returns "").
			if shop := s.tenantShopName(r); shop != "" {
				page.Name, page.NamePrefilled = shop, true
			}
		}
		page.Mobile, page.Address, page.HasLogo = o.Mobile, o.Address, o.HasLogo
		page.VATPercent, page.BaseCurrency, page.CurrencySymbol = vatPercentLabel(o.VATBps), o.BaseCurrency, o.CurrencySymbol
	} else {
		log.Printf("org settings page load: %v", err)
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		log.Printf("org settings csrf: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if list, err := st.ListCurrencies(r.Context()); err == nil {
		for _, c := range list {
			page.Currencies = append(page.Currencies, currencyRow{Code: c.Code, Symbol: c.Symbol, Rate: rateLabel(c.RateMicro)})
		}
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
			Address:    r.FormValue("address"),
			VATPercent: r.FormValue("vat_percent"), BaseCurrency: r.FormValue("base_currency"),
			CurrencySymbol: r.FormValue("currency_symbol"),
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
		// Empty finance fields (identity-only submit) keep the
		// stored values instead of failing validation or resetting
		// to defaults: an empty vat_percent keeps the stored rate
		// (a tenant on 15% must not silently drop to 14%).
		if form.BaseCurrency == "" || form.CurrencySymbol == "" || trimSpace(form.VATPercent) == "" {
			if cur, err := st.OrgSettings(r.Context()); err == nil {
				if form.BaseCurrency == "" {
					form.BaseCurrency = cur.BaseCurrency
				}
				if form.CurrencySymbol == "" {
					form.CurrencySymbol = cur.CurrencySymbol
				}
				if trimSpace(form.VATPercent) == "" {
					form.VATPercent = vatPercentLabel(cur.VATBps)
				}
			}
		}
		vatBps, ok := parseVATPercent(form.VATPercent)
		if !ok {
			fail("نسبة ضريبة القيمة المضافة لازم تكون رقم من 0 لـ 100 — زي 14 أو 15 أو 14.5")
			return
		}
		err := st.SaveOrgSettings(r.Context(), store.OrgSettings{
			Name: form.Name, TaxNumber: form.TaxNumber, Phone: form.Phone,
			Mobile: form.Mobile, Address: form.Address,
			VATBps: vatBps, BaseCurrency: form.BaseCurrency,
			CurrencySymbol: form.CurrencySymbol,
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

// vatPercentLabel renders basis points as a percent label without
// trailing zeros: 1400 -> "14", 1450 -> "14.5", 1425 -> "14.25".
func vatPercentLabel(bps int) string {
	whole, frac := bps/100, bps%100
	if frac == 0 {
		return itoa(whole)
	}
	if frac%10 == 0 {
		return itoa(whole) + "." + itoa(frac/10)
	}
	return itoa(whole) + "." + pad2(frac)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func pad2(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}

// parseVATPercent parses a strict percent string ("14", "15",
// "14.5", "14.25") to basis points; no sign, no commas, max 2
// decimals, 0..100. Empty reaches here only when the stored rate
// could not be loaded (the handler fills it from org_settings
// first); then the Egypt default 14 applies rather than zeroing.
func parseVATPercent(raw string) (int, bool) {
	raw = trimSpace(raw)
	if raw == "" {
		return store.DefaultVATBps, true
	}
	whole, frac, hasDot := raw, "", false
	for i := 0; i < len(raw); i++ {
		if raw[i] == '.' {
			if hasDot {
				return 0, false
			}
			hasDot, whole, frac = true, raw[:i], raw[i+1:]
		}
	}
	if whole == "" || len(whole) > 3 || (hasDot && (frac == "" || len(frac) > 2)) {
		return 0, false
	}
	n := 0
	for i := 0; i < len(whole); i++ {
		if whole[i] < '0' || whole[i] > '9' {
			return 0, false
		}
		n = n*10 + int(whole[i]-'0')
	}
	bps := n * 100
	if len(frac) == 1 {
		if frac[0] < '0' || frac[0] > '9' {
			return 0, false
		}
		bps += int(frac[0]-'0') * 10
	} else if len(frac) == 2 {
		for i := 0; i < 2; i++ {
			if frac[i] < '0' || frac[i] > '9' {
				return 0, false
			}
		}
		bps += int(frac[0]-'0')*10 + int(frac[1]-'0')
	}
	if bps > 10000 {
		return 0, false
	}
	return bps, true
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}

// currencySymbolFor reads the tenant symbol for report pages,
// degrading to the default on error (display only).
func currencySymbolFor(r *http.Request, st *store.Store) string {
	if o, err := st.OrgSettings(r.Context()); err == nil && o.CurrencySymbol != "" {
		return o.CurrencySymbol
	}
	return store.DefaultCurrencySymbol
}

// rateLabel renders rate_micro as a decimal string (50250000 ->
// "50.25", 1000000 -> "1").
func rateLabel(micro int64) string {
	whole, frac := micro/1000000, micro%1000000
	if frac == 0 {
		return itoa(int(whole))
	}
	fs := pad6(frac)
	for len(fs) > 0 && fs[len(fs)-1] == '0' {
		fs = fs[:len(fs)-1]
	}
	return itoa(int(whole)) + "." + fs
}

func pad6(n int64) string {
	s := itoa(int(n))
	for len(s) < 6 {
		s = "0" + s
	}
	return s
}

// parseRateMicro parses a strict positive decimal rate ("50.25",
// up to 6 decimals) to rate_micro. No sign, no commas, no float.
func parseRateMicro(raw string) (int64, bool) {
	raw = trimSpace(raw)
	if raw == "" {
		return 0, false
	}
	whole, frac := raw, ""
	for i := 0; i < len(raw); i++ {
		if raw[i] == '.' {
			if frac != "" || i == 0 {
				return 0, false
			}
			whole, frac = raw[:i], raw[i+1:]
			if frac == "" || len(frac) > 6 {
				return 0, false
			}
		}
	}
	if len(whole) > 4 {
		return 0, false
	}
	var n int64
	for i := 0; i < len(whole); i++ {
		if whole[i] < '0' || whole[i] > '9' {
			return 0, false
		}
		n = n*10 + int64(whole[i]-'0')
	}
	micro := n * 1000000
	scale := int64(100000)
	for i := 0; i < len(frac); i++ {
		if frac[i] < '0' || frac[i] > '9' {
			return 0, false
		}
		micro += int64(frac[i]-'0') * scale
		scale /= 10
	}
	if micro <= 0 {
		return 0, false
	}
	return micro, true
}

// CurrencyUpsert serves POST /settings/currencies (settings.manage,
// CSRF): add/update an additional currency + exchange rate to base.
func (s *Server) CurrencyUpsert(w http.ResponseWriter, r *http.Request) {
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
		rate, ok := parseRateMicro(r.FormValue("rate"))
		if !ok {
			s.renderOrgSettings(w, r, st, http.StatusUnprocessableEntity,
				"سعر الصرف لازم يكون رقم موجب — وحدة واحدة من العملة تساوي كام من العملة الأساسية؟ زي 50.25", nil)
			return
		}
		err := st.UpsertCurrency(r.Context(), store.Currency{
			Code: r.FormValue("code"), Symbol: r.FormValue("symbol"), RateMicro: rate,
		}, user.ID)
		if err != nil {
			if errors.Is(err, store.ErrValidation) {
				s.renderOrgSettings(w, r, st, http.StatusUnprocessableEntity, err.Error(), nil)
				return
			}
			log.Printf("currency upsert: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/settings?saved=1", http.StatusSeeOther)
	})(w, r)
}
