package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"printflow-go/internal/store"
)

// seedActivity inserts rows directly so created_at / branch / user are
// deterministic. Users 1 and 2 exist for the name join.
func seedActivity(t *testing.T, db *sql.DB) {
	t.Helper()
	stmts := []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')`,
		`INSERT INTO users (id, public_id, login, password_hash, name, role)
		 VALUES (1, 'usr000000000000000000001', 'mgr', 'x', 'المدير', 'management')`,
		`INSERT INTO users (id, public_id, login, password_hash, name, role)
		 VALUES (2, 'usr000000000000000000002', 'cash', 'x', 'الكاشير', 'staff')`,
		// id order = insertion order; list must be newest (highest id) first.
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000001', 1, 'invoice.finalise', 'invoice', 'invAAA', 1, '2026-12-01T10:00:00.000Z')`,
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000002', 2, 'expense.create', 'expense', 'expBBB', 1, '2026-12-05T10:00:00.000Z')`,
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000003', 1, 'expense.create', 'expense', 'expCCC', 1, '2026-12-10T10:00:00.000Z')`,
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000004', 2, 'customer.create', 'customer', 'custDDD', 2, '2026-12-10T11:00:00.000Z')`,
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000005', 1, 'auth.login', 'user', 'usr000000000000000000001', 1, '2026-12-20T09:00:00.000Z')`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
}

func activityIDs(entries []store.ActivityEntry) []string {
	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = e.EntityPublicID
	}
	return ids
}

func wantIDs(t *testing.T, entries []store.ActivityEntry, total int, want []string) {
	t.Helper()
	got := activityIDs(entries)
	if total != len(want) || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("entries=%v total=%d, want %v total=%d", got, total, want, len(want))
	}
}

var crossScope = store.BranchScope{CrossBranch: true}

// pinLocalEET pins time.Local to UTC+2 (Cairo winter) so local-day
// filter tests are deterministic on any machine TZ — no skips.
func pinLocalEET(t *testing.T) {
	t.Helper()
	old := time.Local
	time.Local = time.FixedZone("EET", 2*3600)
	t.Cleanup(func() { time.Local = old })
}

func TestActivityFilterByAction(t *testing.T) {
	db := openTenantDB(t)
	seedActivity(t, db)
	st := newStore(t, db)
	entries, total, err := st.ListActivity(context.Background(), crossScope,
		store.ActivityFilter{Action: "expense.create"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"expCCC", "expBBB"}) // newest first
	if entries[0].UserName != "المدير" || entries[1].UserName != "الكاشير" {
		t.Fatalf("user names = %q/%q", entries[0].UserName, entries[1].UserName)
	}
}

func TestActivityFiltersDateUserTableQ(t *testing.T) {
	pinLocalEET(t)
	db := openTenantDB(t)
	seedActivity(t, db)
	st := newStore(t, db)
	ctx := context.Background()

	// Date range inclusive both ends.
	entries, total, err := st.ListActivity(ctx, crossScope,
		store.ActivityFilter{From: "2026-12-05", To: "2026-12-10"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"custDDD", "expCCC", "expBBB"})

	// User.
	entries, total, err = st.ListActivity(ctx, crossScope, store.ActivityFilter{UserID: 2})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"custDDD", "expBBB"})

	// Table (entity).
	entries, total, err = st.ListActivity(ctx, crossScope, store.ActivityFilter{Table: "invoice"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"invAAA"})

	// q searches action / table / record id.
	for q, want := range map[string][]string{
		"finalise": {"invAAA"},
		"customer": {"custDDD"},
		"expCCC":   {"expCCC"},
		"%":        {}, // LIKE wildcard must be escaped, not match-all
		"_":        {}, // ditto (no record/action here is a literal _ match... actions contain no _)
		"' OR 1=1": {},
	} {
		entries, total, err = st.ListActivity(ctx, crossScope, store.ActivityFilter{Q: q})
		if err != nil {
			t.Fatalf("q=%q: %v", q, err)
		}
		wantIDs(t, entries, total, want)
	}

	// Combined filters AND together.
	entries, total, err = st.ListActivity(ctx, crossScope, store.ActivityFilter{
		From: "2026-12-01", To: "2026-12-31", UserID: 1,
		Action: "expense.create", Table: "expense", Q: "exp",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"expCCC"})

	// Bad dates rejected, never silently ignored.
	for _, f := range []store.ActivityFilter{
		{From: "banana"}, {To: "2026-02-30"}, {From: "2026-12-10", To: "2026-12-01"},
	} {
		if _, _, err := st.ListActivity(ctx, crossScope, f); err == nil {
			t.Fatalf("filter %+v accepted, want error", f)
		}
	}
}

