// Backup/restore + business export (Stage 10, Task F6).
//
// Endpoints:
//   - GET  /admin/backup        ZIP of the caller's OWN tenant:
//     manifest.json + app.db + uploads/<flat files>
//   - POST /admin/restore       multipart ZIP produced by backup,
//     confirm=1 + CSRF; replaces the caller's own tenant DB+uploads
//   - GET  /export/customers.csv, /export/invoices.csv,
//     /export/all.json          business records only (internal/export)
//
// Permission decisions (plan F6: "super-admin or tenant admin, own
// tenant only"):
//   - Backup/restore: tenant owner/admin only. Management is refused
//     — the ZIP contains the whole tenant DB including password
//     hashes, so it is an owner-level artefact, not a management
//     report. A super-admin session is refused too: the design's P0
//     rule is that a super-admin session opens system.db only and
//     never a tenant file, and "own tenant" for a super-admin is
//     none. The tenant always comes from the session slug, never
//     from the request — no ?slug= can point at another tenant.
//   - Export: the reports-export gates (CanSeePricing +
//     management.pricing.view + reports.export) plus the screen key
//     of the data (customers.view / invoices.view / reports.view),
//     branch-scoped unless branches.cross. Management holds these by
//     default; employee/workshop/designer do not. all.json carries
//     every table, so it additionally requires every screen switch
//     and every operation switch gating an exported table
//     (allJSONOperationGates) — a revoked invoices.view cannot be
//     bypassed through the full export.
//
// Backup consistency (Instinct safety rule): app.db in the ZIP is
// a VACUUM INTO snapshot — a transactionally consistent copy taken
// by SQLite itself, including everything committed in the WAL —
// never a raw copy of the live file (which can miss WAL pages or
// catch a torn write). Sessions are deleted from the snapshot, so
// a backup never carries live session/CSRF material. The snapshot
// and the uploads copy are taken under backupMu+uploadMu so no
// upload/delete interleaves them; ordinary DB writers may continue
// (VACUUM INTO is consistent against them), but an upload created
// in the same second can still land as an orphan file or a row
// whose file is one second newer than the snapshot — the manifest
// states the stop-writers guidance for a backup that must be exact.
//
// Restore safety: nothing live is touched until the uploaded ZIP
// has been fully staged and validated in a temp directory inside
// the tenant dir — entry allowlist (manifest.json, app.db,
// uploads/<flat name>; no traversal, no duplicates, size caps),
// manifest slug == session slug (a foreign tenant's backup is
// rejected), SQLite header, PRAGMA integrity_check +
// foreign_key_check, schema migrations a prefix of the live set
// (unknown/future schema rejected; an older backup is migrated
// forward in staging, live untouched if that fails), at least one
// active owner/admin user (a restore must not lock the tenant
// out), and no session row naming another tenant. After the
// migrate-forward, the staged sqlite_master must equal a freshly
// migrated database's exactly (type/name/tbl_name/sql — a crafted
// extra trigger/view/table or altered definition is refused even
// with a genuine manifest) and every users.role must be a known
// tenant role (no crafted super_admin). Only then, under
// backupMu+uploadMu, the DB file is swapped through the registry
// (old handle checkpointed+closed, pre-restore file kept until the
// uploads swap also lands, rollback on failure) and the uploads
// directory is swapped by rename. Sessions in the restored DB are
// cleared before the swap: everyone logs in again, no revoked
// session is resurrected. The operator guidance — stop other
// users/writers first, restore in a quiet moment — is in the
// manifest and the success message; in-flight handlers holding the
// old DB handle fail closed after the swap instead of writing into
// the replaced file (see tenant.Registry.SwapTenantDB).
//
// Legacy single-DB mode: backup and export work (slug "" in the
// manifest); restore is refused with 501 because there is no
// registry to swap the live handle through — production runs the
// registry, and a half-safe legacy restore is worse than none.
package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
	"printflow-go/internal/export"
	"printflow-go/internal/limits"
	"printflow-go/internal/store"
	"printflow-go/internal/workshop"
)

// backupFormatVersion is the manifest format this build writes and
// the only one restore accepts.
const backupFormatVersion = 1

// restoreEntryCap bounds ZIP entries in a restore upload (uploads
// are quota-capped files; 100k entries is far beyond any tenant).
const restoreEntryCap = 100000

// backupManifest is manifest.json inside the backup ZIP. It binds
// the ZIP to one tenant slug and one schema version; restore
// refuses a manifest that does not match the session tenant and
// the staged database.
type backupManifest struct {
	Format          string   `json:"format"`
	FormatVersion   int      `json:"format_version"`
	TenantSlug      string   `json:"tenant_slug"`
	CreatedAt       string   `json:"created_at"`
	SchemaVersion   string   `json:"schema_version"`
	Migrations      []string `json:"migrations"`
	RestoreGuidance string   `json:"restore_guidance"`
}

const restoreGuidance = "قبل الاستعادة: وقّف باقي المستخدمين والكتابة على المطبعة دي وخلي الاستعادة في وقت هادي. " +
	"الاستعادة بتبدّل قاعدة البيانات والملفات المرفوعة كلها، والجلسات بتتلغي — الكل هيسجّل دخول من جديد. " +
	"النسخة دي فيها كلمات مرور مشفّرة (hashes) — احفظها في مكان آمن زي كلمة المرور بالظبط."

