// Tests for versioned proof approval (Stage 10, Task F2): versioning,
// customer approve (stage تصميم→طباعة + due date = approval +
// turnaround), reject (stage kept, note required), foreign-customer
// invisibility, and the work-ticket hard block without an approved
// (latest) proof. TDD: written before the implementation.
package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// seedProofOrder creates customer + finalised invoice + order in
// stage تصميم with a stale due date, and returns ids. The order is
// created by Finalise (stage جديد); the test moves it to تصميم.
func seedProofOrder(t *testing.T, tenantDB *sql.DB, s *store.Store, branchID int64) (customerID, orderID int64, orderPublicID string) {
	t.Helper()
	ctx := context.Background()
	// Direct insert: newStore's limits carry no customer quota.
	res, err := tenantDB.Exec(
		"INSERT INTO customers (public_id, name) VALUES (?, 'عميل البروفة')",
		"proofcust000000000000001",
	)
	if err != nil {
		t.Fatal(err)
	}
	customerID, err = res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	cust := store.Customer{ID: customerID}
	inv, err := s.CreateDraft(ctx, 1, branchID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "كروت", Qty: 1, UnitPrice: money.Piaster(10000)}); err != nil {
		t.Fatal(err)
	}
	if _, err := tenantDB.Exec("UPDATE invoices SET customer_id = ? WHERE id = ?", cust.ID, inv.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalise(ctx, inv.ID, 1); err != nil {
		t.Fatal(err)
	}
	err = tenantDB.QueryRow(
		`SELECT o.id, o.public_id FROM orders o WHERE o.invoice_id = ?`, inv.ID,
	).Scan(&orderID, &orderPublicID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenantDB.Exec(
		`UPDATE orders SET stage_id = (SELECT id FROM stages WHERE name = 'تصميم'),
		        due_date = '2026-12-20' WHERE id = ?`, orderID,
	); err != nil {
		t.Fatal(err)
	}
	return cust.ID, orderID, orderPublicID
}

func submitProof(t *testing.T, s *store.Store, orderID, branchID int64, turnaround *int) store.Proof {
	t.Helper()
	p, err := s.SubmitProof(context.Background(), store.ProofInput{
		OrderID: orderID, FilePath: "0123456789abcdef0123456789abcdef.pdf",
		OriginalName: "proof.pdf", Ext: ".pdf", SizeBytes: 123,
		BranchID: branchID, CreatedBy: 1, TurnaroundDays: turnaround,
	})
	if err != nil {
		t.Fatalf("SubmitProof: %v", err)
	}
	return p
}

func orderStageDue(t *testing.T, tenantDB *sql.DB, orderID int64) (stage, due string) {
	t.Helper()
	err := tenantDB.QueryRow(
		`SELECT st.name, COALESCE(o.due_date, '') FROM orders o
		   JOIN stages st ON st.id = o.stage_id WHERE o.id = ?`, orderID,
	).Scan(&stage, &due)
	if err != nil {
		t.Fatal(err)
	}
	return stage, due
}

func TestProofVersioningAndSupersede(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	_, orderID, _ := seedProofOrder(t, tenantDB, s, 1)

	v1 := submitProof(t, s, orderID, 1, nil)
	v2 := submitProof(t, s, orderID, 1, nil)
	if v1.Version != 1 || v2.Version != 2 {
		t.Fatalf("versions = %d, %d; want 1, 2", v1.Version, v2.Version)
	}
	proofs, err := s.ListProofsForOrder(ctx, orderID)
	if err != nil {
		t.Fatal(err)
	}
	if len(proofs) != 2 || proofs[0].Version != 2 || proofs[1].Version != 1 {
		t.Fatalf("ListProofsForOrder = %+v, want v2 then v1", proofs)
	}
	// The still-pending v1 is superseded by v2: stale art can never
	// be approved after a newer version exists.
	if proofs[1].Status != store.ProofStatusSuperseded {
		t.Fatalf("v1 status = %q, want superseded", proofs[1].Status)
	}
	if proofs[0].Status != store.ProofStatusPending {
		t.Fatalf("v2 status = %q, want pending", proofs[0].Status)
	}
}

func TestProofApproveAdvancesStageAndRecomputesDue(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	customerID, orderID, _ := seedProofOrder(t, tenantDB, s, 1)
	turnaround := 3
	v1 := submitProof(t, s, orderID, 1, &turnaround)
	// v1 rejected, v2 approved (the plan's scenario).
	if _, err := s.DecideProof(ctx, customerID, 1, v1.PublicID, false, "اللون غلط", time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("reject v1: %v", err)
	}
	v2 := submitProof(t, s, orderID, 1, nil)
	if v2.Version != 2 {
		t.Fatalf("v2 version = %d, want 2", v2.Version)
	}
	approvedAt := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	got, err := s.DecideProof(ctx, customerID, 1, v2.PublicID, true, "", approvedAt)
	if err != nil {
		t.Fatalf("approve v2: %v", err)
	}
	if got.Status != store.ProofStatusApproved {
		t.Fatalf("status = %q, want approved", got.Status)
	}
	stage, due := orderStageDue(t, tenantDB, orderID)
	if stage != "طباعة" {
		t.Fatalf("stage = %q, want طباعة", stage)
	}
	if due != "2026-12-16" { // approval 2026-12-13 + 3 turnaround days
		t.Fatalf("due = %q, want 2026-12-16 (approval + turnaround, stale 2026-12-20 replaced)", due)
	}
	// Deciding again is refused, stage/due untouched.
	if _, err := s.DecideProof(ctx, customerID, 1, v2.PublicID, true, "", approvedAt); !errors.Is(err, store.ErrProofAlreadyDecided) {
		t.Fatalf("re-decide err = %v, want ErrProofAlreadyDecided", err)
	}
	var n int
	if err := tenantDB.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action IN ('proof.submit','proof.approve','proof.reject')",
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 4 { // submit v1, reject v1, submit v2, approve v2
		t.Fatalf("proof activity rows = %d, want 4", n)
	}
}

func TestProofRejectKeepsStageAndRequiresNote(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	customerID, orderID, _ := seedProofOrder(t, tenantDB, s, 1)
	v1 := submitProof(t, s, orderID, 1, nil)

	if _, err := s.DecideProof(ctx, customerID, 1, v1.PublicID, false, "  ", time.Now()); !errors.Is(err, store.ErrProofNoteRequired) {
		t.Fatalf("reject without note err = %v, want ErrProofNoteRequired", err)
	}
	got, err := s.DecideProof(ctx, customerID, 1, v1.PublicID, false, "غيّر رقم التليفون", time.Now())
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if got.Status != store.ProofStatusRejected || got.CustomerNote != "غيّر رقم التليفون" {
		t.Fatalf("rejected proof = %+v", got)
	}
	stage, due := orderStageDue(t, tenantDB, orderID)
	if stage != "تصميم" || due != "2026-12-20" {
		t.Fatalf("after reject stage/due = %q/%q, want تصميم/2026-12-20 (unchanged)", stage, due)
	}
}

func TestProofForeignCustomerAndBranchInvisible(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatal(err)
	}
	customerID, orderID, _ := seedProofOrder(t, tenantDB, s, 1)
	res, err := tenantDB.Exec(
		"INSERT INTO customers (public_id, name) VALUES ('proofcust000000000000002', 'عميل تاني')",
	)
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	other := store.Customer{ID: otherID}
	v1 := submitProof(t, s, orderID, 1, nil)

	// Another customer: indistinguishable from unknown.
	if _, err := s.DecideProof(ctx, other.ID, 0, v1.PublicID, true, "", time.Now()); !errors.Is(err, store.ErrProofNotFound) {
		t.Fatalf("foreign customer err = %v, want ErrProofNotFound", err)
	}
	// Own customer but a token scoped to another branch.
	if _, err := s.DecideProof(ctx, customerID, 2, v1.PublicID, true, "", time.Now()); !errors.Is(err, store.ErrProofNotFound) {
		t.Fatalf("foreign branch err = %v, want ErrProofNotFound", err)
	}
	if _, err := s.DecideProof(ctx, customerID, 1, "000000000000000000000000", true, "", time.Now()); !errors.Is(err, store.ErrProofNotFound) {
		t.Fatalf("unknown err = %v, want ErrProofNotFound", err)
	}
	// Portal list: own only, branch-scoped.
	own, err := s.PortalProofs(ctx, customerID, 1)
	if err != nil || len(own) != 1 {
		t.Fatalf("PortalProofs own = %v, %v", own, err)
	}
	foreign, err := s.PortalProofs(ctx, other.ID, 0)
	if err != nil || len(foreign) != 0 {
		t.Fatalf("PortalProofs foreign = %v, %v; want empty", foreign, err)
	}
	wrongBranch, err := s.PortalProofs(ctx, customerID, 2)
	if err != nil || len(wrongBranch) != 0 {
		t.Fatalf("PortalProofs wrong branch = %v, %v; want empty", wrongBranch, err)
	}
	// Still pending after all foreign attempts.
	proofs, _ := s.ListProofsForOrder(ctx, orderID)
	if proofs[0].Status != store.ProofStatusPending {
		t.Fatalf("status = %q after foreign attempts, want pending", proofs[0].Status)
	}
}

