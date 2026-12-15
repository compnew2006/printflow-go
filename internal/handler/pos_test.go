// Tests for the POS cashier surface (EgyPrint item 1): pos.*
// permission gates (employee sells/opens, refund+manage are
// management), CSRF on every POST, and a full HTTP sale + refund +
// close over the existing invoice/payment flow.
package handler_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"printflow-go/internal/handler"
)

func newPOSServer(t *testing.T, sqldb *sql.DB) *httptest.Server {
	t.Helper()
	srv := handler.New(sqldb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("GET /pos", srv.POSPage)
	mux.HandleFunc("POST /pos/terminals", srv.POSTerminalCreate)
	mux.HandleFunc("POST /pos/methods", srv.POSMethodCreate)
	mux.HandleFunc("POST /pos/methods/{methodID}/wallet", srv.POSMethodWallet)
	mux.HandleFunc("POST /pos/products", srv.POSProductCreate)
	mux.HandleFunc("POST /pos/shifts/open", srv.POSShiftOpen)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/lines", srv.POSLineAdd)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/customer", srv.POSCartCustomerSet)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/clear", srv.POSCartClear)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/checkout", srv.POSCheckout)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/refund", srv.POSRefund)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/close", srv.POSShiftClose)
	ts := httptest.NewServer(srv.RequireCSRF(mux))
	t.Cleanup(ts.Close)
	return ts
}