// backupContext is everything backup/restore/export need for the
// session's tenant, resolved from the session only.
type backupContext struct {
	slug       string // "" in legacy mode
	sqldb      *sql.DB
	uploadsDir string
	tenantDir  string // "" in legacy mode
	lim        limits.Limits
}

// resolveBackupContext builds the backupContext from the session:
// registry mode resolves slug → tenant DB + dirs + limits; a
// super-admin session is errSystemSession. Legacy mode uses s.DB +
// Server.UploadsDir with default-plan limits.
func (s *Server) resolveBackupContext(r *http.Request) (backupContext, error) {
	if s.Reg == nil {
		return backupContext{
			sqldb: s.DB, uploadsDir: s.UploadsDir, lim: legacyLimits,
		}, nil
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return backupContext{}, errors.New("no session cookie")
	}
	tenantDB, slug, err := s.Reg.SessionDB(c.Value)
	if err != nil {
		return backupContext{}, err
	}
	if tenantDB == nil {
		return backupContext{}, errors.New("no live session")
	}
	if slug == "system" {
		return backupContext{}, errSystemSession
	}
	var tenantID int64
	if err := s.Reg.SystemDB().QueryRow(
		"SELECT id FROM tenants WHERE slug = ?", slug,
	).Scan(&tenantID); err != nil {
		return backupContext{}, fmt.Errorf("look up tenant %q: %w", slug, err)
	}
	lim, err := limits.For(s.Reg.SystemDB(), tenantID)
	if err != nil {
		return backupContext{}, err
	}
	uploadsDir, err := s.Reg.UploadsDir(slug)
	if err != nil {
		return backupContext{}, err
	}
	tenantDir, err := s.Reg.TenantDir(slug)
	if err != nil {
		return backupContext{}, err
	}
	return backupContext{
		slug: slug, sqldb: tenantDB, uploadsDir: uploadsDir,
		tenantDir: tenantDir, lim: lim,
	}, nil
}

// backupTenantContext resolves the context and writes the error
// response on failure (403 for a system session, 500 otherwise).
func (s *Server) backupTenantContext(w http.ResponseWriter, r *http.Request) (backupContext, bool) {
	bc, err := s.resolveBackupContext(r)
	if errors.Is(err, errSystemSession) {
		http.Error(w, "النسخ الاحتياطي للمطبعة نفسها بس — حساب الإدارة العامة مالوش مطبعة", http.StatusForbidden)
		return backupContext{}, false
	}
	if err != nil {
		log.Printf("backup context: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return backupContext{}, false
	}
	return bc, true
}

// requireTenantAdmin gates backup/restore to the tenant owner/admin
// roles. It is a role gate, not a permission switch: no switch
// grant can hand an employee the tenant's password hashes.
func requireTenantAdmin(w http.ResponseWriter, r *http.Request) bool {
	user := UserFromContext(r)
	if user == nil || !auth.CanAdministerUsers(user.Role) {
		http.Error(w, "النسخ الاحتياطي والاستعادة لمالك المطبعة أو الأدمن بس", http.StatusForbidden)
		return false
	}
	return true
}

// schemaMigrations lists the applied migration versions of a tenant
// DB in application (filename) order.
func schemaMigrations(ctx context.Context, sqldb *sql.DB) ([]string, error) {
	rows, err := sqldb.QueryContext(ctx,
		"SELECT version FROM schema_migrations ORDER BY version")
	if err != nil {
		return nil, fmt.Errorf("read schema migrations: %w", err)
	}
	defer rows.Close()
	var versions []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("read schema migrations: %w", err)
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read schema migrations: %w", err)
	}
	return versions, nil
}

