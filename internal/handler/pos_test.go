// Tests for the POS cashier surface (EgyPrint item 1): pos.*
// permission gates (employee sells/opens, refund+manage are
// management), CSRF on every POST, and a full HTTP sale + refund +
// close over the existing invoice/payment flow.
package handler_test

import (
	"database/sql"
	"io"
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
	mux.HandleFunc("GET /pos/reports", srv.POSReportsPage)
	mux.HandleFunc("GET /pos/shifts/{shiftID}", srv.POSShiftDetail)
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

// setupPOSLoadFailure builds a management session with an open
// shift (100 EGP float), one completed cash sale (10 + VAT = 11.40,
// expected cash 111.40) and a fresh cart line (another 11.40), so
// every POS panel has real content a partial render could leak.
func setupPOSLoadFailure(t *testing.T) (*sql.DB, *httptest.Server, *http.Cookie, string, string) {
	t.Helper()
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234551", "management", "management")
	ts := newPOSServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")
	_, body := getPage(t, ts, "/pos", mgmt)
	csrf := extractCSRFToken(t, body)
	status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"100"},
	}, mgmt)
	if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
		t.Fatalf("open shift = %d loc %q, want 303 with shift", status, loc)
	}
	shiftID := strings.Split(strings.Split(loc, "shift=")[1], "&")[0]
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/lines", url.Values{
		"csrf_token": {csrf}, "custom_label": {"بند بيع التحميل"}, "custom_price": {"10"}, "qty": {"1"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("add sale line = %d, want 303", status)
	}
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"}, "tendered": {""},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("checkout = %d, want 303", status)
	}
	if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/lines", url.Values{
		"csrf_token": {csrf}, "custom_label": {"بند سلة التحميل"}, "custom_price": {"10"}, "qty": {"1"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("add cart line = %d, want 303", status)
	}
	status, body = getPage(t, ts, "/pos?shift="+shiftID, mgmt)
	if status != http.StatusOK || !strings.Contains(body, "بند سلة التحميل") ||
		!strings.Contains(body, "11.40") || !strings.Contains(body, "111.40") {
		t.Fatalf("baseline GET /pos = %d, want cart 11.40 + expected 111.40; body: %s", status, body)
	}
	return sqldb, ts, mgmt, shiftID, csrf
}

// assertPOSStyled500 pins the load-failure contract: status 500,
// the styled Arabic error card, no POS cart/shift content, and no
// leaked storage error detail.
func assertPOSStyled500(t *testing.T, what string, status int, body string, shiftID string) {
	t.Helper()
	if status != http.StatusInternalServerError {
		t.Fatalf("%s = %d, want 500; body: %s", what, status, body)
	}
	if !strings.Contains(body, "حصلت مشكلة") || !strings.Contains(body, `class="error-card"`) {
		t.Fatalf("%s is not the styled Arabic error page; body: %s", what, body)
	}
	for _, leaked := range []string{
		"بند سلة التحميل", "بند بيع التحميل", "11.40", "111.40",
		`action="/pos/shifts/` + shiftID + `/checkout"`,
		"internal error", "no such table", "no such column",
		"integer overflow", "converting driver.Value",
	} {
		if strings.Contains(body, leaked) {
			t.Fatalf("%s leaked %q in the 500 body; body: %s", what, leaked, body)
		}
	}
}

