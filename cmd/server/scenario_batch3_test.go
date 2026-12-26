package main

// User-scenario suite, batch 3: machine counters, employees +
// attendance stub, uploads (die-cut SVG/photo, size + storage
// quota), customer portal + proofs + live SSE, partial payments /
// aging / statement, purchase orders, backup/restore/export, VAT by
// finalise date, shipments, barcode scan dedupe, activity log,
// cross-tenant IDOR + tenant suspension, assets + external-work
// costs, and the seeded demo tenant tour. Same rules as batches 1–2
// (scenario_harness_test.go): real server binary, browser-like
// flows, user-visible assertions only.
//
// DOCUMENTED SEED SHORTCUTS (the only non-UI seeding in batch 3,
// same honesty standard as batch 2 — each marked at the call site):
//   - a second branch (no branch-create UI) — counters branch scope;
//   - the audit paper (no catalog-create UI) — paper photo + PO;
//   - linking a finalised invoice to a customer (the work-order
//     page has no customer picker) — portal/payments/shipments;
//   - expiring a portal token by moving expires_at into the past
//     (the UI issues 30-day tokens; waiting is not an option).
// The demo tour uses the product's own `server -seed-demo` CLI
// against the running server's DATA_DIR before the owner ever logs
// in (seeding refuses a tenant whose activity log is non-empty).
// Everything asserted is still what a user sees over HTTP.

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// scenarioMultipart posts one multipart form (fields + optional file
// part) with the client's current CSRF token inside the body, like a
// browser submitting an upload form. filename "" = no file part.
func (c *scenarioClient) postMultipart(path string, fields url.Values, filename string, content []byte) scenarioResp {
	c.t.Helper()
	if c.csrf == "" {
		c.t.Fatalf("POST %s: no CSRF token seen yet — GET a form page first", path)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("csrf_token", c.csrf); err != nil {
		c.t.Fatal(err)
	}
	for k, vs := range fields {
		for _, v := range vs {
			if err := mw.WriteField(k, v); err != nil {
				c.t.Fatal(err)
			}
		}
	}
	if filename != "" {
		part, err := mw.CreateFormFile("file", filename)
		if err != nil {
			c.t.Fatal(err)
		}
		if _, err := part.Write(content); err != nil {
			c.t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		c.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, c.base+path, &buf)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.noRed.Do(req)
	if err != nil {
		c.t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatalf("read POST %s body: %v", path, err)
	}
	out := scenarioResp{status: resp.StatusCode, body: string(raw), location: resp.Header.Get("Location")}
	if m := scenarioCSRFRe.FindStringSubmatch(out.body); m != nil {
		c.csrf = m[1]
	}
	return out
}

// scenarioCreateCustomer creates a customer through the UI and
// returns (profilePath, publicID) from the rendered list link.
func scenarioCreateCustomer(t *testing.T, owner *scenarioClient, name, phone string) (string, string) {
	t.Helper()
	owner.get("/customers").requireStatus(t, http.StatusOK, "GET /customers")
	owner.post("/customers", url.Values{"name": {name}, "phone": {phone}}).
		requireStatus(t, http.StatusSeeOther, "POST /customers "+name)
	list := owner.get("/customers?q="+url.QueryEscape(phone)).
		requireStatus(t, http.StatusOK, "search customer "+name)
	m := regexp.MustCompile(`href="(/customers/([0-9a-f]+))">` + regexp.QuoteMeta(name) + `<`).
		FindStringSubmatch(list.body)
	if m == nil {
		t.Fatalf("customer %q profile link missing:\n%s", name, list.body)
	}
	return m[1], m[2]
}

// scenarioLinkInvoiceCustomer is the documented seed shortcut that
// attaches a finalised invoice to a customer (no customer picker on
// the work-order page — batch 2 gap).
func scenarioLinkInvoiceCustomer(t *testing.T, shop scenarioShop, invoiceID, customerName string) {
	t.Helper()
	scenarioSeedSQL(t, shop,
		`UPDATE invoices SET customer_id = (SELECT id FROM customers WHERE name = ?)
		 WHERE public_id = ?`, customerName, invoiceID)
}

// scenarioOrderIDs lists the order public IDs on the tracking page.
func scenarioOrderIDs(t *testing.T, user *scenarioClient) map[string]bool {
	t.Helper()
	page := user.get("/work-orders").requireStatus(t, http.StatusOK, "GET /work-orders")
	ids := map[string]bool{}
	for _, m := range regexp.MustCompile(`data-order-id="([0-9a-f]+)"`).FindAllStringSubmatch(page.body, -1) {
		ids[m[1]] = true
	}
	return ids
}

// scenarioMakeOrderNew is scenarioMakeOrder for shops that already
// have orders: it diffs the tracking page so the returned order ID
// is the one this call created.
func scenarioMakeOrderNew(t *testing.T, shop scenarioShop, user *scenarioClient, label, unitPrice string) (string, string) {
	t.Helper()
	before := scenarioOrderIDs(t, user)
	scenarioMustAddLine(t, user, scenarioServicesLine(label, "1", unitPrice))
	invoiceID := scenarioDraftInvoiceID(t, user)
	scenarioFinalise(t, user, invoiceID)
	for id := range scenarioOrderIDs(t, user) {
		if !before[id] {
			return invoiceID, id
		}
	}
	t.Fatalf("no new order appeared on tracking after finalising %q", label)
	return "", ""
}

// scenarioIssuePortalToken issues a portal link from the customer
// profile and returns the raw token from the one-time link page.
func scenarioIssuePortalToken(t *testing.T, owner *scenarioClient, profilePath string) string {
	t.Helper()
	owner.get(profilePath).requireStatus(t, http.StatusOK, "GET customer profile before portal issue")
	page := owner.post(profilePath+"/portal-token", url.Values{}).
		requireStatus(t, http.StatusOK, "POST portal-token issue").
		requireContains(t, "مش هيظهر تاني", "portal link one-time warning")
	m := regexp.MustCompile(`href="/p/([0-9a-f]{64})"`).FindStringSubmatch(page.body)
	if m == nil {
		t.Fatalf("portal link page carries no /p/<token> link:\n%s", page.body)
	}
	return m[1]
}

// scenarioPNG is a real 1×1 PNG, optionally padded to an exact size
// (trailing bytes after IEND; the upload magic check reads the
// signature, and the stored size is what quota accounting sees).
func scenarioPNG(t *testing.T, size int) []byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(
		"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8Xw8AAwMCAO+ip1sAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	if size <= len(raw) {
		return raw
	}
	return append(raw, make([]byte, size-len(raw))...)
}

// --- Counters ------------------------------------------------------------

// Record readings for SM102 (1000 → 1500, delta 500), a lower
// reading is refused in Arabic and stores nothing, and branch 2
// neither sees branch 1's readings nor is blocked by them (its own
// first reading of 200 is accepted).
func TestScenarioBatch3_Counters_MonotonicAndBranchScope(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSeedBranch2(t, shop) // seed shortcut: no branch-create UI
	owner := shop.owner

	page := owner.get("/counters").requireStatus(t, http.StatusOK, "GET /counters").
		requireContains(t, "عدادات الماكينات", "counters page").
		requireContains(t, "مفيش قراءات متسجلة لسه", "empty counters")
	machine := regexp.MustCompile(`<option value="([0-9]+)">SM102`).FindStringSubmatch(page.body)
	if machine == nil {
		t.Fatalf("SM102 not offered in the machine dropdown (audit B4):\n%s", page.body)
	}
	record := func(user *scenarioClient, value, waste string) scenarioResp {
		t.Helper()
		user.get("/counters").requireStatus(t, http.StatusOK, "GET /counters before record")
		return user.post("/counters", url.Values{
			"machine_id": {machine[1]}, "counter_value": {value}, "waste_sheets": {waste},
		})
	}

	record(owner, "1000", "10").requireStatus(t, http.StatusSeeOther, "first reading")
	owner.get("/counters").requireStatus(t, http.StatusOK, "counters after first reading").
		requireContains(t, "<td>SM102</td>", "first reading machine").
		requireContains(t, "<td>1000</td>", "first reading value").
		requireContains(t, "آخر قراءة: 1000", "dropdown shows latest")

	record(owner, "1500", "5").requireStatus(t, http.StatusSeeOther, "second reading")
	owner.get("/counters").requireStatus(t, http.StatusOK, "counters after second reading").
		requireContains(t, "<td>1500</td>", "second reading value").
		requireContains(t, "<td>500</td>", "delta since previous reading")

	// Monotonic guard: 1400 < 1500 refused in Arabic, nothing stored.
	record(owner, "1400", "0").
		requireStatus(t, http.StatusUnprocessableEntity, "lower reading refused").
		requireContains(t, "أقل من آخر قراءة متسجلة", "monotonic refusal").
		requireContains(t, "العداد ما بيرجعش لورا", "monotonic refusal wording")
	owner.get("/counters").requireNotContains(t, "<td>1400</td>", "refused reading not stored")

	// Branch scope: branch 2 sees none of branch 1's readings and
	// its own lower first reading is not blocked by branch 1's 1500.
	branchB := scenarioAddUser(t, shop, "مدير الفرع التاني", "branch-b", "management", "2")
	branchB.get("/counters").requireStatus(t, http.StatusOK, "branch B counters").
		requireContains(t, "مفيش قراءات متسجلة لسه", "branch B sees no branch A readings").
		requireNotContains(t, "آخر قراءة: 1500", "branch B dropdown has no branch A latest")
	record(branchB, "200", "0").requireStatus(t, http.StatusSeeOther, "branch B first reading")
	branchB.get("/counters").requireStatus(t, http.StatusOK, "branch B counters after record").
		requireContains(t, "<td>200</td>", "branch B reading listed").
		requireNotContains(t, "<td>1500</td>", "branch B still cannot see branch A reading")
}

// --- Employees + attendance stub ------------------------------------------

// Create an employee (salary + computed hourly rate shown), then
// the attendance import stub: wrong type and missing file refused
// in Arabic, a valid .xlsx accepted with the honest «قريبًا» notice
// and no attendance data claimed or stored.
func TestScenarioBatch3_Employees_AttendanceStubHonesty(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner

	owner.get("/employees").requireStatus(t, http.StatusOK, "GET /employees").
		requireContains(t, "مفيش موظفين لسه", "empty employees")
	owner.post("/employees", url.Values{
		"name": {"عامل المطبعة"}, "salary": {"8000"},
		"work_start": {"09:00"}, "work_end": {"17:00"},
		"friday_off": {"1"}, "overtime_x1_5": {"1"}, "grace_minutes": {"15"},
	}).requireStatus(t, http.StatusSeeOther, "POST /employees")
	owner.get("/employees").requireStatus(t, http.StatusOK, "employees after create").
		requireContains(t, "عامل المطبعة", "employee listed").
		requireContains(t, "<td class=\"num\">8000.00</td>", "employee salary").
		requireContains(t, "<td class=\"num\">33.33</td>", "hourly rate 8000/30/8")

	// Attendance stub: no file → Arabic refusal.
	owner.get("/employees").requireStatus(t, http.StatusOK, "GET /employees before attendance")
	owner.postMultipart("/employees/attendance", url.Values{}, "", nil).
		requireStatus(t, http.StatusUnprocessableEntity, "attendance with no file").
		requireContains(t, "اختار ملف الحضور الأول", "attendance no-file message")

	// Wrong extension → Arabic refusal.
	owner.get("/employees").requireStatus(t, http.StatusOK, "GET /employees before attendance txt")
	owner.postMultipart("/employees/attendance", url.Values{}, "attendance.txt", []byte("dummy")).
		requireStatus(t, http.StatusUnprocessableEntity, "attendance txt refused").
		requireContains(t, "ملف الحضور لازم يكون xlsx أو xls", "attendance type message")

	// Valid extension → honest stub notice; nothing imported, the
	// employee list is unchanged and no attendance rows appear.
	owner.get("/employees").requireStatus(t, http.StatusOK, "GET /employees before attendance xlsx")
	owner.postMultipart("/employees/attendance", url.Values{}, "attendance.xlsx", []byte("dummy-xlsx")).
		requireStatus(t, http.StatusOK, "attendance xlsx stub").
		requireContains(t, "استيراد الحضور قريبًا — الصيغة لسه بتتأكد", "attendance stub honesty").
		requireNotContains(t, "تم استيراد", "stub must not claim an import")
	owner.get("/employees").requireStatus(t, http.StatusOK, "employees after attendance stub").
		requireContains(t, "عامل المطبعة", "employee still listed").
		requireNotContains(t, "حضور عامل المطبعة", "no fake attendance data")
}

// --- Uploads ---------------------------------------------------------------

// Die-cut uploads: a clean SVG is accepted and downloads back; an
// SVG with a script and an SVG with an external reference are both
// refused in Arabic and store nothing. A paper photo (PNG) is
// accepted; an SVG offered as a photo is refused.
func TestScenarioBatch3_Uploads_DieCutSVGAndPhoto(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSeedAuditCatalog(t, shop) // seed shortcut: no catalog-create UI
	owner := shop.owner
	_, orderID := scenarioMakeOrder(t, shop, owner, "شغلانة القص", "100.00")
	dieCut := "/work-orders/" + orderID + "/die-cut"

	owner.get(dieCut).requireStatus(t, http.StatusOK, "GET die-cut page").
		requireContains(t, "مفيش ملفات قص مرفوعة", "empty die-cut list")

	clean := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="50"><rect x="1" y="1" width="98" height="48" fill="none" stroke="black"/></svg>`)
	owner.postMultipart(dieCut, url.Values{}, "die-cut.svg", clean).
		requireStatus(t, http.StatusSeeOther, "clean SVG upload").
		requireLocation(t, dieCut, "clean SVG upload")
	page := owner.get(dieCut).requireStatus(t, http.StatusOK, "die-cut list after clean upload").
		requireContains(t, "die-cut.svg", "clean SVG listed")
	download := regexp.MustCompile(`href="(/uploads/[0-9a-f]+)">نزّل<`).FindStringSubmatch(page.body)
	if download == nil {
		t.Fatalf("die-cut list has no download link:\n%s", page.body)
	}
	owner.get(download[1]).requireStatus(t, http.StatusOK, "download clean SVG").
		requireContains(t, "<rect", "downloaded SVG content").
		requireNotContains(t, "<script", "downloaded SVG has no script")

	script := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><rect width="10" height="10"/></svg>`)
	owner.get(dieCut).requireStatus(t, http.StatusOK, "GET die-cut before script upload")
	owner.postMultipart(dieCut, url.Values{}, "evil.svg", script).
		requireStatus(t, http.StatusUnprocessableEntity, "script SVG refused").
		requireContains(t, "فيه محتوى غير آمن", "script SVG refusal")
	owner.get(dieCut).requireNotContains(t, "evil.svg", "script SVG not stored")

	external := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="https://example.com/photo.png" width="10" height="10"/></svg>`)
	owner.get(dieCut).requireStatus(t, http.StatusOK, "GET die-cut before external upload")
	owner.postMultipart(dieCut, url.Values{}, "linked.svg", external).
		requireStatus(t, http.StatusUnprocessableEntity, "external-reference SVG refused").
		requireContains(t, "روابط خارجية", "external SVG refusal")
	owner.get(dieCut).requireNotContains(t, "linked.svg", "external SVG not stored")

	// Paper photo: PNG accepted and listed; SVG as photo refused.
	catalog := owner.get("/catalog/papers").requireStatus(t, http.StatusOK, "GET catalog papers")
	photoAction := regexp.MustCompile(`action="(/catalog/papers/[^"/]+/photo)"`).FindStringSubmatch(catalog.body)
	if photoAction == nil {
		t.Fatalf("catalog page offers no paper photo form:\n%s", catalog.body)
	}
	owner.postMultipart(photoAction[1], url.Values{}, "paper.png", scenarioPNG(t, 0)).
		requireStatus(t, http.StatusSeeOther, "paper photo upload")
	owner.get("/catalog/papers").requireStatus(t, http.StatusOK, "catalog after photo").
		requireContains(t, "paper.png", "paper photo listed")
	owner.postMultipart(photoAction[1], url.Values{}, "paper.svg", clean).
		requireStatus(t, http.StatusUnprocessableEntity, "SVG as photo refused").
		requireContains(t, "صورة المنتج لازم تكون JPG أو PNG بس", "photo type refusal")
}

