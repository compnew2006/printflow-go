// Proof approval endpoints (Stage 10, Task F2).
//
// Management/designer surface (auth + designer.view + branch scope;
// designer.view is held by designer + management + admin/owner and
// by nobody else — the inventory.view-gates-photo-upload precedent):
//   - GET  /work-orders/{publicID}/proofs  versions list + upload form
//   - POST /work-orders/{publicID}/proofs  upload a new version
//     (multipart, CSRF, the Task 35 pipeline: allowlist + magic
//     bytes + SVG sanitising + quota; optional turnaround_days)
//   - GET  /proofs/{publicID}              attachment download
//   - GET  /work-orders/{publicID}/ticket  work ticket (tracking.view:
//     the workshop prints it) — hard-blocked 422 without an approved
//     latest proof (store.ErrNoApprovedProof), never a warning.
//
// Customer surface (F1 portal token, no login):
//   - GET  /p/{token}/proofs/{publicID}          own proof download
//   - POST /p/{token}/proofs/{publicID}/decide   approve/reject
//
// Foreign, out-of-branch and unknown proofs are the one generic
// portal 404, byte-identical to a dead token. The decide POST
// carries the double-submit CSRF token the portal page mints
// (pf_csrf cookie — the router-wide RequireCSRF expects the session
// token when a staff session exists in the same browser, else the
// cookie; portalCSRFToken mirrors that resolution so the rendered
// form always matches). Reject without a note is 422; deciding a
// non-pending proof is 409; success redirects back to the portal.
package handler

