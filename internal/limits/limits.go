// Package limits enforces the per-tenant plan limits (MT4).
//
// Limits come from the tenant's plan row plus per-key overrides in
// tenant_limits (MT1); an override wins over the plan default. Override
// keys are the plan column names: max_users, max_customers,
// max_work_orders_month, max_invoices_month, max_branches, max_employees,
// max_storage_bytes, max_file_bytes.
//
// Count checks (CheckUsers, CheckCustomers, CheckEmployees, CheckBranches,
// CheckWorkOrdersMonth, CheckInvoicesMonth) must run inside a
// BEGIN IMMEDIATE transaction at the call site: the count and the following
// insert have to be atomic, otherwise two concurrent requests can both see
// room and both insert, overshooting the limit. The Check* functions take
// a Querier, which is satisfied by both *sql.DB and *sql.Tx — callers pass
// their open transaction so the count runs inside it, on the same
// connection as the insert.
//
// Work orders and invoices are counted separately: two independent
// counters, two independent errors.
//
// CheckStorage measures real bytes on disk (walking the directory), not a
// stored counter, so a deleted file frees quota immediately and a counter
// can never drift from reality.
//
// Every error message is Egyptian Arabic and names the limit value.
package limits

import (
	"database/sql"
	"errors"
	"fmt"

	"printflow-go/internal/storage"
)

// Limits is the effective set of limits for one tenant: the plan defaults
// with any per-key tenant_limits overrides applied.
type Limits struct {
	MaxUsers           int
	MaxCustomers       int
	MaxWorkOrdersMonth int
	MaxInvoicesMonth   int
	MaxBranches        int
	MaxEmployees       int
	MaxStorageBytes    int64
	MaxFileBytes       int64
}

// ErrLimitReached marks a plan-limit refusal. Every Check* function
// returns it (wrapped in a LimitError carrying the Arabic message), so
// callers classify with errors.Is / IsLimitError instead of matching
// Arabic substrings — the messages say «وصلت للحد الأقصى…», which does
// NOT contain «الحد الأقصى», and substring filters silently missed
// every limit error (FIX-EMP-LIMIT).
var ErrLimitReached = errors.New("limit reached")

// LimitError is a plan-limit refusal: Error() is the Egyptian Arabic
// message shown to the user, and errors.Is(err, ErrLimitReached) is
// true.
type LimitError struct {
	message string
}

func (e *LimitError) Error() string { return e.message }

func (e *LimitError) Is(target error) bool { return target == ErrLimitReached }

// NewLimitError builds a LimitError with a formatted Arabic message.
// Store fallbacks that re-derive a limit refusal after a guarded
// insert use it so their errors classify the same as Check* errors.
func NewLimitError(format string, args ...any) error {
	return &LimitError{message: fmt.Sprintf(format, args...)}
}

// IsLimitError reports whether err is a plan-limit refusal (422 with
// its Arabic message), as opposed to an internal failure (500).
func IsLimitError(err error) bool {
	return errors.Is(err, ErrLimitReached)
}

// ErrUsersLimit is the sentinel CheckUsers wraps when the tenant is
// at its users limit (Task 32), so callers map it to 422 with
// errors.Is instead of matching the Arabic message text. It is a
// LimitError, so it also classifies as ErrLimitReached /
// IsLimitError like every other plan-limit refusal (FIX-EMP-LIMIT) —
// both sentinels match the same error.
var ErrUsersLimit = &LimitError{message: "وصلت للحد الأقصى لعدد المستخدمين"}

// Querier is the minimal query surface a count check needs. It is
// satisfied by both *sql.DB and *sql.Tx, so callers pass their
// BEGIN IMMEDIATE transaction and the count runs inside it.
type Querier interface {
	QueryRow(query string, args ...any) *sql.Row
}