// Size + storage quota, set tiny through the super-admin limits UI:
// an oversize file is refused in Arabic; uploads fill the quota and
// the next is refused; deleting (confirm step enforced) frees the
// quota and the same upload then succeeds.
func TestScenarioBatch3_Uploads_OversizeQuotaAndDeleteFrees(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSetLimits(t, shop, map[string]string{
		"max_file_bytes": "2000", "max_storage_bytes": "2500",
	})
	owner := shop.owner
	_, orderID := scenarioMakeOrder(t, shop, owner, "شغلانة الحصة", "100.00")
	dieCut := "/work-orders/" + orderID + "/die-cut"

	// Oversize: 2500 bytes against a 2000-byte file cap.
	owner.get(dieCut).requireStatus(t, http.StatusOK, "GET die-cut page")
	owner.postMultipart(dieCut, url.Values{}, "big.png", scenarioPNG(t, 2500)).
		requireStatus(t, http.StatusUnprocessableEntity, "oversize upload refused").
		requireContains(t, "حجم الملف أكبر من الحد الأقصى المسموح", "oversize refusal")

	// First 1500-byte file fits the 2500-byte quota; the second does not.
	owner.get(dieCut).requireStatus(t, http.StatusOK, "GET die-cut before first upload")
	owner.postMultipart(dieCut, url.Values{}, "first.png", scenarioPNG(t, 1500)).
		requireStatus(t, http.StatusSeeOther, "first upload within quota")
	owner.get(dieCut).requireStatus(t, http.StatusOK, "GET die-cut before second upload")
	owner.postMultipart(dieCut, url.Values{}, "second.png", scenarioPNG(t, 1500)).
		requireStatus(t, http.StatusUnprocessableEntity, "quota-full upload refused").
		requireContains(t, "وصلت للحد الأقصى لمساحة التخزين", "quota refusal")

	// Delete needs the confirm step, then frees the quota.
	page := owner.get(dieCut).requireStatus(t, http.StatusOK, "die-cut list before delete").
		requireContains(t, "first.png", "first file listed").
		requireNotContains(t, "second.png", "refused file not stored")
	del := regexp.MustCompile(`action="(/uploads/[0-9a-f]+/delete)"`).FindStringSubmatch(page.body)
	if del == nil {
		t.Fatalf("die-cut list has no delete form:\n%s", page.body)
	}
	owner.post(del[1], url.Values{"return_to": {dieCut}}).
		requireStatus(t, http.StatusUnprocessableEntity, "delete without confirm refused").
		requireContains(t, "علّم على تأكيد الحذف الأول", "delete confirm message")
	owner.get(dieCut).requireStatus(t, http.StatusOK, "GET die-cut before confirmed delete")
	owner.post(del[1], url.Values{"return_to": {dieCut}, "confirm": {"1"}}).
		requireStatus(t, http.StatusSeeOther, "confirmed delete")

	owner.get(dieCut).requireStatus(t, http.StatusOK, "GET die-cut before re-upload").
		requireNotContains(t, "first.png", "deleted file gone")
	owner.postMultipart(dieCut, url.Values{}, "second.png", scenarioPNG(t, 1500)).
		requireStatus(t, http.StatusSeeOther, "re-upload after delete frees quota")
	owner.get(dieCut).requireContains(t, "second.png", "re-uploaded file listed")
}

