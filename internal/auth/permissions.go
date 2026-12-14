// Permission catalogue and the server-side permission check (Task 32).
//
// The catalogue is the original system's 16 screen switches + 39
// operation switches (30 from Task 32 + customers.portal, Task F1,
// + followups.view, Task F3, + invoices.payment, Task F4,
// + purchase_orders.view/create/receive, Task F5,
// + shipments.view/manage, Task F8, + workshop.scan, Task F9),
// plus the POS cashier (EgyPrint item 1): the pos screen switch and
// pos.sell / pos.shift / pos.refund / pos.manage, plus the storefront
// inbox (EgyPrint item 2): storefront.view + storefront.manage —
// 19 + 45 = 64.
// The audit reports never enumerated the exact
// switches, so the catalogue is defined here from the design doc's
// 15 pages + the counters page (= 16 screens) and from the permission
// keys and endpoints that actually exist in this codebase
// (customers.view/delete, branches.cross, workshop/designer/
// management keys, every create/convert/finalise endpoint, …).
// Every switch either gates a complete server-side operation
// (Enforced) or carries a Note saying why it is not complete yet (a
// screen/endpoint that does not exist, or — employees.attendance —
// a stub endpoint that validates but stores nothing; its gate still
// applies, only the completeness claim is withheld) — no switch
// silently does nothing, which was the audit's High finding against
// the original.
//
// Resolution order in HasPermission (fail closed):
//
//  1. owner / super_admin: every key. An explicit deny row can never
//     lock the owner out of their own shop (documented decision; the
//     permissions UI also refuses to edit an owner's switches).
//  2. An explicit permissions row for the user (migration 026):
//     allowed = 0 denies even when the role default allows (explicit
//     deny wins), allowed = 1 grants even when the role default
//     denies. This is what makes a persisted switch change take
//     effect on the very next request.
//  3. The role default (roleDefaults below; admin = every key).
//     Unknown roles (legacy "staff", "cashier", …) hold nothing.
//
// Roles: owner (all), admin (all by default, deny rows still apply;
// only an owner may create an owner or edit an owner's switches),
// management (sees everything incl. pricing/reports/activity and
// users.view, but NOT workshop/designer transitions, NOT
// branches.cross, NOT user administration — existing MT8 semantics),
// employee (the day-to-day subset: customers/quotations/invoices/
// suppliers/expenses/counters/work-order pricing, no treasury,
// employees, reports, activity or users), workshop and designer
// (their MT8 keys plus dashboard/tracking; workshop also counters).
package auth

import (
	"database/sql"
	"errors"
	"fmt"
)

// Switch is one catalogue permission switch: a screen, an operation
// on it, its Arabic label for the users page, and whether the
// complete operation is implemented and enforced server-side today
// (Note explains the rest, including stubs whose gate already runs).
type Switch struct {
	Screen    string
	Operation string
	Label     string
	Enforced  bool
	Note      string
}

// Key is the dotted permission key, e.g. "customers.delete".
func (s Switch) Key() string { return PermissionKey(s.Screen, s.Operation) }

// ScreenSwitches are the 19 screen switches (operation "view"): the
// design doc's 15 pages plus machine counters. External costs and
// fixed assets were wired in Task 33; inventory was wired in Task 35
// (catalog page + paper photos), so every screen switch is enforced.
var ScreenSwitches = []Switch{
	{"dashboard", "view", "لوحة التحكم", true, ""},
	{"work_orders", "view", "أمر شغل جديد / التسعير", true, ""},
	{"tracking", "view", "تتبع أوامر الشغل", true, ""},
	{"quotations", "view", "عروض الأسعار", true, ""},
	{"treasury", "view", "الخزينة", true, ""},
	{"customers", "view", "العملاء", true, ""},
	{"suppliers", "view", "الموردون", true, ""},
	{"expenses", "view", "المصروفات", true, ""},
	{"external_costs", "view", "تكاليف الشغل الخارجي", true, ""},
	{"inventory", "view", "الخامات والمخزون", true, ""}, // Task 35: gates the catalog page + paper photos
	{"assets", "view", "الأصول الثابتة", true, ""},
	{"employees", "view", "الموظفون والمرتبات", true, ""},
	{"counters", "view", "عدادات الماكينات", true, ""},
	{"activity", "view", "سجل النشاط", true, ""},
	{"reports", "view", "التقارير", true, ""},
	{"users", "view", "المستخدمون والصلاحيات", true, ""},
	{"pos", "view", "نقطة البيع (الكاشير)", true, ""},       // EgyPrint item 1: GET /pos
	{"storefront", "view", "طلبات المتجر (عرض)", true, ""},  // EgyPrint item 2: GET /storefront-requests
	{"settings", "view", "إعدادات المنظمة (عرض)", true, ""}, // owner order 2026-12-14: GET /settings
}

