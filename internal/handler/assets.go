// Fixed assets page (Stage 7, Task 33): GET /assets (list + total,
// clean empty state «لا توجد أصول مسجلة» + 0.00 — the original's
// correct empty state), POST /assets (create, strict EGP parser,
// CSRF, 422 Arabic, PRG, activity log).
//
// Gate: the Task 32 catalogue has only the assets.view screen switch
// (no assets.create operation switch), so both the list and the
// create are gated on assets.view — wiring that switch now instead
// of leaving it labelled unwired. Branch-scoped unless
// branches.cross; a created asset lands in the session branch.
// Styling is body.assets-page in /static/style.css: no inline style
// or script, so CSP default-src 'self' is satisfied.
package handler

import (
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strings"
	"time"

	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var assetsTemplate = template.Must(template.New("assets").Parse(templates.AssetsHTML))

type assetRow struct {
	Name       string
	Value      string
	AcquiredAt string
}

type assetsPage struct {
	Error          string
	Assets         []assetRow
	Count          int
	TotalValue     string
	CSRFToken      string
	FormName       string
	FormValue      string
	FormAcquiredAt string
}

// pageStore builds the tenant store for the session (403 Arabic for a
// system session, 500 otherwise), returning the tenant DB too because
// the permission checks read it. Shared by the assets and costs
// pages; systemMsg names the page in the system-session refusal.
func (s *Server) pageStore(w http.ResponseWriter, r *http.Request, systemMsg string) (*store.Store, *sql.DB, bool) {
	st, sqldb, err := s.workOrderStore(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, systemMsg, http.StatusForbidden)
		return nil, nil, false
	}
	if err != nil {
		log.Printf("page store: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, nil, false
	}
	return st, sqldb, true
}

// AssetsList serves GET /assets (assets.view).
func (s *Server) AssetsList(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.pageStore(w, r, "الأصول الثابتة للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "assets", "view", "مش مسموح لك تشوف الأصول الثابتة") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		s.renderAssets(w, r, st, sc, http.StatusOK, "", "", "", "")
	})(w, r)
}

// AssetCreate serves POST /assets with name + value (EGP) and an
// optional acquired_at date. Gated on assets.view (see file header).
func (s *Server) AssetCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.pageStore(w, r, "الأصول الثابتة للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
		if !ok {
			return
		}
		if !requirePermission(w, r, sqldb, "assets", "view", "مش مسموح لك تسجّل أصول ثابتة") {
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		name := r.FormValue("name")
		valueRaw := r.FormValue("value")
		acquiredAt := strings.TrimSpace(r.FormValue("acquired_at"))
		value, ok := parseMoneyEGP(valueRaw)
		if !ok {
			s.renderAssets(w, r, st, sc, http.StatusUnprocessableEntity,
				"اكتب قيمة الأصل بالجنيه صح — أرقام بس، زي 50000 أو 50000.50", name, valueRaw, acquiredAt)
			return
		}
		if acquiredAt != "" {
			if _, err := time.Parse("2006-01-02", acquiredAt); err != nil {
				s.renderAssets(w, r, st, sc, http.StatusUnprocessableEntity,
					"تاريخ الشراء مش صح — اكتبه بصيغة سنة-شهر-يوم", name, valueRaw, acquiredAt)
				return
			}
		}
		created, err := st.AddAsset(r.Context(), store.FixedAsset{
			Name: name, Value: value, AcquiredAt: acquiredAt,
			BranchID: sessionBranchID(user),
		})
		if err != nil {
			// The user-facing failures (blank name, negative value)
			// already carry Egyptian Arabic messages; anything else
			// is ours. The store messages are the only ones with
			// Arabic, so match on the known prefixes.
			if strings.Contains(err.Error(), "اسم الأصل") || strings.Contains(err.Error(), "قيمة الأصل") {
				s.renderAssets(w, r, st, sc, http.StatusUnprocessableEntity, err.Error(), name, valueRaw, acquiredAt)
				return
			}
			log.Printf("create asset: %v", err)
			s.renderAssets(w, r, st, sc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية", name, valueRaw, acquiredAt)
			return
		}
		logActivityAfter(r, st, user.ID, "asset.create", "asset", created.PublicID, created.BranchID)
		http.Redirect(w, r, "/assets", http.StatusSeeOther)
	})(w, r)
}

func (s *Server) renderAssets(w http.ResponseWriter, r *http.Request, st *store.Store, sc store.BranchScope, status int, errMsg, formName, formValue, formAcquiredAt string) {
	assets, total, err := st.ListAssets(r.Context(), sc)
	if err != nil {
		log.Printf("list assets: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data := assetsPage{
		Error:          errMsg,
		Count:          len(assets),
		TotalValue:     total.String(),
		CSRFToken:      token,
		FormName:       formName,
		FormValue:      formValue,
		FormAcquiredAt: formAcquiredAt,
	}
	for _, a := range assets {
		data.Assets = append(data.Assets, assetRow{
			Name:       a.Name,
			Value:      a.Value.String(),
			AcquiredAt: formatInvoiceDate(a.AcquiredAt),
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = assetsTemplate.Execute(w, data)
}