// --- Customer portal --------------------------------------------------------

// Issue a portal token: the customer sees their own order stage and
// invoice (their own totals, never internal cost/profit), cannot
// reach another customer's invoice or order through the same token,
// a revoked token is dead, and an expired token is dead.
func TestScenarioBatch3_Portal_TokenLifecycleIsolation(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	profileA, _ := scenarioCreateCustomer(t, owner, "عميل البوابة", "01000000021")
	_, _ = scenarioCreateCustomer(t, owner, "عميل تاني", "01000000022")
	invoiceA, orderA := scenarioMakeOrderNew(t, shop, owner, "شغلانة البوابة", "100.00")
	scenarioLinkInvoiceCustomer(t, shop, invoiceA, "عميل البوابة") // seed shortcut: no customer picker
	invoiceB, orderB := scenarioMakeOrderNew(t, shop, owner, "شغلانة العميل التاني", "200.00")
	scenarioLinkInvoiceCustomer(t, shop, invoiceB, "عميل تاني") // seed shortcut: no customer picker

	token := scenarioIssuePortalToken(t, owner, profileA)
	customer := newScenarioClient(t, shop.base)
	portal := customer.get("/p/"+token).requireStatus(t, http.StatusOK, "GET portal page")
	portal.requireContains(t, "أهلًا عميل البوابة", "portal greeting").
		requireContains(t, "جديد", "portal shows order stage").
		requireContains(t, "114.00", "portal shows own invoice total").
		requireNotContains(t, "عميل تاني", "portal must not name another customer").
		requireNotContains(t, orderB, "portal must not show another order").
		requireNotContains(t, "228.00", "portal must not show another invoice total").
		requireNotContains(t, "التكلفة", "portal shows no internal cost").
		requireNotContains(t, "الربح", "portal shows no profit")

	// Isolation: token A cannot open customer B's invoice or order.
	customer.get("/p/"+token+"/invoices/"+invoiceB).
		requireStatus(t, http.StatusNotFound, "foreign invoice through portal token")
	customer.get("/p/"+token+"/orders/"+orderB+"/status-fragment").
		requireStatus(t, http.StatusNotFound, "foreign order through portal token")
	customer.get("/p/"+token+"/orders/"+orderA+"/status-fragment").
		requireStatus(t, http.StatusOK, "own order status fragment").
		requireContains(t, "جديد", "own order stage fragment")

	// Revoke from the profile: the link dies immediately.
	profile := owner.get(profileA).requireStatus(t, http.StatusOK, "profile before revoke").
		requireContains(t, "رابط شغال لحد", "live portal link listed")
	revoke := regexp.MustCompile(`action="(/customers/[0-9a-f]+/portal-token/[0-9a-f]+/revoke)"`).
		FindStringSubmatch(profile.body)
	if revoke == nil {
		t.Fatalf("profile has no portal revoke form:\n%s", profile.body)
	}
	owner.post(revoke[1], url.Values{}).requireStatus(t, http.StatusSeeOther, "POST portal revoke")
	customer.get("/p/"+token).requireStatus(t, http.StatusNotFound, "revoked portal token")

	// Expired token: issue a fresh one, then move its expiry into
	// the past (seed shortcut — the UI only issues 30-day tokens).
	token2 := scenarioIssuePortalToken(t, owner, profileA)
	customer.get("/p/"+token2).requireStatus(t, http.StatusOK, "fresh token works before expiry")
	scenarioSeedSQL(t, shop,
		`UPDATE portal_tokens SET expires_at = '2000-01-01T00:00:00Z' WHERE revoked_at IS NULL`)
	customer.get("/p/"+token2).requireStatus(t, http.StatusNotFound, "expired portal token")
}

