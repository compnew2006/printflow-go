package handler

// Primary colour stylesheet serving (owner order 2026-12-15).
//
// The tenant's chosen colour (store.PrimaryColor) is applied as
// CSS custom-property overrides generated server-side
// (store.PrimaryColorCSS). It is served as a same-origin
// stylesheet — not an inline <style> — because the CSP is
// default-src 'self', which blocks inline styles. Pages link it
// after /static/style.css so the overrides win at equal
// specificity, for :root (light + public surfaces) and
// .app-shell.theme-dark (dark).
//
// Tenant resolution mirrors the org logo surfaces exactly:
// session tenant for staff pages (/theme/primary.css, linked by
// the shell injection in shell.go on every authenticated page,
// POS included), shop slug for the public storefront, portal
// token for the customer portal, request token for the scoped
// storefront request page. A colour is not a secret, but the
// token surfaces keep their generic-404 + no-store behaviour so
// the token stays the only credential that resolves anything.

import (
	"log"
	"net/http"
	"strings"

	"printflow-go/internal/store"
)

// servePrimaryColorCSS writes the tenant's override stylesheet.
// no-cache + ETag: browsers revalidate on every page load, so a
// colour change shows on the next navigation, and an unchanged
// colour costs a 304.
func servePrimaryColorCSS(w http.ResponseWriter, r *http.Request, st *store.Store, cacheControl string) {
	color, err := st.PrimaryColor(r.Context())
	if err != nil {
		// Decoration must never break a page: serve the default.
		log.Printf("primary color load: %v", err)
		color = store.DefaultPrimaryColor
	}
	etag := `"primary-` + strings.TrimPrefix(color, "#") + `"`
	h := w.Header()
	h.Set("Content-Type", "text/css; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", cacheControl)
	h.Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write([]byte(store.PrimaryColorCSS(color)))
}

// PrimaryColorCSS serves GET /theme/primary.css for the session
// tenant. The super-admin has no tenant colour: pageStore refuses
// with 403 and platform pages never link this (shell.go skips the
// injection for super_admin), so they keep the default green.
func (s *Server) PrimaryColorCSS(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, _, ok := s.pageStore(w, r, "لون المطبعة للمطبعات بس")
		if !ok {
			return
		}
		servePrimaryColorCSS(w, r, st, "private, no-cache")
	})(w, r)
}

// ShopPrimaryColorCSS serves GET /shop/{slug}/primary.css (public
// storefront, slug tenant).
func (s *Server) ShopPrimaryColorCSS(w http.ResponseWriter, r *http.Request) {
	uc, _, _, ok := s.resolveShopTenant(w, r)
	if !ok {
		return
	}
	servePrimaryColorCSS(w, r, uc.st, "private, no-cache")
}

// PortalPrimaryColorCSS serves GET /p/{token}/primary.css
// (customer portal, token tenant).
func (s *Server) PortalPrimaryColorCSS(w http.ResponseWriter, r *http.Request) {
	st, _, _, _, _, ok := s.resolvePortalToken(w, r)
	if !ok {
		return
	}
	setPortalHeaders(w)
	servePrimaryColorCSS(w, r, st, "no-store")
}

// StorefrontRequestPrimaryColorCSS serves GET
// /r/{token}/primary.css (scoped request page, token tenant).
func (s *Server) StorefrontRequestPrimaryColorCSS(w http.ResponseWriter, r *http.Request) {
	st, _, _, _, _, ok := s.resolveStorefrontToken(w, r)
	if !ok {
		return
	}
	setPortalHeaders(w)
	servePrimaryColorCSS(w, r, st, "no-store")
}