import (
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/barcode"
	"printflow-go/internal/live"
	"printflow-go/internal/storage"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var (
	proofsTemplate     = template.Must(template.New("proofs").Parse(templates.ProofsHTML))
	workTicketTemplate = template.Must(template.New("work_ticket").Parse(templates.WorkTicketHTML))
)

// proofStatusLabel is the Arabic display label for a proof status.
func proofStatusLabel(status string) string {
	switch status {
	case store.ProofStatusPending:
		return "مستنية اعتمادك"
	case store.ProofStatusApproved:
		return "معتمدة"
	case store.ProofStatusRejected:
		return "مرفوضة"
	case store.ProofStatusSuperseded:
		return "اتبدلت بإصدار أحدث"
	}
	return status
}

type proofRow struct {
	PublicID     string
	Version      int
	Status       string
	StatusLabel  string
	OriginalName string
	SizeLabel    string
	CustomerNote string
	// Readiness is the warning-only «جاهزية طباعة» summary for
	// .pdf/.ai proofs ("" otherwise); rendered as plain text.
	Readiness string
	CreatedAt string
}

type proofsPage struct {
	Error         string
	OrderPublicID string
	Proofs        []proofRow
	CSRFToken     string
}

func (s *Server) renderProofs(w http.ResponseWriter, r *http.Request, uc uploadContext, ref store.OrderRef, status int, errMsg string) {
	proofs, err := uc.st.ListProofsForOrder(r.Context(), ref.ID)
	if err != nil {
		log.Printf("list proofs: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page := proofsPage{
		Error:         errMsg,
		OrderPublicID: r.PathValue("publicID"),
		CSRFToken:     token,
	}
	for _, p := range proofs {
		page.Proofs = append(page.Proofs, proofRow{
			PublicID: p.PublicID, Version: p.Version, Status: p.Status,
			StatusLabel:  proofStatusLabel(p.Status),
			OriginalName: p.OriginalName,
			SizeLabel:    storage.FormatBytes(p.SizeBytes),
			CustomerNote: p.CustomerNote,
			Readiness:    p.Readiness,
			CreatedAt:    formatInvoiceDate(p.CreatedAt),
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = proofsTemplate.Execute(w, page)
}

// proofsGate is the shared management/designer gate: upload context,
// designer.view permission (before the order lookup, so existence is
// not probed), then the branch-scoped order (other-branch = 404).
func (s *Server) proofsGate(w http.ResponseWriter, r *http.Request) (uploadContext, store.OrderRef, bool) {
	uc, ok := s.uploadStore(w, r)
	if !ok {
		return uploadContext{}, store.OrderRef{}, false
	}
	if !requirePermission(w, r, uc.sqldb, "designer", "view", "مش مسموح لك تشوف أو ترفع بروفات") {
		return uploadContext{}, store.OrderRef{}, false
	}
	ref, ok := s.loadScopedOrder(w, r, uc)
	if !ok {
		return uploadContext{}, store.OrderRef{}, false
	}
	return uc, ref, true
}

// ProofsPage serves GET /work-orders/{publicID}/proofs.
func (s *Server) ProofsPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		uc, ref, ok := s.proofsGate(w, r)
		if !ok {
			return
		}
		s.renderProofs(w, r, uc, ref, http.StatusOK, "")
	})(w, r)
}

// ProofUpload serves POST /work-orders/{publicID}/proofs: a new
// proof version through the shared upload pipeline, plus the
// optional turnaround_days (promised production days after the
// customer approves — validated before any file is stored).
func (s *Server) ProofUpload(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.parseUploadMultipart(w, r) {
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		uc, ref, ok := s.proofsGate(w, r)
		if !ok {
			return
		}
		var turnaround *int
		if raw := strings.TrimSpace(r.FormValue("turnaround_days")); raw != "" {
			days, err := strconv.Atoi(raw)
			if err != nil || days < 0 || days > 365 {
				s.renderProofs(w, r, uc, ref, http.StatusUnprocessableEntity,
					"مدة التنفيذ بعد الاعتماد لازم تكون رقم من 0 لـ 365 يوم")
				return
			}
			turnaround = &days
		}
		// checkReadiness=true: receiveFile computes the warning-only
		// «جاهزية طباعة» summary before taking uploadMu and hands it
		// over as f.Readiness; this callback only persists the row.
		_, refusal := s.receiveFile(r, uc, false, true, func(f receivedFile) error {
			_, err := uc.st.SubmitProof(r.Context(), store.ProofInput{
				OrderID: ref.ID, FilePath: f.StoredName,
				OriginalName: f.OriginalName, Ext: f.Ext, SizeBytes: f.SizeBytes,
				Readiness: f.Readiness,
				BranchID:  ref.BranchID, CreatedBy: user.ID,
				TurnaroundDays: turnaround,
			})
			return err
		})
		if refusal != nil {
			s.renderProofs(w, r, uc, ref, refusal.status, refusal.message)
			return
		}
		http.Redirect(w, r, "/work-orders/"+r.PathValue("publicID")+"/proofs", http.StatusSeeOther)
	})(w, r)
}

// ProofDownload serves GET /proofs/{publicID}: management/designer
// attachment download. Unknown, other-branch and no-permission are
// the identical generic 404 (the uploads convention).
func (s *Server) ProofDownload(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		notFound := func() { http.Error(w, "الملف غير موجود", http.StatusNotFound) }
		proof, err := uc.st.ProofByPublicID(r.Context(), r.PathValue("publicID"))
		if errors.Is(err, store.ErrProofNotFound) {
			notFound()
			return
		}
		if err != nil {
			log.Printf("proof lookup: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		sc, ok := sessionBranchScope(w, r, uc.sqldb)
		if !ok {
			return
		}
		if !sc.CrossBranch && proof.BranchID != sc.BranchID {
			notFound()
			return
		}
		allowed, err := auth.HasPermission(uc.sqldb, UserFromContext(r), "designer", "view")
		if err != nil {
			log.Printf("designer.view check: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !allowed {
			notFound()
			return
		}
		serveStoredFile(w, uc.dir, proof.FilePath, proof.PublicID)
	})(w, r)
}

type workTicketPage struct {
	OrderPublicID string
	// JobCode is the floor-scan code printed on the ticket (Task
	// F9): JOB-<public_id>, the Code 128 payload as text until a
	// barcode encoder is vendored (see internal/barcode).
	JobCode string
	// Blocked renders the styled hard-block page (no approved
	// latest proof): the Arabic reason + a way forward, and no
	// ticket content at all.
	Blocked       bool
	Message       string
	InvoiceNumber string
	CustomerName  string
	Stage         string
	DueDate       string
	ProofVersion  int
}

// WorkTicketPage serves GET /work-orders/{publicID}/ticket
// (tracking.view + branch scope; other-branch = 404 like unknown,
// decided before the proof state is revealed). Without an approved
// latest proof it is a hard 422 block — a styled page with the
// reason and onward links, and no ticket content at all.
func (s *Server) WorkTicketPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, uc.sqldb, "tracking", "view", "مش مسموح لك تشوف تذاكر الشغل") {
			return
		}
		// Branch scope first: other-branch reads as unknown, before
		// the proof state is revealed.
		if _, ok := s.loadScopedOrder(w, r, uc); !ok {
			return
		}
		ticket, err := uc.st.WorkTicket(r.Context(), r.PathValue("publicID"))
		if errors.Is(err, store.ErrNoApprovedProof) {
			// Genuinely blocked (no approved latest proof) — but a
			// styled page inside the app shell with the reason and
			// links onward, never a bare text line (owner report:
			// black/blocked screen). Status stays 422 and no ticket
			// content renders.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = workTicketTemplate.Execute(w, workTicketPage{
				OrderPublicID: r.PathValue("publicID"),
				Blocked:       true,
				Message:       store.ErrNoApprovedProof.Error(),
			})
			return
		}
		if err != nil {
			log.Printf("work ticket: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = workTicketTemplate.Execute(w, workTicketPage{
			OrderPublicID: ticket.OrderPublicID,
			JobCode:       barcode.JobCode(ticket.OrderPublicID),
			InvoiceNumber: ticket.InvoiceNumber,
			CustomerName:  ticket.CustomerName,
			Stage:         ticket.Stage,
			DueDate:       ticket.DueDate,
			ProofVersion:  ticket.ProofVersion,
		})
	})(w, r)
}

