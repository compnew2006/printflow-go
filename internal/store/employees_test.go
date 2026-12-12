package store_test

import (
	"context"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

func TestHourlyRate(t *testing.T) {
	if got := store.HourlyRate(money.Piaster(700000)); got != money.Piaster(2917) {
		t.Fatalf("HourlyRate(700000) = %d, want 2917 (7000/30/8 = 29.17 EGP)", got)
	}
	if got := store.HourlyRate(0); got != 0 {
		t.Fatalf("HourlyRate(0) = %d, want 0", got)
	}
	// Half-up: 120 piasters / 240 = 0.5 -> 1.
	if got := store.HourlyRate(money.Piaster(120)); got != 1 {
		t.Fatalf("HourlyRate(120) = %d, want 1 (half-up)", got)
	}
}

func TestEmployeeMigrationDefaults(t *testing.T) {
	tenantDB := openTenantDB(t)
	if _, err := tenantDB.Exec(
		`INSERT INTO employees (public_id, name) VALUES ('aaaaaaaaaaaaaaaaaaaaaaaa', 'افتراضي')`,
	); err != nil {
		t.Fatalf("insert with defaults: %v", err)
	}
	var salary, fridayOff, overtime, grace, branchID int64
	var workStart, workEnd string
	if err := tenantDB.QueryRow(
		`SELECT salary, work_start, work_end, friday_off, overtime_x1_5, grace_minutes, branch_id
		 FROM employees WHERE name = 'افتراضي'`,
	).Scan(&salary, &workStart, &workEnd, &fridayOff, &overtime, &grace, &branchID); err != nil {
		t.Fatal(err)
	}
	if salary != 0 || workStart != "09:00" || workEnd != "17:00" || fridayOff != 1 ||
		overtime != 1 || grace != 15 || branchID != 1 {
		t.Fatalf("defaults = salary %d %s-%s friday %d overtime %d grace %d branch %d, want 0 09:00-17:00 1 1 15 1",
			salary, workStart, workEnd, fridayOff, overtime, grace, branchID)
	}
}

func TestAddEmployeeValidationAndLimit(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxEmployees: 1})

	if _, err := s.AddEmployee(ctx, store.Employee{Name: "   ", Salary: 700000, BranchID: 1}); err == nil ||
		!strings.Contains(err.Error(), "اسم الموظف مطلوب") {
		t.Fatalf("blank name err = %v, want Arabic اسم الموظف مطلوب", err)
	}
	if _, err := s.AddEmployee(ctx, store.Employee{Name: "أحمد", Salary: -1, BranchID: 1}); err == nil ||
		!strings.Contains(err.Error(), "المرتب") {
		t.Fatalf("negative salary err = %v, want Arabic salary refusal", err)
	}
	if _, err := s.AddEmployee(ctx, store.Employee{
		Name: "أحمد", Salary: 700000, WorkStart: "25:00", BranchID: 1,
	}); err == nil || !strings.Contains(err.Error(), "وقت") {
		t.Fatalf("bad work_start err = %v, want Arabic time refusal", err)
	}
	if _, err := s.AddEmployee(ctx, store.Employee{
		Name: "أحمد", Salary: 700000, GraceMinutes: 121, BranchID: 1,
	}); err == nil || !strings.Contains(err.Error(), "السماح") {
		t.Fatalf("grace 121 err = %v, want Arabic grace refusal", err)
	}

	emp, err := s.AddEmployee(ctx, store.Employee{
		Name: "أحمد", Salary: 700000, WorkStart: "09:00", WorkEnd: "17:00",
		FridayOff: true, OvertimeX15: true, GraceMinutes: 15, BranchID: 1,
	})
	if err != nil {
		t.Fatalf("AddEmployee: %v", err)
	}
	if emp.ID == 0 || emp.PublicID == "" || emp.HourlyRate != money.Piaster(2917) {
		t.Fatalf("employee = %+v, want id/public_id and hourly 2917", emp)
	}

	// Limit: max_employees=1, second add refused Arabic, nothing stored.
	if _, err := s.AddEmployee(ctx, store.Employee{Name: "سارة", Salary: 500000, BranchID: 1}); err == nil ||
		!strings.Contains(err.Error(), "للحد الأقصى لعدد الموظفين (1)") {
		t.Fatalf("over-limit err = %v, want Arabic limit refusal naming 1", err)
	}
	var n int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM employees").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("employees = %d, want 1 (refused adds stored nothing)", n)
	}
}

