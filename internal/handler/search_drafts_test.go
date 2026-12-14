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
