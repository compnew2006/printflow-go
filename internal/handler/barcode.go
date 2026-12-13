// Barcode/QR job tracking (Stage 10, Task F9): the workshop floor
// scan surface.
//
//	GET  /scan   scan form (workshop.scan)
//	POST /scan   record one floor scan from the posted code
//
// Access is the workshop by default: the workshop.scan switch
// (employee/management/designer hold it only if granted; owner/admin
// hold every switch). The permission is checked before any order
// lookup, so a user without the switch cannot probe which orders
// exist. CSRF on the POST (checkCustomerCSRF; router-wide
// RequireCSRF is defence in depth). Branch scope is the session
// branch unless branches.cross — another branch's job code is the
// same generic 404 as an unknown one.
//
// Only JOB- codes record a floor scan. A PAY- code is the invoice's
// scan-to-pay code (printed on the finalised invoice): scanning it
// here is refused with an explanation and records nothing — there
// is no payment taken at the floor scanner, and silently treating
// it as labour would corrupt the measurement. Garbage is refused
// the same way (422, nothing stored).
//
// HARD RULE (plan F9): a scan is a measurement only. It never moves
// the job stage, never sends a message, and never changes a price —
// the result page shows the order's measured labour minutes so far
// (start/stop pairs) for the costing comparison, nothing more.
//
// A re-scan of the same job within 60 seconds of its last recorded
// scan is a duplicate (store dedupe): nothing is recorded and the
// page says so in Arabic, still showing the current minutes. The
// permission/CSRF/branch/404 checks all run before the dedupe, in
// the same order as a normal scan.
package handler

import (
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"

	"printflow-go/internal/barcode"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var scanTemplate = template.Must(template.New("scan").Parse(templates.ScanHTML))

type scanPage struct {
	Error         string
	Scanned       bool
	Duplicate     bool
	OrderPublicID string
	LabourMinutes int
	LabourLabel   string
	CSRFToken     string
}

// scanGate resolves the tenant store and checks workshop.scan
// (before any order lookup). ok=false means the error response is
// already written.
func (s *Server) scanGate(w http.ResponseWriter, r *http.Request) (*store.Store, *sql.DB, bool) {
	st, sqldb, ok := s.sectionStore(w, r, "مسح الباركود للمطبعات بس — حساب الإدارة العامة مالوش مطبعة")
	if !ok {
		return nil, nil, false
	}
	if !requirePermission(w, r, sqldb, "workshop", "scan", "مش مسموح لك تمسح باركود الورشة") {
		return nil, nil, false
	}
	return st, sqldb, true
}

// ScanPage serves GET /scan (workshop.scan): the floor-scan form,
// autofocused so a scanner wedge types straight into it.
func (s *Server) ScanPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := s.scanGate(w, r); !ok {
			return
		}
		s.renderScan(w, r, http.StatusOK, scanPage{})
	})(w, r)
}

// ScanCreate serves POST /scan (workshop.scan + CSRF): record one
// floor scan with the server timestamp and show the measured labour
// minutes. Unknown/foreign job codes are the generic 404; garbage
// and PAY codes re-render at 422 and store nothing.
func (s *Server) ScanCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		st, sqldb, ok := s.scanGate(w, r)
		if !ok {
			return
		}
		kind, orderPublicID, parsed := barcode.ScanCode(r.FormValue("code"))
		if !parsed {
			s.renderScan(w, r, http.StatusUnprocessableEntity, scanPage{
				Error: "الكود ده مش كود أمر شغل — امسح الكود اللي على تذكرة الشغل (بيبدأ بـ JOB-)",
			})
			return
		}
		if kind == barcode.KindPay {
			s.renderScan(w, r, http.StatusUnprocessableEntity, scanPage{
				Error: "ده كود دفع فاتورة (PAY-) مش كود شغل — مسح الورشة بياخد كود تذكرة الشغل بس (JOB-)",
			})
			return
		}
		sc, ok := sessionBranchScope(w, r, sqldb)
		if !ok {
			return
		}
		scan, err := st.RecordFloorScan(r.Context(), store.RecordFloorScanInput{
			OrderPublicID: orderPublicID,
			Scope:         sc,
			ActorID:       user.ID,
		})
		if errors.Is(err, store.ErrFloorScanNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			log.Printf("record floor scan: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		s.renderScan(w, r, http.StatusOK, scanPage{
			Scanned:       !scan.Duplicate,
			Duplicate:     scan.Duplicate,
			OrderPublicID: scan.OrderPublicID,
			LabourMinutes: scan.LabourMinutes,
			LabourLabel:   arabicCountLabel(scan.LabourMinutes, "دقيقة", "دقيقتان", "دقائق"),
		})
	})(w, r)
}

func (s *Server) renderScan(w http.ResponseWriter, r *http.Request, status int, page scanPage) {
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page.CSRFToken = token
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = scanTemplate.Execute(w, page)
}
