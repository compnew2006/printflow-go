package handler_test

import (
	"net/http"
	"strings"
	"testing"
)

// Instinct v0.6.3 (#256): a cash method linked to a bank wallet must
// be flagged on the POS page and in POS settings, and a cash method
// that cannot auto-link (only bank wallets in the branch) must show
// the manual-link warning instead of the auto-link promise.
func TestPOSCashBankWalletLinkFlagged(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234592", "management", "management")
	ts := newPOSServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")

	// Pre-fix state: the branch's only wallet is a bank account and
	// «كاش» already points at it.
	if _, err := sqldb.Exec(
		`INSERT INTO wallets (public_id, name, kind, branch_id)
		 VALUES ('bankwallet0000000001', 'حساب البنك', 'bank', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		`UPDATE pos_payment_methods SET wallet_id = (SELECT id FROM wallets WHERE public_id = 'bankwallet0000000001')
		 WHERE kind = 'cash'`); err != nil {
		t.Fatal(err)
	}
	status, body := getPage(t, ts, "/pos", mgmt)
	if status != http.StatusOK {
		t.Fatalf("GET /pos = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "مربوطة بمحفظة بنكية") {
		t.Fatalf("POS page does not flag the cash→bank link; body: %s", body)
	}
	if strings.Contains(body, "badge--success\">مربوطة بمحفظة «حساب البنك»") {
		t.Fatalf("settings still shows the cash→bank link as a healthy link; body: %s", body)
	}
}

func TestPOSCashOnlyBankWalletShowsManualLinkWarning(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234593", "management", "management")
	ts := newPOSServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")

	// Only a bank wallet exists and «كاش» is unlinked: shift-open
	// will NOT auto-link cash (no cash drawer to pick), so the page
	// must warn for a manual choice, not promise auto-linking.
	if _, err := sqldb.Exec(
		`INSERT INTO wallets (public_id, name, kind, branch_id)
		 VALUES ('bankwallet0000000002', 'حساب البنك', 'bank', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		`UPDATE pos_payment_methods SET wallet_id = NULL WHERE kind = 'cash'`); err != nil {
		t.Fatal(err)
	}
	status, body := getPage(t, ts, "/pos", mgmt)
	if status != http.StatusOK {
		t.Fatalf("GET /pos = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "مش مربوطة بمحفظة خزينة") || !strings.Contains(body, "«كاش»") {
		t.Fatalf("POS page missing the manual-link warning for cash; body: %s", body)
	}
}
