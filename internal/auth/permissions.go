// Permission keys and the server-side permission check.
//
// Permission keys are "screen.op" (for example "customers.view"): the
// screen is one of the 16 screens and the operation one of the 30
// operations of the original system. The full screen/operation
// catalogue and the per-user permission rows are NOT defined here —
// they arrive with Task 32 (users + server-enforced permissions UI)
// and the MT8 roles (workshop/management/designer).
//
// Boundary (fail closed): today the only stored permission data is the
// users.role column, read from the database at session resolution
// (auth.UserFromRequest joins sessions to users; the role never comes
// from the request). There is no user_permissions table yet, so a
// non-admin user has no stored permissions to grant and is denied.
// The only roles that exist in the codebase today are "admin" (the
// first tenant admin seeded by tenant.Provision) and "super_admin"
// (synthesised by auth.SuperAdminFromRequest for system-DB sessions);
// both hold every permission. Do NOT extend this list with MT8 role
// names here — MT8 defines them and their keys.
package auth

import "database/sql"

// PermissionKey builds the permission key for an operation on a
// screen: screen + "." + op (for example "customers.view").
func PermissionKey(screen, op string) string {
	return screen + "." + op
}

// IsAdminRole reports whether role is one of the admin roles that
// exist today ("admin" for a tenant admin, "super_admin" for a
// system-DB super-admin session). Admins hold every permission.
func IsAdminRole(role string) bool {
	return role == "admin" || role == "super_admin"
}

// HasPermission reports whether user may perform op on screen.
//
// The check reads the user's stored permissions from db — today that
// is only the users.role column (already read from db at session
// resolution and carried on user.Role; never a request field). A nil
// user is denied. An admin role is allowed. Any other role is denied:
// with no user_permissions table yet (Task 32) there is nothing stored
// that could grant it, so the only honest answer is no.
//
// db, screen and op are kept in the signature so Task 32's per-user
// lookup lands here without changing callers; db is unused until then.
func HasPermission(db *sql.DB, user *User, screen, op string) (bool, error) {
	if user == nil {
		return false, nil
	}
	if IsAdminRole(user.Role) {
		return true, nil
	}
	return false, nil
}
