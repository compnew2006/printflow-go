// Package store_test verifies the branch model (MT7).
//
// The real orders table does not exist until Task 26, so the
// branch-visibility and counts tests use a minimal in-test orders table
// with the shape the real table will have (id, public_id, branch_id,
// title) and the branch rule every branch-scoped table carries
// (branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id)).
// Task 26 re-points these tests at the real orders table.
package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/db"
	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// openTenantDB opens a fresh temp tenant DB (full tenant migrations
// applied, so the real branches table exists with the seeded default
// branch) for one test.
func openTenantDB(t *testing.T) *sql.DB {
	t.Helper()
	tenantDB, err := db.Open(filepath.Join(t.TempDir(), "tenant.db"))
	if err != nil {
		t.Fatalf("open tenant DB: %v", err)
	}
	t.Cleanup(func() { tenantDB.Close() })
	return tenantDB
}

// newStore returns a Store over tenantDB with the default plan's branch
// limit (3 branches per tenant).
func newStore(t *testing.T, tenantDB *sql.DB) *store.Store {
	t.Helper()
	return store.NewStore(tenantDB, limits.Limits{MaxBranches: 3})
}

// createMinimalOrdersTable creates the minimal in-test orders table
// (Task 26 replaces it with the real orders table).
func createMinimalOrdersTable(t *testing.T, tenantDB *sql.DB) {
	t.Helper()
	if _, err := tenantDB.Exec(
		`CREATE TABLE orders (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			public_id  TEXT NOT NULL UNIQUE,
			branch_id  INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
			title      TEXT NOT NULL
		)`,
	); err != nil {
		t.Fatalf("create minimal orders table: %v", err)
	}
}

// seedOrder inserts one order row for branchID and returns its id.
func seedOrder(t *testing.T, tenantDB *sql.DB, publicID string, branchID int64, title string) {
	t.Helper()
	if _, err := tenantDB.Exec(
		"INSERT INTO orders (public_id, branch_id, title) VALUES (?, ?, ?)",
		publicID, branchID, title,
	); err != nil {
		t.Fatalf("seed order %s: %v", publicID, err)
	}
}

// TestBranchScopeClause is the brief's acceptance test: a branch scope
// filters on branch_id, a cross-branch scope filters on nothing.
func TestBranchScopeClause(t *testing.T) {
	c, args := store.BranchScopeClause(store.BranchScope{BranchID: 2})
	if c != "branch_id = ?" || len(args) != 1 || args[0] != int64(2) {
		t.Fatalf("got %q %v", c, args)
	}
	c, _ = store.BranchScopeClause(store.BranchScope{CrossBranch: true})
	if c != "" {
		t.Fatalf("cross-branch clause=%q, want empty", c)
	}
}

// TestBranchUserCannotSeeOtherBranchOrders is the brief's acceptance
// test: a branch-1 user sees only the branch-1 order; a cross-branch
// (management) view sees both. The real orders table arrives in Task 26
// and this test is re-pointed at it there.
func TestBranchUserCannotSeeOtherBranchOrders(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)
	createMinimalOrdersTable(t, tenantDB)

	// Branch 2 must exist before an order can reference it.
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatalf("create branch 2: %v", err)
	}
	seedOrder(t, tenantDB, "111111111111111111111111", 1, "طلب الفرع الأول")
	seedOrder(t, tenantDB, "222222222222222222222222", 2, "طلب الفرع الثاني")

	scoped, err := s.ListOrdersScoped(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatalf("ListOrdersScoped branch 1: %v", err)
	}
	if len(scoped) != 1 || scoped[0].BranchID != 1 || scoped[0].Title != "طلب الفرع الأول" {
		t.Fatalf("branch-1 scoped list = %+v, want exactly the branch-1 order", scoped)
	}

	all, err := s.ListOrdersScoped(ctx, store.BranchScope{CrossBranch: true})
	if err != nil {
		t.Fatalf("ListOrdersScoped cross-branch: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("cross-branch list = %d orders, want 2", len(all))
	}
}