func TestListEmployeesBranchScopeAndAssigneeCounts(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxEmployees: 10})
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatal(err)
	}
	a, err := s.AddEmployee(ctx, store.Employee{Name: "أحمد", Salary: 700000, GraceMinutes: 15, BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.AddEmployee(ctx, store.Employee{Name: "سارة", Salary: 600000, GraceMinutes: 15, BranchID: 2})
	if err != nil {
		t.Fatal(err)
	}

	// orders.assignee_id references users(id) (migration 022) and the
	// employee count joins through employees.user_id only (Task 32):
	// seed users whose ids coincide with the employee ids and LINK
	// each employee to its user, then real assigned orders. The user
	// counts are the USER accounts' (FIX-EMP-COUNT); the employee
	// counts reach the employees only through the explicit link.
	for _, id := range []int64{a.ID, b.ID} {
		if _, err := tenantDB.Exec(
			`INSERT INTO users (id, public_id, login, password_hash, name, role, must_change)
			 VALUES (?, printf('%024d', ?), printf('user%d', ?), 'x', printf('مستخدم %d', ?), 'employee', 0)`,
			id, id, id, id,
		); err != nil {
			t.Fatalf("seed user %d: %v", id, err)
		}
		if _, err := tenantDB.Exec(
			"UPDATE employees SET user_id = ? WHERE id = ?", id, id,
		); err != nil {
			t.Fatalf("link employee %d: %v", id, err)
		}
	}
	seedAssigned := func(publicID string, assignee any) {
		t.Helper()
		if _, err := tenantDB.Exec(
			`INSERT INTO orders (public_id, stage_id, assignee_id, branch_id)
			 SELECT ?, id, ?, 1 FROM stages WHERE name = 'جديد'`, publicID, assignee,
		); err != nil {
			t.Fatalf("seed order %s: %v", publicID, err)
		}
	}
	seedAssigned("aaaaaaaaaaaaaaaaaaaaaaaa", a.ID)
	seedAssigned("bbbbbbbbbbbbbbbbbbbbbbbb", a.ID)
	seedAssigned("cccccccccccccccccccccccc", b.ID)
	seedAssigned("dddddddddddddddddddddddd", nil)

	counts, err := s.AssigneeOrderCounts(ctx, store.BranchScope{CrossBranch: true})
	if err != nil {
		t.Fatalf("AssigneeOrderCounts: %v", err)
	}
	if len(counts) != 2 || counts[0].UserID != a.ID || counts[0].OrderCount != 2 ||
		counts[1].UserID != b.ID || counts[1].OrderCount != 1 {
		t.Fatalf("assignee counts = %+v, want user %d:2 then user %d:1", counts, a.ID, b.ID)
	}
	// Branch scope counts only that branch's orders (all seeded in 1).
	branch2Counts, err := s.AssigneeOrderCounts(ctx, store.BranchScope{BranchID: 2})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range branch2Counts {
		if c.OrderCount != 0 {
			t.Fatalf("branch-2 assignee counts = %+v, want all zero", branch2Counts)
		}
	}

	// The per-user map (keyed by USER id) agrees.
	byUser, err := s.EmployeeOrderCounts(ctx)
	if err != nil {
		t.Fatalf("EmployeeOrderCounts: %v", err)
	}
	if byUser[a.ID] != 2 || byUser[b.ID] != 1 || len(byUser) != 2 {
		t.Fatalf("EmployeeOrderCounts = %v, want {%d:2 %d:1}", byUser, a.ID, b.ID)
	}

	branch1, err := s.ListEmployees(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(branch1) != 1 || branch1[0].Name != "أحمد" || branch1[0].OrderCount != 2 ||
		branch1[0].UserID != a.ID || branch1[0].HourlyRate != money.Piaster(2917) {
		t.Fatalf("branch1 list = %+v, want only أحمد linked, 2 orders, hourly 2917", branch1)
	}
	cross, err := s.ListEmployees(ctx, store.BranchScope{CrossBranch: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(cross) != 2 || cross[1].Name != "سارة" || cross[1].OrderCount != 1 {
		t.Fatalf("cross list = %+v, want both employees with linked counts 2/1", cross)
	}
}
