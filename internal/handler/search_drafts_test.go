package handler_test

// Owner live defects (2026-12-14, design Group 2): the global search
// must include draft invoices labelled «مسودة» (a draft has no number
// yet, so searching by customer name or by «مسودة» itself must find
// it), and the tracking list/board must show the human work-order
// number instead of the long internal public ID.

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func TestGlobalSearchIncludesDraftInvoicesLabelled(t *testing.T) {
	sqldb := openTestDB(t)
	for _, stmt := range []string{
		`INSERT INTO customers (public_id, name) VALUES ('custdraft000000000000001', 'عميل التجربة')`,
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
		 VALUES ('invdraft0000000000000001', NULL, 1, 'draft', 1, 1)`,
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
		 VALUES ('invfinal0000000000000001', '42', 1, 'finalised', 1, 1)`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	ts := newShellServer(t, sqldb)
	cookie := loginAs(t, ts, "admin")

	// By customer name: both invoices appear, the draft labelled.
	_, body, _ := getCustomers(t, ts, "/search?q="+url.QueryEscape("عميل التجربة"), cookie)
	if !strings.Contains(body, `href="/invoices/invdraft0000000000000001"`) {
		t.Errorf("search by customer missing draft invoice link; body: %s", body)
	}
	if !strings.Contains(body, "مسودة") {
		t.Errorf("search by customer missing «مسودة» label; body: %s", body)
	}
	if !strings.Contains(body, `href="/invoices/invfinal0000000000000001"`) {
		t.Errorf("search by customer missing finalised invoice link; body: %s", body)
	}

	// By the word «مسودة» itself: the draft appears, the finalised
	// invoice does not get labelled a draft.
	_, body, _ = getCustomers(t, ts, "/search?q="+url.QueryEscape("مسودة"), cookie)
	if !strings.Contains(body, `href="/invoices/invdraft0000000000000001"`) {
		t.Errorf("search «مسودة» missing draft invoice; body: %s", body)
	}
	if strings.Contains(body, `href="/invoices/invfinal0000000000000001"`) {
		t.Errorf("search «مسودة» must not list the finalised invoice; body: %s", body)
	}
}

func TestTrackingShowsHumanOrderNumberNotInternalID(t *testing.T) {
	sqldb := openTestDB(t)
	seedTrackingData(t, sqldb)
	var orderID int64
	if err := sqldb.QueryRow(
		"SELECT id FROM orders WHERE public_id = ?", trackingOrderLate,
	).Scan(&orderID); err != nil {
		t.Fatal(err)
	}
	ts := newTrackingServer(t, sqldb)
	cookie := loginAs(t, ts, "management")

	for _, path := range []string{"/work-orders", "/work-orders?view=board"} {
		status, body, _ := getCustomers(t, ts, path, cookie)
		if status != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, status)
		}
		want := "أمر شغل #" + strconv.FormatInt(orderID, 10)
		if !strings.Contains(body, want) {
			t.Errorf("GET %s missing human label %q", path, want)
		}
		// The internal ID stays in hrefs/data attributes (routing),
		// never as the visible cell/card text.
		if strings.Contains(body, "<td>"+trackingOrderLate) ||
			strings.Contains(body, `class="meta-line">`+trackingOrderLate) {
			t.Errorf("GET %s still displays the internal ID as text", path)
		}
	}
}

// The invoice section of global search is scoped exactly like
// InvoicesList: invoices.view gate, session branch scope, and
// creator-only unless canViewAnyInvoice. A workshop user, a
// non-creator employee, and a branch-scoped manager must never
// enumerate other people's / other branches' drafts (or the
// customer names on them); admin (branches.cross) finds them all,
// still labelled «مسودة».
func TestGlobalSearchInvoiceIsolation(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234511", "emp-search", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234512", "mgr-search", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234513", "ws-search", "workshop")
	var empID int64
	if err := sqldb.QueryRow("SELECT id FROM users WHERE login = 'emp-search'").Scan(&empID); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO branches (public_id, name) VALUES ('000000000000000000000002', 'الفرع الثاني')`,
		`INSERT INTO customers (public_id, name) VALUES ('custiso00000000000000001', 'عميل العزل')`,
		// admin's draft, branch 1
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
		 VALUES ('invadmin0000000000000001', NULL, 1, 'draft', 1, 1)`,
		// admin's draft, branch 2
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
		 VALUES ('invbranch200000000000001', NULL, 1, 'draft', 1, 2)`,
	} {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	// employee's own draft, branch 1
	if _, err := sqldb.Exec(
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id)
		 VALUES ('invemp000000000000000001', NULL, 1, 'draft', ?, 1)`, empID,
	); err != nil {
		t.Fatal(err)
	}
	ts := newShellServer(t, sqldb)
	search := func(login string) string {
		cookie := loginAs(t, ts, login)
		_, body, _ := getCustomers(t, ts, "/search?q="+url.QueryEscape("مسودة"), cookie)
		return body
	}
	const (
		adminDraft  = `href="/invoices/invadmin0000000000000001"`
		branch2     = `href="/invoices/invbranch200000000000001"`
		empDraft    = `href="/invoices/invemp000000000000000001"`
		customerLbl = "مسودة — عميل العزل"
	)

	// Workshop: no invoices.view — no invoice section at all, and
	// the customer name on the drafts never leaks.
	if body := search("ws-search"); strings.Contains(body, "/invoices/") ||
		strings.Contains(body, "عميل العزل") {
		t.Errorf("workshop search leaked invoices/customer; body: %s", body)
	}
	// Employee (invoices.view, not a management viewer): only own.
	body := search("emp-search")
	if !strings.Contains(body, empDraft) {
		t.Errorf("employee search missing own draft; body: %s", body)
	}
	if strings.Contains(body, adminDraft) || strings.Contains(body, branch2) {
		t.Errorf("employee search leaked non-creator drafts; body: %s", body)
	}
	// Management (canViewAnyInvoice, branch-scoped): branch 1 only.
	body = search("mgr-search")
	if !strings.Contains(body, adminDraft) || !strings.Contains(body, empDraft) {
		t.Errorf("management search missing branch-1 drafts; body: %s", body)
	}
	if strings.Contains(body, branch2) {
		t.Errorf("management search leaked other-branch draft; body: %s", body)
	}
	// Admin (branches.cross): every draft, labelled.
	body = search("admin")
	for _, want := range []string{adminDraft, branch2, empDraft, customerLbl} {
		if !strings.Contains(body, want) {
			t.Errorf("admin search missing %q; body: %s", want, body)
		}
	}
}
