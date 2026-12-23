package main

// User-scenario suite, batch 2: plan limits, branch isolation,
// workshop/designer/management roles, management pricing (the audit
// reference numbers), all 11 pricing tabs, the invoice lifecycle, and
// per-user permission switches. Same rules as batch 1
// (scenario_harness_test.go): real server binary, browser-like flows,
// user-visible assertions only.
//
// DOCUMENTED SEED SHORTCUTS (the only non-UI seeding in batch 2).
// Three things a user cannot create in the UI today, so the scenarios
// that need them insert exactly those rows into the tenant DB file
// (scenarioSeedSQL) and drive everything else through the UI:
//   - a second branch (no branch-create page exists; CreateBranch is
//     store-only) — branch-isolation scenarios;
//   - the audit reference paper كوشيه 150g 70×100 @ 6.00 and a matte
//     lamination سولفان مطفي @ 6.00/sheet (no catalog-create page;
//     machines SM102 and قص/سولفان finishing are migration-seeded) —
//     pricing scenarios;
//   - linking a finalised invoice/order to branch 2 + a customer
//     (the work-order page has no customer picker; drafts now land
//     in the creator's branch since the D3 fix, PR #104, but these
//     isolation setups still move an owner-created order) — setup.
// Each use is marked at the call site. Everything asserted is still
// what a user sees over HTTP.

import (
	"database/sql"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

const (
	scenarioTempPassword = "dummy-temp-pass-5"
	scenarioUserPassword = "dummy-user-pass-6"
)

// scenarioSeedSQL runs one documented seed-shortcut statement against
// the tenant DB file while the real server is running (WAL +
// busy_timeout make this safe). See the file header for why.
func scenarioSeedSQL(t *testing.T, shop scenarioShop, query string, args ...any) {
	t.Helper()
	path := filepath.Join(shop.dataDir, "tenants", shop.slug, "app.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("seed shortcut %q: %v", query, err)
	}
}

// scenarioSeedBranch2 inserts the second branch (no UI for it).
func scenarioSeedBranch2(t *testing.T, shop scenarioShop) {
	t.Helper()
	scenarioSeedSQL(t, shop,
		`INSERT INTO branches (id, public_id, name) VALUES (2, 'scenariobranch0000000002', 'فرع تاني')`)
}

// scenarioSeedAuditCatalog inserts the audit reference paper and the
// matte-lamination finishing service (no catalog-create UI).
func scenarioSeedAuditCatalog(t *testing.T, shop scenarioShop) {
	t.Helper()
	scenarioSeedSQL(t, shop,
		`INSERT INTO papers (public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets)
		 VALUES ('scenariopaper00000000001', 'كوشيه', 150, 700, 1000, 600, 0)`)
	scenarioSeedSQL(t, shop,
		`INSERT INTO finishing_services (public_id, label, basis, rate)
		 VALUES ('scenariofinish0000000001', 'سولفان مطفي', 'per_sheet', 600)`)
}

// scenarioSetLimits sets the tenant's limits through the super-admin
// UI form (all eight fields, like a browser submits them). Keys not
// in overrides get generous values so only the named limit can bite.
func scenarioSetLimits(t *testing.T, shop scenarioShop, overrides map[string]string) {
	t.Helper()
	form := url.Values{
		"max_users":             {"50"},
		"max_customers":         {"500"},
		"max_work_orders_month": {"500"},
		"max_invoices_month":    {"500"},
		"max_branches":          {"3"},
		"max_employees":         {"50"},
		"max_storage_mb":        {"1024"},
		"max_file_mb":           {"20"},
	}
	for k, v := range overrides {
		// One unit per byte limit: a legacy byte override replaces
		// the default ميجا field (both together is a 400).
		if strings.HasSuffix(k, "_bytes") {
			form.Del(strings.TrimSuffix(k, "_bytes") + "_mb")
		}
		form.Set(k, v)
	}
	shop.super.get("/admin/tenants").requireStatus(t, http.StatusOK, "GET /admin/tenants before limits")
	shop.super.post("/admin/tenants/"+shop.slug+"/limits", form).
		requireStatus(t, http.StatusFound, "POST tenant limits").
		requireLocation(t, "/admin/tenants", "POST tenant limits")
	// The page now shows the saved values back to the super-admin.
	// Byte-limit overrides (legacy keys) render in the ميجا fields
	// with the exact ميجا value (2000 bytes = 0.0019073486328125).
	page := shop.super.get("/admin/tenants").requireStatus(t, http.StatusOK, "GET /admin/tenants after limits")
	for k, v := range overrides {
		field, step, shown := k, "1", v
		if strings.HasSuffix(k, "_bytes") {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				t.Fatalf("override %s=%q not an integer: %v", k, v, err)
			}
			field = strings.TrimSuffix(k, "_bytes") + "_mb"
			step = "any"
			shown = strconv.FormatFloat(float64(n)/(1<<20), 'f', -1, 64)
		}
		page.requireContains(t, `name="`+field+`" min="0" step="`+step+`" value="`+shown+`"`,
			"limits form shows saved "+k)
	}
}

// scenarioCreateUserRaw submits the /users create form as the owner
// and returns the response (success or refusal) for the caller to
// assert.
func scenarioCreateUserRaw(t *testing.T, shop scenarioShop, name, login, role, branchID string) scenarioResp {
	t.Helper()
	shop.owner.get("/users").requireStatus(t, http.StatusOK, "GET /users before create "+login)
	return shop.owner.post("/users", url.Values{
		"name": {name}, "login": {login}, "password": {scenarioTempPassword},
		"role": {role}, "branch_id": {branchID},
	})
}

// scenarioAddUser creates a user through the UI, then logs them in
// and completes their forced password change, like a real new hire.
func scenarioAddUser(t *testing.T, shop scenarioShop, name, login, role, branchID string) *scenarioClient {
	t.Helper()
	scenarioCreateUserRaw(t, shop, name, login, role, branchID).
		requireStatus(t, http.StatusSeeOther, "POST /users "+login)
	user := newScenarioClient(t, shop.base)
	user.mustLogin(shop.slug, login, scenarioTempPassword)
	user.mustChangePassword(scenarioTempPassword, scenarioUserPassword)
	return user
}

// scenarioUserPublicID reads a user's public ID from their section
// of the owner's /users page.
func scenarioUserPublicID(t *testing.T, shop scenarioShop, login string) string {
	t.Helper()
	page := shop.owner.get("/users").requireStatus(t, http.StatusOK, "GET /users for public id")
	re := regexp.MustCompile(`— ` + regexp.QuoteMeta(login) + ` \([^)]*\)</h2>[\s\S]*?action="/users/([0-9a-f]+)/branch"`)
	m := re.FindStringSubmatch(page.body)
	if m == nil {
		t.Fatalf("GET /users: no section for login %q:\n%s", login, page.body)
	}
	return m[1]
}

