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
	"fmt"
	"io/fs"
	"path/filepath"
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
		return fmt.Errorf("وصلت للحد الأقصى لعدد المستخدمين (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxUsers)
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
		return fmt.Errorf("وصلت للحد الأقصى لعدد العملاء (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxCustomers)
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
		return fmt.Errorf("وصلت للحد الأقصى لعدد الموظفين (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxEmployees)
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
		return fmt.Errorf("وصلت للحد الأقصى لعدد الفروع (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxBranches)
	}
	return nil
}

// CheckWorkOrdersMonth rejects creating another work order when the tenant
// already has MaxWorkOrdersMonth work orders created in the current
// calendar month (server local time, from created_at). Counted separately
// from invoices. Pass the caller's BEGIN IMMEDIATE transaction so the
// count and the following insert are atomic.
func CheckWorkOrdersMonth(db Querier, lim Limits) error {
	count, err := countRowsThisMonth(db, "work_orders")
	if err != nil {
		return err
	}
	if count >= lim.MaxWorkOrdersMonth {
		return fmt.Errorf("وصلت للحد الأقصى لعدد أوامر الشغل في الشهر (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxWorkOrdersMonth)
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
		return fmt.Errorf("وصلت للحد الأقصى لعدد الفواتير في الشهر (%d) — تواصل مع الإدارة لزيادة الحد", lim.MaxInvoicesMonth)
	}
	return nil
}

// CheckFileSize rejects a single upload larger than MaxFileBytes.
func CheckFileSize(size int64, lim Limits) error {
	if size > lim.MaxFileBytes {
		return fmt.Errorf("حجم الملف أكبر من الحد الأقصى المسموح (%s) — تواصل مع الإدارة لزيادة الحد", formatBytes(lim.MaxFileBytes))
	}
	return nil
}

// CheckStorage rejects an upload that would push the tenant's real bytes
// on disk in dir past MaxStorageBytes. It walks the directory and sums
// the actual file sizes, so it never drifts from reality the way a stored
// counter can.
func CheckStorage(dir string, newBytes int64, lim Limits) error {
	used, err := dirSize(dir)
	if err != nil {
		return fmt.Errorf("limits: measure storage in %s: %w", dir, err)
	}
	if used+newBytes > lim.MaxStorageBytes {
		return fmt.Errorf("وصلت للحد الأقصى لمساحة التخزين (%s) — تواصل مع الإدارة لزيادة الحد", formatBytes(lim.MaxStorageBytes))
	}
	return nil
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

// dirSize sums the sizes of all regular files under dir.
func dirSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

// formatBytes renders a byte limit the way the Arabic error messages name
// it: "1 GB", "20 MB", "500 KB", or a plain byte count when it is not a
// round multiple.
func formatBytes(n int64) string {
	switch {
	case n%(1<<30) == 0:
		return fmt.Sprintf("%d GB", n>>30)
	case n%(1<<20) == 0:
		return fmt.Sprintf("%d MB", n>>20)
	case n%(1<<10) == 0:
		return fmt.Sprintf("%d KB", n>>10)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
