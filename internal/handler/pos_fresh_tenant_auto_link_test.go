package handler_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestPOSFreshTenantAutoLinksOnShiftOpenNoManualStep (owner
// walkthrough, fix 2): a fresh tenant's first POS open must not
// scare the owner with an unlinked-method error that forces manual
// linking. Rendering still provisions nothing (#242), but the page
// says the defaults auto-link on shift-open; the explicit
// shift-open POST then creates the wallets and links ALL THREE
// seeded defaults (كاش → «خزنة الكاشير», كارت/تحويل → «حساب
// بنكي»), and a cash sale lands in the treasury with no manual
// linking step anywhere.
func TestPOSFreshTenantAutoLinksOnShiftOpenNoManualStep(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234591", "management", "management")
	ts := newPOSServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")

	count := func(query string) int {
		t.Helper()
		var n int
		if err := sqldb.QueryRow(query).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", query, err)
		}
		return n
	}

	// First open: no error banner demanding manual linking, an
	// auto-link note instead, and GET still provisions nothing.
	status, body := getPage(t, ts, "/pos", mgmt)
	if status != http.StatusOK {
		t.Fatalf("fresh GET /pos = %d; body: %s", status, body)
	}
	if strings.Contains(body, "مش مربوطة بمحفظة خزينة") {
		t.Fatalf("fresh GET /pos shows the manual-link error banner; body: %s", body)
	}
	if !strings.Contains(body, "هتتربط تلقائيًا") {
		t.Fatalf("fresh GET /pos missing the auto-link note; body: %s", body)
	}
	if n := count(`SELECT COUNT(*) FROM wallets`); n != 0 {
		t.Fatalf("GET /pos created %d wallets, want 0 (render must not provision)", n)
	}
	csrf := extractCSRFToken(t, body)

	// Explicit shift-open POST: the only provisioning point.
	status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"0"},
	}, mgmt)
	if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
		t.Fatalf("open shift = %d loc %q, want 303 with shift", status, loc)
	}
	shiftID := strings.Split(strings.Split(loc, "shift=")[1], "&")[0]

	// All three seeded defaults linked, cash to the cash drawer,
	// card/transfer to the bank wallet — no manual step.
	links := map[string]string{}
	rows, err := sqldb.Query(
		`SELECT m.name, w.name FROM pos_payment_methods m
		 JOIN wallets w ON w.id = m.wallet_id WHERE m.branch_id = 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var method, wallet string
		if err := rows.Scan(&method, &wallet); err != nil {
			t.Fatal(err)
		}
		links[method] = wallet
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"كاش": "خزنة الكاشير", "كارت": "حساب بنكي", "تحويل": "حساب بنكي"}
	for method, wallet := range want {
		if links[method] != wallet {
			t.Fatalf("method %q linked to %q, want %q (all links: %v)", method, links[method], wallet, links)
		}
	}
	if n := count(`SELECT COUNT(*) FROM pos_payment_methods WHERE wallet_id IS NULL`); n != 0 {
		t.Fatalf("%d methods still unlinked after shift-open, want 0", n)
	}

	// Cash sale end-to-end → treasury movement in «خزنة الكاشير»,
	// without any manual linking.
	_, body = getPage(t, ts, "/pos?shift="+shiftID, mgmt)
	if strings.Contains(body, "مش مربوطة بمحفظة خزينة") {
		t.Fatalf("unlinked warning still shown after shift-open; body: %s", body)
	}
	csrf = extractCSRFToken(t, body)
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/lines", url.Values{
		"csrf_token": {csrf}, "custom_label": {"بيع كاش"}, "custom_price": {"50"}, "qty": {"1"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("add line = %d, want 303", status)
	}
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"}, "tendered": {""},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("cash checkout = %d, want 303", status)
	}
	var amount int64
	if err := sqldb.QueryRow(
		`SELECT mv.amount FROM movements mv JOIN wallets w ON w.id = mv.wallet_id
		 WHERE w.name = 'خزنة الكاشير' AND mv.kind = 'in'`).Scan(&amount); err != nil {
		t.Fatalf("no treasury movement in خزنة الكاشير: %v", err)
	}
	if amount != 5700 {
		t.Fatalf("treasury movement = %d piasters, want 5700 (50 + 14%% VAT)", amount)
	}
}
