package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Versioned proof approval (Stage 10, Task F2; migration 031).
//
// Lifecycle: management/designer submits a proof version for a work
// order (SubmitProof, version = max+1, file already through the
// Task 34/35 upload pipeline in the handler); submitting supersedes
// any still-pending older version so stale art can never be
// approved. The customer decides through the portal token
// (DecideProof, scoped to that customer + the token's branch — a
// foreign, out-of-branch or unknown proof is ErrProofNotFound,
// indistinguishable). Approval advances the order تصميم→طباعة (never
// backwards: an order already past طباعة keeps its stage) and
// recomputes due_date = approval date + orders.turnaround_days;
// rejection keeps stage and due date and requires a note.
//
// The work ticket (WorkTicket) is hard-blocked with
// ErrNoApprovedProof unless the LATEST proof version is approved —
// no proof, pending, rejected, or an approved version with a newer
// version after it all block. That is the design's "تذكرة الشغل
// تُحظر بلا فن معتمد": printing unapproved (or superseded) art is
// the expensive mistake this feature exists to prevent.
//
// Every mutation writes its activity row in the same transaction
// (proof.submit / proof.approve / proof.reject). The customer has no
// user row, so decisions log user_id 0 via LogTx directly (never
// logCreateTx, which would skip the row).

const (
	ProofStatusPending    = "pending"
	ProofStatusApproved   = "approved"
	ProofStatusRejected   = "rejected"
	ProofStatusSuperseded = "superseded"
)

// ErrProofNotFound covers unknown, foreign-customer and
// out-of-branch proofs identically.
var ErrProofNotFound = errors.New("البروفة غير موجودة")

// ErrProofAlreadyDecided: the proof is no longer pending (approved,
// rejected or superseded) and cannot be decided again.
var ErrProofAlreadyDecided = errors.New("البروفة دي اتاخد فيها قرار قبل كده")

// ErrProofNoteRequired: a rejection must carry the customer's note.
var ErrProofNoteRequired = errors.New("اكتب ملاحظتك على البروفة عشان المصمم يعرف يعدّل إيه")

// ErrNoApprovedProof hard-blocks the work ticket: the order's latest
// proof is not approved (or there is no proof at all).
var ErrNoApprovedProof = errors.New("مفيش بروفة معتمدة من العميل — تذكرة الشغل محظورة لحد ما العميل يعتمد آخر بروفة")

// Proof is one proofs row. FilePath is the random stored name in the
// tenant uploads dir — never rendered in a page or URL.
type Proof struct {
	ID           int64
	PublicID     string
	OrderID      int64
	Version      int
	FilePath     string
	OriginalName string
	Ext          string
	SizeBytes    int64
	Status       string
	CustomerNote string
	// Readiness is the warning-only «جاهزية طباعة» summary computed
	// at upload (internal/pdfready); "" for non-PDF proofs and rows
	// predating migration 040. Display only — DecideProof ignores it.
	Readiness string
	BranchID  int64
	CreatedBy int64
	DecidedAt string
	CreatedAt string
	// OrderPublicID and OrderStage are transient, populated only by
	// DecideProof (the order's public id and its canonical stage
	// after the decision) so the handler can publish the live
	// stage-change event exactly like a workshop transition.
	OrderPublicID string
	OrderStage    string
}

// ProofInput is a new proof version for an order. FilePath is the
// stored name the upload pipeline produced. TurnaroundDays, when
// non-nil, updates orders.turnaround_days in the same transaction
// (the upload form's promised production time after approval).
type ProofInput struct {
	OrderID      int64
	FilePath     string
	OriginalName string
	Ext          string
	SizeBytes    int64
	// Readiness is the pdfready summary for .pdf/.ai proofs ("" for
	// other types); stored verbatim, never validated or blocking.
	Readiness      string
	BranchID       int64
	CreatedBy      int64
	TurnaroundDays *int
}