// scenarioSetSwitch flips one permission switch for a user through
// the owner's /users permissions form (seen + perm, as rendered).
func scenarioSetSwitch(t *testing.T, shop scenarioShop, login, key string, on bool) {
	t.Helper()
	publicID := scenarioUserPublicID(t, shop, login)
	form := url.Values{"seen": {key}}
	if on {
		form.Set("perm", key)
	}
	shop.owner.post("/users/"+publicID+"/permissions", form).
		requireStatus(t, http.StatusSeeOther, "POST permissions "+login+" "+key)
}

// scenarioAddLine posts one pricing-tab form to the draft and
// returns the re-rendered work-order page.
func scenarioAddLine(t *testing.T, user *scenarioClient, form url.Values) scenarioResp {
	t.Helper()
	user.get("/work-orders/new").requireStatus(t, http.StatusOK, "GET /work-orders/new")
	return user.post("/work-orders/new/lines", form)
}

func scenarioMustAddLine(t *testing.T, user *scenarioClient, form url.Values) scenarioResp {
	t.Helper()
	return scenarioAddLine(t, user, form).
		requireStatus(t, http.StatusOK, "POST /work-orders/new/lines "+form.Get("label")).
		requireContains(t, "اتضافت الشغلانة للمسودة", "line added notice")
}

// scenarioServicesLine is the simplest priced line: qty × unit price,
// zero profit unless the caller overrides profit_pct.
func scenarioServicesLine(label, qty, unitPrice string) url.Values {
	return url.Values{
		"tab": {"services"}, "label": {label}, "qty": {qty},
		"unit_price": {unitPrice}, "profit_pct": {"0"},
	}
}

// scenarioDraftInvoiceID finds the caller's draft invoice public ID
// in the invoices CSV export — the only user-visible surface that
// names a draft (the work-order page itself links nowhere to it;
// recorded as a gap in the checklist).
func scenarioDraftInvoiceID(t *testing.T, user *scenarioClient) string {
	t.Helper()
	csv := user.get("/export/invoices.csv").
		requireStatus(t, http.StatusOK, "GET /export/invoices.csv")
	var draft string
	for _, line := range strings.Split(csv.body, "\n") {
		fields := strings.Split(line, ",")
		if len(fields) >= 3 && fields[2] == "draft" {
			draft = strings.Trim(fields[0], "\ufeff\"")
		}
	}
	if draft == "" {
		t.Fatalf("invoices CSV has no draft row:\n%s", csv.body)
	}
	return draft
}

// scenarioFinalise finalises a draft through its invoice page form.
func scenarioFinalise(t *testing.T, user *scenarioClient, invoiceID string) scenarioResp {
	t.Helper()
	user.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "GET draft invoice")
	return user.post("/invoices/"+invoiceID+"/finalise", url.Values{}).
		requireStatus(t, http.StatusSeeOther, "POST finalise").
		requireLocation(t, "/invoices/"+invoiceID, "POST finalise")
}

// scenarioMakeOrder prices one services line, finalises it, and
// returns (invoiceID, orderID) as seen on the tracking page.
func scenarioMakeOrder(t *testing.T, shop scenarioShop, user *scenarioClient, label, unitPrice string) (string, string) {
	t.Helper()
	scenarioMustAddLine(t, user, scenarioServicesLine(label, "1", unitPrice))
	invoiceID := scenarioDraftInvoiceID(t, user)
	scenarioFinalise(t, user, invoiceID)
	page := user.get("/work-orders").requireStatus(t, http.StatusOK, "GET /work-orders after finalise")
	m := regexp.MustCompile(`data-order-id="([0-9a-f]+)"`).FindStringSubmatch(page.body)
	if m == nil {
		t.Fatalf("tracking page shows no order after finalise:\n%s", page.body)
	}
	return invoiceID, m[1]
}

// scenarioStageMove posts a stage transition from the tracking page.
func scenarioStageMove(t *testing.T, user *scenarioClient, orderID, stage string) scenarioResp {
	t.Helper()
	user.get("/work-orders").requireStatus(t, http.StatusOK, "GET /work-orders before stage move")
	return user.post("/work-orders/"+orderID+"/stage", url.Values{"stage": {stage}})
}

// --- Limits ------------------------------------------------------------

// Small limits set by the super-admin in the UI refuse in Arabic at
// the cap: users, customers, employees, and invoices/month. (Branch
// creation has no UI at all, so the branches cap cannot be hit by a
// user — documented in the checklist, not asserted here. Storage /
// file-size caps belong to the uploads batch.)
func TestScenario_Limits_SmallLimitsRefuseInArabic(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSetLimits(t, shop, map[string]string{
		"max_users": "2", "max_customers": "2",
		"max_employees": "1", "max_invoices_month": "1",
		"max_branches": "1",
	})
	owner := shop.owner

	// Users: owner + 1 = cap 2; the next create is refused.
	scenarioCreateUserRaw(t, shop, "موظف أول", "first-user", "employee", "1").
		requireStatus(t, http.StatusSeeOther, "create user up to the cap")
	scenarioCreateUserRaw(t, shop, "موظف زيادة", "extra-user", "employee", "1").
		requireStatus(t, http.StatusUnprocessableEntity, "create user past the cap").
		requireContains(t, "وصلت للحد الأقصى لعدد المستخدمين (2)", "users limit message")
	owner.get("/users").requireNotContains(t, "extra-user", "refused user not created")

	// Customers: 2 fit, the third is refused.
	owner.get("/customers").requireStatus(t, http.StatusOK, "GET /customers")
	for _, name := range []string{"عميل واحد", "عميل اتنين"} {
		owner.post("/customers", url.Values{"name": {name}}).
			requireStatus(t, http.StatusSeeOther, "create customer "+name)
		owner.get("/customers").requireStatus(t, http.StatusOK, "customers after "+name)
	}
	owner.post("/customers", url.Values{"name": {"عميل زيادة"}}).
		requireStatus(t, http.StatusUnprocessableEntity, "create customer past the cap").
		requireContains(t, "وصلت للحد الأقصى لعدد العملاء (2)", "customers limit message")
	owner.get("/customers").requireContains(t, "العدد: 2", "customer count stays at cap")

	// Employees: 1 fits, the second is refused.
	owner.get("/employees").requireStatus(t, http.StatusOK, "GET /employees")
	owner.post("/employees", url.Values{"name": {"عامل أول"}, "salary": {"5000"}}).
		requireStatus(t, http.StatusSeeOther, "create employee up to the cap")
	owner.get("/employees").requireStatus(t, http.StatusOK, "employees after create").
		requireContains(t, "عامل أول", "employee listed")
	owner.post("/employees", url.Values{"name": {"عامل زيادة"}, "salary": {"5000"}}).
		requireStatus(t, http.StatusUnprocessableEntity, "create employee past the cap").
		requireContains(t, "وصلت للحد الأقصى لعدد الموظفين (1)", "employees limit message")
	owner.get("/employees").requireNotContains(t, "عامل زيادة", "refused employee not created")

	// Invoices/month = 1: the first draft finalises; opening a new
	// work order (which creates the next draft) is refused in Arabic.
	scenarioMustAddLine(t, owner, scenarioServicesLine("شغلانة الحد", "1", "100.00"))
	scenarioFinalise(t, owner, scenarioDraftInvoiceID(t, owner))
	owner.get("/work-orders/new").
		requireStatus(t, http.StatusUnprocessableEntity, "second draft in the month").
		requireContains(t, "وصلت للحد الأقصى لعدد الفواتير في الشهر (1)", "invoices limit message")
}

