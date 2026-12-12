// Package limits_test verifies per-tenant limits enforcement (MT4).
//
// The real work_orders table does not exist until Task 26, so its
// month-count tests use a minimal in-test temp table with the same shape
// (id, created_at) that the real table will have. Invoices are real since
// Task 15 (migration 017) and branches since MT7 (015), so those tests
// seed the real tables.
package limits_test

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/db"
	"printflow-go/internal/limits"
)

// defaultLimits mirrors the 'default' plan seeded by the system migration
// (MT1): 5 users, 500 customers, 500 work orders/month, 500 invoices/month,
// 3 branches, 10 employees, 1 GB storage, 20 MB max file.
func defaultLimits() limits.Limits {
	return limits.Limits{
		MaxUsers:           5,
		MaxCustomers:       500,
		MaxWorkOrdersMonth: 500,
		MaxInvoicesMonth:   500,
		MaxBranches:        3,
		MaxEmployees:       10,
		MaxStorageBytes:    1 << 30,
		MaxFileBytes:       20 << 20,
	}
}

// openTenantDB opens a fresh temp tenant DB (tenant migrations applied,
// so the real users table exists) for one test.
func openTenantDB(t *testing.T) *sql.DB {
	t.Helper()
	tenantDB, err := db.Open(filepath.Join(t.TempDir(), "tenant.db"))
	if err != nil {
		t.Fatalf("open tenant DB: %v", err)
	}
	t.Cleanup(func() { tenantDB.Close() })
	return tenantDB
}

// openSystemDB opens a fresh temp system DB (system migrations applied,
// so tenants/plans/tenant_limits exist) for one test.
func openSystemDB(t *testing.T) *sql.DB {
	t.Helper()
	systemDB, err := db.OpenSystem(filepath.Join(t.TempDir(), "system.db"))
	if err != nil {
		t.Fatalf("open system DB: %v", err)
	}
	t.Cleanup(func() { systemDB.Close() })
	return systemDB
}

// seedUsers inserts n users into the tenant DB.
func seedUsers(t *testing.T, tenantDB *sql.DB, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := tenantDB.Exec(
			"INSERT INTO users (public_id, login, password_hash, name, role) VALUES (?, ?, ?, ?, ?)",
			fmt.Sprintf("pub-%d", i), fmt.Sprintf("user%d", i), "hash", fmt.Sprintf("User %d", i), "cashier",
		); err != nil {
			t.Fatalf("seed user %d: %v", i, err)
		}
	}
}

// createCountTable creates a minimal in-test temp table with the shape the
// real table will have: an id and a created_at timestamp. Used for
// work_orders, whose real table does not exist under that name (orders
// landed in Task 26).
func createCountTable(t *testing.T, tenantDB *sql.DB, name string) {
	t.Helper()
	if _, err := tenantDB.Exec(fmt.Sprintf(
		"CREATE TABLE %s (id INTEGER PRIMARY KEY AUTOINCREMENT, created_at TEXT NOT NULL)", name,
	)); err != nil {
		t.Fatalf("create temp table %s: %v", name, err)
	}
}

// seedBranches inserts n branch rows (public_id, name) into the real
// branches table (MT7). The migration-seeded default branch already
// counts as one row.
func seedBranches(t *testing.T, tenantDB *sql.DB, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := tenantDB.Exec(
			"INSERT INTO branches (public_id, name) VALUES (?, ?)",
			fmt.Sprintf("pub-branch-%d", i), fmt.Sprintf("Branch %d", i),
		); err != nil {
			t.Fatalf("seed branch %d: %v", i, err)
		}
	}
}

// seedInvoices inserts n rows into the real invoices table (Task 15,
// migration 017) with the given created_at.
func seedInvoices(t *testing.T, tenantDB *sql.DB, n int, createdAt time.Time) {
	t.Helper()
	stamp := createdAt.UTC().Format("2006-01-02T15:04:05.000Z")
	for i := 0; i < n; i++ {
		if _, err := tenantDB.Exec(
			"INSERT INTO invoices (public_id, created_by, created_at) VALUES (?, 1, ?)",
			fmt.Sprintf("pub-invoice-%d", i), stamp,
		); err != nil {
			t.Fatalf("seed invoice %d: %v", i, err)
		}
	}
}

