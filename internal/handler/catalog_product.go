// Catalog product tabs (EgyPrint gap audit 2026-12-14: «product
// form tabs + ready sizes + availability toggle»).
//
//	GET  /catalog/products                              list (pos.view)
//	POST /catalog/products                              create (pos.manage)
//	GET  /catalog/products/{id}?tab=details|prices|sizes|bom|availability
//	POST /catalog/products/{id}/edit                    details/prices (pos.manage)
//	POST /catalog/products/{id}/availability            toggle (pos.manage)
//	POST /catalog/products/{id}/sizes                   add ready size
//	POST /catalog/products/{id}/sizes/{sizeID}/delete
//	POST /catalog/products/{id}/bom                     attach BOM line
//	POST /catalog/products/{id}/bom/{bomID}/delete|toggle
//
// REUSE: the product is the pos_products row the POS grid sells
// (store/catalog_product.go), BOM lines are the existing
// product_bom_lines, availability is pos_products.active — enforced
// by ListPOSProducts/ResolveCatalogPrice in POS and by
// ListShopProducts in the shop. Gates are the existing pos.view /
// pos.manage keys (the same switches that already govern product
// create + BOM on /pos); branch scope is the session branch unless
// branches.cross, foreign product = 404 like unknown.
package handler

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strings"

	"printflow-go/internal/auth"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var (
	catalogProductsTemplate = template.Must(template.New("catalog_products").Parse(templates.CatalogProductsHTML))
	catalogProductTemplate  = template.Must(template.New("catalog_product").Parse(templates.CatalogProductHTML))
)

func posKindLabel(kind string) string {
	switch kind {
	case store.POSProductArea:
		return "بالمتر المربع"
	case store.POSProductLinear:
		return "بالمتر الطولي"
	default:
		return "بالقطعة"
	}
}

type catalogProductRow struct {
	PublicID  string
	Name      string
	KindLabel string
	Price     string
	Active    bool
}

type catalogProductsPage struct {
	Error     string
	CanManage bool
	CSRFToken string
	Products  []catalogProductRow
}

type catalogSizeRow struct {
	PublicID       string
	Label          string
	DimsLabel      string
	EffectivePrice string
	Levels         string
	HasOverride    bool
	Active         bool
}

type catalogProductPage struct {
	Error          string
	Tab            string
	CanManage      bool
	CSRFToken      string
	PublicID       string
	Name           string
	Kind           string
	KindLabel      string
	Price          string
	PriceTrade     string
	PriceWholesale string
	MinAreaM2      string
	Active         bool
	Sizes          []catalogSizeRow
	BOMLines       []posBOMRow
	Papers         []posProductRow
}

// catalogTab whitelists the tab name; anything else is details.
func catalogTab(raw string) string {
	switch raw {
	case "prices", "sizes", "bom", "availability":
		return raw
	default:
		return "details"
	}
}