// TestPOSLoadFailureSurfaces: rendering provisions nothing, and ANY
// data load failure behind the POS page (terminals, wallets,
// methods, open/closed shifts, cart customer, customer picker,
// products, cart, sales, shift totals, BOM lines, permission
// checks) is the styled Arabic 500 — never a silently half-empty
// 200 with partial cart/shift panels. Tables are renamed (FK-safe)
// after login + setup, so auth/session stay intact and only the
// named load breaks; shift totals are broken by a SUM overflow the
// sales/refundable loads survive, closed shifts by an unscannable
// stored value only the closed list reads.
func TestPOSLoadFailureSurfaces(t *testing.T) {
	rename := func(table string) func(t *testing.T, sqldb *sql.DB, shiftID string) {
		return func(t *testing.T, sqldb *sql.DB, shiftID string) {
			t.Helper()
			if _, err := sqldb.Exec(`ALTER TABLE ` + table + ` RENAME TO ` + table + `_broken_load`); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name      string
		breakLoad func(t *testing.T, sqldb *sql.DB, shiftID string)
	}{
		{"terminals", rename("pos_terminals")},
		{"wallets", rename("wallets")},
		{"methods", rename("pos_payment_methods")},
		{"open shifts", rename("pos_shifts")},
		{"closed shifts", func(t *testing.T, sqldb *sql.DB, shiftID string) {
			var terminalID int64
			if err := sqldb.QueryRow(
				`SELECT id FROM pos_terminals WHERE public_id = '000000000000000000000301'`).Scan(&terminalID); err != nil {
				t.Fatal(err)
			}
			if _, err := sqldb.Exec(
				`INSERT INTO pos_shifts (public_id, terminal_id, branch_id, status, opening_float)
				 VALUES ('posloadclosed00000000001', ?, 1, 'closed', 'not-a-number')`, terminalID); err != nil {
				t.Fatal(err)
			}
		}},
		{"cart customer", rename("customers")},
		{"customer search", func(t *testing.T, sqldb *sql.DB, shiftID string) {
			if _, err := sqldb.Exec(`ALTER TABLE customers RENAME COLUMN phone_norm TO phone_norm_broken_load`); err != nil {
				t.Fatal(err)
			}
		}},
		{"products", rename("pos_products")},
		{"cart", rename("invoice_lines")},
		{"sales", rename("pos_sales")},
		{"shift totals", func(t *testing.T, sqldb *sql.DB, shiftID string) {
			var shiftNumID, invoiceID int64
			if err := sqldb.QueryRow(
				`SELECT id FROM pos_shifts WHERE public_id = ?`, shiftID).Scan(&shiftNumID); err != nil {
				t.Fatal(err)
			}
			if err := sqldb.QueryRow(`SELECT invoice_id FROM pos_sales LIMIT 1`).Scan(&invoiceID); err != nil {
				t.Fatal(err)
			}
			if _, err := sqldb.Exec(
				`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, branch_id)
				 VALUES ('posloadoverflow000000001', ?, ?, 'cash', 'sale', 9223372036854775807, 1)`,
				shiftNumID, invoiceID); err != nil {
				t.Fatal(err)
			}
		}},
		{"bom lines", rename("product_bom_lines")},
		{"permission checks", rename("permissions")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sqldb, ts, mgmt, shiftID, _ := setupPOSLoadFailure(t)
			tc.breakLoad(t, sqldb, shiftID)
			status, body := getPage(t, ts, "/pos?shift="+shiftID, mgmt)
			assertPOSStyled500(t, "GET /pos with broken "+tc.name+" load", status, body, shiftID)
		})
	}
}

// TestPOSDetailReportsLoadFailureSurfaces: the shift detail and POS
// reports renders follow the same contract — a totals/sales/report
// load failure is the styled Arabic 500 with no partial shift or
// report content, not a page with blank expected money or an empty
// sales table.
func TestPOSDetailReportsLoadFailureSurfaces(t *testing.T) {
	t.Run("shift detail totals", func(t *testing.T) {
		sqldb, ts, mgmt, shiftID, _ := setupPOSLoadFailure(t)
		var shiftNumID, invoiceID int64
		if err := sqldb.QueryRow(
			`SELECT id FROM pos_shifts WHERE public_id = ?`, shiftID).Scan(&shiftNumID); err != nil {
			t.Fatal(err)
		}
		if err := sqldb.QueryRow(`SELECT invoice_id FROM pos_sales LIMIT 1`).Scan(&invoiceID); err != nil {
			t.Fatal(err)
		}
		if _, err := sqldb.Exec(
			`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, branch_id)
			 VALUES ('posloadoverflow000000001', ?, ?, 'cash', 'sale', 9223372036854775807, 1)`,
			shiftNumID, invoiceID); err != nil {
			t.Fatal(err)
		}
		status, body := getPage(t, ts, "/pos/shifts/"+shiftID, mgmt)
		assertPOSStyled500(t, "GET shift detail with broken totals load", status, body, shiftID)
	})
	t.Run("shift detail sales", func(t *testing.T) {
		sqldb, ts, mgmt, shiftID, csrf := setupPOSLoadFailure(t)
		// Close first (cart line cleared) so the detail page reads
		// stored expected money and only the sales load can break.
		if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/clear", url.Values{
			"csrf_token": {csrf},
		}, mgmt); status != http.StatusSeeOther {
			t.Fatalf("clear cart = %d, want 303", status)
		}
		if status, _ := posPost(t, ts, "/pos/shifts/"+shiftID+"/close", url.Values{
			"csrf_token": {csrf}, "actual_cash": {"111.40"}, "actual_card": {"0"}, "actual_transfer": {"0"},
		}, mgmt); status != http.StatusSeeOther {
			t.Fatalf("close shift = %d, want 303", status)
		}
		if _, err := sqldb.Exec(`ALTER TABLE pos_sales RENAME TO pos_sales_broken_load`); err != nil {
			t.Fatal(err)
		}
		status, body := getPage(t, ts, "/pos/shifts/"+shiftID, mgmt)
		assertPOSStyled500(t, "GET shift detail with broken sales load", status, body, shiftID)
	})
	t.Run("reports", func(t *testing.T) {
		sqldb, ts, mgmt, shiftID, _ := setupPOSLoadFailure(t)
		if _, err := sqldb.Exec(`ALTER TABLE pos_sales RENAME TO pos_sales_broken_load`); err != nil {
			t.Fatal(err)
		}
		status, body := getPage(t, ts, "/pos/reports", mgmt)
		assertPOSStyled500(t, "GET /pos/reports with broken report load", status, body, shiftID)
	})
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