// seedCustomers inserts n rows into the real customers table (Task 22,
// migration 019).
func seedCustomers(t *testing.T, tenantDB *sql.DB, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := tenantDB.Exec(
			"INSERT INTO customers (public_id, name) VALUES (?, ?)",
			fmt.Sprintf("pub-customer-%d", i), fmt.Sprintf("Customer %d", i),
		); err != nil {
			t.Fatalf("seed customer %d: %v", i, err)
		}
	}
}

// seedRows inserts n rows with created_at set to now, so they count as
// "this month" — the reason the month-count tests below work
// (TestWorkOrdersLastMonthNotCounted / TestInvoicesLastMonthNotCounted
// seed last month's rows instead, via seedOldRows).
func seedRows(t *testing.T, tenantDB *sql.DB, table string, n int) {
	t.Helper()
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	for i := 0; i < n; i++ {
		if _, err := tenantDB.Exec(
			fmt.Sprintf("INSERT INTO %s (created_at) VALUES (?)", table), now,
		); err != nil {
			t.Fatalf("seed %s row %d: %v", table, i, err)
		}
	}
}

// seedOldRows inserts n rows dated last month, which must NOT count toward
// this month's limit.
func seedOldRows(t *testing.T, tenantDB *sql.DB, table string, n int) {
	t.Helper()
	lastMonth := time.Now().UTC().AddDate(0, -1, 0).Format("2006-01-02T15:04:05.000Z")
	for i := 0; i < n; i++ {
		if _, err := tenantDB.Exec(
			fmt.Sprintf("INSERT INTO %s (created_at) VALUES (?)", table), lastMonth,
		); err != nil {
			t.Fatalf("seed old %s row %d: %v", table, i, err)
		}
	}
}

// expectLimitError fails unless err is non-nil and mentions want.
func expectLimitError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q, got nil", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("expected error containing %q, got %q", want, err.Error())
	}
}

func TestSixthUserRejected(t *testing.T) {
	tenantDB := openTenantDB(t)
	seedUsers(t, tenantDB, 5)
	expectLimitError(t, limits.CheckUsers(tenantDB, defaultLimits()),
		"للحد الأقصى لعدد المستخدمين (5)")
}

func TestUsersUnderLimitAllowed(t *testing.T) {
	tenantDB := openTenantDB(t)
	seedUsers(t, tenantDB, 4)
	if err := limits.CheckUsers(tenantDB, defaultLimits()); err != nil {
		t.Fatalf("4 users should be allowed, got error: %v", err)
	}
}

func TestCustomer501Rejected(t *testing.T) {
	tenantDB := openTenantDB(t)
	// The real customers table exists since Task 22 (migration 019), so
	// seed it directly — no temp table is created.
	seedCustomers(t, tenantDB, 500)
	expectLimitError(t, limits.CheckCustomers(tenantDB, defaultLimits()),
		"للحد الأقصى لعدد العملاء (500)")
}

func TestWorkOrder501InMonthRejected(t *testing.T) {
	tenantDB := openTenantDB(t)
	createCountTable(t, tenantDB, "work_orders")
	seedRows(t, tenantDB, "work_orders", 500)
	// Last month's orders must not count: 500 more, still rejected on
	// this month's 500 alone, and a DB with only last month's rows passes.
	expectLimitError(t, limits.CheckWorkOrdersMonth(tenantDB, defaultLimits()),
		"للحد الأقصى لعدد أوامر الشغل في الشهر (500)")
}

func TestWorkOrdersLastMonthNotCounted(t *testing.T) {
	tenantDB := openTenantDB(t)
	createCountTable(t, tenantDB, "work_orders")
	seedOldRows(t, tenantDB, "work_orders", 500)
	if err := limits.CheckWorkOrdersMonth(tenantDB, defaultLimits()); err != nil {
		t.Fatalf("last month's work orders must not count, got error: %v", err)
	}
}

func TestInvoice501InMonthRejected(t *testing.T) {
	tenantDB := openTenantDB(t)
	// The real invoices table exists since Task 15 (migration 017), so
	// seed it directly — no temp table is created.
	seedInvoices(t, tenantDB, 500, time.Now())
	expectLimitError(t, limits.CheckInvoicesMonth(tenantDB, defaultLimits()),
		"للحد الأقصى لعدد الفواتير في الشهر (500)")
}

func TestInvoicesLastMonthNotCounted(t *testing.T) {
	tenantDB := openTenantDB(t)
	seedInvoices(t, tenantDB, 500, time.Now().AddDate(0, -1, 0))
	if err := limits.CheckInvoicesMonth(tenantDB, defaultLimits()); err != nil {
		t.Fatalf("last month's invoices must not count, got error: %v", err)
	}
}

