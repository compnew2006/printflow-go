package handler_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/auth"
	"printflow-go/internal/handler"
	"printflow-go/internal/middleware"
)

// newUsersServer wires the Task 32 routes (plus the surfaces they gate)
// the way cmd/server/main.go does, behind router-wide RequireCSRF.
func newUsersServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("/change-password", srv.ChangePassword)
	mux.HandleFunc("GET /users", srv.UsersList)
	mux.HandleFunc("POST /users", srv.UserCreate)
	mux.HandleFunc("POST /users/{publicID}/permissions", srv.UserPermissionsUpdate)
	mux.HandleFunc("POST /users/{publicID}/branch", srv.UserBranchAssign)
	mux.HandleFunc("GET /customers", srv.CustomersList)
	mux.HandleFunc("POST /customers", srv.CustomerCreate)
	mux.HandleFunc("GET /customers/{publicID}", srv.CustomerProfile)
	mux.HandleFunc("POST /customers/{publicID}/delete", srv.CustomerDelete)
	mux.HandleFunc("GET /employees", srv.EmployeesList)
	mux.HandleFunc("GET /work-orders", srv.TrackingList)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("POST /invoices/{publicID}/finalise", srv.InvoiceFinalise)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func publicIDByLogin(t *testing.T, sqldb *sql.DB, login string) string {
	t.Helper()
	var pub string
	if err := sqldb.QueryRow("SELECT public_id FROM users WHERE login = ?", login).Scan(&pub); err != nil {
		t.Fatal(err)
	}
	return pub
}

func setPermissionRow(t *testing.T, sqldb *sql.DB, login, screen, op string, allowed int) {
	t.Helper()
	if _, err := sqldb.Exec(
		`INSERT INTO permissions (user_id, screen, operation, allowed)
		 SELECT id, ?, ?, ? FROM users WHERE login = ?
		 ON CONFLICT(user_id, screen, operation) DO UPDATE SET allowed = excluded.allowed`,
		screen, op, allowed, login,
	); err != nil {
		t.Fatal(err)
	}
}

// TestRevokedPermissionBlocksPage is the brief's acceptance test:
// users.view granted -> GET /users 200; revoked via the permissions
// POST -> 403 on the very next request, while /customers (permitted)
// still works. The admin revoking their own users.view is blocked too
// (audit scenario) and can restore it via the admin-only POST.
func TestRevokedPermissionBlocksPage(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234561", "emp1", "employee")
	setPermissionRow(t, sqldb, "emp1", "users", "view", 1)
	ts := newUsersServer(t, sqldb)

	emp := loginAs(t, ts, "emp1")
	status, body, _ := getCustomers(t, ts, "/users", emp)
	if status != http.StatusOK {
		t.Fatalf("granted employee GET /users = %d, want 200; body: %s", status, body)
	}
	for _, want := range []string{"users.view", "customers.delete", "branches.cross", "emp1", "employee"} {
		if !strings.Contains(body, want) {
			t.Fatalf("users page missing %q", want)
		}
	}

	admin := loginSession(t, ts)
	_, adminBody, _ := getCustomers(t, ts, "/users", admin)
	// 16 screen + 30 operation switches rendered per user (2 users)
	// in the admin's editable forms.
	if got := strings.Count(adminBody, `name="seen"`); got != 46*2 {
		t.Fatalf("rendered switches = %d, want %d (16+30 per user)", got, 46*2)
	}
	adminCSRF := extractCSRFToken(t, adminBody)
	empPub := publicIDByLogin(t, sqldb, "emp1")
	status, body, _ = postCustomerForm(t, ts, "/users/"+empPub+"/permissions", url.Values{
		"csrf_token": {adminCSRF},
		"seen":       {"users.view"},
		// no "perm" entry for users.view: unchecked = revoked
	}, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("permissions POST = %d, want 303; body: %s", status, body)
	}

	status, _, _ = getCustomers(t, ts, "/users", emp)
	if status != http.StatusForbidden {
		t.Fatalf("revoked employee GET /users = %d, want 403", status)
	}
	status, _, _ = getCustomers(t, ts, "/customers", emp)
	if status != http.StatusOK {
		t.Fatalf("revoked employee GET /customers = %d, want 200 (permitted)", status)
	}

	// Audit scenario: admin revokes own users.view -> blocked, then
	// restores via the admin-only POST (not gated on users.view).
	adminPub := publicIDByLogin(t, sqldb, "admin")
	status, _, _ = postCustomerForm(t, ts, "/users/"+adminPub+"/permissions", url.Values{
		"csrf_token": {adminCSRF}, "seen": {"users.view"},
	}, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("admin self-revoke POST = %d, want 303", status)
	}
	status, _, _ = getCustomers(t, ts, "/users", admin)
	if status != http.StatusForbidden {
		t.Fatalf("admin with users.view revoked GET /users = %d, want 403", status)
	}
	status, _, _ = postCustomerForm(t, ts, "/users/"+adminPub+"/permissions", url.Values{
		"csrf_token": {adminCSRF}, "seen": {"users.view"}, "perm": {"users.view"},
	}, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("admin self-restore POST = %d, want 303", status)
	}
	status, _, _ = getCustomers(t, ts, "/users", admin)
	if status != http.StatusOK {
		t.Fatalf("admin restored GET /users = %d, want 200", status)
	}
}