// Proof gating: the work ticket is blocked before approval; the
// customer rejects v1 (note required), cannot decide twice, then
// approves v2 — double-approve is refused and the ticket opens.
func TestScenarioBatch3_Portal_ProofApproveRejectGating(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	profile, _ := scenarioCreateCustomer(t, owner, "عميل البروفة", "01000000023")
	invoiceID, orderID := scenarioMakeOrderNew(t, shop, owner, "شغلانة البروفة", "100.00")
	scenarioLinkInvoiceCustomer(t, shop, invoiceID, "عميل البروفة") // seed shortcut: no customer picker
	token := scenarioIssuePortalToken(t, owner, profile)
	customer := newScenarioClient(t, shop.base)

	// No approved proof yet: the work ticket refuses.
	owner.get("/work-orders/"+orderID+"/ticket").
		requireStatus(t, http.StatusUnprocessableEntity, "ticket before proof approval").
		requireContains(t, "مفيش بروفة معتمدة", "ticket gating message")

	proofsPath := "/work-orders/" + orderID + "/proofs"
	owner.get(proofsPath).requireStatus(t, http.StatusOK, "GET proofs page")
	owner.postMultipart(proofsPath, url.Values{}, "proof-v1.png", scenarioPNG(t, 0)).
		requireStatus(t, http.StatusSeeOther, "proof v1 upload")
	owner.get(proofsPath).requireStatus(t, http.StatusOK, "proofs after v1").
		requireContains(t, "إصدار 1", "proof v1 listed").
		requireContains(t, "مستنية اعتمادك", "proof v1 pending")

	portal := customer.get("/p/"+token).requireStatus(t, http.StatusOK, "portal with pending proof").
		requireContains(t, "اعتمد البروفة", "portal approve form")
	decide := regexp.MustCompile(`action="(/p/[0-9a-f]{64}/proofs/([0-9a-f]+)/decide)"`).
		FindStringSubmatch(portal.body)
	if decide == nil {
		t.Fatalf("portal page has no proof decide form:\n%s", portal.body)
	}

	// Reject without a note is refused; with a note it lands.
	customer.post(decide[1], url.Values{"decision": {"reject"}}).
		requireStatus(t, http.StatusUnprocessableEntity, "reject without note").
		requireContains(t, "اكتب ملاحظتك على البروفة", "reject note message")
	customer.get("/p/"+token).requireStatus(t, http.StatusOK, "portal CSRF refresh")
	customer.post(decide[1], url.Values{
		"decision": {"reject"}, "note": {"غيّر لون العنوان"},
	}).requireStatus(t, http.StatusSeeOther, "reject with note")
	customer.get("/p/"+token).requireStatus(t, http.StatusOK, "portal after reject").
		requireContains(t, "مرفوضة", "proof rejected label").
		requireContains(t, "غيّر لون العنوان", "customer note shown")

	// A decided proof cannot be decided again.
	customer.post(decide[1], url.Values{"decision": {"approve"}}).
		requireStatus(t, http.StatusConflict, "double decide refused").
		requireContains(t, "اتاخد فيها قرار قبل كده", "double decide message")

	// v2 uploaded, customer approves, double-approve refused,
	// ticket opens and the stage has advanced to طباعة.
	owner.get(proofsPath).requireStatus(t, http.StatusOK, "GET proofs before v2")
	owner.postMultipart(proofsPath, url.Values{}, "proof-v2.png", scenarioPNG(t, 0)).
		requireStatus(t, http.StatusSeeOther, "proof v2 upload")
	portal = customer.get("/p/"+token).requireStatus(t, http.StatusOK, "portal with v2").
		requireContains(t, "إصدار 2", "proof v2 on portal")
	decide2 := regexp.MustCompile(`action="(/p/[0-9a-f]{64}/proofs/([0-9a-f]+)/decide)"`).
		FindStringSubmatch(portal.body)
	if decide2 == nil {
		t.Fatalf("portal page has no v2 decide form:\n%s", portal.body)
	}
	customer.post(decide2[1], url.Values{"decision": {"approve"}}).
		requireStatus(t, http.StatusSeeOther, "approve v2")
	customer.get("/p/"+token).requireStatus(t, http.StatusOK, "portal after approve").
		requireContains(t, "معتمدة", "proof approved label").
		requireContains(t, "طباعة", "stage advanced after approval")
	customer.post(decide2[1], url.Values{"decision": {"approve"}}).
		requireStatus(t, http.StatusConflict, "double approve refused")
	owner.get("/work-orders/"+orderID+"/ticket").
		requireStatus(t, http.StatusOK, "ticket after proof approval")
}

// Live SSE: the portal event stream for the customer's own order
// delivers a stage frame after the shop moves the stage (bounded
// read with timeout; the stream is closed by context cancel).
func TestScenarioBatch3_Portal_SSELiveStageEvent(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	profile, _ := scenarioCreateCustomer(t, owner, "عميل البث", "01000000024")
	invoiceID, orderID := scenarioMakeOrderNew(t, shop, owner, "شغلانة البث", "100.00")
	scenarioLinkInvoiceCustomer(t, shop, invoiceID, "عميل البث") // seed shortcut: no customer picker
	token := scenarioIssuePortalToken(t, owner, profile)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		shop.base+"/events?order="+orderID+"&portal_token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open portal SSE stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("portal SSE status = %d, want 200; body:\n%s", resp.StatusCode, body)
	}
	lines := make(chan string, 64)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	waitLine := func(want, what string) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("%s: stream closed before %q", what, want)
				}
				if strings.Contains(line, want) {
					return
				}
			case <-deadline:
				t.Fatalf("%s: no line containing %q within 10s", what, want)
			}
		}
	}
	waitLine(": connected", "SSE stream open")

	scenarioStageMove(t, owner, orderID, "تصميم").
		requireStatus(t, http.StatusSeeOther, "owner stage move جديد→تصميم")
	waitLine("event: stage", "SSE stage frame")
	waitLine("تصميم", "SSE stage payload")
}