// D2 regression (batch 2): max_work_orders_month is enforced at
// finalise (PR #103). Intended semantics (coordinator decision,
// 2026-12-13): blocking finalise at the cap is correct — finalising
// without a work order would break tracking/production. So at cap 0
// the finalise POST is refused 422 in Arabic, the invoice stays a
// numberless draft, and no order reaches tracking; once the
// super-admin raises the cap, the same draft finalises and its
// order appears.
func TestScenario_Limits_WorkOrdersMonthEnforced(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSetLimits(t, shop, map[string]string{"max_work_orders_month": "0"})

	scenarioMustAddLine(t, shop.owner, scenarioServicesLine("شغلانة فوق الحد", "1", "100.00"))
	invoiceID := scenarioDraftInvoiceID(t, shop.owner)

	// At cap 0, finalise is refused in Arabic (not a 303 success).
	shop.owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "GET draft invoice")
	shop.owner.post("/invoices/"+invoiceID+"/finalise", url.Values{}).
		requireStatus(t, http.StatusUnprocessableEntity, "POST finalise at zero work-orders cap").
		requireContains(t, "وصلت للحد الأقصى لعدد أوامر الشغل في الشهر (0)", "work-orders limit message")

	// The invoice is untouched: still the same draft, no number.
	if got := scenarioDraftInvoiceID(t, shop.owner); got != invoiceID {
		t.Fatalf("draft invoice after refusal = %s, want same draft %s", got, invoiceID)
	}
	shop.owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "invoice after refusal").
		requireContains(t, "مسودة — لسه ما اتقفلتش", "invoice remains draft").
		requireNotContains(t, "رقم الفاتورة:", "draft has no number")
	shop.owner.get("/work-orders").requireStatus(t, http.StatusOK, "GET /work-orders").
		requireContains(t, "مفيش أوامر شغل", "no order may exist at a zero monthly cap")

	// Raising the cap in the super-admin limits UI unblocks the
	// very same draft: finalise succeeds (303) and the order
	// appears in tracking.
	scenarioSetLimits(t, shop, map[string]string{"max_work_orders_month": "500"})
	scenarioFinalise(t, shop.owner, invoiceID)
	shop.owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "invoice after raise").
		requireContains(t, "رقم الفاتورة: <bdi>1</bdi>", "invoice number issued after raise")
	tracking := shop.owner.get("/work-orders").requireStatus(t, http.StatusOK, "GET /work-orders after raise").
		requireNotContains(t, "مفيش أوامر شغل", "order exists after raise")
	if !regexp.MustCompile(`data-order-id="[0-9a-f]+"`).MatchString(tracking.body) {
		t.Fatalf("tracking page shows no order after cap raise:\n%s", tracking.body)
	}
}

// --- Branch isolation ----------------------------------------------------

// A branch-1 user cannot see branch 2's order, wallet, or customer
// balance; direct URLs answer 404 (order) / 403 (invoice, which
// names the other branch). The branch-2 user sees all of it. The
// customer record itself is tenant-shared by design — only the
// balance is branch-scoped.
func TestScenario_Branches_IsolationOrderWalletBalance(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSeedBranch2(t, shop) // seed shortcut: no branch-create UI
	owner := shop.owner

	owner.get("/customers").requireStatus(t, http.StatusOK, "GET /customers")
	owner.post("/customers", url.Values{"name": {"عميل الفرعين"}, "phone": {"01000000011"}}).
		requireStatus(t, http.StatusSeeOther, "create shared customer")
	list := owner.get("/customers?q="+url.QueryEscape("الفرعين")).
		requireStatus(t, http.StatusOK, "search shared customer")
	profile := regexp.MustCompile(`href="(/customers/[0-9a-f]+)">عميل الفرعين<`).FindStringSubmatch(list.body)
	if profile == nil {
		t.Fatalf("customer profile link missing:\n%s", list.body)
	}

	branchA := scenarioAddUser(t, shop, "مدير الفرع الأول", "branch-a", "management", "1")
	workshopA := scenarioAddUser(t, shop, "ورشة الفرع الأول", "workshop-a", "workshop", "1")
	branchB := scenarioAddUser(t, shop, "مدير الفرع التاني", "branch-b", "management", "2")

	// Branch 2's wallet, created by its own manager.
	branchB.get("/treasury").requireStatus(t, http.StatusOK, "branch B treasury")
	branchB.post("/treasury/wallets", url.Values{
		"name": {"خزنة الفرع التاني"}, "kind": {"cash"}, "opening_balance": {"777"},
	}).requireStatus(t, http.StatusSeeOther, "branch B wallet create")

	// One finalised order (grand 114.00), then the documented seed
	// shortcut moves it to branch 2 and links the customer (no
	// customer picker in the UI; branch placement via a branch-2
	// creator is covered by the D3 regression test below, PR #104).
	invoiceID, _ := scenarioMakeOrder(t, shop, owner, "شغلانة الفرع التاني", "100.00")
	scenarioSeedSQL(t, shop,
		`UPDATE invoices SET branch_id = 2,
		   customer_id = (SELECT id FROM customers WHERE name = 'عميل الفرعين')
		 WHERE public_id = ?`, invoiceID)
	scenarioSeedSQL(t, shop, `UPDATE invoice_lines SET branch_id = 2 WHERE invoice_id =
		(SELECT id FROM invoices WHERE public_id = ?)`, invoiceID)
	scenarioSeedSQL(t, shop, `UPDATE orders SET branch_id = 2 WHERE invoice_id =
		(SELECT id FROM invoices WHERE public_id = ?)`, invoiceID)

	// Branch B sees the order with its total and the customer debt.
	trackingB := branchB.get("/work-orders").requireStatus(t, http.StatusOK, "branch B tracking")
	trackingB.requireContains(t, "114.00", "branch B sees order total")
	orderID := regexp.MustCompile(`data-order-id="([0-9a-f]+)"`).FindStringSubmatch(trackingB.body)
	if orderID == nil {
		t.Fatalf("branch B tracking shows no order:\n%s", trackingB.body)
	}
	branchB.get(profile[1]).requireStatus(t, http.StatusOK, "branch B customer profile").
		requireContains(t, "الرصيد: <strong>114.00 جنيه</strong>", "branch B balance scope")

	// Branch A: no order, no total, no wallet, zero balance scope —
	// but the shared customer record itself is visible.
	branchA.get("/work-orders").requireStatus(t, http.StatusOK, "branch A tracking").
		requireNotContains(t, orderID[1], "branch A must not see branch B order").
		requireNotContains(t, "114.00", "branch A must not see branch B total")
	branchA.get("/orders/"+orderID[1]+"/status-fragment").
		requireStatus(t, http.StatusNotFound, "branch A direct order URL")
	// A branch-A workshop user (holds the transition key) moving
	// branch B's order gets the generic 404, exactly like an
	// unknown order.
	scenarioStageMove(t, workshopA, orderID[1], "تصميم").
		requireStatus(t, http.StatusNotFound, "branch A stage move on branch B order")
	branchA.get("/invoices/"+invoiceID).
		requireStatus(t, http.StatusForbidden, "branch A direct invoice URL").
		requireContains(t, "الفاتورة دي من فرع تاني", "branch A invoice refusal")
	branchA.get("/treasury").requireStatus(t, http.StatusOK, "branch A treasury").
		requireNotContains(t, "خزنة الفرع التاني", "branch A must not see branch B wallet").
		requireNotContains(t, "777.00", "branch A must not see branch B wallet balance")
	branchA.get("/customers?q="+url.QueryEscape("الفرعين")).
		requireStatus(t, http.StatusOK, "branch A customer search").
		requireContains(t, "عميل الفرعين", "customer record is tenant-shared")
	branchA.get(profile[1]).requireStatus(t, http.StatusOK, "branch A customer profile").
		requireContains(t, "الرصيد: <strong>0.00 جنيه</strong>", "branch A balance scope excludes branch B")
}

