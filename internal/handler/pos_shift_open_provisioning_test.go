package handler_test

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Shift-open provisioning order (Instinct #242 follow-up): a refused
// terminal choice must provision NOTHING — no default terminal, no
// payment method, no treasury wallet, no cash-method wallet link —
// as a side effect of the refused POST. Provisioning
// (EnsurePOSDefaults) runs only once the terminal choice is known
// valid, or when the branch has no terminal at all and the default
// must be created to open on it. A valid open provisions TWO
// wallets since fix 2 («خزنة الكاشير» for cash, «حساب بنكي» for
// the seeded card/transfer defaults).

type posProvisionSnapshot struct {
	terminals  int
	methods    int
	wallets    int
	shifts     int
	cashLinked int
}

func posSnapshot(t *testing.T, sqldb *sql.DB) posProvisionSnapshot {
	t.Helper()
	var snap posProvisionSnapshot
	for _, q := range []struct {
		query string
		dst   *int
	}{
		{`SELECT COUNT(*) FROM pos_terminals WHERE branch_id = 1`, &snap.terminals},
		{`SELECT COUNT(*) FROM pos_payment_methods WHERE branch_id = 1`, &snap.methods},
		{`SELECT COUNT(*) FROM wallets WHERE branch_id = 1`, &snap.wallets},
		{`SELECT COUNT(*) FROM pos_shifts`, &snap.shifts},
		{`SELECT COUNT(*) FROM pos_payment_methods
		  WHERE branch_id = 1 AND kind = 'cash' AND wallet_id IS NOT NULL`, &snap.cashLinked},
	} {
		if err := sqldb.QueryRow(q.query).Scan(q.dst); err != nil {
			t.Fatalf("snapshot %q: %v", q.query, err)
		}
	}
	return snap
}

// posShiftOpenFixture seeds a management user, applies mutate to the
// fresh branch-1 POS state (seeded terminal + cash/card/transfer
// methods, cash unlinked, no wallet), logs in and returns a CSRF
// token from GET /pos (which itself must provision nothing).
func posShiftOpenFixture(t *testing.T, mutate func(t *testing.T, sqldb *sql.DB)) (*sql.DB, *httptest.Server, *http.Cookie, string) {
	t.Helper()
	sqldb := openTestDB(t)
	seedRoleUser(t, sqldb, "0123456789abcdef01234583", "management", "management")
	if mutate != nil {
		mutate(t, sqldb)
	}
	ts := newPOSServer(t, sqldb)
	mgmt := loginAs(t, ts, "management")
	status, body := getPage(t, ts, "/pos", mgmt)
	if status != http.StatusOK {
		t.Fatalf("GET /pos = %d; body: %s", status, body)
	}
	return sqldb, ts, mgmt, extractCSRFToken(t, body)
}

func execPOSFixture(t *testing.T, sqldb *sql.DB, queries ...string) {
	t.Helper()
	for _, q := range queries {
		if _, err := sqldb.Exec(q); err != nil {
			t.Fatalf("fixture %q: %v", q, err)
		}
	}
}

// stripPOSDefaults makes provisioning observable: renaming the
// seeded terminal and deleting the card method means any
// EnsurePOSDefaults run would insert a new «كاشير 1» terminal and a
// new «كارت» method, create the wallet and link cash.
func stripPOSDefaults(t *testing.T, sqldb *sql.DB) {
	t.Helper()
	execPOSFixture(t, sqldb,
		`UPDATE pos_terminals SET name = 'كاشير رئيسي' WHERE public_id = '000000000000000000000301'`,
		`DELETE FROM pos_payment_methods WHERE public_id = '000000000000000000000312'`,
	)
}

func TestPOSShiftOpenRefusalProvisionsNothing(t *testing.T) {
	const seededTerminal = "000000000000000000000301"

	refused := func(t *testing.T, sqldb *sql.DB, ts *httptest.Server, cookie *http.Cookie, csrf, terminal, wantMsg string) {
		t.Helper()
		before := posSnapshot(t, sqldb)
		status, _, body := posPostBody(t, ts, "/pos/shifts/open", url.Values{
			"csrf_token": {csrf}, "terminal": {terminal}, "opening_float": {"0"},
		}, cookie)
		if status != http.StatusUnprocessableEntity || !strings.Contains(body, wantMsg) {
			t.Fatalf("open terminal=%q = %d, want 422 containing %q; body: %s", terminal, status, wantMsg, body)
		}
		if after := posSnapshot(t, sqldb); after != before {
			t.Fatalf("refused open terminal=%q provisioned: before %+v, after %+v", terminal, before, after)
		}
	}

	// (1) Sole terminal occupied + empty choice: 422, shift count
	// unchanged, no wallet created, cash still unlinked. The same
	// holds for explicitly picking the occupied terminal.
	t.Run("sole occupied terminal, empty and explicit choice", func(t *testing.T) {
		sqldb, ts, mgmt, csrf := posShiftOpenFixture(t, func(t *testing.T, sqldb *sql.DB) {
			stripPOSDefaults(t, sqldb)
			execPOSFixture(t, sqldb,
				`INSERT INTO pos_shifts (public_id, terminal_id, branch_id, opening_float, opened_by)
				 SELECT 'occupiedshift00000000001', id, 1, 0, 0 FROM pos_terminals
				 WHERE public_id = '000000000000000000000301'`)
		})
		refused(t, sqldb, ts, mgmt, csrf, "", "اختار نقطة البيع")
		refused(t, sqldb, ts, mgmt, csrf, seededTerminal, "وردية مفتوحة أصلًا")
		if snap := posSnapshot(t, sqldb); snap.shifts != 1 || snap.wallets != 0 || snap.cashLinked != 0 {
			t.Fatalf("after occupied refusals snapshot = %+v, want 1 shift, 0 wallets, cash unlinked", snap)
		}
	})

	// (2) Invalid terminal id — unknown, foreign-branch, or
	// inactive: refusal, nothing provisioned.
	t.Run("invalid terminal id", func(t *testing.T) {
		sqldb, ts, mgmt, csrf := posShiftOpenFixture(t, func(t *testing.T, sqldb *sql.DB) {
			stripPOSDefaults(t, sqldb)
			execPOSFixture(t, sqldb,
				`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')`,
				`INSERT INTO pos_terminals (public_id, name, branch_id)
				 VALUES ('foreignterminal000000001', 'كاشير فرع تاني', 2)`)
		})
		refused(t, sqldb, ts, mgmt, csrf, "nosuchterminal0000000001", "العنصر غير موجود")
		refused(t, sqldb, ts, mgmt, csrf, "foreignterminal000000001", "العنصر غير موجود")
		execPOSFixture(t, sqldb,
			`UPDATE pos_terminals SET active = 0 WHERE public_id = '000000000000000000000301'`)
		refused(t, sqldb, ts, mgmt, csrf, seededTerminal, "العنصر غير موجود")
	})

	// Only inactive terminals + empty choice is NOT the fresh
	// no-terminal case: refusal, nothing provisioned (provisioning
	// must not resurrect a default terminal behind a refused pick).
	t.Run("only inactive terminals, empty choice", func(t *testing.T) {
		sqldb, ts, mgmt, csrf := posShiftOpenFixture(t, func(t *testing.T, sqldb *sql.DB) {
			stripPOSDefaults(t, sqldb)
			execPOSFixture(t, sqldb,
				`UPDATE pos_terminals SET active = 0 WHERE public_id = '000000000000000000000301'`)
		})
		refused(t, sqldb, ts, mgmt, csrf, "", "اختار نقطة البيع")
	})

	// (3) Ambiguous: multiple terminals + empty choice: refusal,
	// nothing provisioned.
	t.Run("ambiguous multiple terminals, empty choice", func(t *testing.T) {
		sqldb, ts, mgmt, csrf := posShiftOpenFixture(t, func(t *testing.T, sqldb *sql.DB) {
			stripPOSDefaults(t, sqldb)
			execPOSFixture(t, sqldb,
				`INSERT INTO pos_terminals (public_id, name, branch_id)
				 VALUES ('secondterminal0000000001', 'كاشير تاني', 1)`)
		})
		refused(t, sqldb, ts, mgmt, csrf, "", "اختار نقطة البيع")
	})
}

func TestPOSShiftOpenValidChoiceProvisions(t *testing.T) {
	// (4) Fresh branch with NO terminals at all + empty choice: the
	// one case provisioning must happen first — the default
	// terminal/methods/wallet are created, cash is linked, and the
	// shift opens on the default terminal.
	t.Run("fresh no-terminal branch, empty choice", func(t *testing.T) {
		sqldb, ts, mgmt, csrf := posShiftOpenFixture(t, func(t *testing.T, sqldb *sql.DB) {
			execPOSFixture(t, sqldb,
				`DELETE FROM pos_terminals WHERE branch_id = 1`,
				`DELETE FROM pos_payment_methods WHERE branch_id = 1`)
		})
		status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
			"csrf_token": {csrf}, "terminal": {""}, "opening_float": {"0"},
		}, mgmt)
		if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
			t.Fatalf("fresh empty open = %d loc %q, want 303 with shift", status, loc)
		}
		want := posProvisionSnapshot{terminals: 1, methods: 3, wallets: 2, shifts: 1, cashLinked: 1}
		if snap := posSnapshot(t, sqldb); snap != want {
			t.Fatalf("fresh empty open snapshot = %+v, want %+v", snap, want)
		}
	})

	// (5) Valid explicit pick: provisioning + cash linking still
	// happen (fresh tenant flow unchanged) — the deleted card
	// method is reseeded, the wallet created, cash linked.
	t.Run("valid explicit pick", func(t *testing.T) {
		sqldb, ts, mgmt, csrf := posShiftOpenFixture(t, func(t *testing.T, sqldb *sql.DB) {
			execPOSFixture(t, sqldb,
				`DELETE FROM pos_payment_methods WHERE public_id = '000000000000000000000312'`)
		})
		status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
			"csrf_token": {csrf}, "terminal": {"000000000000000000000301"}, "opening_float": {"0"},
		}, mgmt)
		if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
			t.Fatalf("valid explicit open = %d loc %q, want 303 with shift", status, loc)
		}
		want := posProvisionSnapshot{terminals: 1, methods: 3, wallets: 2, shifts: 1, cashLinked: 1}
		if snap := posSnapshot(t, sqldb); snap != want {
			t.Fatalf("valid explicit open snapshot = %+v, want %+v", snap, want)
		}
	})

	// Sole free terminal + empty choice auto-picks it and still
	// provisions/links before opening.
	t.Run("sole free terminal, empty choice", func(t *testing.T) {
		sqldb, ts, mgmt, csrf := posShiftOpenFixture(t, func(t *testing.T, sqldb *sql.DB) {
			execPOSFixture(t, sqldb,
				`DELETE FROM pos_payment_methods WHERE public_id = '000000000000000000000312'`)
		})
		status, loc := posPost(t, ts, "/pos/shifts/open", url.Values{
			"csrf_token": {csrf}, "terminal": {""}, "opening_float": {"0"},
		}, mgmt)
		if status != http.StatusSeeOther || !strings.Contains(loc, "shift=") {
			t.Fatalf("sole free empty open = %d loc %q, want 303 with shift", status, loc)
		}
		want := posProvisionSnapshot{terminals: 1, methods: 3, wallets: 2, shifts: 1, cashLinked: 1}
		if snap := posSnapshot(t, sqldb); snap != want {
			t.Fatalf("sole free empty open snapshot = %+v, want %+v", snap, want)
		}
	})
}

