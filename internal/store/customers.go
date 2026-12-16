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
//
// Which balance it carries depends on the method: AddCustomer takes
// and CustomerByPublicID returns the OPENING balance
// (customers.balance — invoices/payments never update it), while
// SearchCustomers returns the RECONCILED balance in the viewer's
// branch scope (opening + finalised invoice grands − payments, the
// profile-header formula — profile reconciled in PR #95).
type Customer struct {
	ID        int64
	PublicID  string
	Name      string
	Phone     string
	Balance   money.Piaster
	CreatedAt string
	// PriceLevel is retail/trade/wholesale (migration 044); "" on
	// create means retail.
	PriceLevel string
	// Company fields + credit limit (migration 053). CreditLimit is
	// int64 piasters, 0 = no limit recorded; it is displayed with an
	// over-limit warning, never a finalise block (owner policy).
	CreditLimit   money.Piaster
	TaxNumber     string
	CommercialReg string
	Address       string
	Email         string
	WhatsApp      string
	Notes         string
	// ActorID/ActorBranchID are create-input only (not stored on the
	// customer row): who creates it, for the in-transaction activity
	// log. Customers are tenant-level, so the log branch is the
	// actor's session branch. ActorID 0 skips the log row.
	ActorID       int64
	ActorBranchID int64
}