// D3 regression (batch 2; fixed in PR #104): a draft created by a
// branch-2 user must land in branch 2, not branch 1, so the
// finalised order appears in branch 2's tracking.
func TestScenario_Branches_DraftLandsInCreatorBranch(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSeedBranch2(t, shop) // seed shortcut: no branch-create UI
	branchB := scenarioAddUser(t, shop, "مدير الفرع التاني", "branch-b", "management", "2")

	scenarioMustAddLine(t, branchB, scenarioServicesLine("شغلانة فرعي", "1", "100.00"))
	// The draft is branch 2's (D3 fix, PR #104); the owner
	// (branches.cross) finalises it.
	scenarioFinalise(t, shop.owner, scenarioDraftInvoiceID(t, shop.owner))
	branchB.get("/work-orders").requireStatus(t, http.StatusOK, "branch B tracking").
		requireContains(t, "114.00", "branch B sees its own order")
}

// D4 regression (batch 2; fixed in PR #102): the customer
// profile's invoice list is branch-scoped like the balance above
// it, so a branch-1 user does not see branch 2's invoice number or
// link on the shared customer's profile.
func TestScenario_Branches_ProfileInvoiceListScoped(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSeedBranch2(t, shop) // seed shortcut: no branch-create UI
	owner := shop.owner
	owner.get("/customers").requireStatus(t, http.StatusOK, "GET /customers")
	owner.post("/customers", url.Values{"name": {"عميل الفرعين"}}).
		requireStatus(t, http.StatusSeeOther, "create shared customer")
	list := owner.get("/customers?q="+url.QueryEscape("الفرعين")).
		requireStatus(t, http.StatusOK, "search shared customer")
	profile := regexp.MustCompile(`href="(/customers/[0-9a-f]+)">عميل الفرعين<`).FindStringSubmatch(list.body)
	if profile == nil {
		t.Fatalf("customer profile link missing:\n%s", list.body)
	}
	branchA := scenarioAddUser(t, shop, "موظف الفرع الأول", "branch-a", "employee", "1")

	invoiceID, _ := scenarioMakeOrder(t, shop, owner, "شغلانة الفرع التاني", "100.00")
	scenarioSeedSQL(t, shop,
		`UPDATE invoices SET branch_id = 2,
		   customer_id = (SELECT id FROM customers WHERE name = 'عميل الفرعين')
		 WHERE public_id = ?`, invoiceID)
	scenarioSeedSQL(t, shop, `UPDATE orders SET branch_id = 2 WHERE invoice_id =
		(SELECT id FROM invoices WHERE public_id = ?)`, invoiceID)

	branchA.get(profile[1]).requireStatus(t, http.StatusOK, "branch A customer profile").
		requireNotContains(t, "/invoices/"+invoiceID,
			"branch A profile must not list branch B invoice")
}

// --- Roles: workshop / designer / management ------------------------------

