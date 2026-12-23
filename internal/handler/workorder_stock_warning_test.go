package handler_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// Pricing/save-draft with zero paper stock used to save silently.
// The offset line must still save (warn, never block) but the page
// must warn that the selected paper's branch stock is zero /
// insufficient for the sheets the job needs (130 = 1000/8 + 5 waste).
func TestWorkOrderOffsetWarnsOnZeroPaperStock(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	paperID, machineID, cutID, laminationID := seedReferenceCatalog(t, sqldb)
	cookie := loginAs(t, ts, "admin")
	_, body := getWorkOrder(t, ts, cookie)
	form := offsetReferenceForm(extractCSRFToken(t, body), paperID, machineID, cutID, laminationID)
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST status = %d, want 200 (warn, not block); body: %s", resp.StatusCode, respBody)
	}
	if n := draftLineCount(t, sqldb); n != 1 {
		t.Fatalf("draft lines = %d, want 1 (line still saved)", n)
	}
	for _, want := range []string{"مخزون الورق", "صفر", "130"} {
		if !strings.Contains(string(respBody), want) {
			t.Fatalf("response must warn about zero paper stock (missing %q); body: %s", want, respBody)
		}
	}
}

// Insufficient (non-zero) branch stock warns with both numbers;
// sufficient stock stays silent.
func TestWorkOrderOffsetWarnsOnInsufficientPaperStock(t *testing.T) {
	sqldb := openTestDB(t)
	ts := newWorkOrderServer(t, sqldb)
	paperID, machineID, cutID, laminationID := seedReferenceCatalog(t, sqldb)
	if _, err := sqldb.Exec(
		`INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (?, 1, 50)`, paperID); err != nil {
		t.Fatal(err)
	}
	cookie := loginAs(t, ts, "admin")
	_, body := getWorkOrder(t, ts, cookie)
	form := offsetReferenceForm(extractCSRFToken(t, body), paperID, machineID, cutID, laminationID)
	resp := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST status = %d, want 200; body: %s", resp.StatusCode, respBody)
	}
	for _, want := range []string{"مخزون الورق", "50", "130"} {
		if !strings.Contains(string(respBody), want) {
			t.Fatalf("response must warn stock 50 < needed 130 (missing %q); body: %s", want, respBody)
		}
	}

	// Top the branch up past the need: the next line warns no more.
	if _, err := sqldb.Exec(
		`UPDATE branch_stock SET qty = 500 WHERE paper_id = ? AND branch_id = 1`, paperID); err != nil {
		t.Fatal(err)
	}
	_, body = getWorkOrder(t, ts, cookie)
	form = offsetReferenceForm(extractCSRFToken(t, body), paperID, machineID, cutID, laminationID)
	resp2 := postForm(t, ts.URL+"/work-orders/new/lines", form, []*http.Cookie{cookie})
	defer resp2.Body.Close()
	respBody2, _ := io.ReadAll(resp2.Body)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("POST2 status = %d, want 200; body: %s", resp2.StatusCode, respBody2)
	}
	// The page now always explains when stock is deducted
	// («مخزون الورق: سطور التسعير…»), so pin the WARNING's own
	// wording, not the topic words.
	if strings.Contains(string(respBody2), "تحذير: مخزون الورق المختار") {
		t.Fatalf("sufficient stock must not warn; body: %s", respBody2)
	}
	if n := draftLineCount(t, sqldb); n != 2 {
		t.Fatalf("draft lines = %d, want 2", n)
	}
}