func TestActivityBranchScopeAndPagination(t *testing.T) {
	db := openTenantDB(t)
	seedActivity(t, db)
	st := newStore(t, db)
	ctx := context.Background()

	// Branch 1 scope hides branch 2's row; cross sees all.
	entries, total, err := st.ListActivity(ctx, store.BranchScope{BranchID: 1}, store.ActivityFilter{})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total,
		[]string{"usr000000000000000000001", "expCCC", "expBBB", "invAAA"})

	// 50/page: seed 55 more branch-1 rows (59 branch-1 total).
	for i := 0; i < 55; i++ {
		if err := store.LogActivityDB(ctx, db, 1, "counter.record", "counter",
			fmt.Sprintf("cnt%03d", i), 1); err != nil {
			t.Fatalf("Log %d: %v", i, err)
		}
	}
	page1, total, err := st.ListActivity(ctx, store.BranchScope{BranchID: 1},
		store.ActivityFilter{Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != store.ActivityPageSize || total != 59 {
		t.Fatalf("page1 len=%d total=%d, want %d/59", len(page1), total, store.ActivityPageSize)
	}
	page2, total, err := st.ListActivity(ctx, store.BranchScope{BranchID: 1},
		store.ActivityFilter{Page: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 9 || total != 59 {
		t.Fatalf("page2 len=%d total=%d, want 9/59", len(page2), total)
	}
	if page1[0].EntityPublicID != "cnt054" || page2[len(page2)-1].EntityPublicID != "invAAA" {
		t.Fatalf("page edges = %q .. %q", page1[0].EntityPublicID, page2[len(page2)-1].EntityPublicID)
	}
	// Page < 1 clamps to page 1.
	again, _, err := st.ListActivity(ctx, store.BranchScope{BranchID: 1},
		store.ActivityFilter{Page: 0})
	if err != nil || len(again) != store.ActivityPageSize {
		t.Fatalf("page 0: len=%d err=%v", len(again), err)
	}
}

func TestActivityLogTxRollback(t *testing.T) {
	db := openTenantDB(t)
	seedActivity(t, db)
	st := newStore(t, db)
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.LogTx(ctx, tx, 1, "wallet.create", "wallet", "walZZZ", 1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	_, total, err := st.ListActivity(ctx, crossScope, store.ActivityFilter{Q: "walZZZ"})
	if err != nil || total != 0 {
		t.Fatalf("after rollback total=%d err=%v, want 0", total, err)
	}
}

// TestActivityDateFilterUsesLocalDay (Instinct): created_at is UTC
// and display converts to server-local (time.Local), so the From/To
// filter must compare the LOCAL calendar day — an entry at 22:30 UTC
// is already tomorrow in Cairo (UTC+2) and must match tomorrow's
// filter, not today's. Deterministic: time.Local is pinned, no skip
// on machines whose TZ is not east of UTC.
func TestActivityDateFilterUsesLocalDay(t *testing.T) {
	pinLocalEET(t)
	db := openTenantDB(t)
	seedActivity(t, db)
	for _, stmt := range []string{
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000006', 1, 'invoice.finalise', 'invoice', 'invLate', 1, '2026-12-15T22:30:00.000Z')`,
		// Last millisecond of Dec 15 local (23:59:59.999 at UTC+2).
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000007', 1, 'invoice.finalise', 'invoice', 'invBeforeMidnight', 1, '2026-12-15T21:59:59.999Z')`,
		// First instant of Dec 16 local (00:00:00.000 at UTC+2).
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000008', 1, 'invoice.finalise', 'invoice', 'invMidnight', 1, '2026-12-15T22:00:00.000Z')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	st := newStore(t, db)
	ctx := context.Background()
	entries, total, err := st.ListActivity(ctx, crossScope,
		store.ActivityFilter{From: "2026-12-16", To: "2026-12-16"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"invMidnight", "invLate"})
	entries, total, err = st.ListActivity(ctx, crossScope,
		store.ActivityFilter{From: "2026-12-15", To: "2026-12-15"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"invBeforeMidnight"})
	// One-sided bounds use the same local-day edges.
	entries, total, err = st.ListActivity(ctx, crossScope,
		store.ActivityFilter{From: "2026-12-16"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"invMidnight", "invLate", "usr000000000000000000001"})
	entries, total, err = st.ListActivity(ctx, crossScope,
		store.ActivityFilter{To: "2026-12-15", Q: "inv"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"invBeforeMidnight", "invAAA"})
}

// TestActivityDateFilterDSTStartAtMidnight: Egypt starts DST at
// local midnight (2026-04-24 00:00 -> 01:00, UTC+2 -> UTC+3), so
// that day's local midnight does not exist and ParseInLocation
// normalizes it to 01:00. The To bound must still be the NEXT
// calendar day's local midnight (2026-04-25 00:00 +03 =
// 2026-04-24T21:00Z), not 01:00 next day (22:00Z) — otherwise
// Apr 25 00:00-00:59 local wrongly matches To=2026-04-24.
func TestActivityDateFilterDSTStartAtMidnight(t *testing.T) {
	cairo, err := time.LoadLocation("Africa/Cairo")
	if err != nil {
		t.Skipf("tzdata for Africa/Cairo unavailable: %v", err)
	}
	old := time.Local
	time.Local = cairo
	t.Cleanup(func() { time.Local = old })

	db := openTenantDB(t)
	seedActivity(t, db)
	for _, stmt := range []string{
		// 2026-04-24 23:30 local (+03): inside Apr 24.
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000009', 1, 'invoice.finalise', 'invoice', 'invDSTIn', 1, '2026-04-24T20:30:00.000Z')`,
		// 2026-04-25 00:30 local (+03): outside Apr 24.
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000010', 1, 'invoice.finalise', 'invoice', 'invDSTOut', 1, '2026-04-24T21:30:00.000Z')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	st := newStore(t, db)
	ctx := context.Background()
	entries, total, err := st.ListActivity(ctx, crossScope,
		store.ActivityFilter{From: "2026-04-24", To: "2026-04-24"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"invDSTIn"})
	entries, total, err = st.ListActivity(ctx, crossScope,
		store.ActivityFilter{From: "2026-04-25", To: "2026-04-25"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"invDSTOut"})
}

// TestActivityDateFilterDSTStartAtMidnightNegativeOffset: Chile
// starts DST at local midnight too (2026-09-06 00:00 -04 does not
// exist; the day starts 01:00 -03 = 2026-09-06T04:00Z), but in a
// negative-offset zone ParseInLocation normalizes the nonexistent
// midnight BACKWARD to 2026-09-05 23:00 -04 (03:00Z). Used as a
// bound that cut Sep 5's last hour off To=2026-09-05 and started
// From=2026-09-06 an hour early; both bounds must be the true
// first instant of the local day (04:00Z).
func TestActivityDateFilterDSTStartAtMidnightNegativeOffset(t *testing.T) {
	santiago, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Skipf("tzdata for America/Santiago unavailable: %v", err)
	}
	old := time.Local
	time.Local = santiago
	t.Cleanup(func() { time.Local = old })

	db := openTenantDB(t)
	seedActivity(t, db)
	for _, stmt := range []string{
		// 2026-09-05 23:30 local (-04): inside Sep 5.
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000011', 1, 'invoice.finalise', 'invoice', 'invSantiagoIn', 1, '2026-09-06T03:30:00.000Z')`,
		// Last millisecond of Sep 5 local (23:59:59.999 -04).
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000012', 1, 'invoice.finalise', 'invoice', 'invSantiagoLast', 1, '2026-09-06T03:59:59.999Z')`,
		// First instant of Sep 6 local (01:00 -03; 00:00-00:59 do not exist).
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000013', 1, 'invoice.finalise', 'invoice', 'invSantiagoFirst', 1, '2026-09-06T04:00:00.000Z')`,
		// 2026-09-06 01:30 local (-03): inside Sep 6.
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000014', 1, 'invoice.finalise', 'invoice', 'invSantiagoOut', 1, '2026-09-06T04:30:00.000Z')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	st := newStore(t, db)
	ctx := context.Background()
	// To bound: Sep 5 keeps its last hour, excludes Sep 6.
	entries, total, err := st.ListActivity(ctx, crossScope,
		store.ActivityFilter{From: "2026-09-05", To: "2026-09-05"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"invSantiagoLast", "invSantiagoIn"})
	// From bound: Sep 6 starts at 04:00Z, not 03:00Z.
	entries, total, err = st.ListActivity(ctx, crossScope,
		store.ActivityFilter{From: "2026-09-06", To: "2026-09-06"})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, entries, total, []string{"invSantiagoOut", "invSantiagoFirst"})
}

// TestActivityDateFilterSkippedLocalDate: Pacific/Apia skipped
// 2011-12-30 entirely (2011-12-29 23:59:59 -10 -> 2011-12-31
// 00:00 +14). The skipped date matches nothing, and its neighbours
// keep their exact edges.
func TestActivityDateFilterSkippedLocalDate(t *testing.T) {
	apia, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Skipf("tzdata for Pacific/Apia unavailable: %v", err)
	}
	old := time.Local
	time.Local = apia
	t.Cleanup(func() { time.Local = old })

	db := openTenantDB(t)
	seedActivity(t, db)
	for _, stmt := range []string{
		// 2011-12-29 23:30 local (-10): inside Dec 29.
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000015', 1, 'invoice.finalise', 'invoice', 'invApiaBefore', 1, '2011-12-30T09:30:00.000Z')`,
		// 2011-12-31 00:30 local (+14): inside Dec 31.
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('act000000000000000000016', 1, 'invoice.finalise', 'invoice', 'invApiaAfter', 1, '2011-12-30T10:30:00.000Z')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	st := newStore(t, db)
	ctx := context.Background()
	for _, tc := range []struct {
		day  string
		want []string
	}{
		{"2011-12-29", []string{"invApiaBefore"}},
		{"2011-12-30", []string{}},
		{"2011-12-31", []string{"invApiaAfter"}},
	} {
		entries, total, err := st.ListActivity(ctx, crossScope,
			store.ActivityFilter{From: tc.day, To: tc.day})
		if err != nil {
			t.Fatal(err)
		}
		wantIDs(t, entries, total, tc.want)
	}
}
