package store_test

import (
	"context"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// FIX-EMP-COUNT regression (Instinct, PR #46): orders.assignee_id is a
// users.id FK, so an order assigned to user wael (users.id=2) must
// never surface as a count on the unrelated employee Sara
// (employees.id=2). Since Task 32 the only path from a user count to
// an employee is the explicit employees.user_id link — Sara here is
// UNLINKED, so she carries no count (shown as —) in the employees
// list and in reports, while reports still label the count as the
// assignee USER's. RED first: this scenario failed against the old
// id-equality join (Sara showed 1).
func TestEmployeeCountNotFromAssigneeUserID(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxEmployees: 10})

	// Employee Sara gets employees.id=2 (after a first employee).
	if _, err := s.AddEmployee(ctx, store.Employee{Name: "أحمد", Salary: 700000, GraceMinutes: 15, BranchID: 1}); err != nil {
		t.Fatal(err)
	}
	sara, err := s.AddEmployee(ctx, store.Employee{Name: "سارة", Salary: 600000, GraceMinutes: 15, BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if sara.ID != 2 {
		t.Fatalf("Sara employees.id = %d, want 2 (fixture for the id collision)", sara.ID)
	}
	// User wael is users.id=2 — a different person from Sara.
	if _, err := tenantDB.Exec(
		`INSERT INTO users (id, public_id, login, password_hash, name, role, must_change)
		 VALUES (2, 'wael00000000000000000002', 'wael', 'x', 'وائل', 'workshop', 0)`,
	); err != nil {
		t.Fatalf("seed user wael: %v", err)
	}
	if _, err := tenantDB.Exec(
		`INSERT INTO orders (public_id, stage_id, assignee_id, branch_id)
		 SELECT 'ordwael00000000000000001', id, 2, 1 FROM stages WHERE name = 'جديد'`,
	); err != nil {
		t.Fatalf("seed order assigned to wael: %v", err)
	}

	// The employees list still returns Sara — unlinked (UserID 0), so
	// no order count attaches to her identity (the UI shows —), never
	// wael's 1 through the coinciding id.
	employees, err := s.ListEmployees(ctx, store.BranchScope{CrossBranch: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(employees) != 2 || employees[1].Name != "سارة" ||
		employees[1].UserID != 0 || employees[1].OrderCount != 0 {
		t.Fatalf("employees = %+v, want أحمد then سارة unlinked with no count", employees)
	}

	// The count exists exactly once, labelled as wael the USER.
	counts, err := s.AssigneeOrderCounts(ctx, store.BranchScope{CrossBranch: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 1 || counts[0].UserID != 2 || counts[0].Name != "وائل" || counts[0].OrderCount != 1 {
		t.Fatalf("assignee counts = %+v, want only user 2 وائل with 1", counts)
	}

	// Reports likewise: assignees are users (وائل with 1); Sara appears
	// only as an unlinked employee (Linked=false, shown as —), never
	// credited with wael's order.
	sum, err := s.MonthlySummary(ctx, store.BranchScope{CrossBranch: true}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Assignees) != 1 || sum.Assignees[0].Name != "وائل" || sum.Assignees[0].OrderCount != 1 {
		t.Fatalf("report assignees = %+v, want only وائل with 1 (never سارة)", sum.Assignees)
	}
	for _, emp := range sum.Employees {
		if emp.Name == "سارة" && (emp.Linked || emp.OrderCount != 0) {
			t.Fatalf("report employees = %+v, want سارة unlinked with no count", sum.Employees)
		}
	}
}
