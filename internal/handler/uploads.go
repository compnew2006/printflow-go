// Die-cut + catalog-photo uploads (Stage 8, Task 35).
//
// Endpoints:
//   - GET  /work-orders/{publicID}/die-cut   files page (list + form)
//   - POST /work-orders/{publicID}/die-cut   upload a die-cut file
//   - GET  /catalog/papers                   catalog page (add/edit + photo forms)
//   - POST /catalog/papers                   add a catalog paper
//   - POST /catalog/papers/{publicID}/edit   edit price/stock
//   - POST /catalog/papers/{publicID}/photo  upload a paper photo
//   - GET  /uploads/{publicID}               authenticated download
//   - POST /uploads/{publicID}/delete        delete (confirm=1)
//
// Permission keys are the catalogue's real ones (Task 32 — the plan's
// "workorders.edit" does not exist in the catalogue): die-cut
// upload/delete use invoices.create (the same key that adds lines to
// the order's invoice; the file links to order + invoice), die-cut
// download and the files page use tracking.view (every order-facing
// role holds it), and catalog photos use inventory.view (the
// catalogue's catalog/stock screen key — this task is its first real
// surface). The catalog has no products table; papers are its items,
// so the "product photo" target is a catalog paper.
//
// Upload pipeline, in order, nothing written before its step passes:
// limits.CheckFileSize (effective cap = min(plan endpoint cap 10 MB,
// tenant max_file_bytes)) → bounded read → upload.ValidateBytes
// (allowlist + magic bytes; photos additionally images-only) →
// upload.SanitizeSVG for .svg → limits.CheckStorage against the real
// bytes in the tenant uploads dir (delete frees quota because usage
// is measured from disk, never a counter) → upload.Store (random
// name) → link row + activity log in one transaction. Any failure
// after Store removes the stored file; failures before Store write
// nothing. UploadError/LimitError answer 422 with their Arabic
// message; anything else is a generic 500.
//
// Serving is by upload public_id only — the stored filename never
// appears in a URL or page, so files cannot be guessed or enumerated.
// Downloads are always Content-Disposition: attachment with nosniff
// and the allowlist Content-Type; a user SVG is never inlined or
// embedded in a page. Unknown, other-tenant, other-branch (without
// branches.cross) and no-permission downloads/deletes all return the
// identical generic 404, so existence is never leaked.
package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/pdfready"
	"printflow-go/internal/storage"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
	"printflow-go/internal/upload"
)

var (
	dieCutTemplate  = template.Must(template.New("diecut").Parse(templates.DieCutHTML))
	catalogTemplate = template.Must(template.New("catalog").Parse(templates.CatalogHTML))
)

// dieCutMaxBytes is the plan's endpoint cap for uploads (10 MB). The
// effective per-file cap is min(this, tenant max_file_bytes) — a
// tenant plan may allow 20 MB files generally, but these endpoints
// never take more than 10 MB; a smaller tenant limit wins.
const dieCutMaxBytes = 10 << 20

// uploadRefusal is a pipeline refusal carrying its HTTP status and
// the Arabic message to show. 422 for upload/limit refusals, 500
// (generic message only) for internal failures.
type uploadRefusal struct {
	status  int
	message string
}

func refusal422(msg string) *uploadRefusal {
	return &uploadRefusal{status: http.StatusUnprocessableEntity, message: msg}
}

func refusal500() *uploadRefusal {
	return &uploadRefusal{status: http.StatusInternalServerError, message: "حصلت مشكلة من عندنا — حاول تاني بعد شوية"}
}

// uploadContext is everything an upload endpoint needs for the
// session's tenant: store, tenant DB (permission rows), effective
// limits, and the tenant uploads directory.
type uploadContext struct {
	st    *store.Store
	sqldb *sql.DB
	lim   limits.Limits
	dir   string
}

// resolveUploadContext builds the uploadContext from the session
// only: slug → tenant id → limits.For → uploads dir beside the tenant
// DB (slug re-validated before it becomes a path component, reviewer
// M2). A super-admin session is errSystemSession. Legacy single-DB
// mode uses the default-plan limits and Server.UploadsDir.
func (s *Server) resolveUploadContext(r *http.Request) (uploadContext, error) {
	if s.Reg == nil {
		if s.UploadsDir == "" {
			return uploadContext{}, errors.New("uploads directory not configured for legacy mode")
		}
		return uploadContext{
			st: store.NewStore(s.DB, legacyLimits), sqldb: s.DB,
			lim: legacyLimits, dir: s.UploadsDir,
		}, nil
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return uploadContext{}, errors.New("no session cookie")
	}
	tenantDB, slug, err := s.Reg.SessionDB(c.Value)
	if err != nil {
		return uploadContext{}, err
	}
	if tenantDB == nil {
		return uploadContext{}, errors.New("no live session")
	}
	if slug == "system" {
		return uploadContext{}, errSystemSession
	}
	var tenantID int64
	if err := s.Reg.SystemDB().QueryRow(
		"SELECT id FROM tenants WHERE slug = ?", slug,
	).Scan(&tenantID); err != nil {
		return uploadContext{}, fmt.Errorf("look up tenant %q: %w", slug, err)
	}
	lim, err := limits.For(s.Reg.SystemDB(), tenantID)
	if err != nil {
		return uploadContext{}, err
	}
	dir, err := s.Reg.UploadsDir(slug)
	if err != nil {
		return uploadContext{}, err
	}
	return uploadContext{
		st: store.NewStore(tenantDB, lim), sqldb: tenantDB, lim: lim, dir: dir,
	}, nil
}