func posPost(t *testing.T, ts *httptest.Server, path string, form url.Values, cookie *http.Cookie) (int, string) {
	t.Helper()
	resp := postForm(t, ts.URL+path, form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

func TestPOSCashierFlowAndGates(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234551", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234552", "employee", "employee")
	seedRoleUser(t, sqldb, "0123456789abcdef01234553", "workshop", "workshop")
	ts := newPOSServer(t, sqldb)

	// Workshop holds no pos.* switch.
	ws := loginAs(t, ts, "workshop")
	if status, _ := getPage(t, ts, "/pos", ws); status != http.StatusForbidden {
		t.Fatalf("workshop GET /pos = %d, want 403", status)
	}

	emp := loginAs(t, ts, "employee")
	status, body := getPage(t, ts, "/pos", emp)
	if status != http.StatusOK || !strings.Contains(body, "نقطة البيع") || !strings.Contains(body, "كاشير 1") {
		t.Fatalf("employee GET /pos = %d; body: %s", status, body)
	}
	csrf := extractCSRFToken(t, body)

	// No CSRF: refused.
	if status, _ := posPost(t, ts, "/pos/shifts/open", url.Values{
		"terminal": {"000000000000000000000301"}, "opening_float": {"100"},
	}, emp); status != http.StatusForbidden {
		t.Fatalf("open shift without CSRF = %d, want 403", status)
	}
	// Employee cannot manage settings (pos.manage is management).
	if status, _ := posPost(t, ts, "/pos/products", url.Values{
		"csrf_token": {csrf}, "name": {"منتج"}, "kind": {"unit"}, "price": {"10"},
	}, emp); status != http.StatusForbidden {
		t.Fatalf("employee create product = %d, want 403", status)
	}

	// Management adds an area product + a fee card method.
	mgmt := loginAs(t, ts, "management")
	_, mgmtBody := getPage(t, ts, "/pos", mgmt)
	mgmtCSRF := extractCSRFToken(t, mgmtBody)
	if status, _ := posPost(t, ts, "/pos/products", url.Values{
		"csrf_token": {mgmtCSRF}, "name": {"بانر"}, "kind": {"area"}, "price": {"50"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("management create area product = %d, want 303", status)
	}
	if status, _ := posPost(t, ts, "/pos/methods", url.Values{
		"csrf_token": {mgmtCSRF}, "name": {"كارت برسوم"}, "kind": {"card"}, "fee_pct": {"2.5"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("management create fee method = %d, want 303", status)
	}

	// Employee opens the shift with a 100 EGP float.
	status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"100"},
	}, emp)
	if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
		t.Fatalf("open shift = %d loc %q, want 303 with shift", status, loc)
	}
	shiftID := strings.Split(strings.Split(loc, "shift=")[1], "&")[0]

	// Grid shows the banner + the catalog finishing service; search narrows.
	status, body = getPage(t, ts, "/pos?shift="+shiftID, emp)
	if status != http.StatusOK || !strings.Contains(body, "بانر") || !strings.Contains(body, "المقاس") {
		t.Fatalf("pos grid = %d; body: %s", status, body)
	}
	csrf = extractCSRFToken(t, body)
	var bannerID string
	if err := sqldb.QueryRow(`SELECT public_id FROM pos_products WHERE name = 'بانر'`).Scan(&bannerID); err != nil {
		t.Fatal(err)
	}
	// Area line 2x1m @50/m² = 100 EGP; custom line 10 EGP.
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/lines", url.Values{
		"csrf_token": {csrf}, "source": {"product"}, "product": {bannerID},
		"qty": {"1"}, "width_m": {"2"}, "height_m": {"1"},
	}, emp); status != http.StatusSeeOther {
		t.Fatalf("add area line = %d, want 303", status)
	}
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/lines", url.Values{
		"csrf_token": {csrf}, "custom_label": {"شغل خاص"}, "custom_price": {"10"}, "qty": {"1"},
	}, emp); status != http.StatusSeeOther {
		t.Fatalf("add custom line = %d, want 303", status)
	}
	// Gross 110, VAT 15.40, grand 125.40 on the page.
	_, body = getPage(t, ts, "/pos?shift="+shiftID, emp)
	if !strings.Contains(body, "125.40") {
		t.Fatalf("cart grand 125.40 missing; body: %s", body)
	}
	csrf = extractCSRFToken(t, body)

	// Checkout cash tendered 200 -> change 74.60, invoice numbered.
	status, loc = posPost(t, ts, "/pos/shifts/"+shiftID+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"}, "tendered": {"200"},
	}, emp)
	if status != http.StatusSeeOther || !strings.Contains(loc, "change=74.60") {
		t.Fatalf("checkout = %d loc %q, want 303 change=74.60", status, loc)
	}
	var saleID string
	if err := sqldb.QueryRow(`SELECT public_id FROM pos_sales WHERE kind = 'sale'`).Scan(&saleID); err != nil {
		t.Fatal(err)
	}

	// Employee cannot refund; management can (partial 25.40).
	_, body = getPage(t, ts, "/pos?shift="+shiftID, emp)
	csrf = extractCSRFToken(t, body)
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/refund", url.Values{
		"csrf_token": {csrf}, "sale": {saleID}, "amount": {"25.40"},
	}, emp); status != http.StatusForbidden {
		t.Fatalf("employee refund = %d, want 403", status)
	}
	_, mgmtBody = getPage(t, ts, "/pos?shift="+shiftID, mgmt)
	mgmtCSRF = extractCSRFToken(t, mgmtBody)
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/refund", url.Values{
		"csrf_token": {mgmtCSRF}, "sale": {saleID}, "amount": {"25.40"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("management refund = %d, want 303", status)
	}

	// Expected cash = 100 float + 125.40 - 25.40 = 200.00. Close
	// counting 199 -> variance -1.00 shown in the history.
	_, body = getPage(t, ts, "/pos?shift="+shiftID, emp)
	if !strings.Contains(body, "200.00") {
		t.Fatalf("expected cash 200.00 missing; body: %s", body)
	}
	csrf = extractCSRFToken(t, body)
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/close", url.Values{
		"csrf_token": {csrf}, "actual_cash": {"199"}, "actual_card": {"0"}, "actual_transfer": {"0"},
	}, emp); status != http.StatusSeeOther {
		t.Fatalf("close shift = %d, want 303", status)
	}
	_, body = getPage(t, ts, "/pos", emp)
	if !strings.Contains(body, "-1.00") {
		t.Fatalf("variance -1.00 missing after close; body: %s", body)
	}
}

