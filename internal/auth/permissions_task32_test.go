package auth_test

import (
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/db"
)

// Task 32: catalogue shape — 18 screen switches + 44 operation (Task F3 followups.view, Task F4 invoices.payment,
// Task F5 purchase_orders.view/create/receive, Task F8 shipments.view/manage, Task F9 workshop.scan)
// switches, every switch either enforced somewhere or labelled with
// why it is not (yet) wired. No switch may silently do nothing.
func TestPermissionCatalogueShape(t *testing.T) {
	if got := len(auth.ScreenSwitches); got != 19 {
		t.Fatalf("screen switches = %d, want 19", got)
	}
	if got := len(auth.OperationSwitches); got != 45 {
		t.Fatalf("operation switches = %d, want 45", got)
	}
	seen := map[string]bool{}
	for _, sw := range auth.AllSwitches() {
		if sw.Screen == "" || sw.Operation == "" || sw.Label == "" {
			t.Fatalf("switch %+v missing screen/operation/label", sw)
		}
		if seen[sw.Key()] {
			t.Fatalf("duplicate switch %q", sw.Key())
		}
		seen[sw.Key()] = true
		if !sw.Enforced && sw.Note == "" {
			t.Fatalf("switch %q neither enforced nor labelled", sw.Key())
		}
		if !auth.IsCatalogueKey(sw.Screen, sw.Operation) {
			t.Fatalf("IsCatalogueKey(%q) = false for catalogue switch", sw.Key())
		}
	}
	for _, key := range []string{
		"users.view", "users.create", "users.permissions", "customers.view",
		"customers.create", "customers.delete", "customers.portal", "branches.cross", "followups.view",
		"workshop.view", "workshop.transition", "designer.view",
		"designer.transition", "management.approve", "management.pricing.view",
	} {
		if !seen[key] {
			t.Fatalf("catalogue missing existing key %q", key)
		}
	}
	if auth.IsCatalogueKey("nope", "view") || auth.IsCatalogueKey("users", "nope") {
		t.Fatal("unknown key reported as catalogue key")
	}
}

// Honesty label (Instinct live execution 2026-12-12): the attendance
// XLSX upload is still a stub — it validates the file and stores
// nothing — so employees.attendance must be labelled incomplete in
// the catalogue (Enforced=false + Note, shown on /users), never
// claimed as a complete implemented operation. The key itself and
// its role defaults stay: the stub endpoint still gates on it.
func TestAttendanceSwitchLabelledIncomplete(t *testing.T) {
	for _, sw := range auth.AllSwitches() {
		if sw.Key() != "employees.attendance" {
			continue
		}
		if sw.Enforced {
			t.Fatal("employees.attendance marked enforced, but the import is a stub that stores nothing")
		}
		if sw.Note == "" {
			t.Fatal("employees.attendance has no incomplete-operation note for /users")
		}
		if !auth.IsCatalogueKey("employees", "attendance") {
			t.Fatal("employees.attendance dropped from catalogue keys")
		}
		if !auth.RoleDefault("management", "employees", "attendance") {
			t.Fatal("management lost employees.attendance default; gate behaviour must stay")
		}
		return
	}
	t.Fatal("catalogue missing employees.attendance")
}

// Owner holds every catalogue key end-to-end, and an explicit deny row
// cannot lock the owner out (documented decision). Explicit deny DOES
// override admin/management/employee defaults; explicit grant extends
// a role that lacks the key by default.
func TestOwnerAllAndExplicitDenyWins(t *testing.T) {
	sqldb, err := db.Open(t.TempDir() + "/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqldb.Close() })

	users := map[string]int64{"owner": 1, "admin": 2, "management": 3, "employee": 4}
	for role, id := range users {
		if _, err := sqldb.Exec(
			`INSERT INTO users (id, public_id, login, password_hash, name, role, must_change)
			 VALUES (?, printf('%024d', ?), ?, 'x', ?, ?, 0)`, id, id, role, role, role,
		); err != nil {
			t.Fatal(err)
		}
	}
	deny := func(userID int64, screen, op string) {
		t.Helper()
		if _, err := sqldb.Exec(
			`INSERT INTO permissions (user_id, screen, operation, allowed) VALUES (?, ?, ?, 0)`,
			userID, screen, op,
		); err != nil {
			t.Fatal(err)
		}
	}
	grant := func(userID int64, screen, op string) {
		t.Helper()
		if _, err := sqldb.Exec(
			`INSERT INTO permissions (user_id, screen, operation, allowed) VALUES (?, ?, ?, 1)`,
			userID, screen, op,
		); err != nil {
			t.Fatal(err)
		}
	}
	has := func(role string, id int64, screen, op string) bool {
		t.Helper()
		ok, err := auth.HasPermission(sqldb, &auth.User{ID: id, Role: role}, screen, op)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	// Owner: every catalogue key, even with deny rows present.
	deny(1, "users", "view")
	deny(1, "customers", "delete")
	for _, sw := range auth.AllSwitches() {
		if !has("owner", 1, sw.Screen, sw.Operation) {
			t.Fatalf("owner denied %q, want all", sw.Key())
		}
	}

	// Admin default is all, but explicit deny wins.
	if !has("admin", 2, "users", "view") {
		t.Fatal("admin denied users.view by default")
	}
	deny(2, "users", "view")
	if has("admin", 2, "users", "view") {
		t.Fatal("explicit deny did not override admin default")
	}
	if !has("admin", 2, "customers", "view") {
		t.Fatal("admin lost unrelated key after one deny")
	}

	// Management keeps MT8 semantics: no transitions, no cross by default.
	if has("management", 3, "workshop", "transition") || has("management", 3, "branches", "cross") {
		t.Fatal("management gained transition/cross by default")
	}
	if !has("management", 3, "management", "approve") || !has("management", 3, "reports", "view") {
		t.Fatal("management lost approve/reports default")
	}
	deny(3, "management", "approve")
	if has("management", 3, "management", "approve") {
		t.Fatal("explicit deny did not override management default")
	}
	grant(3, "branches", "cross")
	if !has("management", 3, "branches", "cross") {
		t.Fatal("explicit grant did not give management branches.cross")
	}

	// Employee subset: customers yes, users/reports/treasury no; grant extends.
	if !has("employee", 4, "customers", "view") || !has("employee", 4, "customers", "create") {
		t.Fatal("employee lost customers subset")
	}
	for _, key := range [][2]string{{"users", "view"}, {"reports", "view"}, {"treasury", "view"}, {"customers", "delete"}} {
		if has("employee", 4, key[0], key[1]) {
			t.Fatalf("employee granted %s.%s by default, want subset only", key[0], key[1])
		}
	}
	grant(4, "users", "view")
	if !has("employee", 4, "users", "view") {
		t.Fatal("explicit grant did not extend employee")
	}
	deny(4, "customers", "create")
	if has("employee", 4, "customers", "create") {
		t.Fatal("explicit deny did not override employee default")
	}
}