func TestBranch4Rejected(t *testing.T) {
	tenantDB := openTenantDB(t)
	// The real branches table now exists (MT7 migration 015) and already
	// holds the seeded default branch, so seed 2 more to reach the
	// limit of 3 — no temp table is created.
	seedBranches(t, tenantDB, 2)
	expectLimitError(t, limits.CheckBranches(tenantDB, defaultLimits()),
		"للحد الأقصى لعدد الفروع (3)")
}

func TestEmployee11Rejected(t *testing.T) {
	tenantDB := openTenantDB(t)
	// The real employees table exists since Task 27 (migration 023), so
	// seed it directly — no temp table is created.
	for i := 0; i < 10; i++ {
		if _, err := tenantDB.Exec(
			"INSERT INTO employees (public_id, name) VALUES (?, ?)",
			fmt.Sprintf("pub-employee-%d", i), fmt.Sprintf("Employee %d", i),
		); err != nil {
			t.Fatalf("seed employee %d: %v", i, err)
		}
	}
	expectLimitError(t, limits.CheckEmployees(tenantDB, defaultLimits()),
		"للحد الأقصى لعدد الموظفين (10)")
}

// TestCheckStorageMissingDirCountsAsZero pins the MT5D semantics:
// a missing upload directory counts as 0 used, not an error — a tenant
// that has never uploaded anything has nothing stored yet. (MT4's
// dirSize errored on a missing dir; the delegation to storage aligns
// CheckStorage with storage.DirSize.)
func TestCheckStorageMissingDirCountsAsZero(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	if err := limits.CheckStorage(missing, 1, defaultLimits()); err != nil {
		t.Fatalf("CheckStorage on a missing dir: want nil, got %v", err)
	}
}

func TestOverQuotaUploadRejected(t *testing.T) {
	dir := t.TempDir()
	// A sparse 1 GB file: real bytes on disk as reported by size, without
	// actually writing 1 GB.
	f, err := os.Create(filepath.Join(dir, "big.bin"))
	if err != nil {
		t.Fatalf("create sparse file: %v", err)
	}
	if err := f.Truncate(1 << 30); err != nil {
		t.Fatalf("truncate sparse file: %v", err)
	}
	f.Close()
	expectLimitError(t, limits.CheckStorage(dir, 1, defaultLimits()),
		"1 GB")
}

func TestOver20MBFileRejected(t *testing.T) {
	expectLimitError(t, limits.CheckFileSize(21<<20, defaultLimits()),
		"(20 MB)")
}

func TestFileAtLimitAllowed(t *testing.T) {
	if err := limits.CheckFileSize(20<<20, defaultLimits()); err != nil {
		t.Fatalf("a 20 MB file should be allowed, got error: %v", err)
	}
}

func TestForPlanDefaults(t *testing.T) {
	systemDB := openSystemDB(t)
	if _, err := systemDB.Exec(
		"INSERT INTO tenants (slug, name, plan) VALUES (?, ?, ?)", "acme", "Acme", "default",
	); err != nil {
		t.Fatalf("insert tenant: %v", err)
	}
	got, err := limits.For(systemDB, 1)
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	want := defaultLimits()
	if got != want {
		t.Fatalf("For = %+v, want %+v", got, want)
	}
}

func TestForOverrideWins(t *testing.T) {
	systemDB := openSystemDB(t)
	if _, err := systemDB.Exec(
		"INSERT INTO tenants (slug, name, plan) VALUES (?, ?, ?)", "acme", "Acme", "default",
	); err != nil {
		t.Fatalf("insert tenant: %v", err)
	}
	// "key" is a SQLite keyword: it must be quoted in every query.
	if _, err := systemDB.Exec(
		`INSERT INTO tenant_limits (tenant_id, "key", value) VALUES (?, ?, ?)`, 1, "max_users", 10,
	); err != nil {
		t.Fatalf("insert override: %v", err)
	}
	got, err := limits.For(systemDB, 1)
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	if got.MaxUsers != 10 {
		t.Fatalf("For MaxUsers = %d, want 10 (override wins)", got.MaxUsers)
	}
	if got.MaxCustomers != 500 {
		t.Fatalf("For MaxCustomers = %d, want 500 (plan default kept)", got.MaxCustomers)
	}
}