// OperationSwitches are the 45 operation switches. Each enforced one
// names a real, complete endpoint/check in this codebase; the rest
// are labelled with what is missing (endpoint, or — attendance —
// the import itself behind its stub).
var OperationSwitches = []Switch{
	{"customers", "create", "إضافة عميل", true, ""},
	{"customers", "delete", "حذف عميل", true, ""},
	{"customers", "portal", "رابط بوابة العميل (إصدار / إلغاء)", true, ""}, // Task F1
	{"customers", "edit", "تعديل عميل", true, ""},                          // EgyPrint item 3: price-level edit on the profile
	{"suppliers", "create", "إضافة مورد", true, ""},
	{"suppliers", "delete", "حذف مورد", false, "مفيش حذف مورد لسه — المفتاح محفوظ وهيتفعّل معاه"},
	{"expenses", "create", "إضافة مصروف", true, ""},
	{"expenses", "delete", "حذف مصروف", false, "مفيش حذف مصروف لسه — المفتاح محفوظ وهيتفعّل معاه"},
	{"treasury", "wallet.create", "إضافة محفظة خزينة", true, ""},
	{"treasury", "movement.create", "حركة خزينة (داخل/خارج)", true, ""},
	{"employees", "create", "إضافة موظف", true, ""},
	{"employees", "attendance", "استيراد الحضور", false, "استيراد الحضور لسه ما اتبناش — الرفع الحالي بيتحقق من الملف بس ومبيخزّنش حاجة (مرحلة جاية) — المفتاح محفوظ وهيتفعّل كامل معاه"},
	{"counters", "record", "تسجيل قراءة عداد", true, ""},
	{"quotations", "create", "إضافة عرض سعر", true, ""},
	{"quotations", "convert", "تحويل عرض السعر", true, ""},
	{"invoices", "view", "عرض فاتورة", true, ""},
	{"invoices", "create", "إنشاء فاتورة / إضافة بند", true, ""},
	{"invoices", "finalise", "إقفال فاتورة", true, ""},
	{"invoices", "payment", "تسجيل دفعة على فاتورة", true, ""}, // Task F4
	{"workshop", "view", "عرض الورشة", true, ""},
	{"workshop", "transition", "تحريك مرحلة (ورشة)", true, ""},
	{"workshop", "scan", "مسح باركود الورشة (قياس زمن الشغل)", true, ""}, // Task F9: GET+POST /scan
	{"designer", "view", "عرض التصميم", true, ""},
	{"designer", "transition", "تحريك مرحلة (تصميم)", true, ""},
	{"management", "approve", "اعتماد الإدارة (رجوع مرحلة / حذف عرض)", true, ""},
	{"management", "pricing.view", "رؤية الأسعار والأرباح", true, ""},
	{"branches", "cross", "رؤية كل الفروع", true, ""},
	{"stages", "settings", "إعدادات المراحل", true, ""},
	{"users", "create", "إضافة مستخدم", true, ""},
	{"users", "permissions", "تعديل صلاحيات المستخدمين", true, ""},
	{"users", "assign", "تعيين فرع / ربط موظف بمستخدم", true, ""},
	{"reports", "export", "تصدير التقارير", true, ""},                                      // Task 36: GET /reports/export.csv
	{"followups", "view", "المتابعات (عرض وإرسال تذكير واتساب)", true, ""},                 // Task F3: GET /follow-ups + chase
	{"purchase_orders", "view", "أوامر الشراء (عرض)", true, ""},                            // Task F5: GET /purchase-orders
	{"purchase_orders", "create", "إنشاء أمر شراء", true, ""},                              // Task F5: POST /purchase-orders
	{"purchase_orders", "receive", "استلام أمر شراء (جزئي / كامل)", true, ""},              // Task F5: POST /purchase-orders/{id}/receive
	{"activity", "export", "تصدير سجل النشاط", true, ""},                                   // Task F6: GET /export/all.json carries activity_log and requires this key
	{"shipments", "view", "الشحن والتسليم (عرض)", true, ""},                                // Task F8: GET /work-orders/{id}/shipments
	{"shipments", "manage", "الشحن والتسليم (إضافة وتصحيح)", true, ""},                     // Task F8: POST shipments + correct
	{"pos", "sell", "بيع من نقطة البيع (سلة وإتمام بيع)", true, ""},                        // EgyPrint item 1: POST /pos/shifts/{id}/lines|clear|checkout
	{"pos", "shift", "فتح وقفل وردية الكاشير", true, ""},                                   // EgyPrint item 1: POST /pos/shifts/open + /close
	{"pos", "refund", "استرداد من عمليات الوردية", true, ""},                               // EgyPrint item 1: POST /pos/shifts/{id}/refund
	{"pos", "manage", "إعدادات نقطة البيع (نقاط ووسائل دفع ومنتجات)", true, ""},            // EgyPrint item 1: POST /pos/terminals|methods|products
	{"storefront", "manage", "المتجر (تسعير الطلبات وإدارة المحتوى والكوبونات)", true, ""}, // EgyPrint item 2 + gap audit: POST /storefront-requests/{id}/price|reject|convert, /store-admin/*
	{"settings", "manage", "إعدادات المنظمة (تعديل)", true, ""},                            // owner order 2026-12-14: POST /settings
}