// One order (grand 114.00) walked through the stages by each role:
// workshop moves forward only and never sees a price; the designer
// moves تصميم → طباعة only; management sees prices, moves backward
// only, and cannot administer users.
func TestScenario_Roles_WorkshopDesignerManagement(t *testing.T) {
	shop := newScenarioShop(t)
	_, orderID := scenarioMakeOrder(t, shop, shop.owner, "شغلانة الأدوار", "100.00")
	workshopUser := scenarioAddUser(t, shop, "عامل الورشة", "workshop-user", "workshop", "1")
	designer := scenarioAddUser(t, shop, "المصمم", "designer-user", "designer", "1")
	manager := scenarioAddUser(t, shop, "المدير", "manager-user", "management", "1")

	// Workshop: order visible, prices nowhere, pricing/report pages 403.
	workshopUser.get("/work-orders").requireStatus(t, http.StatusOK, "workshop tracking").
		requireContains(t, orderID, "workshop sees the order").
		requireNotContains(t, "114.00", "workshop must not see the total").
		requireNotContains(t, "الإجمالي (جنيه)", "workshop must not see the price column")
	workshopUser.get("/work-orders/new").requireStatus(t, http.StatusForbidden, "workshop pricing page")
	workshopUser.get("/reports").requireStatus(t, http.StatusForbidden, "workshop reports page")
	workshopUser.get("/customers").requireStatus(t, http.StatusForbidden, "workshop customers page")

	// Workshop forward جديد → تصميم works; backward and skip refuse.
	scenarioStageMove(t, workshopUser, orderID, "تصميم").
		requireStatus(t, http.StatusSeeOther, "workshop forward move")
	scenarioStageMove(t, workshopUser, orderID, "جديد").
		requireStatus(t, http.StatusForbidden, "workshop backward move refused")
	scenarioStageMove(t, workshopUser, orderID, "تشطيب").
		requireStatus(t, http.StatusForbidden, "workshop skip-ahead refused")

	// Designer: no prices, تصميم → طباعة only.
	designer.get("/work-orders").requireStatus(t, http.StatusOK, "designer tracking").
		requireNotContains(t, "114.00", "designer must not see the total")
	designer.get("/work-orders/new").requireStatus(t, http.StatusForbidden, "designer pricing page")
	scenarioStageMove(t, designer, orderID, "طباعة").
		requireStatus(t, http.StatusSeeOther, "designer design-to-print move")
	scenarioStageMove(t, designer, orderID, "تشطيب").
		requireStatus(t, http.StatusForbidden, "designer print-to-finishing refused")
	scenarioStageMove(t, designer, orderID, "تصميم").
		requireStatus(t, http.StatusForbidden, "designer backward move refused")

	// Management: prices visible, backward only, no user admin.
	manager.get("/work-orders").requireStatus(t, http.StatusOK, "management tracking").
		requireContains(t, "114.00", "management sees the total")
	manager.get("/work-orders/new").requireStatus(t, http.StatusOK, "management pricing page")
	scenarioStageMove(t, manager, orderID, "تشطيب").
		requireStatus(t, http.StatusForbidden, "management forward move refused")
	scenarioStageMove(t, manager, orderID, "تصميم").
		requireStatus(t, http.StatusSeeOther, "management backward move")
	manager.get("/users").requireStatus(t, http.StatusOK, "management may view users")
	manager.get("/customers").requireStatus(t, http.StatusOK, "management CSRF refresh")
	manager.post("/users", url.Values{
		"name": {"مستخدم من المدير"}, "login": {"by-manager"},
		"password": {scenarioTempPassword}, "role": {"employee"}, "branch_id": {"1"},
	}).requireStatus(t, http.StatusForbidden, "management cannot create users").
		requireContains(t, "إضافة المستخدمين للأدمن أو المالك بس", "user-admin refusal")
}

// --- Pricing: audit numbers ------------------------------------------------

// scenarioOffsetForm builds the audit reference offset job from the
// IDs the rendered form itself offers.
func scenarioOffsetForm(t *testing.T, page scenarioResp, finishingLabels ...string) url.Values {
	t.Helper()
	option := func(pattern, what string) string {
		m := regexp.MustCompile(pattern).FindStringSubmatch(page.body)
		if m == nil {
			t.Fatalf("work-order page: %s not offered:\n%s", what, page.body)
		}
		return m[1]
	}
	form := url.Values{
		"tab": {"offset"}, "label": {"فلايرز A4"}, "qty": {"1000"},
		"paper_id":         {option(`<option value="([0-9]+)" title="[^"]*">كوشيه 150 جرام — 700×1000 مم — 6.00 جنيه/فرخ</option>`, "audit paper")},
		"machine_id":       {option(`<option value="([0-9]+)">SM102 —`, "SM102 machine")},
		"colours":          {"1"},
		"pieces_per_sheet": {"8"},
		"waste_sheets":     {"5"},
		"item_w_cm":        {"21"},
		"item_h_cm":        {"29.7"},
		"profit_pct":       {"20"},
	}
	for _, label := range finishingLabels {
		id := option(`name="finishing_id" value="([0-9]+)"> `+regexp.QuoteMeta(label)+` —`,
			"finishing "+label)
		form.Add("finishing_id", id)
	}
	return form
}

// The audit reference numbers, priced by a management user through
// the work-order form: offset 1000 flyers cost 1010 → 1212 after
// 20% profit; with قص + سولفان finishing cost 1450 → 1740 (bug B1
// stays fixed); digital 500 flyers 2750 before finishing, 4250 with
// matte lamination. Invalid lines (qty 0, empty name, negative
// profit) refuse in Arabic and add nothing. Each variant is
// finalised before the next so drafts never mix.
func TestScenario_Pricing_AuditNumbers(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSeedAuditCatalog(t, shop) // seed shortcut: no catalog UI
	manager := scenarioAddUser(t, shop, "المدير", "manager-user", "management", "1")

	// Invalid lines first: Arabic 422s, draft stays empty.
	for _, tc := range []struct {
		name string
		form url.Values
		want string
	}{
		{"qty zero", scenarioServicesLine("شغلانة صفر", "0", "100.00"),
			"الكمية لازم تكون رقم أكبر من صفر"},
		{"empty name", scenarioServicesLine("  ", "1", "100.00"),
			"اسم الشغلانة مطلوب"},
		{"negative profit", func() url.Values {
			f := scenarioServicesLine("شغلانة خسارة", "1", "100.00")
			f.Set("profit_pct", "-5")
			return f
		}(), "الربح السالب مش مقبول"},
	} {
		scenarioAddLine(t, manager, tc.form).
			requireStatus(t, http.StatusUnprocessableEntity, tc.name).
			requireContains(t, tc.want, tc.name)
	}
	manager.get("/work-orders/new").requireStatus(t, http.StatusOK, "draft after refusals").
		requireContains(t, "المسودة فاضية لسه", "refused lines added nothing")

	finaliseDraft := func() {
		t.Helper()
		scenarioFinalise(t, manager, scenarioDraftInvoiceID(t, manager))
	}

	// Offset, no finishing: cost 1010.00, after profit 1212.00,
	// VAT 14% on 1212 = 169.68, grand 1381.68 (no discount applied
	// here; the 1243.51 discount variant is the D5 regression test
	// below, fixed in PR #105).
	page := manager.get("/work-orders/new").requireStatus(t, http.StatusOK, "GET work-order page")
	scenarioMustAddLine(t, manager, scenarioOffsetForm(t, page)).
		requireContains(t, "1010.00", "offset cost").
		requireContains(t, "1212.00", "offset after 20% profit").
		requireContains(t, `الإجمالي قبل الضريبة: <span class="money">1212.00</span> جنيه`, "offset subtotal").
		requireContains(t, `ضريبة القيمة المضافة <span class="pct">14%</span>: <span class="money">169.68</span> جنيه`, "offset VAT").
		requireContains(t, `الإجمالي: <span class="money">1381.68</span> جنيه`, "offset grand")
	finaliseDraft()

	// Offset with finishing: cost 1450.00, after profit 1740.00 —
	// never the original's broken 1010/1212 for this variant.
	page = manager.get("/work-orders/new").requireStatus(t, http.StatusOK, "GET work-order page")
	scenarioMustAddLine(t, manager, scenarioOffsetForm(t, page, "قص", "سولفان")).
		requireContains(t, "1450.00", "offset+finishing cost").
		requireContains(t, "1740.00", "offset+finishing after profit").
		requireNotContains(t, "1010.00", "finishing must be inside the total (B1)")
	finaliseDraft()

	// Digital, no finishing: 250 sheets × 11.00 = 2750.00.
	digital := url.Values{
		"tab": {"digital"}, "label": {"فلايرز ديجيتال"}, "qty": {"500"},
		"item_w_cm": {"21"}, "item_h_cm": {"29.7"},
		"paper_w_cm": {"48.8"}, "paper_h_cm": {"33"},
		"tier_min_1": {"101"}, "tier_max_1": {"500"}, "tier_price_1": {"11.00"},
		"profit_pct": {"0"},
	}
	scenarioMustAddLine(t, manager, digital).
		requireContains(t, "2750.00", "digital before finishing").
		requireContains(t, "التركيب: 2 نسختان في الفرخ، والشغلانة محتاجة 250 فرخ", "digital imposition")
	finaliseDraft()

	// Digital with matte lamination 6.00/sheet: 4250.00.
	page = manager.get("/work-orders/new").requireStatus(t, http.StatusOK, "GET work-order page")
	matte := regexp.MustCompile(`name="finishing_id" value="([0-9]+)"> سولفان مطفي —`).
		FindStringSubmatch(page.body)
	if matte == nil {
		t.Fatalf("matte lamination not offered:\n%s", page.body)
	}
	digital.Set("label", "فلايرز ديجيتال بسولفان")
	digital.Add("finishing_id", matte[1])
	scenarioMustAddLine(t, manager, digital).
		requireContains(t, "4250.00", "digital with lamination")
	finaliseDraft()
}