// AdminBackup serves GET /admin/backup: a ZIP download of the
// caller's own tenant (manifest.json + consistent app.db snapshot
// + uploads/). The ZIP is built into a temp file first, so a
// failure mid-build is a clean 500, never a truncated download
// with a 200.
func (s *Server) AdminBackup(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		bc, ok := s.backupTenantContext(w, r)
		if !ok {
			return
		}
		if !requireTenantAdmin(w, r) {
			return
		}
		user := UserFromContext(r)

		s.backupMu.Lock()
		zipPath, size, err := s.buildBackupZip(r.Context(), bc)
		s.backupMu.Unlock()
		if err != nil {
			log.Printf("backup build tenant %q: %v", bc.slug, err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		defer os.Remove(zipPath)
		// Audit the download (it carries password hashes): action
		// code + slug only, never file contents. A log failure is
		// server-logged and does not block the owner's backup.
		if err := store.LogActivityDB(r.Context(), bc.sqldb, user.ID,
			"backup.download", "tenant", bc.slug, sessionBranchID(user)); err != nil {
			log.Printf("activity log backup.download tenant %q: %v", bc.slug, err)
		}
		f, err := os.Open(zipPath)
		if err != nil {
			log.Printf("backup open built zip: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		defer f.Close()
		name := "printflow-backup"
		if bc.slug != "" {
			name += "-" + bc.slug
		}
		name += "-" + time.Now().UTC().Format("20060102-150405") + ".zip"
		h := w.Header()
		h.Set("Content-Type", "application/zip")
		h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
		h.Set("Content-Length", fmt.Sprint(size))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusOK)
		if _, err := io.Copy(w, f); err != nil {
			log.Printf("backup stream tenant %q: %v", bc.slug, err)
		}
	})(w, r)
}

// buildBackupZip snapshots the tenant DB with VACUUM INTO, clears
// sessions from the snapshot, and zips manifest + snapshot +
// uploads into a temp file. Caller holds backupMu; uploadMu is
// taken here so no upload/delete interleaves snapshot and copy.
func (s *Server) buildBackupZip(ctx context.Context, bc backupContext) (string, int64, error) {
	migrations, err := schemaMigrations(ctx, bc.sqldb)
	if err != nil {
		return "", 0, err
	}
	if len(migrations) == 0 {
		return "", 0, errors.New("tenant database has no schema migrations")
	}
	tmpDir, err := os.MkdirTemp("", "printflow-backup-*")
	if err != nil {
		return "", 0, fmt.Errorf("backup temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()

	snapPath := filepath.Join(tmpDir, "app.db")
	// VACUUM INTO takes a filename literal; the path is ours
	// (MkdirTemp), never user input, and single quotes are doubled
	// per SQL string rules regardless.
	if _, err := bc.sqldb.ExecContext(ctx,
		"VACUUM INTO '"+strings.ReplaceAll(snapPath, "'", "''")+"'"); err != nil {
		return "", 0, fmt.Errorf("backup snapshot: %w", err)
	}
	if err := clearSessionsAndCheckpoint(snapPath); err != nil {
		return "", 0, err
	}

	manifest := backupManifest{
		Format:          "printflow-tenant-backup",
		FormatVersion:   backupFormatVersion,
		TenantSlug:      bc.slug,
		CreatedAt:       time.Now().UTC().Format(time.RFC3339),
		SchemaVersion:   migrations[len(migrations)-1],
		Migrations:      migrations,
		RestoreGuidance: restoreGuidance,
	}
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", 0, fmt.Errorf("backup manifest: %w", err)
	}

	zipFile, err := os.CreateTemp("", "printflow-backup-*.zip")
	if err != nil {
		return "", 0, fmt.Errorf("backup zip temp: %w", err)
	}
	zipPath := zipFile.Name()
	fail := func(err error) (string, int64, error) {
		zipFile.Close()
		os.Remove(zipPath)
		return "", 0, err
	}
	zw := zip.NewWriter(zipFile)
	if err := writeZipEntry(zw, "manifest.json", bytes.NewReader(manifestJSON)); err != nil {
		return fail(err)
	}
	snap, err := os.Open(snapPath)
	if err != nil {
		return fail(fmt.Errorf("backup open snapshot: %w", err))
	}
	err = writeZipEntry(zw, "app.db", snap)
	snap.Close()
	if err != nil {
		return fail(err)
	}
	if bc.uploadsDir != "" {
		if err := zipUploads(zw, bc.uploadsDir); err != nil {
			return fail(err)
		}
	}
	if err := zw.Close(); err != nil {
		return fail(fmt.Errorf("backup zip close: %w", err))
	}
	info, err := zipFile.Stat()
	if err != nil {
		return fail(fmt.Errorf("backup zip stat: %w", err))
	}
	if err := zipFile.Close(); err != nil {
		os.Remove(zipPath)
		return "", 0, fmt.Errorf("backup zip close: %w", err)
	}
	return zipPath, info.Size(), nil
}

// writeZipEntry streams one file into the ZIP under name.
func writeZipEntry(zw *zip.Writer, name string, src io.Reader) error {
	entry, err := zw.Create(name)
	if err != nil {
		return fmt.Errorf("backup zip entry %s: %w", name, err)
	}
	if _, err := io.Copy(entry, src); err != nil {
		return fmt.Errorf("backup zip write %s: %w", name, err)
	}
	return nil
}

// zipUploads adds the tenant's upload files as uploads/<name>.
// Uploads are flat random-named regular files by construction
// (Task 35); anything else in the directory (subdirectories,
// symlinks — never followed) is skipped and logged, so the ZIP
// restore allowlist can stay flat-only.
func zipUploads(zw *zip.Writer, dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("backup read uploads dir: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			log.Printf("backup: skipping non-regular uploads entry %q", entry.Name())
			continue
		}
		f, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			return fmt.Errorf("backup open upload %q: %w", entry.Name(), err)
		}
		err = writeZipEntry(zw, "uploads/"+entry.Name(), f)
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// clearSessionsAndCheckpoint deletes every session row from the
// standalone database file at path and folds its WAL back into the
// main file, so the file travels alone. Used on the backup
// snapshot and on the staged restore database.
func clearSessionsAndCheckpoint(path string) error {
	sqldb, err := db.Open(path)
	if err != nil {
		return fmt.Errorf("open standalone database: %w", err)
	}
	if _, err := sqldb.Exec("DELETE FROM sessions"); err != nil {
		sqldb.Close()
		return fmt.Errorf("clear sessions: %w", err)
	}
	var busy, logPages, checkpointed int
	if err := sqldb.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").
		Scan(&busy, &logPages, &checkpointed); err != nil {
		sqldb.Close()
		return fmt.Errorf("checkpoint standalone database: %w", err)
	}
	if err := sqldb.Close(); err != nil {
		return fmt.Errorf("close standalone database: %w", err)
	}
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")
	return nil
}

// restoreRefusal is a user-facing restore rejection (422, Arabic):
// the uploaded ZIP is not a restorable backup of this tenant and
// live data is untouched. Internal failures are plain errors and
// answer a generic 500.
type restoreRefusal struct{ message string }

func (e *restoreRefusal) Error() string { return e.message }

func refuseRestore(msg string) error { return &restoreRefusal{message: msg} }

// AdminRestore serves POST /admin/restore (multipart: file=ZIP,
// confirm=1, csrf_token). See the file comment for the validation
// and swap sequence. Success is a plain Arabic 200 stating that
// sessions were cleared and everyone must log in again — the
// caller's own session is gone too, so a redirect to a protected
// page would only bounce to /login without explanation.
func (s *Server) AdminRestore(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		bc, ok := s.backupTenantContext(w, r)
		if !ok {
			return
		}
		if !requireTenantAdmin(w, r) {
			return
		}
		if s.Reg == nil {
			http.Error(w, "الاستعادة متاحة في وضع المستأجرين بس", http.StatusNotImplemented)
			return
		}
		// Inline CSRF (router-wide RequireCSRF is defence in depth;
		// it also parsed the multipart body with the restore-sized
		// cap for an authorised admin — see csrf.go).
		if !s.checkCustomerCSRF(w, r) {
			return
		}
		if r.FormValue("confirm") != "1" {
			http.Error(w, "الاستعادة بتبدّل بيانات المطبعة كلها — أكّد الاستعادة الأول (confirm=1) ووقّف باقي المستخدمين قبلها", http.StatusUnprocessableEntity)
			return
		}
		user := UserFromContext(r)

		s.backupMu.Lock()
		defer s.backupMu.Unlock()
		if err := s.restoreTenant(r, bc, user); err != nil {
			var refusal *restoreRefusal
			if errors.As(err, &refusal) {
				http.Error(w, refusal.message, http.StatusUnprocessableEntity)
				return
			}
			log.Printf("restore tenant %q: %v", bc.slug, err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "تمت الاستعادة بنجاح — قاعدة البيانات والملفات المرفوعة رجعوا من النسخة الاحتياطية. "+
			"الجلسات اتلغت، فالكل لازم يسجّل دخول من جديد.\n")
	})(w, r)
}

// restoreTenant stages, validates, and swaps in the uploaded
// backup. Caller holds backupMu. Live data is untouched until
// every validation has passed; the swap itself rolls back on
// failure (registry pre-restore file + uploads rename-back).
func (s *Server) restoreTenant(r *http.Request, bc backupContext, user *auth.User) error {
	file, header, err := r.FormFile("file")
	if err != nil {
		return refuseRestore("اختار ملف النسخة الاحتياطية (ZIP) الأول")
	}
	defer file.Close()
	// Size cap: the tenant's storage quota for uploads plus a
	// generous database allowance. The multipart layer already
	// capped the body; this binds it to this tenant's plan.
	maxZip := bc.lim.MaxStorageBytes + (512 << 20)
	if header.Size > maxZip {
		return refuseRestore("ملف النسخة الاحتياطية أكبر من الحد المسموح للمطبعة دي")
	}

	stageDir, err := os.MkdirTemp(bc.tenantDir, ".restore-stage-*")
	if err != nil {
		return fmt.Errorf("restore stage dir: %w", err)
	}
	defer os.RemoveAll(stageDir)

	manifest, err := stageRestoreZip(file, header.Size, stageDir, maxZip)
	if err != nil {
		return err
	}
	if manifest.TenantSlug != bc.slug {
		return refuseRestore("النسخة الاحتياطية دي بتاعة مطبعة تانية — الاستعادة اترفضت وبياناتك زي ما هي")
	}
	stagedDB := filepath.Join(stageDir, "app.db")
	liveMigrations, err := schemaMigrations(r.Context(), bc.sqldb)
	if err != nil {
		return err
	}
	if err := validateStagedDB(r.Context(), stagedDB, manifest, liveMigrations, bc.slug); err != nil {
		return err
	}
	// Migrate the staged copy forward to the live schema (an older
	// backup), clear its sessions, checkpoint it standalone. All
	// in staging: a failure here leaves live data untouched.
	if err := clearSessionsAndCheckpoint(stagedDB); err != nil {
		return refuseRestore("ملف قاعدة البيانات في النسخة مش سليم — الاستعادة اترفضت وبياناتك زي ما هي")
	}
	// Post-migration crafted-DB check (fix round F6): the staged
	// schema must now be EXACTLY the schema a freshly migrated
	// database has — an extra/altered table, index, view or
	// trigger (e.g. one that promotes a user on the next insert)
	// is refused — and every user role must be a known tenant
	// role (a crafted super_admin row would hold every key).
	if err := validateMigratedStagedDB(r.Context(), stagedDB, stageDir); err != nil {
		return err
	}
	// The staged DB must sit directly in the tenant dir for the
	// registry's atomic rename.
	finalStaged := filepath.Join(bc.tenantDir, ".restore-"+randomHex()+".db")
	if err := os.Rename(stagedDB, finalStaged); err != nil {
		return fmt.Errorf("restore stage database into tenant dir: %w", err)
	}
	defer os.Remove(finalStaged) // no-op after a successful swap

	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()

	newDB, prePath, err := s.Reg.SwapTenantDB(bc.slug, finalStaged)
	if err != nil {
		return fmt.Errorf("restore swap database: %w", err)
	}
	preUploads, err := swapUploadsDir(bc.uploadsDir, filepath.Join(stageDir, "uploads"))
	if err != nil {
		if rbErr := s.Reg.RollbackTenantDBSwap(bc.slug, prePath); rbErr != nil {
			log.Printf("restore rollback database tenant %q: %v", bc.slug, rbErr)
		}
		return fmt.Errorf("restore swap uploads: %w", err)
	}
	// Whole restore landed: discard the pre-restore DB and uploads.
	if err := s.Reg.DiscardPreRestoreDB(bc.slug, prePath); err != nil {
		log.Printf("restore discard pre-restore db tenant %q: %v", bc.slug, err)
	}
	if preUploads != "" {
		if err := os.RemoveAll(preUploads); err != nil {
			log.Printf("restore discard pre-restore uploads tenant %q: %v", bc.slug, err)
		}
	}
	// Audit into the RESTORED database (the old one's log went with
	// it): actor id/branch from the pre-restore session; the branch
	// must exist in the restored DB or the FK refuses the row, so
	// fall back to the seeded default branch.
	branchID := sessionBranchID(user)
	var n int
	if err := newDB.QueryRow("SELECT COUNT(*) FROM branches WHERE id = ?", branchID).Scan(&n); err != nil || n == 0 {
		branchID = 1
	}
	if err := store.LogActivityDB(r.Context(), newDB, user.ID,
		"backup.restore", "tenant", bc.slug, branchID); err != nil {
		log.Printf("activity log backup.restore tenant %q: %v", bc.slug, err)
	}
	return nil
}

// stageRestoreZip extracts the uploaded ZIP into stageDir under a
// strict allowlist — manifest.json, app.db, uploads/<flat name> —
// with entry-count, per-entry, and total uncompressed caps, and
// returns the parsed manifest. Anything else (traversal, nested
// paths, duplicates, symlinks, extra files) is a refusal.
func stageRestoreZip(file io.ReaderAt, size int64, stageDir string, maxTotal int64) (backupManifest, error) {
	zr, err := zip.NewReader(file, size)
	if err != nil {
		return backupManifest{}, refuseRestore("الملف ده مش ZIP سليم — الاستعادة اترفضت وبياناتك زي ما هي")
	}
	if len(zr.File) > restoreEntryCap {
		return backupManifest{}, refuseRestore("ملف النسخة فيه ملفات أكتر من الحد المسموح")
	}
	if err := os.MkdirAll(filepath.Join(stageDir, "uploads"), 0o755); err != nil {
		return backupManifest{}, fmt.Errorf("restore stage uploads dir: %w", err)
	}
	seen := map[string]bool{}
	var total int64
	var manifestJSON []byte
	for _, entry := range zr.File {
		name := entry.Name
		if seen[name] {
			return backupManifest{}, refuseRestore("ملف النسخة فيه أسماء مكررة — الاستعادة اترفضت")
		}
		seen[name] = true
		if entry.FileInfo().Mode()&os.ModeSymlink != 0 {
			return backupManifest{}, refuseRestore("ملف النسخة فيه روابط رمزية — الاستعادة اترفضت")
		}
		var dest string
		switch {
		case name == "manifest.json":
			// Parsed below, not written to disk.
		case name == "app.db":
			dest = filepath.Join(stageDir, "app.db")
		case strings.HasPrefix(name, "uploads/"):
			flat := strings.TrimPrefix(name, "uploads/")
			if flat == "" || flat != filepath.Base(flat) || strings.Contains(flat, "/") || strings.Contains(flat, "\\") {
				return backupManifest{}, refuseRestore("ملف النسخة فيه مسارات ملفات مش مسموحة — الاستعادة اترفضت")
			}
			dest = filepath.Join(stageDir, "uploads", flat)
		default:
			return backupManifest{}, refuseRestore("ملف النسخة فيه ملفات مش من النسخة الاحتياطية — الاستعادة اترفضت")
		}
		if entry.UncompressedSize64 > uint64(maxTotal) {
			return backupManifest{}, refuseRestore("ملف النسخة أكبر من الحد المسموح للمطبعة دي")
		}
		rc, err := entry.Open()
		if err != nil {
			return backupManifest{}, refuseRestore("ملف النسخة مش قابل للقراءة — الاستعادة اترفضت")
		}
		// Bounded copy: the header size is a claim, the cap is
		// enforced on bytes actually written (zip-bomb guard).
		remaining := maxTotal - total
		var written int64
		if dest == "" {
			var buf bytes.Buffer
			written, err = io.Copy(&buf, io.LimitReader(rc, 1<<20))
			manifestJSON = buf.Bytes()
		} else {
			out, createErr := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
			if createErr != nil {
				rc.Close()
				return backupManifest{}, fmt.Errorf("restore stage %s: %w", name, createErr)
			}
			written, err = io.Copy(out, io.LimitReader(rc, remaining+1))
			closeErr := out.Close()
			if err == nil {
				err = closeErr
			}
		}
		rc.Close()
		if err != nil {
			return backupManifest{}, refuseRestore("ملف النسخة مش قابل للقراءة — الاستعادة اترفضت")
		}
		total += written
		if total > maxTotal {
			return backupManifest{}, refuseRestore("ملف النسخة أكبر من الحد المسموح للمطبعة دي")
		}
	}
	if manifestJSON == nil || !seen["app.db"] {
		return backupManifest{}, refuseRestore("الملف ده مش نسخة احتياطية كاملة (ناقص manifest أو قاعدة البيانات)")
	}
	var manifest backupManifest
	if err := json.Unmarshal(manifestJSON, &manifest); err != nil {
		return backupManifest{}, refuseRestore("بيانات النسخة الاحتياطية (manifest) مش سليمة")
	}
	if manifest.Format != "printflow-tenant-backup" || manifest.FormatVersion != backupFormatVersion {
		return backupManifest{}, refuseRestore("صيغة النسخة الاحتياطية دي مش مدعومة")
	}
	return manifest, nil
}

// validateStagedDB inspects the staged database exactly as it
// arrived (no migrations run): SQLite header, integrity, foreign
// keys, schema version a prefix of the live set and matching the
// manifest, at least one active owner/admin, and no session naming
// another tenant. Every failure is a refusal — live untouched.
func validateStagedDB(ctx context.Context, path string, manifest backupManifest, liveMigrations []string, slug string) error {
	header := make([]byte, 16)
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("restore open staged database: %w", err)
	}
	_, readErr := io.ReadFull(f, header)
	f.Close()
	if readErr != nil || string(header) != "SQLite format 3\x00" {
		return refuseRestore("ملف قاعدة البيانات في النسخة مش SQLite سليم — الاستعادة اترفضت وبياناتك زي ما هي")
	}
	sqldb, err := db.OpenExisting(path)
	if err != nil {
		return refuseRestore("ملف قاعدة البيانات في النسخة مش قابل للفتح — الاستعادة اترفضت")
	}
	defer sqldb.Close()

	var integrity string
	if err := sqldb.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		return refuseRestore("فحص سلامة قاعدة البيانات في النسخة فشل — الاستعادة اترفضت وبياناتك زي ما هي")
	}
	fkRows, err := sqldb.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return refuseRestore("فحص سلامة قاعدة البيانات في النسخة فشل — الاستعادة اترفضت")
	}
	hasFKViolation := fkRows.Next()
	fkRows.Close()
	if hasFKViolation {
		return refuseRestore("قاعدة البيانات في النسخة فيها علاقات مكسورة — الاستعادة اترفضت وبياناتك زي ما هي")
	}

	migrations, err := schemaMigrations(ctx, sqldb)
	if err != nil || len(migrations) == 0 {
		return refuseRestore("النسخة مفيهاش إصدار مخطط معروف — الاستعادة اترفضت")
	}
	if !equalStrings(migrations, manifest.Migrations) ||
		manifest.SchemaVersion != migrations[len(migrations)-1] {
		return refuseRestore("إصدار المخطط في النسخة مش مطابق لبياناتها (manifest) — الاستعادة اترفضت")
	}
	// The staged schema must be a prefix of the live schema: an
	// older backup migrates forward in staging; a newer or foreign
	// schema (unknown migrations) is refused outright.
	if len(migrations) > len(liveMigrations) ||
		!equalStrings(migrations, liveMigrations[:len(migrations)]) {
		return refuseRestore("إصدار مخطط النسخة أحدث أو مختلف عن إصدار النظام الحالي — الاستعادة اترفضت وبياناتك زي ما هي")
	}

	var admins int
	if err := sqldb.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users
		  WHERE active = 1 AND role IN ('owner', 'admin')`).Scan(&admins); err != nil || admins == 0 {
		return refuseRestore("النسخة مفيهاش مستخدم مالك/أدمن شغال — الاستعادة كانت هتقفل المطبعة، فاترفضت")
	}
	// Sessions naming another tenant mean the database itself is
	// foreign even if the manifest was forged to match. (Backups
	// this build writes carry no sessions at all.) The column
	// exists from migration 005; older staged schemas skip this
	// and gain the column empty when migrated in staging.
	if hasMigration(migrations, "005_sessions_tenant_slug") {
		var foreign int
		if err := sqldb.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM sessions WHERE tenant_slug NOT IN ('', ?)", slug).Scan(&foreign); err != nil || foreign > 0 {
			return refuseRestore("قاعدة البيانات في النسخة بتاعة مطبعة تانية — الاستعادة اترفضت وبياناتك زي ما هي")
		}
	}
	return nil
}

// schemaObject is one sqlite_master row: the identity of a table,
// index, view or trigger. rootpage is deliberately excluded — it
// legitimately differs between a lived-in database and a fresh
// one; type/name/tbl_name/sql are the schema itself.
type schemaObject struct {
	typ     string
	name    string
	tblName string
	sql     sql.NullString
}

func readSchemaObjects(ctx context.Context, sqldb *sql.DB) ([]schemaObject, error) {
	rows, err := sqldb.QueryContext(ctx,
		"SELECT type, name, tbl_name, sql FROM sqlite_master ORDER BY type, name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var objects []schemaObject
	for rows.Next() {
		var obj schemaObject
		if err := rows.Scan(&obj.typ, &obj.name, &obj.tblName, &obj.sql); err != nil {
			return nil, err
		}
		objects = append(objects, obj)
	}
	return objects, rows.Err()
}

// validateMigratedStagedDB runs after the staged database has been
// migrated forward in staging (fix round F6). The pre-migration
// checks prove the manifest/migration list match; they cannot see
// a crafted database whose migration list is genuine but whose
// schema carries extra objects — a trigger that promotes a user,
// a view shadowing a table, an altered table definition. So the
// staged sqlite_master (type/name/tbl_name/sql) must equal a
// freshly migrated database's exactly: any extra, missing or
// altered object is a refusal. Every users.role must also be a
// known tenant role — super_admin lives only in system.db and
// holds every permission key, so a crafted tenant row with that
// role (or any unknown role) is refused. Live data is untouched:
// this all happens in the staging directory before the swap.
func validateMigratedStagedDB(ctx context.Context, stagedPath, stageDir string) error {
	staged, err := db.OpenExisting(stagedPath)
	if err != nil {
		return refuseRestore("ملف قاعدة البيانات في النسخة مش قابل للفتح — الاستعادة اترفضت")
	}
	defer staged.Close()
	stagedObjects, err := readSchemaObjects(ctx, staged)
	if err != nil {
		return refuseRestore("مخطط قاعدة البيانات في النسخة مش سليم — الاستعادة اترفضت وبياناتك زي ما هي")
	}

	// The expected schema: a brand-new database migrated by this
	// build, created inside the staging directory and removed
	// with it.
	expectedPath := filepath.Join(stageDir, "expected-schema.db")
	expected, err := db.Open(expectedPath)
	if err != nil {
		return fmt.Errorf("restore expected-schema database: %w", err)
	}
	expectedObjects, err := readSchemaObjects(ctx, expected)
	closeErr := expected.Close()
	if err != nil {
		return fmt.Errorf("restore read expected schema: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("restore close expected-schema database: %w", closeErr)
	}
	if len(stagedObjects) != len(expectedObjects) {
		return refuseRestore("مخطط قاعدة البيانات في النسخة مختلف عن مخطط النظام — الاستعادة اترفضت وبياناتك زي ما هي")
	}
	for i := range expectedObjects {
		if stagedObjects[i] != expectedObjects[i] {
			return refuseRestore("مخطط قاعدة البيانات في النسخة مختلف عن مخطط النظام — الاستعادة اترفضت وبياناتك زي ما هي")
		}
	}

	roleRows, err := staged.QueryContext(ctx, "SELECT DISTINCT role FROM users")
	if err != nil {
		return refuseRestore("مستخدمين النسخة مش سليمين — الاستعادة اترفضت وبياناتك زي ما هي")
	}
	defer roleRows.Close()
	for roleRows.Next() {
		var role string
		if err := roleRows.Scan(&role); err != nil {
			return refuseRestore("مستخدمين النسخة مش سليمين — الاستعادة اترفضت وبياناتك زي ما هي")
		}
		if !auth.ValidRole(role) {
			return refuseRestore("النسخة فيها مستخدم بدور مش معروف — الاستعادة اترفضت وبياناتك زي ما هي")
		}
	}
	if err := roleRows.Err(); err != nil {
		return refuseRestore("مستخدمين النسخة مش سليمين — الاستعادة اترفضت وبياناتك زي ما هي")
	}
	return nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func hasMigration(migrations []string, version string) bool {
	for _, m := range migrations {
		if m == version {
			return true
		}
	}
	return false
}

// swapUploadsDir replaces the live uploads directory with the
// staged one by rename, returning the pre-restore directory path
// ("" when there was no live uploads dir) for the caller to
// discard or roll back. On failure the live directory is put back.
func swapUploadsDir(liveDir, stagedDir string) (string, error) {
	preDir := liveDir + ".pre-restore-" + randomHex()
	hadLive := true
	if err := os.Rename(liveDir, preDir); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("move live uploads aside: %w", err)
		}
		hadLive = false
	}
	if err := os.Rename(stagedDir, liveDir); err != nil {
		if hadLive {
			_ = os.Rename(preDir, liveDir)
		}
		return "", fmt.Errorf("move restored uploads into place: %w", err)
	}
	if !hadLive {
		return "", nil
	}
	return preDir, nil
}

func randomHex() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is effectively impossible; fall back
		// to a timestamp so the name is still unique enough for a
		// temp staging path inside the tenant dir.
		return fmt.Sprint(time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// --- Business export endpoints ------------------------------------

// exportContext resolves the tenant and applies the shared export
// gates: pricing visibility + reports.export + the screen key of
// the data being exported, then branch scope.
func (s *Server) exportContext(w http.ResponseWriter, r *http.Request, screen, op string) (backupContext, store.BranchScope, bool) {
	bc, ok := s.backupTenantContext(w, r)
	if !ok {
		return backupContext{}, store.BranchScope{}, false
	}
	user := UserFromContext(r)
	if !workshop.CanSeePricing(user.Role) {
		http.Error(w, "التصدير للإدارة بس — فيه أسعار وأرصدة", http.StatusForbidden)
		return backupContext{}, store.BranchScope{}, false
	}
	if !requirePermission(w, r, bc.sqldb, "management", "pricing.view", "مش مسموح لك تشوف الأسعار والأرباح") {
		return backupContext{}, store.BranchScope{}, false
	}
	if !requirePermission(w, r, bc.sqldb, "reports", "export", "مش مسموح لك تصدّر البيانات") {
		return backupContext{}, store.BranchScope{}, false
	}
	if !requirePermission(w, r, bc.sqldb, screen, op, "مش مسموح لك تصدّر البيانات دي") {
		return backupContext{}, store.BranchScope{}, false
	}
	sc, ok := sessionBranchScope(w, r, bc.sqldb)
	if !ok {
		return backupContext{}, store.BranchScope{}, false
	}
	return bc, sc, true
}

// serveExport runs one export into a buffer first (consistent
// read snapshot inside internal/export), audits it, then serves
// it as a download — a failure is a clean 500, never a truncated
// 200.
func (s *Server) serveExport(w http.ResponseWriter, r *http.Request, screen, op, filename, contentType string,
	extra func(w http.ResponseWriter, r *http.Request, bc backupContext) bool,
	run func(ctx context.Context, bc backupContext, sc store.BranchScope, buf *bytes.Buffer) error) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		bc, sc, ok := s.exportContext(w, r, screen, op)
		if !ok {
			return
		}
		if extra != nil && !extra(w, r, bc) {
			return
		}
		var buf bytes.Buffer
		if err := run(r.Context(), bc, sc, &buf); err != nil {
			log.Printf("export %s tenant %q: %v", filename, bc.slug, err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		user := UserFromContext(r)
		if err := store.LogActivityDB(r.Context(), bc.sqldb, user.ID,
			"export."+filename, "tenant", bc.slug, sessionBranchID(user)); err != nil {
			log.Printf("activity log export.%s tenant %q: %v", filename, bc.slug, err)
		}
		h := w.Header()
		h.Set("Content-Type", contentType)
		h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		h.Set("Content-Length", fmt.Sprint(buf.Len()))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())
	})(w, r)
}

// ExportCustomersCSV serves GET /export/customers.csv.
func (s *Server) ExportCustomersCSV(w http.ResponseWriter, r *http.Request) {
	s.serveExport(w, r, "customers", "view", "customers.csv", "text/csv; charset=utf-8", nil,
		func(ctx context.Context, bc backupContext, sc store.BranchScope, buf *bytes.Buffer) error {
			return export.CustomersCSV(ctx, bc.sqldb, buf)
		})
}

// ExportInvoicesCSV serves GET /export/invoices.csv (branch-scoped).
func (s *Server) ExportInvoicesCSV(w http.ResponseWriter, r *http.Request) {
	s.serveExport(w, r, "invoices", "view", "invoices.csv", "text/csv; charset=utf-8", nil,
		func(ctx context.Context, bc backupContext, sc store.BranchScope, buf *bytes.Buffer) error {
			return export.InvoicesCSV(ctx, bc.sqldb, sc, buf)
		})
}

// allJSONOperationGates are the operation switches gating data in
// the full export whose pages are not screen switches (fix round
// F6: requiring only the 16 screens let a revoked invoices.view be
// bypassed through all.json). Audited against every exported
// table in internal/export:
//   - invoices/invoice_lines/payments: invoices.view
//   - purchase_orders/purchase_order_lines: purchase_orders.view
//   - notifications: followups.view
//   - portal_tokens: customers.portal (the portal section gate)
//   - proofs: designer.view; orders: workshop.view + designer.view
//     (the tracking board's role views)
//   - shipments/shipment_events: shipments.view (Task F8)
//   - floor_scans: workshop.view (audit note: workshop.scan is the write/action switch management lacks by default, so the export rides the view gate)
//   - recurring_obligations: expenses.view (screen switch, already
//     required; orders.installation_date rides the orders gates)
//   - activity_log: activity.export (it is an export of the log;
//     activity.view itself is a screen switch, already required)
//
// The remaining exported tables are gated by screen switches
// (customers/suppliers/treasury/expenses/employees/counters/
// quotations/assets/inventory for papers+stock/uploads/tracking/
// users+permissions/reports), by management.pricing.view +
// reports.export (exportContext), or have no view gate of their
// own (branches/stages — branches.cross is scope, not a view gate,
// and branch scope already filters the export).
var allJSONOperationGates = []struct{ screen, op string }{
	{"invoices", "view"},
	{"purchase_orders", "view"},
	{"followups", "view"},
	{"customers", "portal"},
	{"designer", "view"},
	{"workshop", "view"},
	{"activity", "export"},
	{"shipments", "view"},
}

// ExportAllJSON serves GET /export/all.json: every allowlisted
// business table in branch scope, omitted fields stated in the
// document, never credentials or sessions.
func (s *Server) ExportAllJSON(w http.ResponseWriter, r *http.Request) {
	// The full export contains every screen's data (salaries,
	// treasury, users, invoices, purchase orders, …), so a revoked
	// switch blocks it: every screen view key AND every operation
	// switch gating an exported table is required, not just
	// reports.view.
	s.serveExport(w, r, "reports", "view", "all.json", "application/json; charset=utf-8",
		func(w http.ResponseWriter, r *http.Request, bc backupContext) bool {
			for _, sw := range auth.ScreenSwitches {
				if !requirePermission(w, r, bc.sqldb, sw.Screen, sw.Operation,
					"مش مسموح لك تصدّر كل البيانات — فيه شاشات مقفولة عليك") {
					return false
				}
			}
			for _, gate := range allJSONOperationGates {
				if !requirePermission(w, r, bc.sqldb, gate.screen, gate.op,
					"مش مسموح لك تصدّر كل البيانات — فيه شاشات مقفولة عليك") {
					return false
				}
			}
			return true
		},
		func(ctx context.Context, bc backupContext, sc store.BranchScope, buf *bytes.Buffer) error {
			return export.AllJSON(ctx, bc.sqldb, sc, bc.slug, buf)
		})
}