// uploadStore resolves the context and writes the error response on
// failure (403 Arabic for a system session, generic 500 otherwise),
// like the other tenant-page store helpers.
func (s *Server) uploadStore(w http.ResponseWriter, r *http.Request) (uploadContext, bool) {
	uc, err := s.resolveUploadContext(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "الصفحة دي للمطبعات بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return uploadContext{}, false
	}
	if err != nil {
		log.Printf("upload context: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return uploadContext{}, false
	}
	return uc, true
}

// parseUploadMultipart parses the multipart body defensively (the
// router-wide RequireCSRF already parsed it — Task 27's fix, with a
// 1 MB maxMemory so large parts spill to temp files — so this is a
// no-op then; it keeps the handler protected if the middleware is
// ever unwired) and checks the inline CSRF token, exactly like the
// attendance stub. The body cap matches RequireCSRF's 32 MB; the real
// per-file cap is enforced by CheckFileSize in the pipeline. Temp
// file cleanup is owned by RequireCSRF (deferred there, after the
// handler returns); callers also defer r.MultipartForm.RemoveAll()
// as belt-and-braces for the unwired case — either way it runs only
// after the file part has been consumed.
func (s *Server) parseUploadMultipart(w http.ResponseWriter, r *http.Request) bool {
	if r.MultipartForm == nil {
		r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
		if err := r.ParseMultipartForm(1 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
			renderForbidden403(w)
			return false
		}
	}
	return s.checkCustomerCSRF(w, r)
}

// receivedFile is one file that passed the upload pipeline and is
// stored on disk under its random StoredName.
type receivedFile struct {
	StoredName   string
	OriginalName string
	Ext          string
	SizeBytes    int64
	// Data is the file bytes as stored (post SVG sanitising),
	// already fully in memory under the 10 MiB endpoint cap.
	// Never persisted as-is.
	Data []byte
	// Readiness is the warning-only pdfready summary for .pdf/.ai
	// proof uploads ("" otherwise), computed in receiveFile from
	// Data BEFORE uploadMu is taken — the scan must never run
	// inside the lock that serialises quota/store/persist.
	Readiness string
}

// receiveUpload runs the upload pipeline for one multipart "file"
// part and, on success, returns the created link row. link carries
// the kind + target ids + branch + creator; the pipeline fills the
// stored name, original name, ext and size.
func (s *Server) receiveUpload(r *http.Request, uc uploadContext, link store.Upload) (store.Upload, *uploadRefusal) {
	var created store.Upload
	_, refusal := s.receiveFile(r, uc, link.Kind == store.UploadKindPhoto, false, func(f receivedFile) error {
		link.StoredName = f.StoredName
		link.OriginalName = f.OriginalName
		link.Ext = f.Ext
		link.SizeBytes = f.SizeBytes
		var err error
		created, err = uc.st.CreateUpload(r.Context(), link)
		return err
	})
	return created, refusal
}

// receiveFile is the shared upload pipeline (Task 35, reused by
// proof uploads in Task F2): size cap, bounded read, allowlist +
// magic bytes (imagesOnly additionally restricts to JPG/PNG), SVG
// sanitising, storage quota, random-name store, then persist(f) for
// the caller's row insert — quota/store/persist under uploadMu so
// concurrent uploads cannot both pass against the same free space.
// Any failure after Store removes the stored file (no orphans);
// failures before Store write nothing.
//
// checkReadiness (proof uploads) runs the warning-only pdfready
// scan over the bytes already in memory BEFORE uploadMu is taken:
// the scan is pure CPU over attacker-controlled bytes and must not
// serialise unrelated uploads behind the quota lock. pdfready.Check
// never fails (it recovers its own panics into a «تعذّر فحص»
// warning), and because it runs before Store, even a hypothetical
// failure could not orphan a stored file.
func (s *Server) receiveFile(r *http.Request, uc uploadContext, imagesOnly, checkReadiness bool, persist func(receivedFile) error) (receivedFile, *uploadRefusal) {
	file, header, err := r.FormFile("file")
	if err != nil {
		return receivedFile{}, refusal422("اختار ملف الأول وبعدين ارفعه")
	}
	defer file.Close()

	// Effective cap: min(plan endpoint cap 10 MB, tenant limit).
	effective := int64(dieCutMaxBytes)
	if uc.lim.MaxFileBytes > 0 && uc.lim.MaxFileBytes < effective {
		effective = uc.lim.MaxFileBytes
	}
	lim := uc.lim
	lim.MaxFileBytes = effective
	if err := limits.CheckFileSize(header.Size, lim); err != nil {
		return receivedFile{}, refusal422(err.Error())
	}
	// Bounded read: one byte past the cap proves oversize even if the
	// multipart header understated the size.
	data, err := io.ReadAll(io.LimitReader(file, effective+1))
	if err != nil {
		log.Printf("upload read: %v", err)
		return receivedFile{}, refusal500()
	}
	if int64(len(data)) > effective {
		if err := limits.CheckFileSize(int64(len(data)), lim); err != nil {
			return receivedFile{}, refusal422(err.Error())
		}
		return receivedFile{}, refusal422("حجم الملف أكبر من الحد الأقصى المسموح — صغّر الملف وحاول تاني")
	}
	ext, err := upload.ValidateBytes(data, header.Filename, effective)
	if err != nil {
		if upload.IsUploadError(err) {
			return receivedFile{}, refusal422(err.Error())
		}
		log.Printf("upload validate: %v", err)
		return receivedFile{}, refusal500()
	}
	if imagesOnly && ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
		return receivedFile{}, refusal422("صورة المنتج لازم تكون JPG أو PNG بس")
	}
	if ext == ".svg" {
		clean, err := upload.SanitizeSVG(data)
		if err != nil {
			if upload.IsUploadError(err) {
				return receivedFile{}, refusal422(err.Error())
			}
			log.Printf("upload sanitize svg: %v", err)
			return receivedFile{}, refusal500()
		}
		data = clean
	}

	// Warning-only print-readiness («جاهزية طباعة») for PDF-based
	// proofs, computed here — data already in memory, lock not yet
	// taken. An unreadable file stores «تعذّر فحص جاهزية الطباعة»
	// and the upload proceeds; approval is never blocked by it.
	readiness := ""
	if checkReadiness && (ext == ".pdf" || ext == ".ai") {
		readiness = pdfready.Check(data).Summary
	}

	// Quota check + store + row insert under one lock: usage is real
	// disk bytes, and two concurrent uploads must not both pass
	// against the same free space.
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if err := limits.CheckStorage(uc.dir, int64(len(data)), uc.lim); err != nil {
		if limits.IsLimitError(err) {
			return receivedFile{}, refusal422(err.Error())
		}
		log.Printf("upload storage check: %v", err)
		return receivedFile{}, refusal500()
	}
	storedName, err := upload.Store(uc.dir, data, ext)
	if err != nil {
		if upload.IsUploadError(err) {
			return receivedFile{}, refusal422(err.Error())
		}
		log.Printf("upload store: %v", err)
		return receivedFile{}, refusal500()
	}
	f := receivedFile{
		StoredName:   storedName,
		OriginalName: sanitiseOriginalName(header.Filename),
		Ext:          ext,
		SizeBytes:    int64(len(data)),
		Data:         data,
		Readiness:    readiness,
	}
	if err := persist(f); err != nil {
		// No orphans: the row failed, so the file goes too.
		if rmErr := os.Remove(filepath.Join(uc.dir, storedName)); rmErr != nil {
			log.Printf("upload orphan cleanup %s: %v", storedName, rmErr)
		}
		log.Printf("upload create row: %v", err)
		return receivedFile{}, refusal500()
	}
	return f, nil
}