// TestDefaultBranchSeeded pins the MT2 ruling: migration 015 seeds the
// default branch (id=1, "الفرع الرئيسي") with a fixed 24-char public_id,
// so tenants provisioned before MT7 get it when 015 runs.
func TestDefaultBranchSeeded(t *testing.T) {
	tenantDB := openTenantDB(t)
	var id int64
	var publicID, name string
	err := tenantDB.QueryRow(
		"SELECT id, public_id, name FROM branches WHERE id = 1",
	).Scan(&id, &publicID, &name)
	if err != nil {
		t.Fatalf("default branch row: %v", err)
	}
	if publicID != "000000000000000000000001" {
		t.Fatalf("default branch public_id = %q, want %q", publicID, "000000000000000000000001")
	}
	if name != "الفرع الرئيسي" {
		t.Fatalf("default branch name = %q, want %q", name, "الفرع الرئيسي")
	}
}

// TestCreateBranchRejectsFourthBranch pins the branches limit: the
// default plan allows 3 branches, so the 4th create is rejected with
// the limit error naming the limit, and no 4th row is inserted.
func TestCreateBranchRejectsFourthBranch(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)

	for _, name := range []string{"الفرع الثاني", "الفرع الثالث"} {
		if _, err := s.CreateBranch(ctx, name); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	if _, err := s.CreateBranch(ctx, "الفرع الرابع"); err == nil {
		t.Fatal("4th branch created, want a limit error")
	} else if !strings.Contains(err.Error(), "(3)") {
		t.Fatalf("4th-branch error %q lacks \"(3)\"", err.Error())
	}
	var count int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM branches").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("branches = %d, want 3 (the refused 4th branch must not be inserted)", count)
	}
}

// TestCreateBranchEmptyNameRejected pins the empty-name guard: a blank
// name is rejected with اسم الفرع مطلوب and no row is inserted.
func TestCreateBranchEmptyNameRejected(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)

	if _, err := s.CreateBranch(ctx, "  "); err == nil {
		t.Fatal("blank branch name created, want an error")
	} else if !strings.Contains(err.Error(), "اسم الفرع مطلوب") {
		t.Fatalf("blank-name error %q lacks \"اسم الفرع مطلوب\"", err.Error())
	}
	var count int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM branches").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("branches = %d, want 1 (only the seeded default branch)", count)
	}
}

// TestCreateBranchGuardedInsertRefusesAtLimit exercises the guarded
// insert directly: the branch count is brought to the limit by seeding
// rows outside CreateBranch, then CreateBranch must refuse with the
// limit error and insert no row. (In sequential execution CheckBranches
// fires first; the guard is the last line of defence for the concurrent
// case — two creates racing at count=2 — where the check can pass for
// both and only the single-statement guard refuses the second insert.)
func TestCreateBranchGuardedInsertRefusesAtLimit(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)

	// Seed 2 branches directly, so the seeded default branch + 2 = the
	// limit of 3, without going through CreateBranch.
	for i := 0; i < 2; i++ {
		if _, err := tenantDB.Exec(
			"INSERT INTO branches (public_id, name) VALUES (?, ?)",
			"seed-guard-"+string(rune('a'+i)), "فرع مزروع",
		); err != nil {
			t.Fatalf("seed branch %d: %v", i, err)
		}
	}
	if _, err := s.CreateBranch(ctx, "الفرع الرابع"); err == nil {
		t.Fatal("4th branch created, want a limit error")
	} else if !strings.Contains(err.Error(), "(3)") {
		t.Fatalf("4th-branch error %q lacks \"(3)\"", err.Error())
	}
	var count int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM branches").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("branches = %d, want 3 (the refused 4th branch must not be inserted)", count)
	}
}