func TestForUnknownTenant(t *testing.T) {
	systemDB := openSystemDB(t)
	if _, err := limits.For(systemDB, 999); err == nil {
		t.Fatal("expected error for unknown tenant, got nil")
	}
}

// TestCheckInsideTransactionSeesOwnWrites proves the fix for review
// finding 1: a Check* call must work inside a *sql.Tx and see the
// transaction's own uncommitted writes, so a caller can pass its
// BEGIN IMMEDIATE transaction and the count check and the insert are
// atomic. A Check* on the *sql.DB would run on a different pooled
// connection and miss the uncommitted insert.
func TestCheckInsideTransactionSeesOwnWrites(t *testing.T) {
	tenantDB := openTenantDB(t)
	seedUsers(t, tenantDB, 4)

	tx, err := tenantDB.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(
		"INSERT INTO users (public_id, login, password_hash, name, role) VALUES (?, ?, ?, ?, ?)",
		"pub-4", "user4", "hash", "User 4", "cashier",
	); err != nil {
		t.Fatalf("insert 5th user in tx: %v", err)
	}
	// The check inside the transaction must see all 5 users and reject.
	expectLimitError(t, limits.CheckUsers(tx, defaultLimits()),
		"للحد الأقصى لعدد المستخدمين (5)")
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit tx: %v", err)
	}
}

// TestForUnknownOverrideKeyRejected proves the fix for review finding 2:
// an override row with a key that is not one of the known plan-column
// names must fail loudly, not be silently ignored.
func TestForUnknownOverrideKeyRejected(t *testing.T) {
	systemDB := openSystemDB(t)
	if _, err := systemDB.Exec(
		"INSERT INTO tenants (slug, name, plan) VALUES (?, ?, ?)", "acme", "Acme", "default",
	); err != nil {
		t.Fatalf("insert tenant: %v", err)
	}
	if _, err := systemDB.Exec(
		`INSERT INTO tenant_limits (tenant_id, "key", value) VALUES (?, ?, ?)`, 1, "max_nope", 10,
	); err != nil {
		t.Fatalf("insert bogus override: %v", err)
	}
	_, err := limits.For(systemDB, 1)
	if err == nil {
		t.Fatal("expected error for unknown override key max_nope, got nil")
	}
	if !strings.Contains(err.Error(), "max_nope") {
		t.Fatalf("error should name the unknown key, got %q", err.Error())
	}
}

// TestLimitErrorsClassifyBySentinel: every Check* refusal (and a
// store-style NewLimitError) is errors.Is ErrLimitReached /
// IsLimitError, even wrapped — handlers must never need Arabic
// substring matching, which missed «للحد الأقصى» (FIX-EMP-LIMIT).
// Zero limits refuse on an empty DB (count 0 >= limit 0).
func TestLimitErrorsClassifyBySentinel(t *testing.T) {
	tenantDB := openTenantDB(t)
	createCountTable(t, tenantDB, "work_orders")
	zero := limits.Limits{}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.bin"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]error{
		"users":       limits.CheckUsers(tenantDB, zero),
		"customers":   limits.CheckCustomers(tenantDB, zero),
		"employees":   limits.CheckEmployees(tenantDB, zero),
		"branches":    limits.CheckBranches(tenantDB, zero),
		"work orders": limits.CheckWorkOrdersMonth(tenantDB, zero),
		"invoices":    limits.CheckInvoicesMonth(tenantDB, zero),
		"file size":   limits.CheckFileSize(1, zero),
		"storage":     limits.CheckStorage(dir, 1, zero),
		"fallback":    limits.NewLimitError("وصلت للحد الأقصى لعدد الموظفين (%d)", 10),
	}
	for name, err := range cases {
		if err == nil {
			t.Fatalf("%s: expected limit error, got nil", name)
		}
		if !errors.Is(err, limits.ErrLimitReached) || !limits.IsLimitError(err) {
			t.Fatalf("%s: %q does not classify as ErrLimitReached", name, err)
		}
		if !limits.IsLimitError(fmt.Errorf("wrap: %w", err)) {
			t.Fatalf("%s: wrapped %q does not classify as ErrLimitReached", name, err)
		}
		if !strings.Contains(err.Error(), "الحد الأقصى") && !strings.Contains(err.Error(), "للحد الأقصى") {
			t.Fatalf("%s: message lost its Arabic limit wording: %q", name, err)
		}
	}
	if limits.IsLimitError(errors.New("boom")) || limits.IsLimitError(nil) {
		t.Fatal("non-limit errors must not classify as limit errors")
	}
}