// validateCustomerCompanyFields trims and validates the migration-053
// company fields in place: credit limit never negative, email (when
// given) minimally shaped, text fields length-capped. Shared by
// create and edit so the rules cannot drift.
func validateCustomerCompanyFields(c *Customer) error {
	c.TaxNumber = strings.TrimSpace(c.TaxNumber)
	c.CommercialReg = strings.TrimSpace(c.CommercialReg)
	c.Address = strings.TrimSpace(c.Address)
	c.Email = strings.TrimSpace(c.Email)
	c.WhatsApp = strings.TrimSpace(c.WhatsApp)
	c.Notes = strings.TrimSpace(c.Notes)
	if c.CreditLimit < 0 {
		return validationErrorf("حد الائتمان ما ينفعش يكون بالسالب")
	}
	if c.Email != "" && (strings.Count(c.Email, "@") != 1 || strings.Contains(c.Email, " ") ||
		strings.HasPrefix(c.Email, "@") || strings.HasSuffix(c.Email, "@")) {
		return validationErrorf("البريد الإلكتروني مش صالح")
	}
	if len(c.TaxNumber) > 50 || len(c.CommercialReg) > 50 || len(c.Email) > 200 || len(c.Address) > 500 || len(c.WhatsApp) > 30 || len(c.Notes) > 2000 {
		return validationErrorf("بيانات الشركة طويلة زيادة — اختصرها شوية")
	}
	return nil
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
	if err := validateCustomerCompanyFields(&c); err != nil {
		return Customer{}, err
	}
	if !ValidPriceLevel(c.PriceLevel) {
		return Customer{}, validationErrorf("مستوى السعر لازم يكون قطاعي أو تجاري أو جملة")
	}
	if c.PriceLevel == "" {
		c.PriceLevel = PriceLevelRetail
	}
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
		`INSERT INTO customers (public_id, name, phone, phone_norm, balance, price_level,
		                        credit_limit, tax_number, commercial_reg, address, email, whatsapp, whatsapp_norm, notes)
		 SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE (SELECT COUNT(*) FROM customers) < ?`,
		publicID, c.Name, c.Phone, phoneNormValue(c.Phone), int64(c.Balance), c.PriceLevel,
		int64(c.CreditLimit), c.TaxNumber, c.CommercialReg, c.Address, c.Email, c.WhatsApp, phoneNormValue(c.WhatsApp), c.Notes,
		s.lim.MaxCustomers,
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

// customerReconciledExpr is the reconciled-balance SQL expression
// for a customers row aliased c under scope sc: the opening balance
// (c.balance) plus the grand totals (lines + 14% VAT, the
// InvoiceTotals rule via invoiceGrandBaseExpr) of the customer's
// finalised invoices in scope, minus payments against the
// customer's invoices in scope — exactly opening + the statement's
// final running balance (Statement in payments.go), so the list
// and the total debt can never disagree (and neither can the
// profile header, reconciled to this formula in PR #95). The
// branch filter is on the invoice's branch, as in Statement; the
// opening term is unfiltered — it has no branch attribution, so a
// branch-scoped figure carries the full tenant opening (see
// TotalCustomerDebt: never sum branch totals). The returned args
// bind the expression's placeholders in order.
func customerReconciledExpr(sc BranchScope) (string, []any) {
	branch := ""
	var branchArgs []any
	if !sc.CrossBranch {
		branch = " AND i.branch_id = ?"
		branchArgs = []any{sc.BranchID}
	}
	expr := `c.balance
		+ COALESCE((SELECT SUM(` + invoiceGrandBaseExpr + `)
		              FROM invoices i
		             WHERE i.customer_id = c.id AND i.status = ?` + branch + `), 0)
		- COALESCE((SELECT SUM(p.amount)
		              FROM payments p JOIN invoices i ON i.id = p.invoice_id
		             WHERE i.customer_id = c.id` + branch + `), 0)`
	args := []any{InvoiceStatusFinalised}
	args = append(args, branchArgs...)
	args = append(args, branchArgs...)
	return expr, args
}

// SearchCustomers returns one page of customers whose name OR phone
// contains q, plus the total number matching (independent of the
// page), in id order. This is the audit B2 fix: the demo's search
// ignored the query and returned everyone. Each returned Balance is
// the RECONCILED balance in scope sc (customerReconciledExpr), not
// the opening column alone — one query with subqueries, no N+1.
//
// q is matched with LIKE and parameter binding only; %, _ and \ in q
// are escaped (ESCAPE '\') so they match literally — searching "%"
// does not match everything. An empty (or whitespace-only) q matches
// all customers. A limit <= 0 falls back to 20 (a negative LIMIT in
// SQLite means "no limit", which a paginated API must never pass
// through) and a negative offset is treated as 0.
func (s *Store) SearchCustomers(ctx context.Context, sc BranchScope, q string, limit, offset int) ([]Customer, int, error) {
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	pattern := "%" + escapeLike(strings.TrimSpace(q)) + "%"
	// A phone-shaped query also matches the normalised columns, so
	// searching 01001234567 finds a number stored spaced or in
	// Arabic digits (migrations 079/080).
	norm := phoneNormValue(q)

	var total int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM customers
		 WHERE name LIKE ? ESCAPE '\' OR phone LIKE ? ESCAPE '\'
		    OR (? != '' AND (phone_norm = ? OR whatsapp_norm = ?))`,
		pattern, pattern, norm, norm, norm,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count customers: %w", err)
	}

	reconciled, reconciledArgs := customerReconciledExpr(sc)
	args := append(reconciledArgs, pattern, pattern, norm, norm, norm, limit, offset)
	rows, err := s.db.QueryContext(ctx,
		`SELECT c.id, c.public_id, c.name, c.phone, `+reconciled+`, c.created_at, c.price_level, c.credit_limit, c.tax_number, c.commercial_reg, c.address, c.email, c.whatsapp, c.notes
		 FROM customers c
		 WHERE c.name LIKE ? ESCAPE '\' OR c.phone LIKE ? ESCAPE '\'
		    OR (? != '' AND (c.phone_norm = ? OR c.whatsapp_norm = ?))
		 ORDER BY c.id LIMIT ? OFFSET ?`,
		args...,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("search customers: %w", err)
	}
	defer rows.Close()
	var customers []Customer
	for rows.Next() {
		var c Customer
		var balance int64
		if err := rows.Scan(&c.ID, &c.PublicID, &c.Name, &c.Phone, &balance, &c.CreatedAt, &c.PriceLevel, &c.CreditLimit, &c.TaxNumber, &c.CommercialReg, &c.Address, &c.Email, &c.WhatsApp, &c.Notes); err != nil {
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
// public_id and is ErrCustomerNotFound, same as any unknown ID. The
// returned Balance is the OPENING balance; the profile header adds
// the statement's final running balance to it.
func (s *Store) CustomerByPublicID(ctx context.Context, publicID string) (Customer, error) {
	var c Customer
	var balance int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, public_id, name, phone, balance, created_at, price_level,
		        credit_limit, tax_number, commercial_reg, address, email, whatsapp, notes
		 FROM customers WHERE public_id = ?`, publicID,
	).Scan(&c.ID, &c.PublicID, &c.Name, &c.Phone, &balance, &c.CreatedAt, &c.PriceLevel,
		&c.CreditLimit, &c.TaxNumber, &c.CommercialReg, &c.Address, &c.Email, &c.WhatsApp, &c.Notes)
	if err == sql.ErrNoRows {
		return Customer{}, ErrCustomerNotFound
	}
	if err != nil {
		return Customer{}, fmt.Errorf("read customer by public id: %w", err)
	}
	c.Balance = money.Piaster(balance)
	return c, nil
}