// SubmitProof records a new pending proof version for the order
// (version = max+1), supersedes any still-pending older version,
// optionally updates the order's turnaround, and logs proof.submit —
// one transaction. An unknown order is sql.ErrNoRows.
func (s *Store) SubmitProof(ctx context.Context, in ProofInput) (Proof, error) {
	if in.TurnaroundDays != nil && (*in.TurnaroundDays < 0 || *in.TurnaroundDays > 365) {
		return Proof{}, validationErrorf("مدة التنفيذ بعد الاعتماد لازم تكون من 0 لـ 365 يوم")
	}
	publicID, err := newPublicID()
	if err != nil {
		return Proof{}, fmt.Errorf("generate proof public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Proof{}, fmt.Errorf("begin submit proof: %w", err)
	}
	defer tx.Rollback()

	var orderPublicID string
	err = tx.QueryRowContext(ctx,
		"SELECT public_id FROM orders WHERE id = ?", in.OrderID,
	).Scan(&orderPublicID)
	if errors.Is(err, sql.ErrNoRows) {
		return Proof{}, sql.ErrNoRows
	}
	if err != nil {
		return Proof{}, fmt.Errorf("look up proof order: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE proofs SET status = ? WHERE order_id = ? AND status = ?`,
		ProofStatusSuperseded, in.OrderID, ProofStatusPending,
	); err != nil {
		return Proof{}, fmt.Errorf("supersede pending proofs: %w", err)
	}
	var version int
	if err := tx.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(version), 0) + 1 FROM proofs WHERE order_id = ?", in.OrderID,
	).Scan(&version); err != nil {
		return Proof{}, fmt.Errorf("next proof version: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO proofs (public_id, order_id, version, file_path, original_name,
		                     ext, size_bytes, status, readiness, branch_id, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, in.OrderID, version, in.FilePath, in.OriginalName,
		in.Ext, in.SizeBytes, ProofStatusPending, in.Readiness, in.BranchID, in.CreatedBy,
	)
	if err != nil {
		return Proof{}, fmt.Errorf("insert proof: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Proof{}, fmt.Errorf("proof row id: %w", err)
	}
	if in.TurnaroundDays != nil {
		if _, err := tx.ExecContext(ctx,
			"UPDATE orders SET turnaround_days = ? WHERE id = ?",
			*in.TurnaroundDays, in.OrderID,
		); err != nil {
			return Proof{}, fmt.Errorf("update turnaround: %w", err)
		}
	}
	if err := s.logCreateTx(ctx, tx, in.CreatedBy, "proof.submit", "proof", publicID, in.BranchID); err != nil {
		return Proof{}, err
	}
	if err := tx.Commit(); err != nil {
		return Proof{}, fmt.Errorf("commit submit proof: %w", err)
	}
	return Proof{
		ID: id, PublicID: publicID, OrderID: in.OrderID, Version: version,
		FilePath: in.FilePath, OriginalName: in.OriginalName, Ext: in.Ext,
		SizeBytes: in.SizeBytes, Status: ProofStatusPending, Readiness: in.Readiness,
		BranchID: in.BranchID, CreatedBy: in.CreatedBy,
	}, nil
}

const proofSelect = `SELECT id, public_id, order_id, version, file_path, original_name,
	ext, size_bytes, status, customer_note, readiness, branch_id, created_by,
	COALESCE(decided_at, ''), created_at FROM proofs`

func scanProof(sc uploadScanner) (Proof, error) {
	var p Proof
	err := sc.Scan(&p.ID, &p.PublicID, &p.OrderID, &p.Version, &p.FilePath,
		&p.OriginalName, &p.Ext, &p.SizeBytes, &p.Status, &p.CustomerNote, &p.Readiness,
		&p.BranchID, &p.CreatedBy, &p.DecidedAt, &p.CreatedAt)
	return p, err
}

// ListProofsForOrder returns an order's proof versions, newest first
// (the management/designer proofs page).
func (s *Store) ListProofsForOrder(ctx context.Context, orderID int64) ([]Proof, error) {
	rows, err := s.db.QueryContext(ctx,
		proofSelect+" WHERE order_id = ? ORDER BY version DESC", orderID,
	)
	if err != nil {
		return nil, fmt.Errorf("list proofs: %w", err)
	}
	defer rows.Close()
	var proofs []Proof
	for rows.Next() {
		p, err := scanProof(rows)
		if err != nil {
			return nil, fmt.Errorf("scan proof: %w", err)
		}
		proofs = append(proofs, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list proofs: %w", err)
	}
	return proofs, nil
}

// ProofByPublicID returns one proof row, or ErrProofNotFound. Branch
// scoping is the caller's check (the download handler folds
// other-branch into the same generic 404 as unknown).
func (s *Store) ProofByPublicID(ctx context.Context, publicID string) (Proof, error) {
	p, err := scanProof(s.db.QueryRowContext(ctx, proofSelect+" WHERE public_id = ?", publicID))
	if errors.Is(err, sql.ErrNoRows) {
		return Proof{}, ErrProofNotFound
	}
	if err != nil {
		return Proof{}, fmt.Errorf("proof by public id: %w", err)
	}
	return p, nil
}

// PortalProof is one proof as the portal customer sees it: version,
// status, their note, and the invoice the order belongs to. No file
// path, no internal ids.
type PortalProof struct {
	PublicID     string
	Version      int
	Status       string
	CustomerNote string
	// Readiness is the warning-only «جاهزية طباعة» summary ("" when
	// none); the portal shows it before the approve/reject buttons.
	Readiness     string
	InvoiceNumber string
	CreatedAt     string
}

// PortalProofs lists the customer's proofs under the token's branch
// scope (branchID 0 = every branch), newest first. Reached through
// order → invoice → customer, exactly like PortalDataFor's jobs.
func (s *Store) PortalProofs(ctx context.Context, customerID, branchID int64) ([]PortalProof, error) {
	clause, args := portalBranchClause("o", branchID)
	return s.listProofs(ctx, "i.customer_id = ?"+clause,
		append([]any{customerID}, args...))
}

// ScopedProofs lists the proofs of ONE storefront request's order in
// exactly its branch — the request-scoped token's whole proof view.
// A request with no order yet (unpriced) lists nothing.
func (s *Store) ScopedProofs(ctx context.Context, requestID, branchID int64) ([]PortalProof, error) {
	return s.listProofs(ctx,
		"o.id = (SELECT order_id FROM storefront_requests WHERE id = ? AND branch_id = ?) AND o.branch_id = ?",
		[]any{requestID, branchID, branchID})
}

func (s *Store) listProofs(ctx context.Context, where string, args []any) ([]PortalProof, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT p.public_id, p.version, p.status, p.customer_note, p.readiness,
		        COALESCE(i.number, ''), p.created_at
		   FROM proofs p
		   JOIN orders o ON o.id = p.order_id
		   JOIN invoices i ON i.id = o.invoice_id
		  WHERE `+where+`
		  ORDER BY p.id DESC`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("portal proofs: %w", err)
	}
	defer rows.Close()
	var proofs []PortalProof
	for rows.Next() {
		var p PortalProof
		if err := rows.Scan(&p.PublicID, &p.Version, &p.Status, &p.CustomerNote, &p.Readiness,
			&p.InvoiceNumber, &p.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan portal proof: %w", err)
		}
		proofs = append(proofs, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("portal proofs: %w", err)
	}
	return proofs, nil
}

// PortalProofFile resolves one proof's stored file for the portal
// download: own customer + token branch scope only, anything else
// ErrProofNotFound (the handler's generic 404).
func (s *Store) PortalProofFile(ctx context.Context, customerID, branchID int64, publicID string) (Proof, error) {
	clause, args := portalBranchClause("o", branchID)
	return s.proofFile(ctx, "p.public_id = ? AND i.customer_id = ?"+clause,
		append([]any{publicID, customerID}, args...))
}

// ScopedProofFile is PortalProofFile for the request-scoped token:
// only a proof on that one request's order, in its branch.
func (s *Store) ScopedProofFile(ctx context.Context, requestID, branchID int64, publicID string) (Proof, error) {
	return s.proofFile(ctx,
		"p.public_id = ? AND o.id = (SELECT order_id FROM storefront_requests WHERE id = ? AND branch_id = ?) AND o.branch_id = ?",
		[]any{publicID, requestID, branchID, branchID})
}

func (s *Store) proofFile(ctx context.Context, where string, args []any) (Proof, error) {
	var p Proof
	err := s.db.QueryRowContext(ctx,
		`SELECT p.id, p.public_id, p.order_id, p.version, p.file_path, p.original_name,
		        p.ext, p.size_bytes, p.status, p.customer_note, p.readiness, p.branch_id, p.created_by,
		        COALESCE(p.decided_at, ''), p.created_at
		   FROM proofs p
		   JOIN orders o ON o.id = p.order_id
		   JOIN invoices i ON i.id = o.invoice_id
		  WHERE `+where,
		args...,
	).Scan(&p.ID, &p.PublicID, &p.OrderID, &p.Version, &p.FilePath, &p.OriginalName,
		&p.Ext, &p.SizeBytes, &p.Status, &p.CustomerNote, &p.Readiness, &p.BranchID, &p.CreatedBy,
		&p.DecidedAt, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Proof{}, ErrProofNotFound
	}
	if err != nil {
		return Proof{}, fmt.Errorf("portal proof file: %w", err)
	}
	return p, nil
}

// DecideProof records the portal customer's decision on their own
// pending proof. Scope is customerID + the token's branchID (0 =
// every branch); foreign/out-of-branch/unknown is ErrProofNotFound,
// a non-pending proof is ErrProofAlreadyDecided, and a rejection
// without a note is ErrProofNoteRequired — in every refusal nothing
// changes.
//
// Approval: proof approved (+note if given), order advances to
// طباعة unless already past it, ready_for_delivery cleared, and
// due_date recomputed as the approval date (now) +
// orders.turnaround_days. Rejection: proof rejected with the note,
// stage and due date untouched. The activity row (user_id 0 — the
// customer) commits with the decision.
func (s *Store) DecideProof(ctx context.Context, customerID, branchID int64, proofPublicID string, approved bool, note string, now time.Time) (Proof, error) {
	clause, args := portalBranchClause("o", branchID)
	return s.decideProof(ctx,
		"p.public_id = ? AND i.customer_id = ?"+clause,
		append([]any{proofPublicID, customerID}, args...), approved, note, now)
}

// DecideProofScoped is DecideProof for the request-scoped token:
// only a proof on that one request's order, in its branch. A proof
// on any other order of the same customer is foreign here.
func (s *Store) DecideProofScoped(ctx context.Context, requestID, branchID int64, proofPublicID string, approved bool, note string, now time.Time) (Proof, error) {
	return s.decideProof(ctx,
		"p.public_id = ? AND o.id = (SELECT order_id FROM storefront_requests WHERE id = ? AND branch_id = ?) AND o.branch_id = ?",
		[]any{proofPublicID, requestID, branchID, branchID}, approved, note, now)
}

func (s *Store) decideProof(ctx context.Context, where string, args []any, approved bool, note string, now time.Time) (Proof, error) {
	note = strings.TrimSpace(note)
	if !approved && note == "" {
		return Proof{}, ErrProofNoteRequired
	}
	if len([]rune(note)) > 1000 {
		return Proof{}, validationErrorf("ملاحظتك طويلة قوي — اختصرها في 1000 حرف")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Proof{}, fmt.Errorf("begin decide proof: %w", err)
	}
	defer tx.Rollback()

	var p Proof
	var stageID int64
	var turnaround int
	err = tx.QueryRowContext(ctx,
		`SELECT p.id, p.public_id, p.order_id, p.version, p.file_path, p.original_name,
		        p.ext, p.size_bytes, p.status, p.customer_note, p.readiness, p.branch_id, p.created_by,
		        COALESCE(p.decided_at, ''), p.created_at, o.stage_id, o.turnaround_days, o.public_id
		   FROM proofs p
		   JOIN orders o ON o.id = p.order_id
		   JOIN invoices i ON i.id = o.invoice_id
		  WHERE `+where,
		args...,
	).Scan(&p.ID, &p.PublicID, &p.OrderID, &p.Version, &p.FilePath, &p.OriginalName,
		&p.Ext, &p.SizeBytes, &p.Status, &p.CustomerNote, &p.Readiness, &p.BranchID, &p.CreatedBy,
		&p.DecidedAt, &p.CreatedAt, &stageID, &turnaround, &p.OrderPublicID)
	if errors.Is(err, sql.ErrNoRows) {
		return Proof{}, ErrProofNotFound
	}
	if err != nil {
		return Proof{}, fmt.Errorf("look up proof to decide: %w", err)
	}
	if p.Status != ProofStatusPending {
		return Proof{}, ErrProofAlreadyDecided
	}

	decidedAt := now.UTC().Format(time.RFC3339Nano)
	status := ProofStatusRejected
	action := "proof.reject"
	if approved {
		status = ProofStatusApproved
		action = "proof.approve"
	}
	// Conditional on still-pending: a concurrent decision (double
	// submit, second tab) loses here instead of double-advancing.
	res, err := tx.ExecContext(ctx,
		`UPDATE proofs SET status = ?, customer_note = ?, decided_at = ?
		  WHERE id = ? AND status = ?`,
		status, note, decidedAt, p.ID, ProofStatusPending,
	)
	if err != nil {
		return Proof{}, fmt.Errorf("decide proof: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			return Proof{}, fmt.Errorf("decide proof rows: %w", err)
		}
		return Proof{}, ErrProofAlreadyDecided
	}

	if approved {
		printStageID, _ := canonicalStageID("طباعة")
		due := now.AddDate(0, 0, turnaround).Format("2006-01-02")
		if stageID < printStageID {
			// تصميم (or جديد) → طباعة; ready flag cleared (طباعة is
			// not جاهز للتسليم — SetStage's ownership rule).
			if _, err := tx.ExecContext(ctx,
				`UPDATE orders SET stage_id = ?, ready_for_delivery = 0, due_date = ?
				  WHERE id = ?`,
				printStageID, due, p.OrderID,
			); err != nil {
				return Proof{}, fmt.Errorf("advance order on proof approval: %w", err)
			}
		} else {
			// Already طباعة or beyond: never move backwards, but the
			// due date still recomputes from this approval.
			if _, err := tx.ExecContext(ctx,
				"UPDATE orders SET due_date = ? WHERE id = ?", due, p.OrderID,
			); err != nil {
				return Proof{}, fmt.Errorf("recompute due date on proof approval: %w", err)
			}
		}
	}
	if err := s.LogTx(ctx, tx, 0, action, "proof", p.PublicID, p.BranchID); err != nil {
		return Proof{}, err
	}
	if err := tx.Commit(); err != nil {
		return Proof{}, fmt.Errorf("commit decide proof: %w", err)
	}
	p.Status = status
	p.CustomerNote = note
	p.DecidedAt = decidedAt
	if name, ok := canonicalStageName(stageID); ok {
		p.OrderStage = name
	}
	if approved {
		if printStageID, _ := canonicalStageID("طباعة"); stageID < printStageID {
			p.OrderStage = "طباعة"
		}
	}
	return p, nil
}

// WorkTicketData is the printable work ticket: order, customer,
// invoice, stage, due date and the approved proof version. No
// prices — the ticket goes to the workshop floor.
type WorkTicketData struct {
	OrderPublicID string
	InvoiceNumber string
	CustomerName  string
	Stage         string
	DueDate       string
	BranchID      int64
	ProofVersion  int
	ProofPublicID string
}

// WorkTicket returns the ticket data for an order, or
// ErrNoApprovedProof when the order's latest proof version is not
// approved (including no proof at all) — the hard block. An unknown
// order is sql.ErrNoRows. Branch scoping is the caller's check via
// the returned BranchID (other-branch folds into the same 404 as
// unknown, before the proof state is revealed).
func (s *Store) WorkTicket(ctx context.Context, orderPublicID string) (WorkTicketData, error) {
	var t WorkTicketData
	err := s.db.QueryRowContext(ctx,
		`SELECT o.public_id, COALESCE(i.number, ''), COALESCE(c.name, ''),
		        st.name, COALESCE(o.due_date, ''), o.branch_id
		   FROM orders o
		   JOIN stages st ON st.id = o.stage_id
		   LEFT JOIN invoices i ON i.id = o.invoice_id
		   LEFT JOIN customers c ON c.id = i.customer_id
		  WHERE o.public_id = ?`, orderPublicID,
	).Scan(&t.OrderPublicID, &t.InvoiceNumber, &t.CustomerName, &t.Stage, &t.DueDate, &t.BranchID)
	if err != nil {
		return WorkTicketData{}, err
	}
	var version int
	var proofPublicID, status string
	err = s.db.QueryRowContext(ctx,
		`SELECT p.version, p.public_id, p.status FROM proofs p
		   JOIN orders o ON o.id = p.order_id
		  WHERE o.public_id = ? ORDER BY p.version DESC LIMIT 1`, orderPublicID,
	).Scan(&version, &proofPublicID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNoApprovedProof
	}
	if err != nil {
		return WorkTicketData{}, fmt.Errorf("work ticket proof: %w", err)
	}
	if status != ProofStatusApproved {
		return t, ErrNoApprovedProof
	}
	t.ProofVersion = version
	t.ProofPublicID = proofPublicID
	return t, nil
}