func (s *Server) renderCatalogProducts(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, canManage bool, status int, errMsg string) {
	products, err := st.ListCatalogProducts(r.Context(), sc)
	if err != nil {
		log.Printf("list catalog products: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page := catalogProductsPage{Error: errMsg, CanManage: canManage, CSRFToken: token}
	for _, p := range products {
		page.Products = append(page.Products, catalogProductRow{
			PublicID: p.PublicID, Name: p.Name, KindLabel: posKindLabel(p.Kind),
			Price: p.Price.String(), Active: p.Active,
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = catalogProductsTemplate.Execute(w, page)
}

// CatalogProductsPage serves GET /catalog/products (pos.view):
// every product in scope, unavailable ones included and marked.
func (s *Server) CatalogProductsPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, sc, ok := s.posGate(w, r, "view", "مش مسموح لك تشوف منتجات الكتالوج")
		if !ok {
			return
		}
		canManage, _ := auth.HasPermission(sqldb, UserFromContext(r), "pos", "manage")
		s.renderCatalogProducts(w, r, st, sc, canManage, http.StatusOK, "")
	})(w, r)
}

func (s *Server) renderCatalogProduct(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, product store.POSProduct, canManage bool, status int, errMsg string) {
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page := catalogProductPage{
		Error: errMsg, Tab: catalogTab(r.URL.Query().Get("tab")),
		CanManage: canManage, CSRFToken: token,
		PublicID: product.PublicID, Name: product.Name, Kind: product.Kind,
		KindLabel: posKindLabel(product.Kind), Price: product.Price.String(),
		Active: product.Active,
	}
	if product.PriceTrade != nil {
		page.PriceTrade = product.PriceTrade.String()
	}
	if product.PriceWholesale != nil {
		page.PriceWholesale = product.PriceWholesale.String()
	}
	if product.MinAreaM2 > 0 {
		page.MinAreaM2 = strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.4f", product.MinAreaM2), "0"), ".")
	}
	if sizes, err := st.ListReadySizes(r.Context(), product.PublicID, sc); err == nil {
		for _, size := range sizes {
			row := catalogSizeRow{
				PublicID: size.PublicID, Label: size.Label,
				DimsLabel:      fmt.Sprintf("%s×%s سم", trimCM(size.WidthMM), trimCM(size.HeightMM)),
				EffectivePrice: size.EffectivePrice(product).String(),
				HasOverride:    size.Price != nil,
				Active:         size.Active,
			}
			var levels []string
			if size.PriceTrade != nil {
				levels = append(levels, "تجاري "+size.PriceTrade.String())
			}
			if size.PriceWholesale != nil {
				levels = append(levels, "جملة "+size.PriceWholesale.String())
			}
			row.Levels = strings.Join(levels, " · ")
			page.Sizes = append(page.Sizes, row)
		}
	} else {
		log.Printf("catalog ready sizes: %v", err)
	}
	if lines, err := st.ListBOMLines(r.Context(), sc); err == nil {
		for _, line := range lines {
			if line.ProductPublicID != product.PublicID {
				continue
			}
			page.BOMLines = append(page.BOMLines, posBOMRow{
				PublicID: line.PublicID, ProductName: line.ProductName,
				PaperLabel: line.PaperLabel, PaperPublicID: line.PaperPublicID,
				Basis: line.Basis, BasisLabel: store.BOMBasisLabel(line.Basis), Active: line.Active,
				Qty:      strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.4f", line.Qty()), "0"), "."),
				WastePct: line.WastePct,
			})
		}
	} else {
		log.Printf("catalog bom lines: %v", err)
	}
	if papers, err := st.ListPapers(r.Context()); err == nil {
		for _, paper := range papers {
			page.Papers = append(page.Papers, posProductRow{
				PublicID: paper.PublicID,
				Name:     fmt.Sprintf("%s %d جرام (%d×%d مم)", paper.Kind, paper.GSM, paper.WidthMM, paper.HeightMM),
			})
		}
	} else {
		log.Printf("catalog bom papers: %v", err)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = catalogProductTemplate.Execute(w, page)
}

// trimCM renders whole mm as cm without trailing zeros (148 -> 14.8).
func trimCM(mm int) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.1f", float64(mm)/10), "0"), ".")
}

// CatalogProductPage serves GET /catalog/products/{publicID}?tab=
// (pos.view). Foreign/unknown product is the one generic 404.
func (s *Server) CatalogProductPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, sc, ok := s.posGate(w, r, "view", "مش مسموح لك تشوف منتجات الكتالوج")
		if !ok {
			return
		}
		product, err := st.GetCatalogProduct(r.Context(), r.PathValue("publicID"), sc)
		if errors.Is(err, store.ErrPOSNotFound) {
			http.Error(w, "المنتج غير موجود", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("catalog product: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		canManage, _ := auth.HasPermission(sqldb, UserFromContext(r), "pos", "manage")
		s.renderCatalogProduct(w, r, st, sc, product, canManage, http.StatusOK, "")
	})(w, r)
}

// catalogManage is the shared catalog POST shape: CSRF, pos.manage,
// run, PRG back to the product tab (or the list for create), 422
// re-render on a user-facing refusal, 404 on not-found.
func (s *Server) catalogManage(w http.ResponseWriter, r *http.Request, tab string,
	run func(st *store.Store, sc store.BranchScope, user *auth.User) (string, error)) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, _, sc, ok := s.posGate(w, r, "manage", "مش مسموح لك تعدل منتجات الكتالوج")
		if !ok {
			return
		}
		target, err := run(st, sc, UserFromContext(r))
		if err != nil {
			if errors.Is(err, store.ErrPOSNotFound) {
				http.Error(w, "المنتج غير موجود", http.StatusNotFound)
				return
			}
			if errors.Is(err, store.ErrValidation) {
				if product, gerr := st.GetCatalogProduct(r.Context(), r.PathValue("publicID"), sc); gerr == nil {
					r.URL.RawQuery = "tab=" + catalogTab(tab)
					s.renderCatalogProduct(w, r, st, sc, product, true, http.StatusUnprocessableEntity, err.Error())
					return
				}
				s.renderCatalogProducts(w, r, st, sc, true, http.StatusUnprocessableEntity, err.Error())
				return
			}
			log.Printf("catalog product manage: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	})(w, r)
}

func catalogProductTarget(publicID, tab string) string {
	return "/catalog/products/" + publicID + "?tab=" + catalogTab(tab)
}

// CatalogProductCreate serves POST /catalog/products (pos.manage):
// same create as POST /pos/products, landing on the new product.
func (s *Server) CatalogProductCreate(w http.ResponseWriter, r *http.Request) {
	s.catalogManage(w, r, "details", func(st *store.Store, sc store.BranchScope, user *auth.User) (string, error) {
		price, ok := parseMoneyEGP(r.FormValue("price"))
		if !ok {
			return "", fmt.Errorf("%w: اكتب السعر بالجنيه زي 10 أو 10.50", store.ErrValidation)
		}
		prod, err := st.CreatePOSProduct(r.Context(), store.POSProduct{
			Name: r.FormValue("name"), Kind: strings.TrimSpace(r.FormValue("kind")),
			Price: price, BranchID: sessionBranchID(user),
		}, user.ID)
		if err != nil {
			return "", err
		}
		return catalogProductTarget(prod.PublicID, "details"), nil
	})
}

// CatalogProductUpdate serves POST /catalog/products/{id}/edit
// (pos.manage). Partial overlay: only fields the tab's form posted
// change, so the prices tab never wipes details and vice versa.
func (s *Server) CatalogProductUpdate(w http.ResponseWriter, r *http.Request) {
	tab := r.FormValue("tab")
	s.catalogManage(w, r, tab, func(st *store.Store, sc store.BranchScope, user *auth.User) (string, error) {
		current, err := st.GetCatalogProduct(r.Context(), r.PathValue("publicID"), sc)
		if err != nil {
			return "", err
		}
		if r.Form.Has("name") {
			current.Name = r.FormValue("name")
		}
		if r.Form.Has("kind") {
			current.Kind = strings.TrimSpace(r.FormValue("kind"))
		}
		if r.Form.Has("min_area_m2") {
			current.MinAreaM2 = 0
			if raw := strings.TrimSpace(r.FormValue("min_area_m2")); raw != "" {
				parsed, ok := parsePositiveDecimal(raw)
				if !ok {
					return "", fmt.Errorf("%w: الحد الأدنى للمساحة لازم يكون رقم أكبر من صفر أو سيبه فاضي", store.ErrValidation)
				}
				current.MinAreaM2 = parsed
			}
		}
		if r.Form.Has("price") {
			price, ok := parseMoneyEGP(r.FormValue("price"))
			if !ok {
				return "", fmt.Errorf("%w: اكتب السعر بالجنيه زي 10 أو 10.50", store.ErrValidation)
			}
			current.Price = price
		}
		for _, field := range []struct {
			name string
			dst  **money.Piaster
		}{{"price_trade", &current.PriceTrade}, {"price_wholesale", &current.PriceWholesale}} {
			if !r.Form.Has(field.name) {
				continue
			}
			*field.dst = nil
			if raw := strings.TrimSpace(r.FormValue(field.name)); raw != "" {
				parsed, ok := parseMoneyEGP(raw)
				if !ok {
					return "", fmt.Errorf("%w: اكتب سعر المستوى بالجنيه زي 10 أو 10.50 أو سيبه فاضي", store.ErrValidation)
				}
				*field.dst = &parsed
			}
		}
		if _, err := st.UpdatePOSProduct(r.Context(), current.PublicID, current, sc, user.ID); err != nil {
			return "", err
		}
		return catalogProductTarget(current.PublicID, tab), nil
	})
}

// CatalogProductAvailability serves POST .../availability
// (pos.manage): active=1 enables, anything else disables.
func (s *Server) CatalogProductAvailability(w http.ResponseWriter, r *http.Request) {
	s.catalogManage(w, r, "availability", func(st *store.Store, sc store.BranchScope, user *auth.User) (string, error) {
		if err := st.SetPOSProductActive(r.Context(), r.PathValue("publicID"),
			r.FormValue("active") == "1", sc, user.ID); err != nil {
			return "", err
		}
		return catalogProductTarget(r.PathValue("publicID"), "availability"), nil
	})
}

// CatalogReadySizeCreate serves POST .../sizes (pos.manage):
// label + width/height in cm (exact mm via parseCMtoMM) + optional
// fixed price.
func (s *Server) CatalogReadySizeCreate(w http.ResponseWriter, r *http.Request) {
	s.catalogManage(w, r, "sizes", func(st *store.Store, sc store.BranchScope, user *auth.User) (string, error) {
		widthMM, okW := parseCMtoMM(strings.TrimSpace(r.FormValue("width_cm")))
		heightMM, okH := parseCMtoMM(strings.TrimSpace(r.FormValue("height_cm")))
		if !okW || !okH {
			return "", fmt.Errorf("%w: اكتب العرض والطول بالسم زي 14.8 أو 200", store.ErrValidation)
		}
		size := store.ReadySize{Label: r.FormValue("label"), WidthMM: widthMM, HeightMM: heightMM}
		for _, field := range []struct {
			name string
			dst  **money.Piaster
		}{{"price", &size.Price}, {"price_trade", &size.PriceTrade}, {"price_wholesale", &size.PriceWholesale}} {
			if raw := strings.TrimSpace(r.FormValue(field.name)); raw != "" {
				price, ok := parseMoneyEGP(raw)
				if !ok {
					return "", fmt.Errorf("%w: اكتب سعر المقاس بالجنيه زي 10 أو 10.50 أو سيبه فاضي", store.ErrValidation)
				}
				*field.dst = &price
			}
		}
		if raw := strings.TrimSpace(r.FormValue("sort_order")); raw != "" {
			parsed, ok := parseIntField(raw)
			if !ok {
				return "", fmt.Errorf("%w: ترتيب المقاس لازم يكون رقم صحيح", store.ErrValidation)
			}
			size.SortOrder = parsed
		}
		if _, err := st.CreateReadySize(r.Context(), r.PathValue("publicID"), size, sc, user.ID); err != nil {
			return "", err
		}
		return catalogProductTarget(r.PathValue("publicID"), "sizes"), nil
	})
}

// CatalogReadySizeDelete serves POST .../sizes/{sizeID}/delete.
func (s *Server) CatalogReadySizeDelete(w http.ResponseWriter, r *http.Request) {
	s.catalogManage(w, r, "sizes", func(st *store.Store, sc store.BranchScope, user *auth.User) (string, error) {
		// The product in the URL must be visible too, so a size id
		// cannot be deleted through a foreign product's path.
		if _, err := st.GetCatalogProduct(r.Context(), r.PathValue("publicID"), sc); err != nil {
			return "", err
		}
		if err := st.DeleteReadySize(r.Context(), r.PathValue("sizeID"), sc, user.ID); err != nil {
			return "", err
		}
		return catalogProductTarget(r.PathValue("publicID"), "sizes"), nil
	})
}

// CatalogReadySizeToggle serves POST .../sizes/{sizeID}/toggle:
// the size's own availability (inactive sizes leave the shop).
func (s *Server) CatalogReadySizeToggle(w http.ResponseWriter, r *http.Request) {
	s.catalogManage(w, r, "sizes", func(st *store.Store, sc store.BranchScope, user *auth.User) (string, error) {
		if _, err := st.GetCatalogProduct(r.Context(), r.PathValue("publicID"), sc); err != nil {
			return "", err
		}
		if err := st.SetReadySizeActive(r.Context(), r.PathValue("sizeID"),
			r.FormValue("active") == "1", sc, user.ID); err != nil {
			return "", err
		}
		return catalogProductTarget(r.PathValue("publicID"), "sizes"), nil
	})
}

// CatalogBOMCreate serves POST .../bom (pos.manage): attach a paper
// material to this product (existing BOM store, same as /pos/bom).
func (s *Server) CatalogBOMCreate(w http.ResponseWriter, r *http.Request) {
	s.catalogManage(w, r, "bom", func(st *store.Store, sc store.BranchScope, user *auth.User) (string, error) {
		qty, waste, err := bomFormValues(r)
		if err != nil {
			return "", err
		}
		if _, err := st.CreateBOMLine(r.Context(), store.BOMLineInput{
			ProductPublicID: r.PathValue("publicID"),
			PaperPublicID:   strings.TrimSpace(r.FormValue("paper")),
			Basis:           strings.TrimSpace(r.FormValue("basis")),
			Qty:             qty, WastePct: waste,
		}, sc, user.ID); err != nil {
			return "", err
		}
		return catalogProductTarget(r.PathValue("publicID"), "bom"), nil
	})
}

// catalogBOMLineVisible checks the BOM line belongs to the product
// in the URL (same-branch cross-product paths must not edit it).
func catalogBOMLineVisible(st *store.Store, r *http.Request, sc store.BranchScope) error {
	if _, err := st.GetCatalogProduct(r.Context(), r.PathValue("publicID"), sc); err != nil {
		return err
	}
	lines, err := st.ListBOMLines(r.Context(), sc)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if line.PublicID == r.PathValue("bomID") && line.ProductPublicID == r.PathValue("publicID") {
			return nil
		}
	}
	return store.ErrPOSNotFound
}

// CatalogBOMDelete serves POST .../bom/{bomID}/delete.
func (s *Server) CatalogBOMDelete(w http.ResponseWriter, r *http.Request) {
	s.catalogManage(w, r, "bom", func(st *store.Store, sc store.BranchScope, user *auth.User) (string, error) {
		if err := catalogBOMLineVisible(st, r, sc); err != nil {
			return "", err
		}
		if err := st.DeleteBOMLine(r.Context(), r.PathValue("bomID"), sc, user.ID); err != nil {
			return "", err
		}
		return catalogProductTarget(r.PathValue("publicID"), "bom"), nil
	})
}

// CatalogBOMToggle serves POST .../bom/{bomID}/toggle.
func (s *Server) CatalogBOMToggle(w http.ResponseWriter, r *http.Request) {
	s.catalogManage(w, r, "bom", func(st *store.Store, sc store.BranchScope, user *auth.User) (string, error) {
		if err := catalogBOMLineVisible(st, r, sc); err != nil {
			return "", err
		}
		if err := st.SetBOMLineActive(r.Context(), r.PathValue("bomID"),
			r.FormValue("active") == "1", sc, user.ID); err != nil {
			return "", err
		}
		return catalogProductTarget(r.PathValue("publicID"), "bom"), nil
	})
}