// D5 regression (batch 2; fixed in PR #105): the audit's discount
// variant, driven end to end through the real UI — a services line
// at cost 1010.00 with 20% profit (gross 1212.00, grand 1381.68
// before discount), then 10% in the work-order discount form:
// discount 121.20, net 1090.80, VAT 14% = 152.71, grand 1243.51.
// The same totals must survive a reload, finalise, and show on the
// invoice page, its print copy, and the invoices CSV. (This test
// previously asserted only that a discount field exists; Instinct's
// PR #107 evaluation flagged that as not covering the 1243.51
// total, so the assertion now pins every number.)
func TestScenario_Pricing_DiscountVariant1243(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner

	owner.get("/work-orders/new").requireStatus(t, http.StatusOK, "GET work-order page").
		requireContains(t, `name="discount_pct"`, "work-order form offers a discount field")

	// Audit line via the services tab: qty 1 × 1010.00, profit 20%.
	line := scenarioServicesLine("شغلانة التدقيق", "1", "1010.00")
	line.Set("profit_pct", "20")
	scenarioMustAddLine(t, owner, line).
		requireContains(t, "1010.00", "line cost").
		requireContains(t, "1212.00", "line after 20% profit").
		requireContains(t, `الإجمالي قبل الضريبة: <span class="money">1212.00</span> جنيه`, "gross before discount").
		requireContains(t, `ضريبة القيمة المضافة <span class="pct">14%</span>: <span class="money">169.68</span> جنيه`, "VAT before discount").
		requireContains(t, `الإجمالي: <span class="money">1381.68</span> جنيه`, "grand before discount")

	// 10% discount through the work-order totals form.
	owner.get("/work-orders/new").requireStatus(t, http.StatusOK, "GET work-order page before discount")
	discounted := owner.post("/work-orders/new/discount", url.Values{"discount_pct": {"10"}}).
		requireStatus(t, http.StatusOK, "POST work-order discount 10%")
	discounted.requireContains(t, "اتسجل الخصم على المسودة", "discount saved notice").
		requireContains(t, `الإجمالي قبل الخصم: <span class="money">1212.00</span> جنيه`, "gross 1212.00").
		requireContains(t, `خصم <span class="pct">10%</span>: <span class="money">-121.20</span> جنيه`, "discount amount 121.20").
		requireContains(t, `الإجمالي قبل الضريبة: <span class="money">1090.80</span> جنيه`, "net 1090.80").
		requireContains(t, `ضريبة القيمة المضافة <span class="pct">14%</span>: <span class="money">152.71</span> جنيه`, "VAT 152.71").
		requireContains(t, `الإجمالي: <span class="money">1243.51</span> جنيه`, "grand 1243.51").
		requireContains(t, `name="discount_pct" min="0" max="100" step="1" value="10"`,
			"discount field carries the stored 10%").
		requireNotContains(t, "1381.68", "pre-discount grand is gone")

	// Persisted: a fresh GET of the work-order page shows the same
	// discounted totals.
	owner.get("/work-orders/new").requireStatus(t, http.StatusOK, "GET work-order page after discount").
		requireContains(t, `خصم <span class="pct">10%</span>: <span class="money">-121.20</span> جنيه`, "reloaded discount 121.20").
		requireContains(t, `الإجمالي قبل الضريبة: <span class="money">1090.80</span> جنيه`, "reloaded net 1090.80").
		requireContains(t, `ضريبة القيمة المضافة <span class="pct">14%</span>: <span class="money">152.71</span> جنيه`, "reloaded VAT 152.71").
		requireContains(t, `الإجمالي: <span class="money">1243.51</span> جنيه`, "reloaded grand 1243.51")

	// Finalise: the invoice page shows the identical totals.
	invoiceID := scenarioDraftInvoiceID(t, owner)
	scenarioFinalise(t, owner, invoiceID)
	owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "finalised invoice view").
		requireContains(t, "رقم الفاتورة: <bdi>1</bdi>", "invoice number issued").
		requireContains(t, "الحالة: مقفولة", "finalised status").
		requireContains(t, `المجموع قبل الخصم: <span class="money">1212.00</span> جنيه`, "invoice gross 1212.00").
		requireContains(t, `خصم <span class="pct">10%</span>: <span class="money">-121.20</span> جنيه`, "invoice discount 121.20").
		requireContains(t, `المجموع قبل الضريبة: <span class="money">1090.80</span> جنيه`, "invoice net 1090.80").
		requireContains(t, `ضريبة القيمة المضافة <span class="pct">14%</span>: <span class="money">152.71</span> جنيه`, "invoice VAT 152.71").
		requireContains(t, `الإجمالي: <span class="money">1243.51</span> جنيه`, "invoice grand 1243.51")

	// Print copy: same grand (and every total), no forms.
	owner.get("/invoices/"+invoiceID+"/print").
		requireStatus(t, http.StatusOK, "invoice print view").
		requireContains(t, "رقم الفاتورة: <bdi>1</bdi>", "print number").
		requireContains(t, `المجموع قبل الخصم: <span class="money">1212.00</span> جنيه`, "print gross 1212.00").
		requireContains(t, `خصم <span class="pct">10%</span>: <span class="money">-121.20</span> جنيه`, "print discount 121.20").
		requireContains(t, `المجموع قبل الضريبة: <span class="money">1090.80</span> جنيه`, "print net 1090.80").
		requireContains(t, `ضريبة القيمة المضافة <span class="pct">14%</span>: <span class="money">152.71</span> جنيه`, "print VAT 152.71").
		requireContains(t, `الإجمالي: <span class="money">1243.51</span> جنيه`, "print grand 1243.51").
		requireNotContains(t, "<form", "print view has no forms")

	// CSV export: the finalised row carries gross, discount % and
	// amount, net, VAT, payment fee (0.00 here — no POS fee) and
	// grand in base currency, then the invoice currency columns
	// (EGP here, so the invoice-currency grand matches the base
	// grand), then paid and remaining, in column order.
	csv := owner.get("/export/invoices.csv").
		requireStatus(t, http.StatusOK, "GET /export/invoices.csv")
	csv.requireContains(t, invoiceID, "CSV invoice id").
		requireContains(t, "finalised", "CSV status").
		requireContains(t, "الإجمالي (جنيه),العملة,الإجمالي بعملة الفاتورة,المدفوع (جنيه),المتبقي (جنيه)",
			"CSV currency column headers").
		requireContains(t, ",1212.00,10,121.20,1090.80,152.71,0.00,1243.51,EGP,1243.51,0.00,1243.51,",
			"CSV totals gross/discount/net/VAT/fee/grand/currency/invoice-grand/paid/remaining")
}

