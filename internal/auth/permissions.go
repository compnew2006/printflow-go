// Permission keys and the server-side permission check.
//
// Permission keys are "screen.op" (for example "customers.view"): the
// screen is one of the 16 screens and the operation one of the 30
// operations of the original system. The full screen/operation
// catalogue and the per-user permission rows are NOT defined here —
// they arrive with Task 32 (users + server-enforced permissions UI).
//
// Boundary (fail closed): today the only stored permission data is the
// users.role column, read from the database at session resolution
// (auth.UserFromRequest joins sessions to users; the role never comes
// from the request). There is no user_permissions table yet, so a role
// holds only the keys its entry in roleKeys grants (MT8) or, for the
// admin roles, everything. Unknown roles hold nothing.
//
// MT8 roles (design doc §و + ADR-8):
//
//   - workshop: workshop.view, workshop.transition
//   - designer: designer.view, designer.transition
//   - management: management.pricing.view, management.approve, plus
//     workshop.view and designer.view — management sees everything,
//     stages included — but NOT the transition keys: moving a stage
//     forward is the workshop's (or the designer's) job, and the move
//     itself is decided by workshop.ValidTransition. A management
//     backward move is gated on management.approve.
//   - admin / super_admin: every key (IsAdminRole, unchanged).
//   - "owner" is NOT in roleKeys: it is named in the brief's
//     CanSeePricing but is not a stored role in the design doc, so it
//     fails closed here. Task 32 must define it (or confirm owner ==
//     admin) before granting it anything; workshop.CanSeePricing and
//     workshop.ValidTransition already treat it as privileged, in the
//     pure functions, per the brief's literal wording.
package auth

import "database/sql"

// roleKeys maps a stored non-admin role to exactly the permission keys
// it holds. It is the single place Task 32 consults when it adds the
// user_permissions table: per-user rows will replace (not extend) this
// map's authority for the roles they cover.
var roleKeys = map[string][]string{
	"workshop":   {"workshop.view", "workshop.transition"},
	"designer":   {"designer.view", "designer.transition"},
	"management": {"management.pricing.view", "management.approve", "workshop.view", "designer.view"},
}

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
// user is denied. An admin role is allowed. Any other role is allowed
// only when the key is in its roleKeys entry; with no
// user_permissions table yet (Task 32) there is nothing else stored
// that could grant it, so the only honest answer for any other key is
// no.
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
	key := PermissionKey(screen, op)
	for _, k := range roleKeys[user.Role] {
		if k == key {
			return true, nil
		}
	}
	return false, nil
}
