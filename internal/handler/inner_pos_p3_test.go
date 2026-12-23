package handler_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/tenant"
)

// Inner-tour defects 2026-12-23 (owner device): POS wallet-link
// buttons enabled with an empty/invalid wallet pick, POS report
// filters empty while data shows, org name empty despite the shop
// name, and no success confirmation after creating a customer /
// supplier / treasury wallet.

// P2: every wallet-link form carries the JS hook + an Arabic hint;
// with no wallets at all the hint says to create one in treasury
// first; a valid preselected link hides the hint.
func TestPOSWalletLinkHintAndHook(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234594", "management", "management")
	ts := newPOSServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")

	// No wallets in the branch yet: link forms must say so.
	status, body := getPage(t, ts, "/pos", mgmt)
	if status != http.StatusOK {
		t.Fatalf("GET /pos = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "data-pos-wallet-link") {
		t.Fatalf("wallet-link forms carry no data-pos-wallet-link hook; body: %s", body)
	}
	if !strings.Contains(body, "مفيش محافظ خزينة") {
		t.Fatalf("empty wallet list shows no Arabic hint; body: %s", body)
	}

	// A wallet exists but «كاش» is unlinked: hint asks for a pick.
	if _, err := sqldb.Exec(
		`INSERT INTO wallets (public_id, name, kind, branch_id)
		 VALUES ('cashwallet0000000001', 'خزنة الكاشير', 'cash', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldb.Exec(
		`UPDATE pos_payment_methods SET wallet_id = NULL WHERE kind = 'cash'`); err != nil {
		t.Fatal(err)
	}
	_, body = getPage(t, ts, "/pos", mgmt)
	if !strings.Contains(body, "اختار محفظة من القائمة الأول") {
		t.Fatalf("unlinked method shows no pick-first hint; body: %s", body)
	}

	// Linked to that wallet: the pick is valid, hint hidden.
	if _, err := sqldb.Exec(
		`UPDATE pos_payment_methods SET wallet_id = (SELECT id FROM wallets WHERE public_id = 'cashwallet0000000001')
		 WHERE kind = 'cash'`); err != nil {
		t.Fatal(err)
	}
	_, body = getPage(t, ts, "/pos", mgmt)
	if !strings.Contains(body, `data-pos-wallet-hint hidden`) {
		t.Fatalf("valid preselected link does not hide its hint; body: %s", body)
	}
}

// P3: POS reports state the period actually shown — empty filters
// mean all time and must say so; an explicit range echoes itself.
func TestPOSReportsPeriodLabel(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234595", "management", "management")
	ts := newPOSServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")

	status, body := getPage(t, ts, "/pos/reports", mgmt)
	if status != http.StatusOK {
		t.Fatalf("GET /pos/reports = %d; body: %s", status, body)
	}
	if !strings.Contains(body, "الفترة المعروضة: كل الفترة") {
		t.Fatalf("empty filters do not state all-time period; body: %s", body)
	}
	_, body = getPage(t, ts, "/pos/reports?from=2026-12-01&to=2026-12-23", mgmt)
	if !strings.Contains(body, "الفترة المعروضة: من 2026-12-01 لحد 2026-12-23") {
		t.Fatalf("explicit range not echoed as shown period; body: %s", body)
	}

	// A rejected period shows no period label at all: nothing was
	// shown, so echoing the bad/reversed bounds as «الفترة
	// المعروضة» next to the 422 would claim a period that never
	// rendered. The form still echoes the typed values for fixing.
	for _, path := range []string{
		"/pos/reports?from=garbage",
		"/pos/reports?from=2026-12-31&to=2026-12-01",
	} {
		status, body = getPage(t, ts, path, mgmt)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("GET %s = %d, want 422; body: %s", path, status, body)
		}
		if strings.Contains(body, "الفترة المعروضة") {
			t.Fatalf("GET %s shows a period label beside the error; body: %s", path, body)
		}
	}
}

// P3: org settings prefill the organisation name from the tenant
// (shop) name when org settings carry none yet, with a hint; the
// generic legacy fallback is never prefilled.
func TestOrgSettingsNamePrefilledFromShopName(t *testing.T) {
	sysdb, err := db.OpenSystem(t.TempDir() + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysdb.Close() })
	dir := t.TempDir()
	if _, err := tenant.Provision(sysdb, dir, "مطبعة النور", "nour", "default", "admin-nour", "pass-nour"); err != nil {
		t.Fatal(err)
	}
	reg := tenant.NewRegistry(sysdb, dir)
	tdb, err := reg.DB("nour")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tdb.Exec("UPDATE users SET must_change = 0"); err != nil {
		t.Fatal(err)
	}
	srv := handler.NewWithRegistry(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /settings", srv.OrgSettingsPage)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)

	cookie := loginSessionSlug(t, ts, "nour", "admin-nour", "pass-nour")
	status, body := getPage(t, ts, "/settings", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /settings = %d; body: %s", status, body)
	}
	if !strings.Contains(body, `name="name" value="مطبعة النور"`) {
		t.Fatalf("org name not prefilled from shop name; body: %s", body)
	}
	if !strings.Contains(body, "اتعبى من اسم المطبعة") {
		t.Fatalf("prefilled org name carries no hint; body: %s", body)
	}

	// Legacy single-shop mode has no real shop name: the generic
	// fallback must not be written into the field.
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234596", "mgr-legacy", "management")
	legacy := newOrgSettingsServer(t, sqldb)
	mgr := loginAs(t, legacy, "mgr-legacy")
	_, body = getPage(t, legacy, "/settings", mgr)
	if strings.Contains(body, `name="name" value="المطبعة"`) || strings.Contains(body, `name="name" value="PrintFlow"`) {
		t.Fatalf("generic fallback prefilled as org name; body: %s", body)
	}
}

// P3: creating a customer lands back on the list with an Arabic
// success notice (msg=created), keeping the search term.
func TestCustomerCreateSuccessNotice(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234597", "management", "management")
	ts := newCustomerServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")

	_, body, _ := getCustomers(t, ts, "/customers", mgmt)
	csrf := extractCSRFToken(t, body)
	status, _, location := postCustomerForm(t, ts, "/customers", url.Values{
		"csrf_token": {csrf}, "name": {"عميل جديد"}, "q": {"جديد"},
	}, mgmt)
	if status != http.StatusSeeOther || location != "/customers?q=%D8%AC%D8%AF%D9%8A%D8%AF&msg=created" {
		t.Fatalf("create customer = %d -> %q, want msg=created with search kept", status, location)
	}
	_, body, _ = getCustomers(t, ts, "/customers?msg=created", mgmt)
	if !strings.Contains(body, "اتضاف العميل") {
		t.Fatalf("customers list shows no success notice; body: %s", body)
	}
	// An unknown msg code renders nothing (whitelist, never echo).
	_, body, _ = getCustomers(t, ts, "/customers?msg=<script>", mgmt)
	if strings.Contains(body, "اتضاف العميل") || strings.Contains(body, "<script>") {
		t.Fatalf("unknown msg code leaked into page; body: %s", body)
	}
}
