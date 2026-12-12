package store

import (
	"context"
	"fmt"
	"strings"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
)

// Customer is one tenant-level customer record, shared across the
// tenant's branches (MT7: no branch_id — branch-scoped balances are
// computed per branch from that branch's invoices/payments).
//
// Balance is int64 piasters with this sign convention: a POSITIVE
// balance is the amount owed BY the customer (their debt, matching the
// audit's debt presentation — 60,270 EGP total); a negative balance is
// credit in the customer's favour.
type Customer struct {
	ID        int64
	PublicID  string
	Name      string
	Phone     string
	Balance   money.Piaster
	CreatedAt string
}

// AddCustomer inserts one customer, enforcing the tenant customers
// limit FIRST via limits.CheckCustomers (which produces the friendly
// Arabic limit error). As in CreateBranch, the insert itself is a
// guarded single statement — INSERT ... SELECT ... WHERE (SELECT
// COUNT(*) FROM customers) < MaxCustomers — so it is atomic under
// SQLite's write lock and two concurrent creates at the limit cannot
// both insert; the preceding check runs in a plain deferred
// transaction and alone would not close that race.
//
// The name must be non-empty after trimming. The phone is optional and
// stored as given (trimmed only — no invented format rules). Balance
// is the opening balance in piasters (positive = owed by the customer).
func (s *Store) AddCustomer(ctx context.Context, c Customer) (Customer, error) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return Customer{}, fmt.Errorf("اسم العميل مطلوب")
	}
	c.Phone = strings.TrimSpace(c.Phone)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Customer{}, fmt.Errorf("begin add customer: %w", err)
	}
	defer tx.Rollback()
	if err := limits.CheckCustomers(tx, s.lim); err != nil {
		return Customer{}, err
	}
	publicID, err := newPublicID()
	if err != nil {
		return Customer{}, fmt.Errorf("generate customer public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO customers (public_id, name, phone, balance)
		 SELECT ?, ?, ?, ? WHERE (SELECT COUNT(*) FROM customers) < ?`,
		publicID, c.Name, c.Phone, int64(c.Balance), s.lim.MaxCustomers,
	)
	if err != nil {
		return Customer{}, fmt.Errorf("insert customer: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Customer{}, fmt.Errorf("customer insert rows affected: %w", err)
	}
	if affected == 0 {
		// The guarded insert refused: the customer count reached the
		// limit after CheckCustomers passed (a concurrent create filled
		// the last slot). Re-derive the limit error from CheckCustomers
		// so the message stays in one place.
		if err := limits.CheckCustomers(tx, s.lim); err != nil {
			return Customer{}, err
		}
		return Customer{}, fmt.Errorf("وصلت للحد الأقصى لعدد العملاء (%d) — تواصل مع الإدارة لزيادة الحد", s.lim.MaxCustomers)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Customer{}, fmt.Errorf("customer row id: %w", err)
	}
	c.ID = id
	c.PublicID = publicID
	if err := tx.QueryRowContext(ctx,
		"SELECT created_at FROM customers WHERE id = ?", id,
	).Scan(&c.CreatedAt); err != nil {
		return Customer{}, fmt.Errorf("read customer created_at: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Customer{}, fmt.Errorf("commit add customer: %w", err)
	}
	return c, nil
}

// SearchCustomers returns one page of customers whose name OR phone
// contains q, plus the total number matching (independent of the
// page), in id order. This is the audit B2 fix: the demo's search
// ignored the query and returned everyone.
//
// q is matched with LIKE and parameter binding only; %, _ and \ in q
// are escaped (ESCAPE '\') so they match literally — searching "%"
// does not match everything. An empty (or whitespace-only) q matches
// all customers. A limit <= 0 falls back to 20 (a negative LIMIT in
// SQLite means "no limit", which a paginated API must never pass
// through) and a negative offset is treated as 0.
func (s *Store) SearchCustomers(ctx context.Context, q string, limit, offset int) ([]Customer, int, error) {
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	pattern := "%" + escapeLike(strings.TrimSpace(q)) + "%"

	var total int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM customers
		 WHERE name LIKE ? ESCAPE '\' OR phone LIKE ? ESCAPE '\'`,
		pattern, pattern,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count customers: %w", err)
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, name, phone, balance, created_at
		 FROM customers
		 WHERE name LIKE ? ESCAPE '\' OR phone LIKE ? ESCAPE '\'
		 ORDER BY id LIMIT ? OFFSET ?`,
		pattern, pattern, limit, offset,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("search customers: %w", err)
	}
	defer rows.Close()
	var customers []Customer
	for rows.Next() {
		var c Customer
		var balance int64
		if err := rows.Scan(&c.ID, &c.PublicID, &c.Name, &c.Phone, &balance, &c.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("scan customer: %w", err)
		}
		c.Balance = money.Piaster(balance)
		customers = append(customers, c)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("search customers: %w", err)
	}
	return customers, total, nil
}

// escapeLike escapes the LIKE wildcards % and _ and the escape
// character itself, for use with ESCAPE '\'.
func escapeLike(q string) string {
	var b strings.Builder
	b.Grow(len(q))
	for _, r := range q {
		if r == '%' || r == '_' || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
