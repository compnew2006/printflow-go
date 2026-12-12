// Tests for the permission-key model (internal/auth/permissions.go).
//
// TDD: written before the implementation (RED first). The boundary
// under test: no user_permissions table exists yet (Task 32's job) and
// the MT8 roles do not exist yet, so only the admin roles that exist
// today may pass; every other role fails closed.
package auth_test

import (
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
)

func TestPermissionKey(t *testing.T) {
	if got := auth.PermissionKey("customers", "view"); got != "customers.view" {
		t.Fatalf("PermissionKey(customers, view) = %q, want customers.view", got)
	}
	if got := auth.PermissionKey("invoices", "create"); got != "invoices.create" {
		t.Fatalf("PermissionKey(invoices, create) = %q, want invoices.create", got)
	}
}

func TestIsAdminRole(t *testing.T) {
	for _, role := range []string{"admin", "super_admin"} {
		if !auth.IsAdminRole(role) {
			t.Fatalf("IsAdminRole(%q) = false, want true", role)
		}
	}
	for _, role := range []string{"", "staff", "workshop", "management", "designer"} {
		if auth.IsAdminRole(role) {
			t.Fatalf("IsAdminRole(%q) = true, want false", role)
		}
	}
}

func TestHasPermission(t *testing.T) {
	sqldb, err := db.Open(t.TempDir() + "/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqldb.Close() })

	admin := &auth.User{ID: 1, Login: "admin", Role: "admin"}
	ok, err := auth.HasPermission(sqldb, admin, "customers", "view")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("admin denied customers.view")
	}

	superAdmin := &auth.User{ID: 1, Login: "root", Role: "super_admin"}
	ok, err = auth.HasPermission(sqldb, superAdmin, "tenants", "create")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("super_admin denied tenants.create")
	}

	// Fail closed: a non-admin role has no stored permissions yet, so
	// it is denied — never silently granted.
	staff := &auth.User{ID: 2, Login: "staff", Role: "staff"}
	ok, err = auth.HasPermission(sqldb, staff, "customers", "view")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("non-admin staff granted customers.view")
	}

	ok, err = auth.HasPermission(sqldb, nil, "customers", "view")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("nil user granted a permission")
	}
}