// portalCSRFToken returns the token the portal decide form must
// carry and ensures the double-submit cookie exists: the session
// token when a staff session is present in this browser (that is
// what RequireCSRF will expect), else the pf_csrf cookie value
// (reused when present, minted when absent — the login pattern, so
// an already-rendered form is never invalidated).
func (s *Server) portalCSRFToken(w http.ResponseWriter, r *http.Request) string {
	if tok, err := s.sessionCSRFToken(r); err == nil && tok != "" {
		return tok
	}
	if c, err := r.Cookie(auth.CSRFCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	tok, err := auth.NewCSRFToken()
	if err != nil {
		return ""
	}
	setCSRFCookie(w, r, tok)
	return tok
}

// PortalProofDownload serves GET /p/{token}/proofs/{publicID}: the
// customer's own proof file as an attachment. Foreign,
// out-of-branch and unknown are the generic portal 404.
func (s *Server) PortalProofDownload(w http.ResponseWriter, r *http.Request) {
	st, tok, cust, dir, _, ok := s.resolvePortalToken(w, r)
	if !ok {
		return
	}
	proof, err := st.PortalProofFile(r.Context(), cust.ID, tok.BranchID, r.PathValue("publicID"))
	if errors.Is(err, store.ErrProofNotFound) {
		portalNotFound(w)
		return
	}
	if err != nil {
		log.Printf("portal proof file: %v", err)
		portalNotFound(w)
		return
	}
	setPortalHeaders(w)
	serveStoredFile(w, dir, proof.FilePath, proof.PublicID)
}

// PortalProofDecide serves POST /p/{token}/proofs/{publicID}/decide
// (decision=approve|reject, note). CSRF is enforced by the
// router-wide RequireCSRF and re-checked inline (defence in depth,
// the handlers' convention). Foreign/out-of-branch/unknown proof =
// generic portal 404; reject without note = 422; already decided =
// 409; success = 303 back to the portal page.
func (s *Server) PortalProofDecide(w http.ResponseWriter, r *http.Request) {
	st, tok, cust, _, slug, ok := s.resolvePortalToken(w, r)
	if !ok {
		return
	}
	expected, err := s.expectedCSRFToken(r)
	if err != nil {
		log.Printf("portal decide csrf resolve: %v", err)
		portalNotFound(w)
		return
	}
	if !auth.ValidateCSRF(expected, r.FormValue(auth.CSRFFormField)) {
		renderForbidden403(w)
		return
	}
	var approved bool
	switch r.FormValue("decision") {
	case "approve":
		approved = true
	case "reject":
		approved = false
	default:
		http.Error(w, "اختار اعتماد أو رفض", http.StatusUnprocessableEntity)
		return
	}
	proof, err := st.DecideProof(r.Context(), cust.ID, tok.BranchID,
		r.PathValue("publicID"), approved, r.FormValue("note"), time.Now())
	switch {
	case err == nil:
		// Publish the stage move to live views exactly like a
		// workshop transition (approval advances تصميم→طباعة);
		// a rejection changes no stage and publishes nothing.
		if approved && proof.OrderPublicID != "" && proof.OrderStage != "" {
			s.liveHub().Publish(slug, live.Event{
				OrderPublicID: proof.OrderPublicID,
				Stage:         proof.OrderStage,
				At:            time.Now().UTC().Format(time.RFC3339),
			})
		}
		setPortalHeaders(w)
		http.Redirect(w, r, "/p/"+r.PathValue("token"), http.StatusSeeOther)
	case errors.Is(err, store.ErrProofNotFound):
		portalNotFound(w)
	case errors.Is(err, store.ErrProofNoteRequired):
		http.Error(w, store.ErrProofNoteRequired.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, store.ErrValidation):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, store.ErrProofAlreadyDecided):
		http.Error(w, store.ErrProofAlreadyDecided.Error(), http.StatusConflict)
	default:
		log.Printf("portal decide proof: %v", err)
		portalNotFound(w)
	}
}