// sanitiseOriginalName reduces a user-supplied filename to a display
// string: basename only (both separator styles), no control
// characters, capped length. It is never used as a path.
func sanitiseOriginalName(name string) string {
	name = strings.ReplaceAll(name, `\`, "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "ملف"
	}
	if utf8.RuneCountInString(name) > 120 {
		name = string([]rune(name)[:120])
	}
	return name
}

// uploadRow is one file in a list: display name + download/delete by
// public_id. The stored name is deliberately absent.
type uploadRow struct {
	PublicID     string
	OriginalName string
	Ext          string
	SizeLabel    string
	CreatedAt    string
	ReturnTo     string
	CanDelete    bool
}

func toUploadRows(uploads []store.Upload, returnTo string, canDelete bool) []uploadRow {
	rows := make([]uploadRow, 0, len(uploads))
	for _, up := range uploads {
		rows = append(rows, uploadRow{
			PublicID:     up.PublicID,
			OriginalName: up.OriginalName,
			Ext:          up.Ext,
			SizeLabel:    storage.FormatBytes(up.SizeBytes),
			CreatedAt:    formatInvoiceDate(up.CreatedAt),
			ReturnTo:     returnTo,
			CanDelete:    canDelete,
		})
	}
	return rows
}

type dieCutPage struct {
	Error         string
	OrderPublicID string
	Files         []uploadRow
	CanUpload     bool
	CSRFToken     string
}

// loadScopedOrder resolves the {publicID} work order inside the
// caller's branch scope. Unknown and other-branch (without
// branches.cross) are the identical 404 — the tracking convention.
func (s *Server) loadScopedOrder(w http.ResponseWriter, r *http.Request, uc uploadContext) (store.OrderRef, bool) {
	ref, err := uc.st.OrderRefByPublicID(r.Context(), r.PathValue("publicID"))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "أمر الشغل غير موجود", http.StatusNotFound)
		return store.OrderRef{}, false
	}
	if err != nil {
		log.Printf("order lookup for upload: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return store.OrderRef{}, false
	}
	sc, ok := sessionBranchScope(w, r, uc.sqldb)
	if !ok {
		return store.OrderRef{}, false
	}
	if !sc.CrossBranch && ref.BranchID != sc.BranchID {
		http.Error(w, "أمر الشغل غير موجود", http.StatusNotFound)
		return store.OrderRef{}, false
	}
	return ref, true
}

func (s *Server) renderDieCut(w http.ResponseWriter, r *http.Request, uc uploadContext, orderPublicID string, ref store.OrderRef, status int, errMsg string) {
	user := UserFromContext(r)
	files, err := uc.st.ListUploadsForOrder(r.Context(), ref.ID)
	if err != nil {
		log.Printf("list die-cut files: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	canUpload, err := auth.HasPermission(uc.sqldb, user, "invoices", "create")
	if err != nil {
		log.Printf("invoices.create check: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page := dieCutPage{
		Error:         errMsg,
		OrderPublicID: orderPublicID,
		Files:         toUploadRows(files, dieCutPath(orderPublicID), canUpload),
		CanUpload:     canUpload,
		CSRFToken:     token,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = dieCutTemplate.Execute(w, page)
}

// DieCutFilesPage serves GET /work-orders/{publicID}/die-cut: the
// order's die-cut files with download/delete and the upload form
// (tracking.view; the form and delete buttons need invoices.create).
func (s *Server) DieCutFilesPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, uc.sqldb, "tracking", "view", "مش مسموح لك تشوف ملفات أوامر الشغل") {
			return
		}
		ref, ok := s.loadScopedOrder(w, r, uc)
		if !ok {
			return
		}
		s.renderDieCut(w, r, uc, r.PathValue("publicID"), ref, http.StatusOK, "")
	})(w, r)
}

// DieCutUpload serves POST /work-orders/{publicID}/die-cut
// (multipart, CSRF, invoices.create, branch-scoped order).
func (s *Server) DieCutUpload(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.parseUploadMultipart(w, r) {
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		// Permission before resolving the order, so existence is not
		// probed by a user who may not upload (customers pattern).
		if !requirePermission(w, r, uc.sqldb, "invoices", "create", "مش مسموح لك ترفع ملفات قص") {
			return
		}
		ref, ok := s.loadScopedOrder(w, r, uc)
		if !ok {
			return
		}
		_, refusal := s.receiveUpload(r, uc, store.Upload{
			Kind:      store.UploadKindDieCut,
			OrderID:   ref.ID,
			InvoiceID: ref.InvoiceID,
			BranchID:  ref.BranchID,
			CreatedBy: user.ID,
		})
		if refusal != nil {
			s.renderDieCut(w, r, uc, r.PathValue("publicID"), ref, refusal.status, refusal.message)
			return
		}
		http.Redirect(w, r, dieCutPath(r.PathValue("publicID")), http.StatusSeeOther)
	})(w, r)
}

type catalogPaperRow struct {
	PublicID string
	Kind     string
	GSM      int
	WidthMM  int
	HeightMM int
	// PricePerSheet is the EGP display string ("6.50") — it prefills
	// the edit form, whose POST parses it back via parseMoneyEGP.
	PricePerSheet string
	StockSheets   int
	// BranchStock is the session branch's real balance; it prefills
	// the edit form (whose stock field sets that branch), while
	// StockSheets is the all-branches display total.
	BranchStock int
	// Unit/UnitLabel/MinStock: counting unit + low-stock
	// threshold (053); LowStock flags branch balance at/below it.
	Unit      string
	UnitLabel string
	MinStock  int
	LowStock  bool
	Photos    []uploadRow
}

type stockMovementRow struct {
	PaperLabel   string
	KindLabel    string
	Delta        int
	UnitLabel    string
	BalanceAfter int
	Reason       string
	CreatedAt    string
}

type unitOption struct {
	Value string
	Label string
}

type catalogPage struct {
	Error          string
	Papers         []catalogPaperRow
	Units          []unitOption
	StockMovements []stockMovementRow
	CSRFToken      string
}

func (s *Server) renderCatalog(w http.ResponseWriter, r *http.Request, uc uploadContext, status int, errMsg string) {
	sc, ok := sessionBranchScope(w, r, uc.sqldb)
	if !ok {
		return
	}
	papers, err := uc.st.ListPapers(r.Context())
	if err != nil {
		log.Printf("list papers for catalog: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	token, err := s.sessionCSRFToken(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// One query for every paper's photos, grouped here (newest first
	// within each paper, as ListPhotoUploads orders by id DESC);
	// branch scoping applies during grouping.
	allPhotos, err := uc.st.ListPhotoUploads(r.Context())
	if err != nil {
		log.Printf("list paper photos: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	photosByPaper := make(map[int64][]store.Upload, len(papers))
	for _, ph := range allPhotos {
		if !sc.CrossBranch && ph.BranchID != sc.BranchID {
			continue
		}
		photosByPaper[ph.PaperID] = append(photosByPaper[ph.PaperID], ph)
	}
	branchStock := make(map[int64]int, len(papers))
	stockRows, err := uc.sqldb.QueryContext(r.Context(),
		`SELECT paper_id, qty FROM branch_stock WHERE branch_id = ?`, sc.BranchID)
	if err != nil {
		log.Printf("list branch stock for catalog: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	for stockRows.Next() {
		var paperID int64
		var qty int
		if err := stockRows.Scan(&paperID, &qty); err != nil {
			stockRows.Close()
			log.Printf("scan branch stock for catalog: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		branchStock[paperID] = qty
	}
	stockRows.Close()
	if err := stockRows.Err(); err != nil {
		log.Printf("list branch stock for catalog: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	page := catalogPage{Error: errMsg, CSRFToken: token}
	for _, u := range store.PaperUnits {
		page.Units = append(page.Units, unitOption{Value: u, Label: store.UnitLabel(u)})
	}
	for _, p := range papers {
		page.Papers = append(page.Papers, catalogPaperRow{
			PublicID: p.PublicID, Kind: p.Kind, GSM: p.GSM,
			WidthMM: p.WidthMM, HeightMM: p.HeightMM,
			PricePerSheet: p.PricePerSheet.String(), StockSheets: p.StockSheets,
			BranchStock: branchStock[p.ID],
			Unit:        p.Unit, UnitLabel: store.UnitLabel(p.Unit), MinStock: p.MinStock,
			LowStock: p.MinStock > 0 && branchStock[p.ID] <= p.MinStock,
			Photos:   toUploadRows(photosByPaper[p.ID], "/catalog/papers", true),
		})
	}
	// Stock ledger (053), branch-scoped like the balances above.
	moves, _, err := uc.st.ListStockMovements(r.Context(), sc, 50, 0)
	if err != nil {
		log.Printf("list stock movements for catalog: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	for _, m := range moves {
		page.StockMovements = append(page.StockMovements, stockMovementRow{
			PaperLabel: m.PaperLabel, KindLabel: store.StockMovementKindLabel(m.Kind),
			Delta: m.Delta, UnitLabel: store.UnitLabel(m.Unit),
			BalanceAfter: m.BalanceAfter, Reason: m.Reason,
			CreatedAt: formatInvoiceDate(m.CreatedAt),
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = catalogTemplate.Execute(w, page)
}

// CatalogPapersPage serves GET /catalog/papers: the paper catalog
// with the add-paper form, each paper's price/stock edit form, and
// its photos + photo upload form (inventory.view). The setup
// checklist's «ضيف خامة (ورق) في الكتالوج» step links here — before
// the add form existed a fresh tenant could never create a paper
// from the UI, so offset pricing had nothing to select.
func (s *Server) CatalogPapersPage(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, uc.sqldb, "inventory", "view", "مش مسموح لك تشوف كتالوج الخامات") {
			return
		}
		s.renderCatalog(w, r, uc, http.StatusOK, "")
	})(w, r)
}

// parseCMtoMM parses a sheet dimension typed in centimetres ("70",
// "70.5") into whole millimetres, exactly — string arithmetic, never
// a float. One decimal place is the finest exact step (0.1cm = 1mm);
// anything finer, signed, or over 1000cm is refused rather than
// silently rounded into a different sheet size.
func parseCMtoMM(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	whole, frac, hasFrac := strings.Cut(raw, ".")
	if whole == "" || len(whole) > 4 || !allDigits(whole) {
		return 0, false
	}
	cm, err := strconv.Atoi(whole)
	if err != nil || cm > 1000 {
		return 0, false
	}
	mm := cm * 10
	if hasFrac {
		if len(frac) != 1 || !allDigits(frac) {
			return 0, false
		}
		mm += int(frac[0] - '0')
	}
	if mm <= 0 {
		return 0, false
	}
	return mm, true
}

// paperPriceStockFields parses the price/stock pair shared by the
// create and edit forms. Empty stock means 0 (a fresh paper often
// starts with none counted yet); price is required money.
func paperPriceStockFields(r *http.Request) (price money.Piaster, stock int, msg string) {
	amount, m := moneyField(r, "price_per_sheet", "سعر الفرخ")
	if m != "" {
		return 0, 0, m
	}
	if strings.TrimSpace(r.FormValue("stock_sheets")) != "" {
		n, m := intField(r, "stock_sheets", "المخزون (فرخ)", 0, 10_000_000)
		if m != "" {
			return 0, 0, m
		}
		stock = n
	}
	return amount, stock, ""
}

// CatalogPaperCreate serves POST /catalog/papers: add one catalog
// paper (kind, gsm, sheet size in cm stored as mm, price/sheet,
// stock sheets). Same gate as the page itself (inventory.view — the
// catalogue has no separate inventory edit switch) plus CSRF. A
// duplicate identity is a 422 Arabic message pointing at the edit
// form, never a second row at another price (audit B5).
func (s *Server) CatalogPaperCreate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, uc.sqldb, "inventory", "view", "مش مسموح لك تضيف خامات للكتالوج") {
			return
		}
		kind := strings.TrimSpace(r.FormValue("kind"))
		if kind == "" || utf8.RuneCountInString(kind) > 100 {
			s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity,
				"اكتب نوع الورق (زي كوشيه أو دوبلكس) في حدود 100 حرف")
			return
		}
		gsm, msg := intField(r, "gsm", "جرام الورق", 1, 10_000)
		if msg != "" {
			s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, msg)
			return
		}
		widthMM, okW := parseCMtoMM(r.FormValue("width_cm"))
		heightMM, okH := parseCMtoMM(r.FormValue("height_cm"))
		if !okW || !okH {
			s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity,
				"مقاس الفرخ لازم يكون بالسم أكبر من صفر — زي 70×100 أو 70.5×100")
			return
		}
		price, stock, msg := paperPriceStockFields(r)
		if msg != "" {
			s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, msg)
			return
		}
		minStock := 0
		if strings.TrimSpace(r.FormValue("min_stock")) != "" {
			n, m := intField(r, "min_stock", "حد التنبيه للمخزون", 0, 10_000_000)
			if m != "" {
				s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, m)
				return
			}
			minStock = n
		}
		err := uc.st.AddPaperWithBranchStock(r.Context(), store.Paper{
			Kind: kind, GSM: gsm, WidthMM: widthMM, HeightMM: heightMM,
			PricePerSheet: price, StockSheets: stock,
			Unit: strings.TrimSpace(r.FormValue("unit")), MinStock: minStock,
		}, sessionBranchID(user))
		if errors.Is(err, store.ErrPaperDuplicate) {
			s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity,
				"الصنف ده موجود أصلًا في الكتالوج (نفس النوع والجرام والمقاس) — عدّل سعره أو مخزونه من تحت بدل ما تضيفه تاني")
			return
		}
		if errors.Is(err, store.ErrValidation) {
			s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if err != nil {
			log.Printf("create catalog paper: %v", err)
			s.renderCatalog(w, r, uc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية")
			return
		}
		http.Redirect(w, r, "/catalog/papers", http.StatusSeeOther)
	})(w, r)
}

// CatalogPaperUpdate serves POST /catalog/papers/{publicID}/edit:
// edit one paper's price per sheet and stock total (identity fields
// stay fixed — see store.UpdatePaper). Same gate as the page
// (inventory.view) plus CSRF; unknown paper is 404.
func (s *Server) CatalogPaperUpdate(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, uc.sqldb, "inventory", "view", "مش مسموح لك تعدّل خامات الكتالوج") {
			return
		}
		price, stock, msg := paperPriceStockFields(r)
		if msg != "" {
			s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, msg)
			return
		}
		if unit := strings.TrimSpace(r.FormValue("unit")); unit != "" {
			minStock := 0
			if strings.TrimSpace(r.FormValue("min_stock")) != "" {
				n, m := intField(r, "min_stock", "حد التنبيه للمخزون", 0, 10_000_000)
				if m != "" {
					s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, m)
					return
				}
				minStock = n
			}
			if err := uc.st.SetPaperUnitMinStock(r.Context(), r.PathValue("publicID"), unit, minStock); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					http.Error(w, "الصنف غير موجود في الكتالوج", http.StatusNotFound)
					return
				}
				if errors.Is(err, store.ErrValidation) {
					s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, err.Error())
					return
				}
				log.Printf("update catalog paper unit: %v", err)
				s.renderCatalog(w, r, uc, http.StatusInternalServerError,
					"حصلت مشكلة من عندنا — حاول تاني بعد شوية")
				return
			}
		}
		err := uc.st.UpdatePaper(r.Context(), r.PathValue("publicID"), price, stock, sessionBranchID(user))
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "الصنف غير موجود في الكتالوج", http.StatusNotFound)
			return
		}
		if errors.Is(err, store.ErrValidation) {
			s.renderCatalog(w, r, uc, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if err != nil {
			log.Printf("update catalog paper: %v", err)
			s.renderCatalog(w, r, uc, http.StatusInternalServerError,
				"حصلت مشكلة من عندنا — حاول تاني بعد شوية")
			return
		}
		http.Redirect(w, r, "/catalog/papers", http.StatusSeeOther)
	})(w, r)
}

// PaperPhotoUpload serves POST /catalog/papers/{publicID}/photo
// (multipart, CSRF, inventory.view, images only).
func (s *Server) PaperPhotoUpload(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.parseUploadMultipart(w, r) {
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		if !requirePermission(w, r, uc.sqldb, "inventory", "view", "مش مسموح لك ترفع صور للكتالوج") {
			return
		}
		paper, err := uc.st.PaperByPublicID(r.Context(), r.PathValue("publicID"))
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "الصنف غير موجود في الكتالوج", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("paper lookup for photo: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		_, refusal := s.receiveUpload(r, uc, store.Upload{
			Kind:      store.UploadKindPhoto,
			PaperID:   paper.ID,
			BranchID:  sessionBranchID(user),
			CreatedBy: user.ID,
		})
		if refusal != nil {
			s.renderCatalog(w, r, uc, refusal.status, refusal.message)
			return
		}
		http.Redirect(w, r, "/catalog/papers", http.StatusSeeOther)
	})(w, r)
}

// storedNamePattern is the exact shape upload.Store writes: 16 random
// bytes hex + allowlisted extension. A row whose stored_name does not
// match (tampered/imported) is never turned into a path.
var storedNamePattern = regexp.MustCompile(`^[0-9a-f]{32}\.(svg|pdf|ai|jpg|jpeg|png)$`)

// loadServableUpload resolves {publicID} to an upload the caller may
// access for the given operation ("download" or "delete"), writing
// the identical generic 404 for unknown / other-branch /
// no-permission so existence is never leaked. Permission by kind:
// die-cut download tracking.view, die-cut delete invoices.create,
// photo download/delete inventory.view.
func (s *Server) loadServableUpload(w http.ResponseWriter, r *http.Request, uc uploadContext, operation string) (store.Upload, bool) {
	notFound := func() (store.Upload, bool) {
		http.Error(w, "الملف غير موجود", http.StatusNotFound)
		return store.Upload{}, false
	}
	up, err := uc.st.UploadByPublicID(r.Context(), r.PathValue("publicID"))
	if errors.Is(err, store.ErrUploadNotFound) {
		return notFound()
	}
	if err != nil {
		log.Printf("upload lookup: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return store.Upload{}, false
	}
	sc, ok := sessionBranchScope(w, r, uc.sqldb)
	if !ok {
		return store.Upload{}, false
	}
	if !sc.CrossBranch && up.BranchID != sc.BranchID {
		return notFound()
	}
	screen, op := "inventory", "view"
	if up.Kind == store.UploadKindDieCut {
		if operation == "delete" {
			screen, op = "invoices", "create"
		} else {
			screen, op = "tracking", "view"
		}
	}
	allowed, err := auth.HasPermission(uc.sqldb, UserFromContext(r), screen, op)
	if err != nil {
		log.Printf("upload permission check %s.%s: %v", screen, op, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return store.Upload{}, false
	}
	if !allowed {
		return notFound()
	}
	if !storedNamePattern.MatchString(up.StoredName) {
		log.Printf("upload %s has malformed stored_name, refusing to serve", up.PublicID)
		return notFound()
	}
	return up, true
}

// UploadDownload serves GET /uploads/{publicID}: authenticated,
// permission- and branch-scoped attachment download. Never inline,
// never executed, stored name never in the URL.
func (s *Server) UploadDownload(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		up, ok := s.loadServableUpload(w, r, uc, "download")
		if !ok {
			return
		}
		serveStoredFile(w, uc.dir, up.StoredName, up.PublicID)
	})(w, r)
}

// serveStoredFile streams one stored upload/proof file as an
// attachment. The stored name must match storedNamePattern (the
// exact shape upload.Store writes) and resolve inside dir; anything
// else — tampered row, missing file — is the generic 404. Never
// inline, never executed; the download name is fixed, the user's
// original name never reaches a header. Shared by upload downloads
// (Task 35) and proof downloads (Task F2, management + portal).
func serveStoredFile(w http.ResponseWriter, dir, storedName, publicID string) {
	if dir == "" || !storedNamePattern.MatchString(storedName) {
		http.Error(w, "الملف غير موجود", http.StatusNotFound)
		return
	}
	path := filepath.Join(dir, storedName)
	if filepath.Dir(path) != filepath.Clean(dir) {
		http.Error(w, "الملف غير موجود", http.StatusNotFound)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		// Row without its file (manual disk cleanup): same
		// generic 404, nothing leaked.
		log.Printf("stored file open %s: %v", publicID, err)
		http.Error(w, "الملف غير موجود", http.StatusNotFound)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "الملف غير موجود", http.StatusNotFound)
		return
	}
	// Extension from the pattern-validated stored name, never a
	// stored ext column: a tampered row cannot inject header text.
	ext := filepath.Ext(storedName)
	h := w.Header()
	h.Set("Content-Type", upload.ContentType(ext))
	h.Set("Content-Disposition", `attachment; filename="download`+ext+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

// UploadDelete serves POST /uploads/{publicID}/delete: CSRF,
// permission- and branch-scoped (identical generic 404), confirm=1
// required (the existing delete pattern). The file is removed first,
// then the row + activity log commit; if the row delete fails the
// request can be retried (a missing file is ignored), and quota —
// measured from disk — drops as soon as the file is gone.
func (s *Server) UploadDelete(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r)
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		uc, ok := s.uploadStore(w, r)
		if !ok {
			return
		}
		up, ok := s.loadServableUpload(w, r, uc, "delete")
		if !ok {
			return
		}
		if r.FormValue("confirm") != "1" {
			http.Error(w, "علّم على تأكيد الحذف الأول عشان نمسح الملف", http.StatusUnprocessableEntity)
			return
		}
		path := filepath.Join(uc.dir, up.StoredName)
		if filepath.Dir(path) != filepath.Clean(uc.dir) {
			http.Error(w, "الملف غير موجود", http.StatusNotFound)
			return
		}
		// Same lock as the upload pipeline's quota check + store:
		// a delete racing CheckStorage's DirSize walk would make
		// the walk error on the vanishing file and 500 the upload.
		s.uploadMu.Lock()
		defer s.uploadMu.Unlock()
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.Printf("upload delete file %s: %v", up.PublicID, err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if err := uc.st.DeleteUpload(r.Context(), up, user.ID); err != nil {
			if errors.Is(err, store.ErrUploadNotFound) {
				http.Error(w, "الملف غير موجود", http.StatusNotFound)
				return
			}
			log.Printf("upload delete row: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, safeReturnTo(r.FormValue("return_to")), http.StatusSeeOther)
	})(w, r)
}

// dieCutReturnPattern is the exact shape of the die-cut files page
// path: the middle segment is an order public_id, validated against
// a tight charset (public ids are 24 hex chars; the slightly wider
// [A-Za-z0-9_-] also admits seeded/imported ids) instead of
// blacklist checks — CR/LF, spaces, control characters, slashes,
// dots and backslashes can never match, so nothing user-supplied is
// echoed into a Location header unsanitised.
var dieCutReturnPattern = regexp.MustCompile(`^/work-orders/[A-Za-z0-9_-]{1,64}/die-cut$`)

// dieCutPath builds the die-cut files page path for an order
// public_id, or "/" when the id does not fit the charset above (a
// tampered/imported id must not reach a Location header or a form's
// return_to verbatim).
func dieCutPath(orderPublicID string) string {
	path := "/work-orders/" + orderPublicID + "/die-cut"
	if dieCutReturnPattern.MatchString(path) {
		return path
	}
	return "/"
}

// safeReturnTo validates the delete form's return target against the
// two pages that render delete forms; anything else goes home. No
// open redirect: absolute URLs, protocol-relative and backslash
// forms are all rejected by the exact-shape rules.
func safeReturnTo(v string) string {
	if v == "/catalog/papers" {
		return v
	}
	if dieCutReturnPattern.MatchString(v) {
		return v
	}
	return "/"
}