// AllSwitches returns the full catalogue: 19 screens + 45 operations.
func AllSwitches() []Switch {
	all := make([]Switch, 0, len(ScreenSwitches)+len(OperationSwitches))
	all = append(all, ScreenSwitches...)
	all = append(all, OperationSwitches...)
	return all
}

var catalogueKeys = func() map[string]bool {
	m := make(map[string]bool, 64)
	for _, sw := range AllSwitches() {
		m[sw.Key()] = true
	}
	return m
}()

// IsCatalogueKey reports whether screen.operation is a catalogue
// switch. The permissions POST rejects anything else, so a forged
// form cannot invent keys.
func IsCatalogueKey(screen, op string) bool {
	return catalogueKeys[PermissionKey(screen, op)]
}

// Roles are the stored tenant roles a user can be created with.
// super_admin is deliberately absent: it lives in the system DB and
// is never a tenant user.
var Roles = []string{"owner", "admin", "management", "employee", "workshop", "designer"}

// ValidRole reports whether role is a creatable tenant role.
func ValidRole(role string) bool {
	for _, r := range Roles {
		if r == role {
			return true
		}
	}
	return false
}

// roleDefaults maps a role to the catalogue keys it holds before any
// per-user permissions row overrides them. owner/super_admin/admin
// are handled in RoleDefault (every key), not listed here.
var roleDefaults = map[string][]string{
	"management": {
		// All 19 screens.
		"dashboard.view", "work_orders.view", "tracking.view", "quotations.view",
		"treasury.view", "customers.view", "suppliers.view", "expenses.view",
		"external_costs.view", "inventory.view", "assets.view", "employees.view",
		"counters.view", "activity.view", "reports.view", "users.view", "pos.view",
		"storefront.view", "settings.view",
		// Operations: everything except the transitions (MT8: moving
		// work forward is the workshop's/designer's job), branches.cross
		// (existing semantics: management is branch-scoped until granted)
		// and user administration (admin/owner only).
		"customers.create", "customers.delete", "customers.edit", "customers.portal",
		"suppliers.create", "suppliers.delete",
		"expenses.create", "expenses.delete",
		"treasury.wallet.create", "treasury.movement.create",
		"employees.create", "employees.attendance",
		"counters.record",
		"quotations.create", "quotations.convert",
		"invoices.view", "invoices.create", "invoices.finalise", "invoices.payment",
		"workshop.view", "designer.view",
		"management.approve", "management.pricing.view",
		"stages.settings", "reports.export", "activity.export", "followups.view",
		"purchase_orders.view", "purchase_orders.create", "purchase_orders.receive",
		"shipments.view", "shipments.manage",
		"pos.sell", "pos.shift", "pos.refund", "pos.manage", "storefront.manage",
		"settings.manage",
	},
	"employee": {
		"dashboard.view", "work_orders.view", "tracking.view", "quotations.view",
		"customers.view", "suppliers.view", "expenses.view", "counters.view",
		"customers.create", "suppliers.create", "expenses.create",
		"counters.record", "quotations.create", "quotations.convert",
		"invoices.view", "invoices.create", "invoices.finalise",
		"pos.view", "pos.sell", "pos.shift", "storefront.view", "storefront.manage",
	},
	"workshop": {
		"dashboard.view", "tracking.view", "counters.view",
		"workshop.view", "workshop.transition", "workshop.scan", "counters.record",
	},
	"designer": {
		"dashboard.view", "tracking.view",
		"designer.view", "designer.transition",
	},
}

