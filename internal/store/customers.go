package store

import (
	"context"
	"database/sql"
	"errors"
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
	// ActorID/ActorBranchID are create-input only (not stored on the
	// customer row): who creates it, for the in-transaction activity
	// log. Customers are tenant-level, so the log branch is the
	// actor's session branch. ActorID 0 skips the log row.
	ActorID       int64
	ActorBranchID int64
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
		return Customer{}, validationErrorf("اسم العميل مطلوب")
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
		return Customer{}, limits.NewLimitError("وصلت للحد الأقصى لعدد العملاء (%d) — تواصل مع الإدارة لزيادة الحد", s.lim.MaxCustomers)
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
	if err := s.logCreateTx(ctx, tx, c.ActorID, "customer.create", "customer", publicID, c.ActorBranchID); err != nil {
		return Customer{}, err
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

// ErrCustomerNotFound is returned when no customer matches the public
// ID lookup. The handler maps it to 404 with no customer data.
var ErrCustomerNotFound = errors.New("العميل غير موجود")

// ErrCustomerHasRecords is returned when a delete is refused because
// the customer has invoices or payments (the original's rule: a
// customer with history is never deleted).
var ErrCustomerHasRecords = errors.New("العميل ده له فواتير أو مدفوعات — ماينفعش يتمسح")

// CustomerByPublicID looks a customer up by public ID only — the only
// id that ever leaves the server (audit IDOR fix: sequential row IDs
// exposed phones/balances). A numeric row ID simply matches no
// public_id and is ErrCustomerNotFound, same as any unknown ID.
func (s *Store) CustomerByPublicID(ctx context.Context, publicID string) (Customer, error) {
	var c Customer
	var balance int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, public_id, name, phone, balance, created_at
		 FROM customers WHERE public_id = ?`, publicID,
	).Scan(&c.ID, &c.PublicID, &c.Name, &c.Phone, &balance, &c.CreatedAt)
	if err == sql.ErrNoRows {
		return Customer{}, ErrCustomerNotFound
	}
	if err != nil {
		return Customer{}, fmt.Errorf("read customer by public id: %w", err)
	}
	c.Balance = money.Piaster(balance)
	return c, nil
}

// TotalCustomerDebt is the tenant's total customer debt: the sum of
// POSITIVE balances only, in piasters. A negative balance is credit in
// that customer's favour and does not offset what other customers owe.
func (s *Store) TotalCustomerDebt(ctx context.Context) (money.Piaster, error) {
	var total int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COALESCE(SUM(balance), 0) FROM customers WHERE balance > 0",
	).Scan(&total); err != nil {
		return 0, fmt.Errorf("total customer debt: %w", err)
	}
	return money.Piaster(total), nil
}

// ListCustomerInvoices returns the customer's invoices (by
// invoices.customer_id, which carries no FK yet), newest first. A
// customer with none gets an empty list, never invented rows.
func (s *Store) ListCustomerInvoices(ctx context.Context, customerID int64) ([]Invoice, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, number, customer_id, status, created_by, created_at, branch_id
		 FROM invoices WHERE customer_id = ? ORDER BY id DESC`, customerID,
	)
	if err != nil {
		return nil, fmt.Errorf("list customer invoices: %w", err)
	}
	defer rows.Close()
	var invoices []Invoice
	for rows.Next() {
		var inv Invoice
		var number sql.NullString
		var custID sql.NullInt64
		if err := rows.Scan(&inv.ID, &inv.PublicID, &number, &custID, &inv.Status,
			&inv.CreatedBy, &inv.CreatedAt, &inv.BranchID); err != nil {
			return nil, fmt.Errorf("scan customer invoice: %w", err)
		}
		inv.Number = number.String
		inv.CustomerID = custID.Int64
		invoices = append(invoices, inv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list customer invoices: %w", err)
	}
	return invoices, nil
}

// DeleteCustomer deletes the customer with the given public ID and
// writes the activity_log entry in the same transaction. It refuses
// with ErrCustomerHasRecords when the customer has invoices or
// payments, and with ErrCustomerNotFound for an unknown public ID.
//
// The delete itself is one guarded statement — DELETE ... WHERE
// public_id = ? AND NOT EXISTS (invoices...) [AND NOT EXISTS
// (payments...)] — so an invoice landing between a check and the
// delete cannot slip past the guard. There is no payments table yet
// (it arrives with a later task, linked by customer_id or via
// invoice_id); the guard clause is added only when the table exists,
// in the shape its columns declare, so the rule holds the day that
// table lands without this code changing.
func (s *Store) DeleteCustomer(ctx context.Context, publicID string, userID, branchID int64) error {
	if branchID <= 0 {
		branchID = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete customer: %w", err)
	}
	defer tx.Rollback()

	paymentsGuard, err := paymentsGuardClause(ctx, tx)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`DELETE FROM customers
		 WHERE public_id = ?
		   AND NOT EXISTS (SELECT 1 FROM invoices WHERE invoices.customer_id = customers.id)`+
			paymentsGuard,
		publicID,
	)
	if err != nil {
		return fmt.Errorf("delete customer: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete customer rows affected: %w", err)
	}
	if affected == 0 {
		// The guard refused, or there is no such customer. Read once
		// to say which.
		var exists int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM customers WHERE public_id = ?", publicID,
		).Scan(&exists); err != nil {
			return fmt.Errorf("read customer for delete: %w", err)
		}
		if exists == 0 {
			return ErrCustomerNotFound
		}
		return ErrCustomerHasRecords
	}
	if err := s.LogTx(ctx, tx, userID, "customer.delete", "customer", publicID, branchID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete customer: %w", err)
	}
	return nil
}

// paymentsGuardClause returns the NOT EXISTS clause refusing a
// customer delete when payments reference the customer, or "" when no
// payments table exists yet. The clause is one of two fixed strings
// chosen by the table's declared columns — never built from input.
func paymentsGuardClause(ctx context.Context, tx *sql.Tx) (string, error) {
	rows, err := tx.QueryContext(ctx, "PRAGMA table_info(payments)")
	if err != nil {
		return "", fmt.Errorf("inspect payments table: %w", err)
	}
	defer rows.Close()
	var hasCustomerID, hasInvoiceID bool
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return "", fmt.Errorf("scan payments column: %w", err)
		}
		switch name {
		case "customer_id":
			hasCustomerID = true
		case "invoice_id":
			hasInvoiceID = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("inspect payments table: %w", err)
	}
	switch {
	case hasCustomerID:
		return ` AND NOT EXISTS (SELECT 1 FROM payments WHERE payments.customer_id = customers.id)`, nil
	case hasInvoiceID:
		return ` AND NOT EXISTS (SELECT 1 FROM payments
			JOIN invoices ON invoices.id = payments.invoice_id
			WHERE invoices.customer_id = customers.id)`, nil
	default:
		return "", nil
	}
}