// Concurrent double shift-open on the same terminal (Instinct #248
// caveat): exactly one racer opens the shift, the loser gets the
// Arabic occupied refusal, and provisioning happens exactly once —
// the loser creates no extra terminal/method/wallet/shift.
func TestPOSShiftOpenConcurrentSameTerminal(t *testing.T) {
	sqldb, ts, mgmt, csrf := posShiftOpenFixture(t, func(t *testing.T, sqldb *sql.DB) {
		stripPOSDefaults(t, sqldb)
		seedRoleUser(t, sqldb, "0123456789abcdef01234584", "management2", "management")
	})
	mgmt2 := loginAs(t, ts, "management2")
	_, body2 := getPage(t, ts, "/pos", mgmt2)
	csrf2 := extractCSRFToken(t, body2)

	before := posSnapshot(t, sqldb)
	if want := (posProvisionSnapshot{terminals: 1, methods: 2, wallets: 0, shifts: 0, cashLinked: 0}); before != want {
		t.Fatalf("before race snapshot = %+v, want %+v", before, want)
	}

	type result struct {
		status int
		body   string
		err    error
	}
	racers := []struct {
		cookie *http.Cookie
		csrf   string
	}{{mgmt, csrf}, {mgmt2, csrf2}}
	start := make(chan struct{})
	results := make(chan result, len(racers))
	for _, racer := range racers {
		go func(cookie *http.Cookie, token string) {
			<-start
			form := url.Values{
				"csrf_token": {token}, "terminal": {"000000000000000000000301"}, "opening_float": {"0"},
			}
			req, err := http.NewRequest(http.MethodPost, ts.URL+"/pos/shifts/open", strings.NewReader(form.Encode()))
			if err != nil {
				results <- result{err: err}
				return
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.AddCookie(cookie)
			resp, err := noRedirectClient().Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			results <- result{status: resp.StatusCode, body: string(body), err: err}
		}(racer.cookie, racer.csrf)
	}
	close(start)

	var opened, refused int
	for range racers {
		res := <-results
		if res.err != nil {
			t.Fatalf("racer error: %v", res.err)
		}
		switch res.status {
		case http.StatusSeeOther:
			opened++
		case http.StatusUnprocessableEntity:
			refused++
			if !strings.Contains(res.body, "وردية مفتوحة أصلًا") {
				t.Fatalf("loser body lacks Arabic occupied refusal: %s", res.body)
			}
		default:
			t.Fatalf("racer status = %d, want 303 or 422; body: %s", res.status, res.body)
		}
	}
	if opened != 1 || refused != 1 {
		t.Fatalf("race outcome opened=%d refused=%d, want exactly 1 each", opened, refused)
	}
	// Single provisioning: renamed terminal + reseeded default,
	// card method reseeded, one wallet, cash linked, one shift.
	want := posProvisionSnapshot{terminals: 2, methods: 3, wallets: 2, shifts: 1, cashLinked: 1}
	if snap := posSnapshot(t, sqldb); snap != want {
		t.Fatalf("after race snapshot = %+v, want %+v (provisioning exactly once)", snap, want)
	}
	var openShifts int
	if err := sqldb.QueryRow(`SELECT COUNT(*) FROM pos_shifts WHERE status = 'open'`).Scan(&openShifts); err != nil || openShifts != 1 {
		t.Fatalf("open shifts = %d err %v, want exactly 1", openShifts, err)
	}
}