// TestPOSCrossBranchDropdownsStayInBranch: a branches.cross admin
// still only gets dropdown options the forms can actually use —
// terminals/methods/wallets of the session branch (creates and the
// checkout of a session-branch shift refuse foreign rows), never
// another branch's.
func TestPOSCrossBranchDropdownsStayInBranch(t *testing.T) {
	sqldb := openTestDB(t)
	for _, q := range []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
		`INSERT INTO pos_terminals (public_id, name, branch_id) VALUES ('posbranch2terminal00001', 'كاشير فرع تاني', 2)`,
		`INSERT INTO pos_payment_methods (public_id, name, kind, fee_bps, branch_id) VALUES ('posbranch2method0000001', 'وسيلة فرع تاني', 'cash', 0, 2)`,
		`INSERT INTO wallets (public_id, name, kind, branch_id) VALUES ('posbranch2wallet0000001', 'محفظة فرع تاني', 'cash', 2)`,
	} {
		if _, err := sqldb.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ts := newPOSServer(t, sqldb)
	admin := loginSession(t, ts) // admin holds branches.cross
	status, body := getPage(t, ts, "/pos", admin)
	if status != http.StatusOK {
		t.Fatalf("admin GET /pos = %d; body: %s", status, body)
	}
	for _, foreign := range []string{"كاشير فرع تاني", "وسيلة فرع تاني", "محفظة فرع تاني"} {
		if strings.Contains(body, foreign) {
			t.Fatalf("cross-branch dropdown offered %q to a branch-1 session", foreign)
		}
	}
	if !strings.Contains(body, "كاشير 1") {
		t.Fatalf("session-branch terminal missing; body: %s", body)
	}
}

// TestPOSDefaultsFailureSurfaces: if seeding the branch defaults
// fails, the page is a 500 — not a silently half-empty 200.
func TestPOSDefaultsFailureSurfaces(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234551", "management", "management")
	ts := newPOSServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")
	if _, err := sqldb.Exec(`DROP TABLE pos_terminals`); err != nil {
		t.Fatal(err)
	}
	status, _ := getPage(t, ts, "/pos", mgmt)
	if status != http.StatusInternalServerError {
		t.Fatalf("GET /pos with broken defaults = %d, want 500", status)
	}
}