func TestWorkTicketHardBlockedWithoutApprovedProof(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	customerID, orderID, orderPublicID := seedProofOrder(t, tenantDB, s, 1)

	// No proof at all.
	if _, err := s.WorkTicket(ctx, orderPublicID); !errors.Is(err, store.ErrNoApprovedProof) {
		t.Fatalf("no proof err = %v, want ErrNoApprovedProof", err)
	}
	// Pending proof only.
	v1 := submitProof(t, s, orderID, 1, nil)
	if _, err := s.WorkTicket(ctx, orderPublicID); !errors.Is(err, store.ErrNoApprovedProof) {
		t.Fatalf("pending err = %v, want ErrNoApprovedProof", err)
	}
	// Rejected proof only.
	if _, err := s.DecideProof(ctx, customerID, 1, v1.PublicID, false, "لا", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WorkTicket(ctx, orderPublicID); !errors.Is(err, store.ErrNoApprovedProof) {
		t.Fatalf("rejected err = %v, want ErrNoApprovedProof", err)
	}
	// Approved latest proof: ticket renders with that version.
	v2 := submitProof(t, s, orderID, 1, nil)
	if _, err := s.DecideProof(ctx, customerID, 1, v2.PublicID, true, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	ticket, err := s.WorkTicket(ctx, orderPublicID)
	if err != nil {
		t.Fatalf("WorkTicket approved: %v", err)
	}
	if ticket.ProofVersion != 2 || ticket.CustomerName != "عميل البروفة" || ticket.BranchID != 1 {
		t.Fatalf("ticket = %+v", ticket)
	}
	// A newer pending version re-blocks: the approved art is stale.
	submitProof(t, s, orderID, 1, nil)
	if _, err := s.WorkTicket(ctx, orderPublicID); !errors.Is(err, store.ErrNoApprovedProof) {
		t.Fatalf("newer pending err = %v, want ErrNoApprovedProof", err)
	}
	// Unknown order is ErrNoRows, not the proof block.
	if _, err := s.WorkTicket(ctx, "000000000000000000000000"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown order err = %v, want sql.ErrNoRows", err)
	}
}

func TestSubmitProofValidatesTurnaroundAndOrder(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	_, orderID, _ := seedProofOrder(t, tenantDB, s, 1)
	neg := -1
	if _, err := s.SubmitProof(ctx, store.ProofInput{
		OrderID: orderID, FilePath: "x.pdf", BranchID: 1, CreatedBy: 1, TurnaroundDays: &neg,
	}); err == nil {
		t.Fatal("negative turnaround accepted")
	}
	if _, err := s.SubmitProof(ctx, store.ProofInput{
		OrderID: 999999, FilePath: "x.pdf", BranchID: 1, CreatedBy: 1,
	}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown order err = %v, want sql.ErrNoRows", err)
	}
}

// TestProofReadinessRoundTripAndPortalScope: the warning-only
// readiness summary stored via ProofInput comes back on the staff
// list and the customer's portal list, stays invisible to another
// customer / another branch scope, and never affects DecideProof.
func TestProofReadinessRoundTripAndPortalScope(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})
	customerID, orderID, _ := seedProofOrder(t, tenantDB, s, 1)

	const summary = "جاهزية الطباعة (تحذير فقط — الاعتماد متاح):\nتنبيه: فيه ألوان RGB"
	p, err := s.SubmitProof(ctx, store.ProofInput{
		OrderID: orderID, FilePath: "0123456789abcdef0123456789abcdef.pdf",
		OriginalName: "art.pdf", Ext: ".pdf", SizeBytes: 456,
		Readiness: summary, BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatalf("SubmitProof: %v", err)
	}
	if p.Readiness != summary {
		t.Fatalf("submitted readiness = %q, want %q", p.Readiness, summary)
	}
	listed, err := s.ListProofsForOrder(ctx, orderID)
	if err != nil || len(listed) != 1 || listed[0].Readiness != summary {
		t.Fatalf("ListProofsForOrder = %+v, %v", listed, err)
	}
	portal, err := s.PortalProofs(ctx, customerID, 1)
	if err != nil || len(portal) != 1 || portal[0].Readiness != summary {
		t.Fatalf("PortalProofs own = %+v, %v", portal, err)
	}
	// Other branch scope and foreign customer: no proof, no summary.
	if other, err := s.PortalProofs(ctx, customerID, 2); err != nil || len(other) != 0 {
		t.Fatalf("PortalProofs other branch = %+v, %v", other, err)
	}
	if foreign, err := s.PortalProofs(ctx, customerID+999, 1); err != nil || len(foreign) != 0 {
		t.Fatalf("PortalProofs foreign = %+v, %v", foreign, err)
	}
	// Approval ignores the warning entirely.
	decided, err := s.DecideProof(ctx, customerID, 1, p.PublicID, true, "", time.Now())
	if err != nil || decided.Status != store.ProofStatusApproved || decided.Readiness != summary {
		t.Fatalf("DecideProof = %+v, %v", decided, err)
	}
}
