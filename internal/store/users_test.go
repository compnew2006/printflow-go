package store_test

import (
	"context"
	"errors"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// Task 32 store: create user enforces the users limit via a sentinel,
// duplicate login is its own sentinel, permissions persist, branch +
// employee link assignment validates conflicts.
func TestStoreUsersCreateLimitDuplicate(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3, MaxUsers: 2, MaxEmployees: 10})

	admin, err := s.CreateUser(ctx, store.NewUser{
		Login: "admin", Name: "الأدمن", Role: "admin",
		PasswordHash: "hash", BranchID: 1, ActorID: 0, ActorBranchID: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if admin.PublicID == "" || !admin.MustChange || admin.BranchID != 1 {
		t.Fatalf("created admin = %+v, want public id, must_change, branch 1", admin)
	}
	if _, err := s.CreateUser(ctx, store.NewUser{
		Login: "admin", Name: "مكرر", Role: "employee",
		PasswordHash: "hash", BranchID: 1, ActorID: admin.ID, ActorBranchID: 1,
	}); !errors.Is(err, store.ErrDuplicateLogin) {
		t.Fatalf("duplicate login err = %v, want ErrDuplicateLogin", err)
	}
	emp, err := s.CreateUser(ctx, store.NewUser{
		Login: "emp", Name: "موظف", Role: "employee",
		PasswordHash: "hash", BranchID: 1, ActorID: admin.ID, ActorBranchID: 1,
	})
	if err != nil {
		t.Fatalf("CreateUser emp: %v", err)
	}
	if _, err := s.CreateUser(ctx, store.NewUser{
		Login: "third", Name: "تالت", Role: "employee",
		PasswordHash: "hash", BranchID: 1, ActorID: admin.ID, ActorBranchID: 1,
	}); !errors.Is(err, limits.ErrUsersLimit) {
		t.Fatalf("over-limit err = %v, want limits.ErrUsersLimit sentinel", err)
	}
	if _, err := s.CreateUser(ctx, store.NewUser{
		Login: "x", Name: "x", Role: "nope",
		PasswordHash: "hash", BranchID: 1, ActorID: admin.ID, ActorBranchID: 1,
	}); err == nil {
		t.Fatal("invalid role accepted")
	}

	// Permissions persist + unknown keys refused.
	if err := s.SetUserPermissions(ctx, admin.ID, 1, emp.PublicID, map[string]bool{
		"users.view": true, "customers.create": false,
	}); err != nil {
		t.Fatalf("SetUserPermissions: %v", err)
	}
	var allowed int
	if err := tenantDB.QueryRow(
		`SELECT allowed FROM permissions WHERE user_id = ? AND screen = 'users' AND operation = 'view'`,
		emp.ID,
	).Scan(&allowed); err != nil || allowed != 1 {
		t.Fatalf("stored users.view allowed = %d (%v), want 1", allowed, err)
	}
	if err := s.SetUserPermissions(ctx, admin.ID, 1, emp.PublicID, map[string]bool{
		"nope.view": true,
	}); err == nil {
		t.Fatal("unknown permission key accepted")
	}
	if err := s.SetUserPermissions(ctx, admin.ID, 1, "does-not-exist", map[string]bool{
		"users.view": true,
	}); !errors.Is(err, store.ErrUserNotFound) {
		t.Fatalf("unknown user err = %v, want ErrUserNotFound", err)
	}

	// Branch + employee link.
	employee, err := s.AddEmployee(ctx, store.Employee{Name: "مرتبط", Salary: 100, BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AssignUserBranch(ctx, admin.ID, 1, emp.PublicID, 1, employee.PublicID); err != nil {
		t.Fatalf("AssignUserBranch: %v", err)
	}
	users, err := s.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, u := range users {
		if u.Login == "emp" {
			found = true
			if u.EmployeeName != "مرتبط" || u.BranchName == "" || u.Role != "employee" {
				t.Fatalf("listed emp = %+v, want linked employee + branch name", u)
			}
		}
	}
	if !found {
		t.Fatalf("ListUsers missing emp: %+v", users)
	}
	if err := s.AssignUserBranch(ctx, admin.ID, 1, admin.PublicID, 1, employee.PublicID); err == nil {
		t.Fatal("linking an already-linked employee to another user accepted")
	}
	if err := s.AssignUserBranch(ctx, admin.ID, 1, emp.PublicID, 999, ""); err == nil {
		t.Fatal("assigning a nonexistent branch accepted")
	}
}