// --- Partial payments / aging / statement -----------------------------------

// Pay part of a finalised invoice: the balance drops exactly,
// overpayment is refused in Arabic and stores nothing, the aging
// buckets carry the remainder, and the customer statement
// reconciles (debit 114, credit 50, running 64 = profile balance).
func TestScenarioBatch3_Payments_PartialOverpayAgingStatement(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	profile, _ := scenarioCreateCustomer(t, owner, "عميل الدفعات", "01000000025")
	invoiceID, _ := scenarioMakeOrderNew(t, shop, owner, "شغلانة الدفعات", "100.00")
	scenarioLinkInvoiceCustomer(t, shop, invoiceID, "عميل الدفعات") // seed shortcut: no customer picker

	owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "finalised invoice").
		requireContains(t, "المدفوع: 0.00 جنيه", "nothing paid yet").
		requireContains(t, "المتبقي: <strong>114.00 جنيه</strong>", "full balance due")

	owner.post("/invoices/"+invoiceID+"/payments", url.Values{
		"amount": {"50.00"}, "method": {"cash"},
	}).requireStatus(t, http.StatusSeeOther, "partial payment")
	owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "invoice after partial payment").
		requireContains(t, "المدفوع: 50.00 جنيه", "paid amount").
		requireContains(t, "المتبقي: <strong>64.00 جنيه</strong>", "balance after partial payment")

	// Overpayment refused; balance untouched.
	owner.post("/invoices/"+invoiceID+"/payments", url.Values{
		"amount": {"64.01"}, "method": {"cash"},
	}).requireStatus(t, http.StatusUnprocessableEntity, "overpayment refused").
		requireContains(t, "الدفعة أكبر من المتبقي على الفاتورة", "overpayment message")
	owner.get("/invoices/"+invoiceID).requireStatus(t, http.StatusOK, "invoice after refused overpayment").
		requireContains(t, "المتبقي: <strong>64.00 جنيه</strong>", "balance untouched by overpayment")

	// Aging: the 64.00 remainder sits in the current (≤30d) bucket.
	owner.get("/follow-ups").requireStatus(t, http.StatusOK, "GET follow-ups aging").
		requireContains(t, "أعمار الديون", "aging section").
		requireContains(t, "<td>64.00</td><td>0.00</td><td>0.00</td><td>0.00</td><td><strong>64.00</strong></td>",
			"aging buckets carry the remainder")

	// Statement reconciles with the profile balance.
	owner.get(profile).requireStatus(t, http.StatusOK, "customer profile statement").
		requireContains(t, "الرصيد: <strong>64.00 جنيه</strong>", "profile balance").
		requireContains(t, "كشف حساب العميل", "statement section").
		requireContains(t, "<td>114.00</td>", "statement debit").
		requireContains(t, "<td>50.00</td>", "statement credit").
		requireContains(t, "<td>64.00</td>", "statement running balance")
}

// --- Purchase orders ----------------------------------------------------------

// Create a PO for 100 sheets, receive 40 (partial, 60 remaining),
// over-receiving is refused in Arabic, receive the rest (complete),
// and the received stock lands in the business export.
func TestScenarioBatch3_PurchaseOrders_PartialReceiveOverReceive(t *testing.T) {
	shop := newScenarioShop(t)
	scenarioSeedAuditCatalog(t, shop) // seed shortcut: no catalog-create UI
	owner := shop.owner

	owner.get("/suppliers").requireStatus(t, http.StatusOK, "GET /suppliers")
	owner.post("/suppliers", url.Values{"name": {"مورد الورق"}, "phone": {"01000000026"}}).
		requireStatus(t, http.StatusSeeOther, "POST /suppliers")

	page := owner.get("/purchase-orders").requireStatus(t, http.StatusOK, "GET /purchase-orders").
		requireContains(t, "مفيش أوامر شراء لسه", "empty purchase orders")
	supplier := regexp.MustCompile(`<option value="([0-9a-f]+)">مورد الورق</option>`).FindStringSubmatch(page.body)
	paper := regexp.MustCompile(`<option value="([^"]+)">كوشيه 150 جرام`).FindStringSubmatch(page.body)
	if supplier == nil || paper == nil {
		t.Fatalf("PO form missing supplier/paper options:\n%s", page.body)
	}
	created := owner.post("/purchase-orders", url.Values{
		"supplier": {supplier[1]}, "confirmation_ref": {"CONF-1"},
		"paper": {paper[1]}, "qty": {"100"}, "price": {"8.00"},
	}).requireStatus(t, http.StatusSeeOther, "POST /purchase-orders")
	poPath := created.location
	if !strings.HasPrefix(poPath, "/purchase-orders/") {
		t.Fatalf("PO create Location = %q, want /purchase-orders/<id>", poPath)
	}
	detail := owner.get(poPath).requireStatus(t, http.StatusOK, "PO detail")
	detail.requireContains(t, "الحالة: <span class=\"badge\">مطلوب</span>", "PO ordered status").
		requireContains(t, "الإجمالي: <strong>800.00 جنيه</strong>", "PO total 100×8").
		requireContains(t, "<td class=\"num\">100</td><td class=\"num\">0</td><td class=\"num\">100</td>", "ordered/received/remaining")
	line := regexp.MustCompile(`name="line" value="([0-9a-f]+)"`).FindStringSubmatch(detail.body)
	if line == nil {
		t.Fatalf("PO detail has no receive form line id:\n%s", detail.body)
	}
	receive := func(qty string) scenarioResp {
		t.Helper()
		owner.get(poPath).requireStatus(t, http.StatusOK, "GET PO before receive")
		return owner.post(poPath+"/receive", url.Values{"line": {line[1]}, "qty": {qty}})
	}

	receive("40").requireStatus(t, http.StatusSeeOther, "partial receive")
	owner.get(poPath).requireStatus(t, http.StatusOK, "PO after partial receive").
		requireContains(t, "الحالة: <span class=\"badge\">استلام جزئي</span>", "PO partial status").
		requireContains(t, "<td class=\"num\">100</td><td class=\"num\">40</td><td class=\"num\">60</td>", "quantities after partial receive")

	receive("61").requireStatus(t, http.StatusUnprocessableEntity, "over-receive refused").
		requireContains(t, "الاستلام ده هيعدّي الكمية المطلوبة", "over-receive message")
	owner.get(poPath).requireContains(t, "<td class=\"num\">100</td><td class=\"num\">40</td><td class=\"num\">60</td>",
		"quantities untouched by over-receive")

	receive("60").requireStatus(t, http.StatusSeeOther, "final receive")
	owner.get(poPath).requireStatus(t, http.StatusOK, "PO after full receive").
		requireContains(t, "الحالة: <span class=\"badge\">تم الاستلام</span>", "PO received status").
		requireContains(t, "<td class=\"num\">100</td><td class=\"num\">100</td><td class=\"num\">0</td>", "quantities after full receive")

	// Stock landed: the business export carries the paper's
	// stock_sheets and the branch_stock quantity.
	export := owner.get("/export/all.json").requireStatus(t, http.StatusOK, "GET all.json after PO receive")
	export.requireContains(t, `"stock_sheets": 100`, "paper stock after receive").
		requireContains(t, `"qty": 100`, "branch stock after receive")
}