// Permission POST: non-admin 403, missing CSRF 403, unknown key 422,
// and a persisted deny is enforced on the next request.
func TestPermissionPostPersistsAndEnforced(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234562", "emp2", "employee")
	ts := newUsersServer(t, sqldb)
	emp := loginAs(t, ts, "emp2")
	empPub := publicIDByLogin(t, sqldb, "emp2")

	_, empBody, _ := getCustomers(t, ts, "/customers", emp)
	empCSRF := extractCSRFToken(t, empBody)
	status, _, _ := postCustomerForm(t, ts, "/users/"+empPub+"/permissions", url.Values{
		"csrf_token": {empCSRF}, "seen": {"customers.create"},
	}, emp)
	if status != http.StatusForbidden {
		t.Fatalf("non-admin permissions POST = %d, want 403", status)
	}

	admin := loginSession(t, ts)
	_, adminBody, _ := getCustomers(t, ts, "/users", admin)
	adminCSRF := extractCSRFToken(t, adminBody)

	status, _, _ = postCustomerForm(t, ts, "/users/"+empPub+"/permissions", url.Values{
		"seen": {"customers.create"},
	}, admin)
	if status != http.StatusForbidden {
		t.Fatalf("permissions POST without CSRF = %d, want 403", status)
	}
	status, body, _ := postCustomerForm(t, ts, "/users/"+empPub+"/permissions", url.Values{
		"csrf_token": {adminCSRF}, "seen": {"nope.view"},
	}, admin)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("unknown permission key POST = %d, want 422; body: %s", status, body)
	}

	// Deny customers.create: enforced next request, nothing stored.
	status, _, _ = postCustomerForm(t, ts, "/users/"+empPub+"/permissions", url.Values{
		"csrf_token": {adminCSRF}, "seen": {"customers.create"},
	}, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("deny POST = %d, want 303", status)
	}
	status, _, _ = postCustomerForm(t, ts, "/customers", url.Values{
		"csrf_token": {empCSRF}, "name": {"عميل ممنوع"},
	}, emp)
	if status != http.StatusForbidden {
		t.Fatalf("denied customer create = %d, want 403", status)
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM customers WHERE name = 'عميل ممنوع'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("denied create stored %d rows (%v), want 0", n, err)
	}
	// Activity log recorded the permission change, no secrets.
	var logs int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM activity_log WHERE action = 'user.permissions' AND entity_public_id = ?`, empPub,
	).Scan(&logs); err != nil || logs != 1 {
		t.Fatalf("permission-change logs = %d (%v), want 1", logs, err)
	}
}

// Create user: duplicate login 422, limit 422, bcrypt + must_change,
// non-admin 403, admin cannot create owner, owner can.
func TestCreateUserLimitDuplicateMustChange(t *testing.T) {
	sqldb := openTestDB(t) // admin = user 1, legacy MaxUsers = 5
	seedRoleUser(t, sqldb, "0123456789abcdef01234563", "boss", "owner")
	ts := newUsersServer(t, sqldb)
	admin := loginSession(t, ts)
	_, body, _ := getCustomers(t, ts, "/users", admin)
	csrf := extractCSRFToken(t, body)

	create := func(cookie *http.Cookie, csrfTok, login, role string) (int, string) {
		status, respBody, _ := postCustomerForm(t, ts, "/users", url.Values{
			"csrf_token": {csrfTok}, "login": {login}, "name": {"مستخدم " + login},
			"password": {"temp-pass-123"}, "role": {role}, "branch_id": {"1"},
		}, cookie)
		return status, respBody
	}

	if status, respBody := create(admin, csrf, "admin", "employee"); status != http.StatusUnprocessableEntity {
		t.Fatalf("duplicate login = %d, want 422; body: %s", status, respBody)
	}
	if status, respBody := create(admin, csrf, "newowner", "owner"); status != http.StatusForbidden {
		t.Fatalf("admin creating owner = %d, want 403; body: %s", status, respBody)
	}
	if status, respBody := create(admin, csrf, "badrole", "superuser"); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid role = %d, want 422; body: %s", status, respBody)
	}
	// Fill to the limit: admin + boss + 3 = 5.
	for _, login := range []string{"u1", "u2", "u3"} {
		if status, respBody := create(admin, csrf, login, "employee"); status != http.StatusSeeOther {
			t.Fatalf("create %s = %d, want 303; body: %s", login, status, respBody)
		}
	}
	if status, respBody := create(admin, csrf, "u4", "employee"); status != http.StatusUnprocessableEntity ||
		!strings.Contains(respBody, "للحد الأقصى لعدد المستخدمين") {
		t.Fatalf("over-limit create = %d, want 422 limit; body: %s", status, respBody)
	}

	// Stored hash is bcrypt, never plaintext; must_change enforced.
	var hash string
	var mustChange int
	if err := sqldb.QueryRow(
		"SELECT password_hash, must_change FROM users WHERE login = 'u1'",
	).Scan(&hash, &mustChange); err != nil {
		t.Fatal(err)
	}
	if hash == "temp-pass-123" || !auth.CheckPassword(hash, "temp-pass-123") || mustChange != 1 {
		t.Fatalf("u1 hash/must_change wrong: must_change=%d hash-check=%v", mustChange, auth.CheckPassword(hash, "temp-pass-123"))
	}
	u1 := loginAsPassword(t, ts, "u1", "temp-pass-123")
	status, _, location := getCustomers(t, ts, "/", u1)
	if status != http.StatusFound || location != "/change-password" {
		t.Fatalf("must-change user GET / = %d -> %q, want 302 /change-password", status, location)
	}
	// Non-admin cannot create users.
	if status, _ := create(u1, csrf, "sneaky", "employee"); status == http.StatusSeeOther {
		t.Fatal("must-change employee created a user")
	}
	var logs int
	if err := sqldb.QueryRow(
		`SELECT COUNT(*) FROM activity_log WHERE action = 'user.create'`,
	).Scan(&logs); err != nil || logs != 3 {
		t.Fatalf("user.create logs = %d (%v), want 3", logs, err)
	}
}

func loginAsPassword(t *testing.T, ts *httptest.Server, login, password string) *http.Cookie {
	t.Helper()
	resp := postLogin(t, ts, login, password)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /login as %q = %d, want 302", login, resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "pf_session" {
			return c
		}
	}
	t.Fatal("no session cookie")
	return nil
}

// Branch: users.branch_id drives the session scope; branches.cross
// grant opens every branch.
func TestBranchScopeAndCrossPermission(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234564", "empb", "employee")
	if _, err := sqldb.Exec(
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec("UPDATE users SET branch_id = 2 WHERE login = 'empb'"); err != nil {
		t.Fatal(err)
	}
	for _, o := range []struct {
		pub    string
		branch int
	}{{"ordbranchone000000000001", 1}, {"ordbranchtwo000000000002", 2}} {
		if _, err := sqldb.Exec(
			`INSERT INTO orders (public_id, stage_id, branch_id) VALUES (?, 1, ?)`, o.pub, o.branch,
		); err != nil {
			t.Fatal(err)
		}
	}
	ts := newUsersServer(t, sqldb)
	emp := loginAs(t, ts, "empb")
	status, body, _ := getCustomers(t, ts, "/work-orders", emp)
	if status != http.StatusOK || !strings.Contains(body, "ordbranchtwo000000000002") ||
		strings.Contains(body, "ordbranchone000000000001") {
		t.Fatalf("branch-2 user tracking = %d, want only branch-2 order; body: %s", status, body)
	}
	setPermissionRow(t, sqldb, "empb", "branches", "cross", 1)
	status, body, _ = getCustomers(t, ts, "/work-orders", emp)
	if status != http.StatusOK || !strings.Contains(body, "ordbranchtwo000000000002") ||
		!strings.Contains(body, "ordbranchone000000000001") {
		t.Fatalf("cross user tracking = %d, want both branches; body: %s", status, body)
	}
}

// Management (management.approve / pricing.view) can view any invoice
// in branch scope; workshop cannot (403, no prices); cross-branch
// management needs branches.cross.
func TestManagementInvoiceVisibility(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234565", "creator", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234566", "mgr", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234576", "ws", "workshop")
	seedRoleUser(t, sqldb, "0123456789abcdef01234568", "other", "employee")
	if _, err := sqldb.Exec(
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
	); err != nil {
		t.Fatal(err)
	}
	ts := newUsersServer(t, sqldb)
	inv := seedInvoiceDraft(t, sqldb, userIDByLogin(t, sqldb, "creator"), 1)

	mgr := loginAs(t, ts, "mgr")
	if status, body := getInvoice(t, ts, inv.PublicID, mgr); status != http.StatusOK ||
		!strings.Contains(body, "136.80") {
		t.Fatalf("management invoice view = %d, want 200 with totals; body: %s", status, body)
	}
	ws := loginAs(t, ts, "ws")
	if status, body := getInvoice(t, ts, inv.PublicID, ws); status != http.StatusForbidden ||
		strings.Contains(body, "136.80") {
		t.Fatalf("workshop invoice view = %d, want 403 no prices; body: %s", status, body)
	}
	other := loginAs(t, ts, "other")
	if status, _ := getInvoice(t, ts, inv.PublicID, other); status != http.StatusForbidden {
		t.Fatalf("other employee invoice view = %d, want 403", status)
	}
	inv2 := seedInvoiceDraft(t, sqldb, userIDByLogin(t, sqldb, "creator"), 2)
	if status, _ := getInvoice(t, ts, inv2.PublicID, mgr); status != http.StatusForbidden {
		t.Fatalf("management other-branch invoice = %d, want 403 without cross", status)
	}
	setPermissionRow(t, sqldb, "mgr", "branches", "cross", 1)
	if status, _ := getInvoice(t, ts, inv2.PublicID, mgr); status != http.StatusOK {
		t.Fatalf("management cross invoice = %d, want 200", status)
	}
}

// Customers delete has its OWN permission: view without delete cannot
// delete; delete without view can (the delete endpoint does not ride
// on customers.view).
func TestCustomerDeleteOwnPermission(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234569", "empd", "employee")
	cust := seedCustomer(t, sqldb, "عميل الحذف", "", 0)
	ts := newUsersServer(t, sqldb)
	emp := loginAs(t, ts, "empd")
	_, body, _ := getCustomers(t, ts, "/customers", emp)
	csrf := extractCSRFToken(t, body)

	// Employee defaults: view yes, delete no.
	status, _, _ := postCustomerForm(t, ts, "/customers/"+cust.PublicID+"/delete", url.Values{
		"csrf_token": {csrf}, "confirm": {"1"},
	}, emp)
	if status != http.StatusForbidden {
		t.Fatalf("delete without customers.delete = %d, want 403", status)
	}
	// Revoke view, grant delete: delete still works.
	setPermissionRow(t, sqldb, "empd", "customers", "view", 0)
	setPermissionRow(t, sqldb, "empd", "customers", "delete", 1)
	status, _, _ = postCustomerForm(t, ts, "/customers/"+cust.PublicID+"/delete", url.Values{
		"csrf_token": {csrf}, "confirm": {"1"},
	}, emp)
	if status != http.StatusSeeOther {
		t.Fatalf("delete with customers.delete (no view) = %d, want 303", status)
	}
	var n int
	if err := sqldb.QueryRow("SELECT COUNT(*) FROM customers WHERE id = ?", cust.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("customer rows = %d (%v), want deleted", n, err)
	}
}

// Employee order counts come from the employees.user_id link only: a
// linked employee shows the exact count; an unlinked employee whose id
// merely coincides with a user id shows —, never that user's count.
func TestEmployeeLinkedCountAndUnlinkedDash(t *testing.T) {
	sqldb := openTestDB(t)                                                 // admin id 1
	seedRoleUser(t, sqldb, "0123456789abcdef01234570", "wael", "workshop") // id 2
	seedRoleUser(t, sqldb, "0123456789abcdef01234571", "sara", "workshop") // id 3
	waelID := userIDByLogin(t, sqldb, "wael")
	saraID := userIDByLogin(t, sqldb, "sara")
	// Ahmed: employee id 10, linked to wael via the branch endpoint.
	// Sara: employee id == sara's user id, deliberately UNLINKED.
	if _, err := sqldb.Exec(
		`INSERT INTO employees (id, public_id, name, salary, branch_id)
		 VALUES (10, 'empahmed0000000000000010', 'أحمد المرتبط', 700000, 1),
		        (?, 'empsara00000000000000003', 'سارة غير المرتبطة', 600000, 1)`, saraID,
	); err != nil {
		t.Fatal(err)
	}
	seedOrders := func(assignee int64, count int, prefix string) {
		for i := 0; i < count; i++ {
			if _, err := sqldb.Exec(
				`INSERT INTO orders (public_id, stage_id, assignee_id, branch_id) VALUES (?, 1, ?, 1)`,
				fmt.Sprintf("%s%02d", prefix, i), assignee,
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	seedOrders(waelID, 2, "ordwael000000000000000")
	seedOrders(saraID, 3, "ordsara000000000000000")

	ts := newUsersServer(t, sqldb)
	admin := loginSession(t, ts)
	_, body, _ := getCustomers(t, ts, "/users", admin)
	csrf := extractCSRFToken(t, body)
	waelPub := publicIDByLogin(t, sqldb, "wael")
	status, respBody, _ := postCustomerForm(t, ts, "/users/"+waelPub+"/branch", url.Values{
		"csrf_token": {csrf}, "branch_id": {"1"},
		"employee_public_id": {"empahmed0000000000000010"},
	}, admin)
	if status != http.StatusSeeOther {
		t.Fatalf("branch/link POST = %d, want 303; body: %s", status, respBody)
	}
	// Linking the same employee to another user is refused 422.
	saraPub := publicIDByLogin(t, sqldb, "sara")
	status, _, _ = postCustomerForm(t, ts, "/users/"+saraPub+"/branch", url.Values{
		"csrf_token": {csrf}, "branch_id": {"1"},
		"employee_public_id": {"empahmed0000000000000010"},
	}, admin)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("double-link POST = %d, want 422", status)
	}
	// Non-admin branch assign is 403.
	wael := loginAs(t, ts, "wael")
	_, waelBody, _ := getCustomers(t, ts, "/", wael)
	status, _, _ = postCustomerForm(t, ts, "/users/"+waelPub+"/branch", url.Values{
		"csrf_token": {extractCSRFToken(t, waelBody)}, "branch_id": {"1"},
	}, wael)
	if status != http.StatusForbidden {
		t.Fatalf("non-admin branch POST = %d, want 403", status)
	}

	status, body, _ = getCustomers(t, ts, "/employees", admin)
	if status != http.StatusOK {
		t.Fatalf("GET /employees = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "أحمد المرتبط") || !strings.Contains(body, ">2</td>") {
		t.Fatalf("linked employee count 2 missing; body: %s", body)
	}
	if !strings.Contains(body, "سارة غير المرتبطة") || !strings.Contains(body, "—") ||
		strings.Contains(body, ">3</td>") {
		t.Fatalf("unlinked employee must show —, never the coinciding user's 3; body: %s", body)
	}
	// Users page shows the linked employee name.
	_, body, _ = getCustomers(t, ts, "/users", admin)
	if !strings.Contains(body, "أحمد المرتبط") {
		t.Fatalf("users page missing linked employee; body: %s", body)
	}
}

// Dual context keys resolved: middleware.RequireAuth and
// handler.RequireAuth store under ONE canonical key, so each accessor
// reads the other's user.
func TestDualContextKeysResolved(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newUsersServer(t, sqldb)
	admin := loginSession(t, ts)
	_ = admin

	user := &auth.User{ID: 7, Login: "canon", Role: "employee"}
	resolve := func(r *http.Request) (*auth.User, *sql.DB, error) { return user, sqldb, nil }

	// middleware stores -> handler reads.
	var got *auth.User
	middleware.RequireAuth(resolve)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = handler.UserFromContext(r)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if got != user {
		t.Fatalf("handler.UserFromContext after middleware.RequireAuth = %+v, want the user", got)
	}
	// auth.WithUser stores -> both read.
	req := httptest.NewRequest("GET", "/", nil)
	req = req.WithContext(auth.WithUser(req.Context(), user))
	if handler.UserFromContext(req) != user || middleware.UserFromContext(req) != user {
		t.Fatal("canonical auth.WithUser not readable via both accessors")
	}
}

// Lockout guard (review-32 blocking): the sole admin denying their own
// users.permissions must be refused 422 and stay capable; with two
// admins, denying one is allowed but denying the last capable one is
// refused. (openTestDB seeds exactly one admin, no owner.)
func TestPermissionsPostRefusesLockout(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newUsersServer(t, sqldb)
	admin := loginSession(t, ts)
	_, body, _ := getCustomers(t, ts, "/users", admin)
	csrf := extractCSRFToken(t, body)
	adminPub := publicIDByLogin(t, sqldb, "admin")
	deny := func(pub string) (int, string) {
		st, b, _ := postCustomerForm(t, ts, "/users/"+pub+"/permissions", url.Values{
			"csrf_token": {csrf}, "seen": {"users.permissions"},
		}, admin)
		return st, b
	}

	// Sole admin self-deny: refused, still capable afterwards.
	if st, b := deny(adminPub); st != http.StatusUnprocessableEntity {
		t.Fatalf("sole admin self-deny users.permissions = %d, want 422; body: %s", st, b)
	}
	if st, _, _ := getCustomers(t, ts, "/users", admin); st != http.StatusOK {
		t.Fatalf("GET /users after refused deny = %d, want 200 (still capable)", st)
	}
	// Still capable of the permissions POST itself (a harmless grant).
	st, b, _ := postCustomerForm(t, ts, "/users/"+adminPub+"/permissions", url.Values{
		"csrf_token": {csrf}, "seen": {"users.permissions"}, "perm": {"users.permissions"},
	}, admin)
	if st != http.StatusSeeOther {
		t.Fatalf("permissions POST after refused deny = %d, want 303; body: %s", st, b)
	}

	// Two admins: denying one is allowed…
	seedRoleUser(t, sqldb, "0123456789abcdef01234563", "admin2", "admin")
	admin2Pub := publicIDByLogin(t, sqldb, "admin2")
	if st, b := deny(admin2Pub); st != http.StatusSeeOther {
		t.Fatalf("deny one of two admins = %d, want 303; body: %s", st, b)
	}
	// …but now admin is the last capable one: self-deny refused again.
	if st, b := deny(adminPub); st != http.StatusUnprocessableEntity {
		t.Fatalf("deny last capable admin = %d, want 422; body: %s", st, b)
	}
	// An explicit grant to a non-admin does not count as capable
	// (the POST also requires owner/admin role), so still refused.
	seedRoleUser(t, sqldb, "0123456789abcdef01234564", "emp9", "employee")
	setPermissionRow(t, sqldb, "emp9", "users", "permissions", 1)
	if st, b := deny(adminPub); st != http.StatusUnprocessableEntity {
		t.Fatalf("deny with only employee grant left = %d, want 422; body: %s", st, b)
	}
	// With an owner present, denying the admin is fine.
	seedRoleUser(t, sqldb, "0123456789abcdef01234565", "boss", "owner")
	if st, b := deny(adminPub); st != http.StatusSeeOther {
		t.Fatalf("deny admin with owner present = %d, want 303; body: %s", st, b)
	}
}