// PermissionKey builds the permission key for an operation on a
// screen: screen + "." + op (for example "customers.view").
func PermissionKey(screen, op string) string {
	return screen + "." + op
}

// IsAdminRole reports whether role is one of the admin roles that
// existed before Task 32 ("admin" for a tenant admin, "super_admin"
// for a system-DB super-admin session). Owner is NOT an admin role
// here — it is its own, stronger role (see IsOwnerRole); callers that
// mean "may administer users" use CanAdministerUsers.
func IsAdminRole(role string) bool {
	return role == "admin" || role == "super_admin"
}

// IsOwnerRole reports whether role is the tenant owner: every
// permission, immune to explicit deny rows, and the only role that
// may create another owner or edit an owner's switches.
func IsOwnerRole(role string) bool { return role == "owner" }

// CanAdministerUsers reports whether role may administer tenant users
// (create users, edit permissions, assign branch/employee link):
// owner or tenant admin. A super-admin session has no tenant and is
// refused by the tenant-store resolution before this matters.
func CanAdministerUsers(role string) bool {
	return role == "owner" || role == "admin"
}

// RoleDefault reports whether role holds screen.op by default, before
// per-user permissions rows. owner/super_admin/admin hold every key;
// unknown roles hold nothing (fail closed).
func RoleDefault(role, screen, op string) bool {
	if IsOwnerRole(role) || IsAdminRole(role) {
		return true
	}
	key := PermissionKey(screen, op)
	for _, k := range roleDefaults[role] {
		if k == key {
			return true
		}
	}
	return false
}

// HasPermission reports whether user may perform op on screen,
// reading the user's explicit permissions rows from db (the tenant DB
// holding the session — never anything from the request). See the
// package comment for the resolution order. A nil user is denied. A
// nil db falls back to role defaults only (callers without a tenant
// DB, e.g. a system session, where owner/super_admin short-circuit
// before any query anyway). A database error fails closed: the error
// is returned and callers must deny.
func HasPermission(db *sql.DB, user *User, screen, op string) (bool, error) {
	if user == nil {
		return false, nil
	}
	if IsOwnerRole(user.Role) || user.Role == "super_admin" {
		return true, nil
	}
	if db != nil {
		var allowed int
		err := db.QueryRow(
			`SELECT allowed FROM permissions
			  WHERE user_id = ? AND screen = ? AND operation = ?`,
			user.ID, screen, op,
		).Scan(&allowed)
		switch {
		case err == nil:
			return allowed != 0, nil
		case errors.Is(err, sql.ErrNoRows):
			// No override row: fall through to the role default.
		default:
			return false, fmt.Errorf("permission check %s: %w", PermissionKey(screen, op), err)
		}
	}
	return RoleDefault(user.Role, screen, op), nil
}

// EffectivePermissions returns the effective allowed state of every
// catalogue switch for user (role defaults overridden by the user's
// permissions rows in db), keyed by dotted key. The users page renders
// its switches from this — display only; enforcement is always
// HasPermission on the server at request time.
func EffectivePermissions(db *sql.DB, user *User) (map[string]bool, error) {
	effective := make(map[string]bool, 62)
	if user == nil {
		return effective, nil
	}
	overrides := map[string]bool{}
	if db != nil && !IsOwnerRole(user.Role) && user.Role != "super_admin" {
		rows, err := db.Query(
			`SELECT screen, operation, allowed FROM permissions WHERE user_id = ?`, user.ID,
		)
		if err != nil {
			return nil, fmt.Errorf("effective permissions: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var screen, op string
			var allowed int
			if err := rows.Scan(&screen, &op, &allowed); err != nil {
				return nil, fmt.Errorf("effective permissions: %w", err)
			}
			overrides[PermissionKey(screen, op)] = allowed != 0
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("effective permissions: %w", err)
		}
	}
	for _, sw := range AllSwitches() {
		if IsOwnerRole(user.Role) || user.Role == "super_admin" {
			effective[sw.Key()] = true
			continue
		}
		if allowed, ok := overrides[sw.Key()]; ok {
			effective[sw.Key()] = allowed
			continue
		}
		effective[sw.Key()] = RoleDefault(user.Role, sw.Screen, sw.Operation)
	}
	return effective, nil
}