// All 11 pricing tabs each produce a draft line; the nine basis
// tabs carry the «تسعير مبدئي» honesty label and finishing bases
// render in Arabic. Profit 0 everywhere, so the draft subtotal is
// the plain sum of the eleven costs (10974.00).
func TestScenario_Pricing_AllElevenTabsProduceLines(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSeedAuditCatalog(t, shop) // seed shortcut: no catalog UI
	owner := shop.owner

	page := owner.get("/work-orders/new").requireStatus(t, http.StatusOK, "GET work-order page")
	for _, label := range []string{
		"أوفست", "ديجيتال", "أوت دور / إن دور + DTF", "سلك سكرين", "ليزر",
		"كرتون", "شغل خارجي", "منتجات بيع مباشر", "مطبوعات ورقية وخدمات",
		"دفاتر NCR", "كتب ونوتات",
	} {
		page.requireContains(t, label, "tab label "+label)
	}
	if got := strings.Count(page.body, "تسعير مبدئي — لسه بيتراجع"); got < 9 {
		t.Fatalf("preliminary-pricing labels = %d, want at least 9", got)
	}
	page.requireContains(t, "(للنسخة)", "Arabic finishing basis per piece").
		requireContains(t, "(للفرخ/وجه)", "Arabic finishing basis per face").
		requireNotContains(t, "(per_piece)", "raw basis code must not leak")

	offset := scenarioOffsetForm(t, page)
	offset.Set("profit_pct", "0") // cost 1010
	lines := []url.Values{
		offset,
		{"tab": {"digital"}, "label": {"ديجيتال"}, "qty": {"500"},
			"item_w_cm": {"21"}, "item_h_cm": {"29.7"},
			"paper_w_cm": {"48.8"}, "paper_h_cm": {"33"},
			"tier_min_1": {"101"}, "tier_max_1": {"500"}, "tier_price_1": {"11.00"},
			"profit_pct": {"0"}}, // 2750
		{"tab": {"outdoor"}, "label": {"بانر"}, "qty": {"2"},
			"width_m": {"3"}, "height_m": {"1.5"}, "price_per_sqm": {"120.00"},
			"profit_pct": {"0"}}, // 1080
		{"tab": {"silkscreen"}, "label": {"تيشيرتات"}, "qty": {"100"},
			"colours": {"3"}, "price_per_colour": {"2.50"},
			"profit_pct": {"0"}}, // 750
		{"tab": {"laser"}, "label": {"حفر"}, "qty": {"10"},
			"minutes": {"45"}, "price_per_minute": {"3.00"}, "material": {"أكريليك"},
			"profit_pct": {"0"}}, // 135
		{"tab": {"carton"}, "label": {"علب"}, "qty": {"500"},
			"unit_price": {"4.25"}, "profit_pct": {"0"}}, // 2125
		{"tab": {"external"}, "label": {"عند الغير"}, "qty": {"1"},
			"external_cost": {"1000.00"}, "margin_pct": {"25"},
			"profit_pct": {"0"}}, // 1250
		{"tab": {"direct"}, "label": {"منتج جاهز"}, "qty": {"50"},
			"tier_min_1": {"1"}, "tier_max_1": {"10"}, "tier_price_1": {"30.00"},
			"tier_min_2": {"11"}, "tier_max_2": {""}, "tier_price_2": {"25.00"},
			"profit_pct": {"0"}}, // 1250
		scenarioServicesLine("تصوير", "200", "1.50"), // 300
		{"tab": {"ncr"}, "label": {"دفاتر"}, "qty": {"20"},
			"copies": {"3"}, "colours": {"1"}, "unit_price": {"0.40"},
			"profit_pct": {"0"}}, // 24
		{"tab": {"books"}, "label": {"نوتات"}, "qty": {"30"},
			"pages": {"100"}, "binding_price": {"0.10"},
			"profit_pct": {"0"}}, // 300
	}
	var last scenarioResp
	for _, form := range lines {
		last = scenarioMustAddLine(t, owner, form)
	}
	for _, label := range []string{
		"فلايرز A4", "ديجيتال", "بانر", "تيشيرتات", "حفر", "علب",
		"عند الغير", "منتج جاهز", "تصوير", "دفاتر", "نوتات",
	} {
		last.requireContains(t, label, "draft line "+label)
	}
	last.requireContains(t, `الإجمالي قبل الضريبة: <span class="money">10974.00</span> جنيه`, "eleven-tab subtotal").
		requireContains(t, `ضريبة القيمة المضافة <span class="pct">14%</span>: <span class="money">1536.36</span> جنيه`, "eleven-tab VAT").
		requireContains(t, `الإجمالي: <span class="money">12510.36</span> جنيه`, "eleven-tab grand")
}

