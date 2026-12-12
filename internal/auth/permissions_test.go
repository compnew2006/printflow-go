// Tests for the permission-key model (internal/auth/permissions.go).
// Task 32 catalogue/override tests live in permissions_task32_test.go.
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

// TestHasPermissionMT8Roles pins the MT8 role semantics inside the
// Task 32 role defaults: workshop/designer hold their own keys,
// management sees everything but holds no transition key, admin and
// owner hold everything, unknown roles stay denied (fail closed).
func TestHasPermissionMT8Roles(t *testing.T) {
	sqldb, err := db.Open(t.TempDir() + "/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqldb.Close() })

	user := func(role string) *auth.User {
		return &auth.User{ID: 2, Login: role, Role: role}
	}
	allowed := func(role, screen, op string) {
		t.Helper()
		ok, err := auth.HasPermission(sqldb, user(role), screen, op)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Fatalf("role %q denied %s.%s, want allowed", role, screen, op)
		}
	}
	denied := func(role, screen, op string) {
		t.Helper()
		ok, err := auth.HasPermission(sqldb, user(role), screen, op)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			t.Fatalf("role %q granted %s.%s, want denied", role, screen, op)
		}
	}

	// Workshop: its own view + transition only.
	allowed("workshop", "workshop", "view")
	allowed("workshop", "workshop", "transition")
	denied("workshop", "management", "pricing.view")
	denied("workshop", "management", "approve")
	denied("workshop", "designer", "view")
	denied("workshop", "designer", "transition")
	denied("workshop", "customers", "view")

	// Designer: its own view + transition only (ADR-8).
	allowed("designer", "designer", "view")
	allowed("designer", "designer", "transition")
	denied("designer", "workshop", "view")
	denied("designer", "workshop", "transition")
	denied("designer", "management", "pricing.view")
	denied("designer", "management", "approve")

	// Management: pricing + approve, plus the workshop/designer views
	// (the design doc: management sees everything, stages included) —
	// but NOT the transitions: moving a stage forward is the workshop's
	// (or the designer's) job, and the move itself is decided by
	// workshop.ValidTransition.
	allowed("management", "management", "pricing.view")
	allowed("management", "management", "approve")
	allowed("management", "workshop", "view")
	allowed("management", "designer", "view")
	denied("management", "workshop", "transition")
	denied("management", "designer", "transition")
	allowed("management", "customers", "view")
	denied("management", "branches", "cross")
	denied("management", "users", "create")

	// Admin roles still hold everything, including the new keys.
	allowed("admin", "workshop", "transition")
	allowed("admin", "designer", "transition")
	allowed("admin", "management", "approve")
	allowed("super_admin", "workshop", "transition")
	allowed("super_admin", "management", "pricing.view")

	// Owner (Task 32) holds everything end-to-end.
	allowed("owner", "workshop", "view")
	allowed("owner", "management", "pricing.view")
	allowed("owner", "users", "permissions")

	// Unknown roles stay denied, even for the new keys.
	denied("staff", "workshop", "view")
	denied("staff", "workshop", "transition")
	denied("staff", "designer", "view")
	denied("staff", "management", "pricing.view")
	denied("", "workshop", "view")
}