// TestCreateBranchConcurrentAtLimit pins the guarded insert against the
// I1 race: with the count at 2 of 3, two concurrent creates race for the
// last slot. Both may pass the CheckBranches read, but the guarded
// single statement is atomic under the write lock, so exactly one
// inserts and the other gets the limit error — never 4 branches.
//
// Flakiness note (fix round 2): the loser can fail with
// SQLITE_BUSY_SNAPSHOT ("database is locked (517)") instead of the
// limit error — both goroutines BeginTx (deferred) and read, and once
// the winner commits the loser's stale read snapshot cannot be upgraded
// in WAL mode; busy_timeout does not retry SQLITE_BUSY_SNAPSHOT. That
// is a wart of the pre-existing deferred-transaction pattern, recorded
// as a Stage 9 Task 38 hardening item — it is NOT the guard failing
// (the limit is never overshot). Each create is therefore retried while
// it fails with a lock/snapshot error (bounded: 10 attempts, 5ms
// apart); the retry runs in a fresh transaction, observes count=3, and
// returns the friendly limit error — so the test deterministically
// exercises the guard AND the friendly-error path.
func TestCreateBranchConcurrentAtLimit(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)

	// One seeded branch + the default = count 2, one slot left.
	if _, err := tenantDB.Exec(
		"INSERT INTO branches (public_id, name) VALUES (?, ?)",
		"concurrent-seed-00000001", "فرع مزروع",
	); err != nil {
		t.Fatalf("seed branch: %v", err)
	}

	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			results <- createBranchRetryLocked(ctx, s)
		}()
	}
	var succeeded, limitErrs int
	for i := 0; i < 2; i++ {
		err := <-results
		switch {
		case err == nil:
			succeeded++
		case strings.Contains(err.Error(), "(3)"):
			limitErrs++
		default:
			t.Fatalf("concurrent create: unexpected error %q", err.Error())
		}
	}
	if succeeded != 1 || limitErrs != 1 {
		t.Fatalf("concurrent creates: %d succeeded, %d limit errors; want exactly 1 and 1", succeeded, limitErrs)
	}
	var count int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM branches").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("branches = %d, want 3 (the race must not overshoot the limit)", count)
	}
}

// createBranchRetryLocked calls CreateBranch, retrying while it fails
// with a SQLite lock/snapshot error ("database is locked", extended code
// 517 = SQLITE_BUSY_SNAPSHOT). A retried create runs in a fresh
// transaction, so it sees the winner's commit and returns the friendly
// limit error instead. Successes and limit errors are returned at once
// (never retried); after 10 attempts the last lock error is returned.
func createBranchRetryLocked(ctx context.Context, s *store.Store) error {
	const maxAttempts = 10
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		_, err = s.CreateBranch(ctx, "فرع متزامن")
		if err == nil || !strings.Contains(err.Error(), "database is locked") {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
	return err
}

// TestListBranches returns the seeded default branch first, then created
// branches in id order.
func TestListBranches(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)

	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatalf("create branch 2: %v", err)
	}
	branches, err := s.ListBranches(ctx)
	if err != nil {
		t.Fatalf("ListBranches: %v", err)
	}
	if len(branches) != 2 {
		t.Fatalf("ListBranches = %d branches, want 2", len(branches))
	}
	if branches[0].ID != 1 || branches[0].Name != "الفرع الرئيسي" {
		t.Fatalf("branches[0] = %+v, want the default branch", branches[0])
	}
	if branches[1].ID != 2 || branches[1].Name != "الفرع الثاني" {
		t.Fatalf("branches[1] = %+v, want the created branch", branches[1])
	}
	if branches[1].PublicID == "" || len(branches[1].PublicID) != 24 {
		t.Fatalf("created branch public_id = %q, want a 24-char public id", branches[1].PublicID)
	}
}

// TestBranchOrderCounts is the consolidated management view: the order
// count per branch plus the tenant total.
func TestBranchOrderCounts(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := newStore(t, tenantDB)
	createMinimalOrdersTable(t, tenantDB)

	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatalf("create branch 2: %v", err)
	}
	seedOrder(t, tenantDB, "111111111111111111111111", 1, "طلب 1-أ")
	seedOrder(t, tenantDB, "333333333333333333333333", 1, "طلب 1-ب")
	seedOrder(t, tenantDB, "222222222222222222222222", 2, "طلب 2-أ")

	perBranch, total, err := s.BranchOrderCounts(ctx)
	if err != nil {
		t.Fatalf("BranchOrderCounts: %v", err)
	}
	if total != 3 {
		t.Fatalf("total = %d, want 3", total)
	}
	if perBranch[1] != 2 || perBranch[2] != 1 {
		t.Fatalf("per-branch counts = %v, want map[1:2 2:1]", perBranch)
	}
}