// --- Invoice lifecycle ------------------------------------------------------

// Draft → finalise (number issued) → print view → CSV export with
// totals; a second finalise refuses in Arabic.
func TestScenario_Invoice_DraftFinalisePrintCSV(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner

	scenarioMustAddLine(t, owner, scenarioServicesLine("بند الفاتورة", "2", "50.00"))
	invoiceID := scenarioDraftInvoiceID(t, owner)

	// Draft view: no number yet, totals shown, finalise form present.
	owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "draft invoice view").
		requireContains(t, "مسودة — لسه ما اتقفلتش", "draft has no number").
		requireContains(t, "بند الفاتورة", "draft line").
		requireContains(t, `المجموع قبل الضريبة: <span class="money">100.00</span> جنيه`, "draft subtotal").
		requireContains(t, `ضريبة القيمة المضافة <span class="pct">14%</span>: <span class="money">14.00</span> جنيه`, "draft VAT").
		requireContains(t, `الإجمالي: <span class="money">114.00</span> جنيه`, "draft grand").
		requireContains(t, "قفل الفاتورة وإصدار الرقم", "finalise form")

	scenarioFinalise(t, owner, invoiceID)

	// Finalised view: number 1, locked status, no finalise form.
	finalised := owner.get("/invoices/"+invoiceID).
		requireStatus(t, http.StatusOK, "finalised invoice view")
	finalised.requireContains(t, "رقم الفاتورة: <bdi>1</bdi>", "invoice number issued").
		requireContains(t, "الحالة: مقفولة", "finalised status").
		requireContains(t, `الإجمالي: <span class="money">114.00</span> جنيه`, "finalised grand").
		requireNotContains(t, "قفل الفاتورة وإصدار الرقم", "no finalise form after finalise")

	// Print view: same number and totals, no forms.
	owner.get("/invoices/"+invoiceID+"/print").
		requireStatus(t, http.StatusOK, "invoice print view").
		requireContains(t, "رقم الفاتورة: <bdi>1</bdi>", "print number").
		requireContains(t, "بند الفاتورة", "print line").
		requireContains(t, `الإجمالي: <span class="money">114.00</span> جنيه`, "print grand").
		requireNotContains(t, "<form", "print view has no forms")

	// CSV export carries the finalised row with its totals.
	csv := owner.get("/export/invoices.csv").
		requireStatus(t, http.StatusOK, "GET /export/invoices.csv")
	csv.requireContains(t, invoiceID, "CSV invoice id").
		requireContains(t, "finalised", "CSV status").
		requireContains(t, "100.00", "CSV subtotal").
		requireContains(t, "14.00", "CSV VAT").
		requireContains(t, "114.00", "CSV grand")

	// Double finalise refuses in Arabic; the number does not move.
	owner.get("/customers").requireStatus(t, http.StatusOK, "CSRF refresh")
	owner.post("/invoices/"+invoiceID+"/finalise", url.Values{}).
		requireStatus(t, http.StatusUnprocessableEntity, "double finalise").
		requireContains(t, "اتقفلت قبل كده", "double finalise message")
	owner.get("/invoices/"+invoiceID).requireContains(t, "رقم الفاتورة: <bdi>1</bdi>", "number unchanged")
}

// --- Permission switches -----------------------------------------------------

// Revoking a screen switch blocks the page; revoking an operation
// switch blocks only the action; an explicit deny beats the role
// default (management loses reports and price visibility on the
// owner's say-so, effective on the next request).
func TestScenario_Permissions_SwitchRevokeAndExplicitDeny(t *testing.T) {
	shop := newScenarioShop(t)
	employee := scenarioAddUser(t, shop, "موظف", "employee-user", "employee", "1")

	// Baseline: employee sees customers and can add one.
	employee.get("/customers").requireStatus(t, http.StatusOK, "employee customers baseline")
	employee.post("/customers", url.Values{"name": {"عميل الموظف"}}).
		requireStatus(t, http.StatusSeeOther, "employee creates customer baseline")

	// Revoke the screen switch: the page itself is 403.
	scenarioSetSwitch(t, shop, "employee-user", "customers.view", false)
	employee.get("/customers").requireStatus(t, http.StatusForbidden, "customers page after screen revoke").
		requireContains(t, "مش مسموح لك تشوف العملاء", "screen revoke message")
	scenarioSetSwitch(t, shop, "employee-user", "customers.view", true)
	employee.get("/customers").requireStatus(t, http.StatusOK, "customers page after restore")

	// Revoke only the operation switch: page loads, create is 403,
	// and nothing is created.
	scenarioSetSwitch(t, shop, "employee-user", "customers.create", false)
	employee.get("/customers").requireStatus(t, http.StatusOK, "customers page with create revoked")
	employee.post("/customers", url.Values{"name": {"عميل ممنوع"}}).
		requireStatus(t, http.StatusForbidden, "create after operation revoke")
	employee.get("/customers?q="+url.QueryEscape("ممنوع")).
		requireStatus(t, http.StatusOK, "search refused customer").
		requireContains(t, "مفيش عملاء مطابقين للبحث ده", "refused create stored nothing")

	// Explicit deny beats role: management holds reports.view and
	// management.pricing.view by default; denying both takes effect
	// immediately (reports 403, tracking prices hidden).
	_, orderID := scenarioMakeOrder(t, shop, shop.owner, "شغلانة الصلاحيات", "100.00")
	manager := scenarioAddUser(t, shop, "المدير", "manager-user", "management", "1")
	manager.get("/reports").requireStatus(t, http.StatusOK, "management reports baseline")
	manager.get("/work-orders").requireStatus(t, http.StatusOK, "management tracking baseline").
		requireContains(t, "114.00", "management sees price baseline")
	scenarioSetSwitch(t, shop, "manager-user", "reports.view", false)
	scenarioSetSwitch(t, shop, "manager-user", "management.pricing.view", false)
	manager.get("/reports").requireStatus(t, http.StatusForbidden, "reports after explicit deny")
	manager.get("/work-orders").requireStatus(t, http.StatusOK, "tracking after pricing deny").
		requireContains(t, orderID, "order still visible after pricing deny").
		requireNotContains(t, "114.00", "price hidden after explicit deny")
}