// TotalCustomerDebt is the total customer debt in scope sc: the sum
// of POSITIVE reconciled balances only (customerReconciledExpr), in
// piasters. A negative reconciled balance is credit in that
// customer's favour and does not offset what other customers owe. A
// cross-branch scope is the tenant total (the dashboard receivables
// figure); a branch scope counts only that branch's invoices and
// payments, matching the list rows beside it — but the OPENING
// balance has no branch attribution (customers are tenant-shared),
// so every branch-scoped total includes the FULL tenant opening.
// Branch totals must therefore never be summed across branches:
// that would count the opening once per branch. Only the
// cross-branch scope is a summable tenant total.
func (s *Store) TotalCustomerDebt(ctx context.Context, sc BranchScope) (money.Piaster, error) {
	reconciled, args := customerReconciledExpr(sc)
	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(reconciled), 0) FROM (
		   SELECT `+reconciled+` AS reconciled FROM customers c
		 ) WHERE reconciled > 0`,
		args...,
	).Scan(&total); err != nil {
		return 0, fmt.Errorf("total customer debt: %w", err)
	}
	return money.Piaster(total), nil
}

// ListCustomerInvoices returns the customer's invoices (by
// invoices.customer_id, which carries no FK yet) visible in scope
// sc, newest first: only the viewer's branch for a branch scope,
// every branch for a cross-branch scope — matching the profile
// header balance and statement, so a branch viewer never sees
// another branch's invoice number or link for the tenant-shared
// customer. A customer with none in scope gets an empty list,
// never invented rows.
func (s *Store) ListCustomerInvoices(ctx context.Context, sc BranchScope, customerID int64) ([]Invoice, error) {
	query := `SELECT id, public_id, number, customer_id, status, created_by, created_at, branch_id
		 FROM invoices WHERE customer_id = ?`
	args := []any{customerID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY id DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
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
// public_id = ? AND NOT EXISTS (invoices...) AND NOT EXISTS
// (payments via invoice_id, Task F4 migration 033) — so a record
// landing between a check and the delete cannot slip past the
// guard.
func (s *Store) DeleteCustomer(ctx context.Context, publicID string, userID, branchID int64) error {
	if branchID <= 0 {
		branchID = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete customer: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`DELETE FROM customers
		 WHERE public_id = ?
		   AND NOT EXISTS (SELECT 1 FROM invoices WHERE invoices.customer_id = customers.id)
		   AND NOT EXISTS (SELECT 1 FROM storefront_requests WHERE storefront_requests.customer_id = customers.id)
		   AND NOT EXISTS (SELECT 1 FROM payments
		                   JOIN invoices ON invoices.id = payments.invoice_id
		                   WHERE invoices.customer_id = customers.id)`,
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