// TestPOSUnlinkedMethodWarnsAndRelinks: rendering provisions
// nothing (fresh GET leaves the defaults unlinked, no wallets)
// but shows an auto-link note, not a manual-link error (fix 2:
// the owner must not be forced to link by hand on first open);
// the explicit shift-open POST provisions «خزنة الكاشير» +
// «حساب بنكي» and links all three seeded defaults, and
// management can still re-link a method from settings — an
// employee cannot.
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
	if strings.Contains(body, "مش مربوطة بمحفظة خزينة") {
		t.Fatalf("fresh GET /pos shows the manual-link error banner; body: %s", body)
	}
	if !strings.Contains(body, "هتتربط تلقائيًا") || !strings.Contains(body, "كارت") {
		t.Fatalf("auto-link note missing; body: %s", body)
	}
	var walletCount int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM wallets`).Scan(&walletCount); err != nil || walletCount != 0 {
		t.Fatalf("GET /pos provisioned %d wallets err %v, want 0", walletCount, err)
	}
	csrf := extractCSRFToken(t, body)
	// Explicit shift-open POST provisions the default wallets and
	// links all three seeded defaults; only then shown as linked.
	if status, _ := posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"0"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("open shift (provisioning) = %d, want 303", status)
	}
	_, body = getPage(t, ts, "/pos", mgmt)
	if !strings.Contains(body, "خزنة الكاشير") || !strings.Contains(body, "حساب بنكي") {
		t.Fatalf("default wallets not shown as linked after shift-open; body: %s", body)
	}
	if strings.Contains(body, "مش مربوطة بمحفظة خزينة") {
		t.Fatalf("unlinked warning still shown after shift-open auto-link; body: %s", body)
	}
	csrf = extractCSRFToken(t, body)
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

	// Management re-links the (auto-linked) card method to the
	// cash wallet instead of the bank wallet.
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

// posPostBody is posPost plus the response body (422 re-renders).
func posPostBody(t *testing.T, ts *httptest.Server, path string, form url.Values, cookie *http.Cookie) (int, string, string) {
	t.Helper()
	resp := postForm(t, ts.URL+path, form, []*http.Cookie{cookie})
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Location"), string(body)
}

// TestPOSRenderDoesNotProvisionCashRetry: rendering /pos (GET or a
// 422 checkout-refusal re-render) must never provision the default
// wallet or link the cash method — only the explicit shift-open
// POST provisions. The refusal re-render must show the shift that
// was acted on (the second one), create nothing, and the same cart
// must sell exactly once after management links a wallet in the UI.
func TestPOSRenderDoesNotProvisionCashRetry(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234581", "management", "management")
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
	cashUnlinked := func() bool {
		t.Helper()
		return count(`SELECT COUNT(*) FROM pos_payment_methods
			WHERE public_id = '000000000000000000000311' AND wallet_id IS NULL`) == 1
	}

	// Fresh branch: terminal/methods seeded by migration, no wallet,
	// cash unlinked. GET /pos shows the auto-link note (fix 2, not
	// a manual-link error) but provisions nothing.
	status, body := getPage(t, ts, "/pos", mgmt)
	if status != http.StatusOK {
		t.Fatalf("fresh GET /pos = %d; body: %s", status, body)
	}
	if strings.Contains(body, "مش مربوطة بمحفظة خزينة") || !strings.Contains(body, "هتتربط تلقائيًا") {
		t.Fatalf("auto-link note missing / manual-link error shown on fresh GET; body: %s", body)
	}
	if n := count(`SELECT COUNT(*) FROM wallets`); n != 0 {
		t.Fatalf("GET /pos created %d wallets, want 0 (render must not provision)", n)
	}
	if !cashUnlinked() {
		t.Fatal("GET /pos linked the cash method, want still NULL")
	}
	csrf := extractCSRFToken(t, body)

	// Explicit shift-open POST provisions + links.
	status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"0"},
	}, mgmt)
	if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
		t.Fatalf("open first shift = %d loc %q, want 303 with shift", status, loc)
	}
	firstShift := strings.Split(strings.Split(loc, "shift=")[1], "&")[0]
	if n := count(`SELECT COUNT(*) FROM wallets`); n != 2 {
		t.Fatalf("shift-open POST left %d wallets, want 2 provisioned (خزنة الكاشير + حساب بنكي)", n)
	}
	if cashUnlinked() {
		t.Fatal("cash still unlinked after explicit shift-open provisioning")
	}

	// Second terminal + shift; the sale happens on the SECOND shift.
	if status, _ := posPost(t, ts, "/pos/terminals", url.Values{
		"csrf_token": {csrf}, "name": {"كاشير 2"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("create second terminal = %d, want 303", status)
	}
	var secondTerminal string
	if err := sqldb.QueryRow(`SELECT public_id FROM pos_terminals WHERE name = 'كاشير 2'`).Scan(&secondTerminal); err != nil {
		t.Fatal(err)
	}
	status, loc = posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {secondTerminal}, "opening_float": {"0"},
	}, mgmt)
	if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
		t.Fatalf("open second shift = %d loc %q, want 303 with shift", status, loc)
	}
	secondShift := strings.Split(strings.Split(loc, "shift=")[1], "&")[0]
	if status, _ := posPost(t, ts, "/pos/shifts/"+secondShift+"/lines", url.Values{
		"csrf_token": {csrf}, "custom_label": {"بند الوردية التانية"}, "custom_price": {"10"}, "qty": {"1"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("add custom line to second shift = %d, want 303", status)
	}

	// Unlink every method and delete the wallets mid-shift:
	// checkout must refuse, the manual-link error banner returns
	// (a shift is open, so no auto-link is pending), and the
	// refusal render must NOT re-provision or re-link.
	for _, q := range []string{
		`UPDATE pos_payment_methods SET wallet_id = NULL`,
		`DELETE FROM wallets`,
	} {
		if _, err := sqldb.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_, body = getPage(t, ts, "/pos?shift="+secondShift, mgmt)
	if !strings.Contains(body, "مش مربوطة بمحفظة خزينة") {
		t.Fatalf("mid-shift unlinked error banner missing; body: %s", body)
	}
	csrf = extractCSRFToken(t, body)
	// The GET above must not have re-provisioned either.
	if n := count(`SELECT COUNT(*) FROM wallets`); n != 0 || !cashUnlinked() {
		t.Fatalf("GET /pos re-provisioned: wallets=%d cashUnlinked=%v, want 0/true", n, cashUnlinked())
	}
	status, _, body = posPostBody(t, ts, "/pos/shifts/"+secondShift+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"}, "tendered": {""},
	}, mgmt)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("unlinked cash checkout = %d, want 422; body: %s", status, body)
	}
	if !strings.Contains(body, "مش مربوطة بخزنة في الفرع ده") {
		t.Fatalf("Arabic unlinked refusal missing; body: %s", body)
	}
	// Refusal shows the acted (second) shift's cart + checkout form,
	// not the first shift's.
	if !strings.Contains(body, "بند الوردية التانية") ||
		!strings.Contains(body, `action="/pos/shifts/`+secondShift+`/checkout"`) {
		t.Fatalf("refusal render does not show second shift cart/checkout; body: %s", body)
	}
	if strings.Contains(body, `action="/pos/shifts/`+firstShift+`/checkout"`) {
		t.Fatalf("refusal render showed first shift checkout form; body: %s", body)
	}
	if n := count(`SELECT COUNT(*) FROM wallets`); n != 0 {
		t.Fatalf("refusal render created %d wallets, want 0", n)
	}
	if !cashUnlinked() {
		t.Fatal("refusal render re-linked cash, want still NULL")
	}
	for table, want := range map[string]int{
		"payments": 0, "movements": 0, "pos_sales": 0, "pos_shifts": 2,
	} {
		if n := count(`SELECT COUNT(*) FROM ` + table); n != want {
			t.Fatalf("after refusal %s = %d, want %d", table, n, want)
		}
	}

	// Plain GET again: still no wallet, cash still unlinked.
	if status, _ := getPage(t, ts, "/pos", mgmt); status != http.StatusOK {
		t.Fatalf("GET /pos after refusal = %d, want 200", status)
	}
	if n := count(`SELECT COUNT(*) FROM wallets`); n != 0 || !cashUnlinked() {
		t.Fatalf("GET /pos after refusal provisioned: wallets=%d cashUnlinked=%v", n, cashUnlinked())
	}

	// Management inserts a wallet and links cash through the UI,
	// then the same second-shift cart sells exactly once.
	if _, err := sqldb.Exec(
		`INSERT INTO wallets (public_id, name, kind, branch_id) VALUES ('posretrywallet0000000001', 'خزنة إعادة المحاولة', 'cash', 1)`,
	); err != nil {
		t.Fatal(err)
	}
	_, body = getPage(t, ts, "/pos?shift="+secondShift, mgmt)
	csrf = extractCSRFToken(t, body)
	if status, _ := posPost(t, ts, "/pos/methods/000000000000000000000311/wallet", url.Values{
		"csrf_token": {csrf}, "wallet": {"posretrywallet0000000001"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("link cash via UI = %d, want 303", status)
	}
	if status, _ := posPost(t, ts, "/pos/shifts/"+secondShift+"/checkout", url.Values{
		"csrf_token": {csrf}, "method": {"000000000000000000000311"}, "tendered": {""},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("retry checkout = %d, want 303", status)
	}
	for table := range map[string]bool{"payments": true, "movements": true, "pos_sales": true} {
		if n := count(`SELECT COUNT(*) FROM ` + table); n != 1 {
			t.Fatalf("after retry %s = %d, want exactly 1", table, n)
		}
	}
	var movementAmount int64
	if err := sqldb.QueryRow(`SELECT amount FROM movements`).Scan(&movementAmount); err != nil {
		t.Fatal(err)
	}
	if movementAmount != 1140 {
		t.Fatalf("treasury movement amount = %d piasters, want 1140 (10 + 14%% VAT)", movementAmount)
	}
}

// TestPOSFreshBranchOpenShiftFormAndAutoPick: a branch with no
// terminals at all still gets an explicit open-shift form (empty
// terminal value, defaults created on open); submitting it
// provisions and opens on the sole terminal. An empty terminal
// pick with more than one terminal is an Arabic refusal that
// opens nothing — never a silently created second shift.
func TestPOSFreshBranchOpenShiftFormAndAutoPick(t *testing.T) {
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234582", "management", "management")
	if _, err := sqldb.Exec(`DELETE FROM pos_terminals`); err != nil {
		t.Fatal(err)
	}
	ts := newPOSServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")

	status, body := getPage(t, ts, "/pos", mgmt)
	if status != http.StatusOK {
		t.Fatalf("GET /pos no terminals = %d; body: %s", status, body)
	}
	if !strings.Contains(body, `action="/pos/shifts/open"`) ||
		!strings.Contains(body, `name="terminal" value=""`) {
		t.Fatalf("explicit open-shift form with empty terminal missing; body: %s", body)
	}
	if !strings.Contains(body, "هتتعمل") {
		t.Fatalf("note that defaults are created on open missing; body: %s", body)
	}
	var terminals, wallets int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM pos_terminals`).Scan(&terminals); err != nil {
		t.Fatal(err)
	}
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM wallets`).Scan(&wallets); err != nil {
		t.Fatal(err)
	}
	if terminals != 0 || wallets != 0 {
		t.Fatalf("GET /pos provisioned terminals=%d wallets=%d, want 0/0", terminals, wallets)
	}
	csrf := extractCSRFToken(t, body)

	// Empty terminal pick: provision, then auto-pick the sole free
	// terminal and open.
	status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {""}, "opening_float": {"0"},
	}, mgmt)
	if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
		t.Fatalf("open with empty terminal = %d loc %q, want 303 with shift", status, loc)
	}
	var shifts int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM pos_shifts`).Scan(&shifts); err != nil {
		t.Fatal(err)
	}
	if shifts != 1 {
		t.Fatalf("shifts = %d, want 1", shifts)
	}

	// Now a second terminal exists (one busy, one free): an empty
	// pick is ambiguous — Arabic refusal, no new shift.
	if status, _ := posPost(t, ts, "/pos/terminals", url.Values{
		"csrf_token": {csrf}, "name": {"كاشير إضافي"},
	}, mgmt); status != http.StatusSeeOther {
		t.Fatalf("create extra terminal = %d, want 303", status)
	}
	status, _, body = posPostBody(t, ts, "/pos/shifts/open", url.Values{
		"csrf_token": {csrf}, "terminal": {""}, "opening_float": {"0"},
	}, mgmt)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "اختار نقطة البيع") {
		t.Fatalf("ambiguous empty terminal pick = %d, want 422 Arabic refusal; body: %s", status, body)
	}
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM pos_shifts`).Scan(&shifts); err != nil {
		t.Fatal(err)
	}
	if shifts != 1 {
		t.Fatalf("shifts after ambiguous pick = %d, want still 1", shifts)
	}
}