// --- Backup / restore / export ------------------------------------------------

// all.json requires shipments.view (403 revoked, 200 restored —
// PR #93 gate); the owner downloads a backup ZIP, a foreign-tenant
// ZIP and a non-ZIP are refused 422 with data untouched, and a
// restore round-trip preserves the marker record from backup time
// (and drops what was created after it; sessions are cleared).
func TestScenarioBatch3_BackupRestoreExport_GatesAndRoundTrip(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	scenarioCreateCustomer(t, owner, "عميل العلامة", "01000000027")

	// Export gate: management holds shipments.view by default;
	// revoking it blocks all.json, restoring it reopens it.
	manager := scenarioAddUser(t, shop, "المدير", "manager-user", "management", "1")
	manager.get("/export/all.json").requireStatus(t, http.StatusOK, "all.json with shipments.view").
		requireContains(t, "عميل العلامة", "all.json carries the marker customer")
	scenarioSetSwitch(t, shop, "manager-user", "shipments.view", false)
	manager.get("/export/all.json").requireStatus(t, http.StatusForbidden,
		"all.json without shipments.view")
	scenarioSetSwitch(t, shop, "manager-user", "shipments.view", true)
	manager.get("/export/all.json").requireStatus(t, http.StatusOK,
		"all.json after shipments.view restored")

	// Backup ZIP: manifest + app.db inside.
	backup := owner.get("/admin/backup").requireStatus(t, http.StatusOK, "GET /admin/backup")
	if !strings.HasPrefix(backup.body, "PK") {
		t.Fatalf("backup body is not a ZIP (first bytes %q)", backup.body[:min(8, len(backup.body))])
	}
	zr, err := zip.NewReader(bytes.NewReader([]byte(backup.body)), int64(len(backup.body)))
	if err != nil {
		t.Fatalf("open backup zip: %v", err)
	}
	entries := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		entries[f.Name] = data
	}
	if entries["manifest.json"] == nil || entries["app.db"] == nil {
		t.Fatalf("backup zip entries = %v, want manifest.json + app.db", keysOf(entries))
	}
	if !strings.Contains(string(entries["manifest.json"]), `"tenant_slug": "scenario-shop"`) {
		t.Fatalf("backup manifest does not name the tenant:\n%s", entries["manifest.json"])
	}

	restore := func(filename string, content []byte) scenarioResp {
		t.Helper()
		owner.get("/customers").requireStatus(t, http.StatusOK, "CSRF refresh before restore")
		return owner.postMultipart("/admin/restore",
			url.Values{"confirm": {"1"}}, filename, content)
	}

	// Foreign tenant's backup (manifest slug swapped): 422, data intact.
	var foreign bytes.Buffer
	zw := zip.NewWriter(&foreign)
	for name, data := range entries {
		if name == "manifest.json" {
			data = bytes.Replace(data, []byte("scenario-shop"), []byte("other-shop"), 1)
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	restore("foreign.zip", foreign.Bytes()).
		requireStatus(t, http.StatusUnprocessableEntity, "foreign backup restore refused").
		requireContains(t, "بتاعة مطبعة تانية", "foreign restore message")

	// Non-ZIP: 422, data intact.
	restore("not-a-backup.zip", []byte("this is not a zip file")).
		requireStatus(t, http.StatusUnprocessableEntity, "non-ZIP restore refused")
	owner.get("/customers?q="+url.QueryEscape("العلامة")).
		requireStatus(t, http.StatusOK, "marker after refused restores").
		requireContains(t, "عميل العلامة", "data untouched by refused restores")

	// Round-trip: a customer created after the backup disappears,
	// the marker from backup time survives, sessions are cleared.
	scenarioCreateCustomer(t, owner, "عميل بعد النسخة", "01000000028")
	restore("backup.zip", []byte(backup.body)).
		requireStatus(t, http.StatusOK, "restore round-trip").
		requireContains(t, "تمت الاستعادة بنجاح", "restore success message")
	owner.get("/customers").requireStatus(t, http.StatusFound, "session cleared by restore").
		requireLocation(t, "/login", "session cleared by restore")
	owner.mustLogin(shop.slug, shop.ownerLogin, shop.ownerPassword)
	owner.get("/customers?q="+url.QueryEscape("العلامة")).
		requireStatus(t, http.StatusOK, "marker after restore").
		requireContains(t, "عميل العلامة", "marker preserved by restore")
	owner.get("/customers?q="+url.QueryEscape("بعد النسخة")).
		requireStatus(t, http.StatusOK, "post-backup customer after restore").
		requireContains(t, "مفيش عملاء مطابقين للبحث ده", "post-backup record rolled back")
}

func keysOf(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// --- VAT by finalise date ------------------------------------------------------

// A draft contributes no VAT; finalising it now puts its output VAT
// in the current period and not in the earlier one.
func TestScenarioBatch3_VAT_FinaliseDatePeriod(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	now := time.Now()
	curFrom := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
	curTo := now.Format("2006-01-02")
	prevMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, -1, 0)
	prevFrom := prevMonth.Format("2006-01-02")
	prevTo := prevMonth.AddDate(0, 1, -1).Format("2006-01-02")

	vatRow := func(from, to, label string) string {
		t.Helper()
		page := owner.get("/reports/vat?from="+from+"&to="+to).
			requireStatus(t, http.StatusOK, "GET VAT report "+from+".."+to)
		// Money rows carry the shop currency symbol since #279
		// («ضريبة المخرجات (ج.م)»); tolerate the optional suffix so the
		// scenario pins the value, not the exact label text.
		m := regexp.MustCompile(`<td>` + regexp.QuoteMeta(label) + `( \([^)]*\))?</td>\s*<td class="num">([^<]+)</td>`).FindStringSubmatch(page.body)
		if m == nil {
			t.Fatalf("VAT report %s..%s has no %q row:\n%s", from, to, label, page.body)
		}
		return m[2]
	}

	scenarioMustAddLine(t, owner, scenarioServicesLine("شغلانة الضريبة", "1", "100.00"))
	if got := vatRow(curFrom, curTo, "ضريبة المخرجات"); got != "0.00" {
		t.Fatalf("draft output VAT in current period = %s, want 0.00", got)
	}
	if got := vatRow(curFrom, curTo, "عدد الفواتير المقفولة"); got != "0" {
		t.Fatalf("draft invoice count in current period = %s, want 0", got)
	}

	scenarioFinalise(t, owner, scenarioDraftInvoiceID(t, owner))
	if got := vatRow(curFrom, curTo, "ضريبة المخرجات"); got != "14.00" {
		t.Fatalf("finalised output VAT in current period = %s, want 14.00", got)
	}
	if got := vatRow(curFrom, curTo, "عدد الفواتير المقفولة"); got != "1" {
		t.Fatalf("finalised invoice count in current period = %s, want 1", got)
	}
	if got := vatRow(prevFrom, prevTo, "ضريبة المخرجات"); got != "0.00" {
		t.Fatalf("output VAT in earlier period = %s, want 0.00 (finalise date rules)", got)
	}
	if got := vatRow(prevFrom, prevTo, "عدد الفواتير المقفولة"); got != "0" {
		t.Fatalf("invoice count in earlier period = %s, want 0", got)
	}
}

// --- Shipments ------------------------------------------------------------------

// Create a delivery shipment, walk its status قيد التجهيز → في
// الطريق → تم التسليم (order stage untouched), and the customer
// portal shows the parcel with its tracking number.
func TestScenarioBatch3_Shipments_CreateStatusPortal(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	profile, _ := scenarioCreateCustomer(t, owner, "عميل الشحن", "01000000029")
	invoiceID, orderID := scenarioMakeOrderNew(t, shop, owner, "شغلانة الشحن", "100.00")
	scenarioLinkInvoiceCustomer(t, shop, invoiceID, "عميل الشحن") // seed shortcut: no customer picker
	token := scenarioIssuePortalToken(t, owner, profile)

	shipPath := "/work-orders/" + orderID + "/shipments"
	owner.get(shipPath).requireStatus(t, http.StatusOK, "GET shipments page").
		requireContains(t, "مفيش طرود لسه", "empty shipments").
		requireContains(t, "مرحلة الشغل دلوقتي: <strong>جديد</strong>", "stage before shipment")
	owner.post(shipPath, url.Values{
		"method": {"delivery"}, "tracking_no": {"TRK-123"}, "handed_to": {"مندوب الشحن"},
	}).requireStatus(t, http.StatusSeeOther, "POST shipment create")
	page := owner.get(shipPath).requireStatus(t, http.StatusOK, "shipments after create")
	page.requireContains(t, "TRK-123", "tracking number listed").
		requireContains(t, "قيد التجهيز", "initial shipment status").
		requireContains(t, "توصيل", "delivery method label")
	correct := regexp.MustCompile(`action="(/work-orders/[0-9a-f]+/shipments/[0-9a-f]+/correct)"`).
		FindStringSubmatch(page.body)
	if correct == nil {
		t.Fatalf("shipments page has no correct form:\n%s", page.body)
	}

	owner.post(correct[1], url.Values{"status": {"in_transit"}, "tracking_no": {"TRK-123"}}).
		requireStatus(t, http.StatusSeeOther, "shipment in transit")
	owner.get(shipPath).requireStatus(t, http.StatusOK, "shipments in transit").
		requireContains(t, "في الطريق", "in-transit label").
		requireContains(t, "مرحلة الشغل دلوقتي: <strong>جديد</strong>", "shipment does not move stage")

	owner.get(shipPath).requireStatus(t, http.StatusOK, "GET shipments before delivered")
	owner.post(correct[1], url.Values{"status": {"delivered"}, "tracking_no": {"TRK-123"}}).
		requireStatus(t, http.StatusSeeOther, "shipment delivered")
	owner.get(shipPath).requireContains(t, "تم التسليم", "delivered label")

	customer := newScenarioClient(t, shop.base)
	customer.get("/p/"+token).requireStatus(t, http.StatusOK, "portal shipments").
		requireContains(t, "الشحن والتسليم", "portal shipment section").
		requireContains(t, "TRK-123", "portal tracking number").
		requireContains(t, "تم التسليم", "portal shipment status")
}

// --- Barcode scan dedupe ---------------------------------------------------------

// The same JOB code scanned twice within 60s: the second is the
// duplicate note and only one scan is recorded (activity log count
// 1, measured minutes still 0). A PAY code on the workshop scanner
// is refused in Arabic.
func TestScenarioBatch3_Scan_DedupeAndPayRefused(t *testing.T) {
	shop := newScenarioShop(t)
	invoiceID, orderID := scenarioMakeOrder(t, shop, shop.owner, "شغلانة المسح", "100.00")
	workshopUser := scenarioAddUser(t, shop, "عامل الورشة", "workshop-user", "workshop", "1")

	workshopUser.get("/scan").requireStatus(t, http.StatusOK, "GET /scan").
		requireContains(t, "مسح باركود الورشة", "scan page")
	workshopUser.post("/scan", url.Values{"code": {"JOB-" + orderID}}).
		requireStatus(t, http.StatusOK, "first JOB scan").
		requireContains(t, "اتسجل المسح لأمر الشغل", "first scan recorded").
		requireContains(t, "<strong>0 دقيقة</strong>", "unpaired scan measures nothing yet")

	workshopUser.get("/scan").requireStatus(t, http.StatusOK, "GET /scan before duplicate")
	workshopUser.post("/scan", url.Values{"code": {"JOB-" + orderID}}).
		requireStatus(t, http.StatusOK, "duplicate JOB scan").
		requireContains(t, "ما اتسجلش تاني", "duplicate scan note").
		requireContains(t, "<strong>0 دقيقة</strong>", "duplicate adds no labour")

	// Exactly one scan was recorded.
	shop.owner.get("/activity?action=workshop.scan").
		requireStatus(t, http.StatusOK, "activity filtered to scans").
		requireContains(t, "إجمالي النتائج: 1", "one recorded scan only")

	workshopUser.get("/scan").requireStatus(t, http.StatusOK, "GET /scan before PAY")
	workshopUser.post("/scan", url.Values{"code": {"PAY-" + invoiceID}}).
		requireStatus(t, http.StatusUnprocessableEntity, "PAY code refused on workshop scanner").
		requireContains(t, "ده كود دفع فاتورة", "PAY refusal message")
	shop.owner.get("/activity?action=workshop.scan").
		requireContains(t, "إجمالي النتائج: 1", "PAY scan recorded nothing")
}

// --- Activity log ------------------------------------------------------------------

// Login, customer-create and invoice-finalise actions are recorded
// and filterable; the page offers no export it does not have, and
// the business export carries the log without credentials.
func TestScenarioBatch3_Activity_LogRecordedAndExportHonesty(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	scenarioCreateCustomer(t, owner, "عميل النشاط", "01000000030")
	scenarioMakeOrder(t, shop, owner, "شغلانة النشاط", "100.00")

	for _, action := range []string{"auth.login", "customer.create", "invoice.finalise"} {
		owner.get("/activity?action="+action).
			requireStatus(t, http.StatusOK, "activity filter "+action).
			// Group A polish: Arabic label only, stored code in title.
			requireContains(t, `title="`+action+`"`, "activity entry "+action).
			requireNotContains(t, "مفيش نشاط مطابق", "activity entry "+action+" exists")
	}

	page := owner.get("/activity").requireStatus(t, http.StatusOK, "GET /activity")
	page.requireContains(t, "سجل النشاط", "activity page").
		requireNotContains(t, "export.csv", "no fake activity CSV export").
		requireNotContains(t, "تصدير السجل", "no fake activity export claim")

	export := owner.get("/export/all.json").requireStatus(t, http.StatusOK, "GET all.json")
	export.requireContains(t, `"activity_log"`, "export carries activity log").
		requireContains(t, "invoice.finalise", "export carries finalise entry").
		requireContains(t, "users.password_hash (credential — never exported)", "export states omitted credentials").
		requireNotContains(t, `"password_hash":`, "export carries no password hash values").
		requireNotContains(t, scenarioOwnerPassword, "export carries no passwords")
}

// --- Security: cross-tenant IDOR + suspension ---------------------------------------

// Tenant B's owner opening tenant A's invoice/customer by public ID
// gets a generic refusal with none of A's data; after the
// super-admin suspends tenant B, B's login is refused in Arabic.
func TestScenarioBatch3_Security_CrossTenantIDORAndSuspension(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner
	profileA, customerA := scenarioCreateCustomer(t, owner, "عميل المطبعة الأولى", "01000000031")
	invoiceA, _ := scenarioMakeOrderNew(t, shop, owner, "شغلانة سرية", "100.00")
	_ = profileA

	scenarioCreateTenant(t, shop.super, "مطبعة تانية", "other-shop", "boss2", scenarioTenantInitPassword)
	other := newScenarioClient(t, shop.base)
	other.mustLogin("other-shop", "boss2", scenarioTenantInitPassword)
	other.mustChangePassword(scenarioTenantInitPassword, scenarioOwnerPassword)

	inv := other.get("/invoices/" + invoiceA)
	if inv.status != http.StatusNotFound && inv.status != http.StatusForbidden {
		t.Fatalf("cross-tenant invoice status = %d, want 404/403; body:\n%s", inv.status, inv.body)
	}
	inv.requireNotContains(t, "شغلانة سرية", "cross-tenant invoice leaks no line").
		requireNotContains(t, "114.00", "cross-tenant invoice leaks no total")
	cust := other.get("/customers/" + customerA)
	if cust.status != http.StatusNotFound && cust.status != http.StatusForbidden {
		t.Fatalf("cross-tenant customer status = %d, want 404/403; body:\n%s", cust.status, cust.body)
	}
	cust.requireNotContains(t, "عميل المطبعة الأولى", "cross-tenant customer leaks no name")
	other.get("/customers?q="+url.QueryEscape("المطبعة الأولى")).
		requireStatus(t, http.StatusOK, "cross-tenant customer search").
		requireContains(t, "العدد: 0", "tenant B sees none of tenant A's customers")

	// Suspend tenant B: a fresh login is refused in Arabic and no
	// session is issued.
	shop.super.get("/admin/tenants").requireStatus(t, http.StatusOK, "GET tenants before suspend")
	shop.super.post("/admin/tenants/other-shop/suspend", url.Values{}).
		requireStatus(t, http.StatusFound, "POST suspend tenant B").
		requireLocation(t, "/admin/tenants", "POST suspend tenant B")
	shop.super.get("/admin/tenants").requireContains(t, "الحالة: <span class=\"badge\">موقوفة</span>", "tenant B suspended")

	locked := newScenarioClient(t, shop.base)
	resp := locked.login("other-shop", "boss2", scenarioOwnerPassword)
	if resp.status == http.StatusFound {
		t.Fatalf("suspended tenant login succeeded (302 to %q)", resp.location)
	}
	resp.requireContains(t, "غير صحيحة", "suspended login Arabic refusal")
	locked.get("/").requireStatus(t, http.StatusOK, "suspended tenant has no session").
		requireContains(t, "landing-page", "suspended tenant has no session").
		requireNotContains(t, "لوحة التحكم", "suspended tenant has no session")
}

// --- Assets + external-work costs -----------------------------------------------------

// Fixed assets list with an exact total; an external-work line on a
// finalised invoice shows on the costs page at its recorded cost
// (margin excluded), with the page total matching.
func TestScenarioBatch3_Assets_ExternalCostsTotals(t *testing.T) {
	shop := newScenarioShop(t)
	owner := shop.owner

	owner.get("/assets").requireStatus(t, http.StatusOK, "GET /assets").
		requireContains(t, "لا توجد أصول مسجلة", "empty assets")
	for _, asset := range []struct{ name, value string }{
		{"ماكينة قص", "150000.50"},
		{"كمبيوتر التصميم", "50000"},
	} {
		owner.post("/assets", url.Values{
			"name": {asset.name}, "value": {asset.value}, "acquired_at": {"2026-01-15"},
		}).requireStatus(t, http.StatusSeeOther, "POST /assets "+asset.name)
		owner.get("/assets").requireStatus(t, http.StatusOK, "assets after "+asset.name)
	}
	owner.get("/assets").requireStatus(t, http.StatusOK, "assets list").
		requireContains(t, "ماكينة قص", "first asset listed").
		requireContains(t, "كمبيوتر التصميم", "second asset listed").
		requireContains(t, "عدد الأصول: 2", "asset count").
		requireContains(t, "إجمالي القيمة: <strong>200000.50 جنيه</strong>", "assets total")

	// External work: cost 1000 + 25% margin on the invoice; the
	// costs page reports the 1000 cost itself, not the 1250 price.
	scenarioMustAddLine(t, owner, url.Values{
		"tab": {"external"}, "label": {"تجليد عند الغير"}, "qty": {"1"},
		"external_cost": {"1000.00"}, "margin_pct": {"25"}, "profit_pct": {"0"},
	})
	scenarioFinalise(t, owner, scenarioDraftInvoiceID(t, owner))
	owner.get("/costs").requireStatus(t, http.StatusOK, "GET /costs").
		requireContains(t, "تكاليف الشغل الخارجي", "costs page").
		requireContains(t, "تجليد عند الغير", "external cost line listed").
		requireContains(t, "إجمالي تكاليف الشغل الخارجي: <strong>1000.00 جنيه</strong>",
			"external costs total excludes margin")
}

// --- Seeded demo tenant tour ------------------------------------------------------------

// The product's own `-seed-demo` CLI fills a fresh tenant (run
// before the owner ever logs in, as seeding requires an empty
// activity log); the owner then sees 15 customers and the audit
// debt total of 60,270 EGP.
func TestScenarioBatch3_SeedDemo_Tour(t *testing.T) {
	base, dataDir := scenarioServerWithDir(t)
	super := scenarioSuperAdmin(t, base)
	scenarioCreateTenant(t, super, "مطبعة تجريبية", "demo-shop", "owner", scenarioTenantInitPassword)

	bin := buildServerBinary(t)
	out, err := runSeedDemoCommand(t, bin, dataDir, []string{"PF_TENANT_SLUG=demo-shop"})
	if err != nil {
		t.Fatalf("-seed-demo against the live DATA_DIR: %v; output:\n%s", err, out)
	}
	if !strings.Contains(out, "seeded demo data for tenant demo-shop") {
		t.Fatalf("-seed-demo output = %q, want it to name the tenant", out)
	}

	owner := newScenarioClient(t, base)
	owner.mustLogin("demo-shop", "owner", scenarioTenantInitPassword)
	owner.mustChangePassword(scenarioTenantInitPassword, scenarioOwnerPassword)
	owner.get("/customers").requireStatus(t, http.StatusOK, "demo customers").
		requireContains(t, "العدد: 15", "demo customer count").
		requireContains(t, "إجمالي ديون العملاء: <strong>60270.00 جنيه</strong>", "demo debt total").
		requireContains(t, "كافيه روستري", "audit-named demo customer")
}