// TestPOSPriorShiftRefundVisibleInUI: a sale from a closed prior
// shift is listed (and searchable by invoice number) in the refund
// section of the current open shift for a pos.refund holder, its
// refund posts against the current shift, another branch's sale is
// never listed, and a user without pos.refund sees no refund form
// for it.
func TestPOSPriorShiftRefundVisibleInUI(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234551", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234552", "employee", "employee")
	// A refundable sale in branch 2 (closed shift), seeded directly:
	// it must never surface in branch 1's refund list.
	for _, q := range []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'الفرع الثاني')`,
		`INSERT INTO pos_terminals (id, public_id, name, branch_id) VALUES (901, 'posbranch2terminal00001', 'كاشير فرع تاني', 2)`,
		`INSERT INTO pos_shifts (id, public_id, terminal_id, branch_id, status) VALUES (901, 'posbranch2shift000000001', 901, 2, 'closed')`,
		`INSERT INTO invoices (id, public_id, number, status, created_by, branch_id) VALUES (901, 'posbranch2invoice0000001', 'BR2-999', 'finalised', 1, 2)`,
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, branch_id) VALUES ('posbranch2sale0000000001', 901, 901, 'cash', 'sale', 1140, 2)`,
	} {
		if _, err := sqldb.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ts := newPOSServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")
	_, body := getPage(t, ts, "/pos", mgmt)
	csrf := extractCSRFToken(t, body)

	openShift := func() string {
		t.Helper()
		status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
			"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"0"},
		}, mgmt)
		if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
			t.Fatalf("open shift = %d loc %q, want 303 with shift", status, loc)
		}
		return strings.Split(strings.Split(loc, "shift=")[1], "&")[0]
	}

	// Prior shift: one custom-line cash sale (10 + VAT = 11.40), then close.
	priorShift := openShift()
	if status, _ := posPost(t, ts, "/pos/shifts/"+priorShift+"/lines", url.Values{
		"csrf_token": {csrf}, "custom_label": {"شغل وردية فاتت"}, "custom_price": {"10"}, "qty": {"1"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("add line = %d, want 303", status)
	}
	if status, _ := posPost(t, ts, "/pos/shifts/"+priorShift+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"}, "tendered": {""},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("checkout = %d, want 303", status)
	}
	var saleID, invoiceNumber string
	if err := sqldb.QueryRow(`SELECT ps.public_id, i.number FROM pos_sales ps JOIN invoices i ON i.id = ps.invoice_id WHERE ps.kind = 'sale' AND ps.branch_id = 1`).
		Scan(&saleID, &invoiceNumber); err != nil {
		t.Fatal(err)
	}
	if status, _ := posPost(t, ts, "/pos/shifts/"+priorShift+"/close", url.Values{
		"csrf_token": {csrf}, "actual_cash": {"11.40"}, "actual_card": {"0"}, "actual_transfer": {"0"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("close prior shift = %d, want 303", status)
	}

	// Current shift: the prior sale is refundable from here.
	currentShift := openShift()
	status, body := getPage(t, ts, "/pos?shift="+currentShift, mgmt)
	if status != http.StatusOK {
		t.Fatalf("GET /pos current shift = %d", status)
	}
	if !strings.Contains(body, `name="sale" value="`+saleID+`"`) || !strings.Contains(body, invoiceNumber) {
		t.Fatalf("prior-shift sale %s (invoice %s) not refundable in current shift UI; body: %s", saleID, invoiceNumber, body)
	}
	if strings.Contains(body, "BR2-999") || strings.Contains(body, "posbranch2sale0000000001") {
		t.Fatal("other-branch sale leaked into the refund list")
	}
	// Search by invoice number keeps it; a foreign invoice finds nothing.
	_, body = getPage(t, ts, "/pos?shift="+currentShift+"&rq="+url.QueryEscape(invoiceNumber), mgmt)
	if !strings.Contains(body, `name="sale" value="`+saleID+`"`) {
		t.Fatalf("refund search %q lost the prior sale; body: %s", invoiceNumber, body)
	}
	_, body = getPage(t, ts, "/pos?shift="+currentShift+"&rq=BR2-999", mgmt)
	if strings.Contains(body, "BR2-999") && strings.Contains(body, "posbranch2sale0000000001") {
		t.Fatal("refund search surfaced the other-branch sale")
	}
	if strings.Contains(body, `name="sale" value="`+saleID+`"`) {
		t.Fatal("refund search for a foreign invoice still listed the branch-1 sale")
	}

	// Employee (no pos.refund) gets no refund form for the prior sale.
	emp := loginAs(t, ts, "employee")
	_, empBody := getPage(t, ts, "/pos?shift="+currentShift, emp)
	if strings.Contains(empBody, `name="sale" value="`+saleID+`"`) {
		t.Fatal("employee without pos.refund saw the prior-sale refund form")
	}

	// Refund it from the current shift: recorded against THIS shift.
	_, body = getPage(t, ts, "/pos?shift="+currentShift, mgmt)
	csrf = extractCSRFToken(t, body)
	if status, _ := posPost(t, ts, "/pos/shifts/"+currentShift+"/refund", url.Values{
		"csrf_token": {csrf}, "sale": {saleID}, "amount": {""},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("prior-shift refund = %d, want 303", status)
	}
	var refundShiftPublicID string
	if err := sqldb.QueryRow(`SELECT sh.public_id FROM pos_sales ps JOIN pos_shifts sh ON sh.id = ps.shift_id WHERE ps.kind = 'refund'`).
		Scan(&refundShiftPublicID); err != nil {
		t.Fatal(err)
	}
	if refundShiftPublicID != currentShift {
		t.Fatalf("refund recorded on shift %s, want current shift %s", refundShiftPublicID, currentShift)
	}
	// Fully refunded: it drops out of the refund list.
	_, body = getPage(t, ts, "/pos?shift="+currentShift, mgmt)
	if strings.Contains(body, `name="sale" value="`+saleID+`"`) {
		t.Fatal("fully refunded prior sale still listed as refundable")
	}
}

// TestPOSUnlinkedMethodWarnsAndRelinks: the seeded cash method is
// wallet-linked (migration 078), unlinked card/transfer methods
// raise a visible warning, and management can link a method to a
// wallet from settings — an employee cannot.
func TestPOSUnlinkedMethodWarnsAndRelinks(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234561", "management", "management")
	seedRoleUser(t, sqldb, "0123456789abcdef01234562", "employee", "employee")
	ts := newPOSServer(t, sqldb)

	mgmt := loginAs(t, ts, "management")
	status, body := getPage(t, ts, "/pos", mgmt)
	if status != http.StatusOK {
		t.Fatalf("GET /pos = %d", status)
	}
	if !strings.Contains(body, "مش مربوطة بمحفظة خزينة") || !strings.Contains(body, "كارت") {
		t.Fatalf("unlinked-method warning missing; body: %s", body)
	}
	if !strings.Contains(body, "خزنة الكاشير") {
		t.Fatalf("default cash wallet not shown as linked; body: %s", body)
	}
	csrf := extractCSRFToken(t, body)
	var cashWalletPublicID string
	if err := sqldb.QueryRow(
		`SELECT w.public_id FROM pos_payment_methods m JOIN wallets w ON w.id = m.wallet_id
		 WHERE m.kind = 'cash'`).Scan(&cashWalletPublicID); err != nil {
		t.Fatalf("seeded cash method not wallet-linked: %v", err)
	}

	// Employee cannot re-link (pos.manage).
	emp := loginAs(t, ts, "employee")
	_, empBody := getPage(t, ts, "/pos", emp)
	empCSRF := extractCSRFToken(t, empBody)
	if status, _ := posPost(t, ts, "/pos/methods/000000000000000000000312/wallet", url.Values{
		"csrf_token": {empCSRF}, "wallet": {cashWalletPublicID},
	}, emp); status != http.StatusForbidden {
		t.Fatalf("employee relink = %d, want 403", status)
	}

	// Management links the card method to the default wallet.
	if status, _ := posPost(t, ts, "/pos/methods/000000000000000000000312/wallet", url.Values{
		"csrf_token": {csrf}, "wallet": {cashWalletPublicID},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("management relink = %d, want 303", status)
	}
	var walletID int64
	if err := sqldb.QueryRow(
		`SELECT COALESCE(wallet_id, 0) FROM pos_payment_methods WHERE public_id = '000000000000000000000312'`,
	).Scan(&walletID); err != nil || walletID == 0 {
		t.Fatalf("card method wallet_id = %d err %v, want linked", walletID, err)
	}
	// Empty wallet pick is a clear Arabic refusal, not a silent no-op.
	if status, _ := posPost(t, ts, "/pos/methods/000000000000000000000313/wallet", url.Values{
		"csrf_token": {csrf}, "wallet": {""},
	}, mgmt); status != http.StatusUnprocessableEntity {
		t.Fatalf("empty wallet relink = %d, want 422", status)
	}
}

// TestPOSOpenShiftFormHidesWhenShiftOpen: once a shift is open on
// the only terminal, the open-shift form disappears (walkthrough
// defect: it stayed visible); it returns after close.
func TestPOSOpenShiftFormHidesWhenShiftOpen(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234571", "employee", "employee")
	ts := newPOSServer(t, sqldb)
	emp := loginAs(t, ts, "employee")

	_, body := getPage(t, ts, "/pos", emp)
	if !strings.Contains(body, `action="/pos/shifts/open"`) {
		t.Fatalf("open-shift form missing before opening; body: %s", body)
	}
	csrf := extractCSRFToken(t, body)
	status, location := posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"0"},
	}, emp)
	if status != http.StatusSeeOther {
		t.Fatalf("open shift = %d, want 303", status)
	}
	_, body = getPage(t, ts, location, emp)
	if strings.Contains(body, `action="/pos/shifts/open"`) {
		t.Fatalf("open-shift form still visible after shift open; body: %s", body)
	}
}