// For returns the effective limits for tenantID: the tenant's plan row
// plus per-key overrides from tenant_limits, where an override wins over
// the plan default. It returns an error for an unknown tenant or plan,
// and for an override row whose key is not one of the known plan-column
// names — an unknown key fails loudly instead of being silently ignored.
func For(systemDB *sql.DB, tenantID int64) (Limits, error) {
	var plan string
	err := systemDB.QueryRow("SELECT plan FROM tenants WHERE id = ?", tenantID).Scan(&plan)
	if err != nil {
		return Limits{}, fmt.Errorf("limits: tenant %d: %w", tenantID, err)
	}
	var lim Limits
	err = systemDB.QueryRow(
		`SELECT max_users, max_customers, max_work_orders_month, max_invoices_month,
		        max_branches, max_employees, max_storage_bytes, max_file_bytes
		   FROM plans WHERE name = ?`, plan,
	).Scan(&lim.MaxUsers, &lim.MaxCustomers, &lim.MaxWorkOrdersMonth,
		&lim.MaxInvoicesMonth, &lim.MaxBranches, &lim.MaxEmployees,
		&lim.MaxStorageBytes, &lim.MaxFileBytes)
	if err != nil {
		return Limits{}, fmt.Errorf("limits: plan %q: %w", plan, err)
	}
	// "key" is a SQLite keyword: it must be quoted in every query.
	rows, err := systemDB.Query(
		`SELECT "key", value FROM tenant_limits WHERE tenant_id = ?`, tenantID,
	)
	if err != nil {
		return Limits{}, fmt.Errorf("limits: overrides for tenant %d: %w", tenantID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var value int64
		if err := rows.Scan(&key, &value); err != nil {
			return Limits{}, fmt.Errorf("limits: override row: %w", err)
		}
		switch key {
		case "max_users":
			lim.MaxUsers = int(value)
		case "max_customers":
			lim.MaxCustomers = int(value)
		case "max_work_orders_month":
			lim.MaxWorkOrdersMonth = int(value)
		case "max_invoices_month":
			lim.MaxInvoicesMonth = int(value)
		case "max_branches":
			lim.MaxBranches = int(value)
		case "max_employees":
			lim.MaxEmployees = int(value)
		case "max_storage_bytes":
			lim.MaxStorageBytes = value
		case "max_file_bytes":
			lim.MaxFileBytes = value
		default:
			// Fail loud: a mistyped or stale override key must not be
			// silently dropped while plan defaults apply instead.
			return Limits{}, fmt.Errorf("limits: unknown override key %q for tenant %d", key, tenantID)
		}
	}
	if err := rows.Err(); err != nil {
		return Limits{}, fmt.Errorf("limits: overrides for tenant %d: %w", tenantID, err)
	}
	return lim, nil
}

// CheckUsers rejects creating another user when the tenant already has
// MaxUsers users. Pass the caller's BEGIN IMMEDIATE transaction so the
// count and the following insert are atomic.
func CheckUsers(db Querier, lim Limits) error {
	count, err := countRows(db, "users")
	if err != nil {
		return err
	}
	if count >= lim.MaxUsers {
		return fmt.Errorf("%w (%d) — تواصل مع الإدارة لزيادة الحد", ErrUsersLimit, lim.MaxUsers)
	}
	return nil
}

// CheckCustomers rejects creating another customer when the tenant already
// has MaxCustomers customers. Pass the caller's BEGIN IMMEDIATE
// transaction so the count and the following insert are atomic.
func CheckCustomers(db Querier, lim Limits) error {
	count, err := countRows(db, "customers")
	if err != nil {
		return err
	}
	if count >= lim.MaxCustomers {
		return NewLimitError("وصلت للحد الأقصى لعدد العملاء (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxCustomers)
	}
	return nil
}

// CheckEmployees rejects creating another employee when the tenant already
// has MaxEmployees employees. Pass the caller's BEGIN IMMEDIATE
// transaction so the count and the following insert are atomic.
func CheckEmployees(db Querier, lim Limits) error {
	count, err := countRows(db, "employees")
	if err != nil {
		return err
	}
	if count >= lim.MaxEmployees {
		return NewLimitError("وصلت للحد الأقصى لعدد الموظفين (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxEmployees)
	}
	return nil
}

// CheckBranches rejects creating another branch when the tenant already
// has MaxBranches branches. Pass the caller's BEGIN IMMEDIATE transaction
// so the count and the following insert are atomic.
func CheckBranches(db Querier, lim Limits) error {
	count, err := countRows(db, "branches")
	if err != nil {
		return err
	}
	if count >= lim.MaxBranches {
		return NewLimitError("وصلت للحد الأقصى لعدد الفروع (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxBranches)
	}
	return nil
}

// CheckWorkOrdersMonth rejects creating another work order when the tenant
// already has MaxWorkOrdersMonth work orders created in the current
// calendar month (server local time, from created_at). Work orders are
// the orders table (Task 26, migration 022) — there is no work_orders
// table. Counted separately from invoices. Pass the caller's BEGIN
// IMMEDIATE transaction so the count and the following insert are atomic.
func CheckWorkOrdersMonth(db Querier, lim Limits) error {
	count, err := countRowsThisMonth(db, "orders")
	if err != nil {
		return err
	}
	if count >= lim.MaxWorkOrdersMonth {
		return NewLimitError("وصلت للحد الأقصى لعدد أوامر الشغل في الشهر (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxWorkOrdersMonth)
	}
	return nil
}

// CheckInvoicesMonth rejects creating another invoice when the tenant
// already has MaxInvoicesMonth invoices created in the current calendar
// month (server local time, from created_at). Counted separately from work
// orders. Pass the caller's BEGIN IMMEDIATE transaction so the count
// and the following insert are atomic.
func CheckInvoicesMonth(db Querier, lim Limits) error {
	count, err := countRowsThisMonth(db, "invoices")
	if err != nil {
		return err
	}
	if count >= lim.MaxInvoicesMonth {
		return NewLimitError("وصلت للحد الأقصى لعدد الفواتير في الشهر (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxInvoicesMonth)
	}
	return nil
}

// CheckFileSize rejects a single upload larger than MaxFileBytes.
func CheckFileSize(size int64, lim Limits) error {
	if size > lim.MaxFileBytes {
		return NewLimitError("حجم الملف أكبر من الحد الأقصى المسموح (%s) — تواصل مع الإدارة لزيادة الحد", storage.FormatBytes(lim.MaxFileBytes))
	}
	return nil
}

// CheckStorage rejects an upload that would push the tenant's real bytes
// on disk in dir past MaxStorageBytes. It delegates to
// storage.CheckQuota, which walks the directory and sums the actual file
// sizes, so it never drifts from reality the way a stored counter can.
// A missing directory counts as 0 used (storage.DirSize's semantics).
// The signature and the Egyptian Arabic error message are unchanged.
func CheckStorage(dir string, newBytes int64, lim Limits) error {
	err := storage.CheckQuota(dir, newBytes, lim.MaxStorageBytes)
	if errors.Is(err, storage.ErrQuotaExceeded) {
		// Re-wrap as a LimitError (message unchanged) so storage
		// refusals classify with IsLimitError like every other limit.
		return NewLimitError("%s", err.Error())
	}
	return err
}

// countRows returns the number of rows in table. The table name is always
// a fixed literal from the Check* functions above, never user input, so
// it is safe to interpolate; every value in the query is a bound parameter.
func countRows(db Querier, table string) (int, error) {
	var count int
	err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("limits: count %s: %w", table, err)
	}
	return count, nil
}

// countRowsThisMonth returns the number of rows in table created in the
// current calendar month by server local time. created_at is stored as a
// UTC ISO timestamp, so the 'localtime' modifier converts it before the
// month comparison.
func countRowsThisMonth(db Querier, table string) (int, error) {
	var count int
	err := db.QueryRow(
		"SELECT COUNT(*) FROM " + table +
			" WHERE strftime('%Y-%m', created_at, 'localtime') = strftime('%Y-%m', 'now', 'localtime')",
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("limits: count %s this month: %w", table, err)
	}
	return count, nil
}
