package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"printflow-go/internal/money"
)

// Sales gaps (EgyPrint page-by-page gap audit, 2026-12-14): customer
// edit (company fields + credit limit, migration 053), customer
// merge, the customer-profile tab data (quotes / payments / job
// cards — invoices and statement already existed), the invoice
// list with tabs + collection KPIs, and payment allocation across a
// customer's open invoices. Everything reuses the existing rows:
// payments/treasury via recordPaymentTx, balances via the same
// grand/paid SQL expressions as payments.go, branch scope via
// BranchScopeClause. Money is int64 piasters throughout.

// UpdateCustomerDetails edits name/phone + the migration-053 company
// fields of one customer (by public ID) and audits customer.edit in
// the same transaction. Balance and price level are NOT editable
// here (opening balance is seed/import only; price level has its own
// gated endpoint) — fields for them in c are ignored.
func (s *Store) UpdateCustomerDetails(ctx context.Context, publicID string, c Customer, actorID, branchID int64) (Customer, error) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return Customer{}, validationErrorf("اسم العميل مطلوب")
	}
	c.Phone = strings.TrimSpace(c.Phone)
	if err := validateCustomerCompanyFields(&c); err != nil {
		return Customer{}, err
	}
	if branchID <= 0 {
		branchID = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Customer{}, fmt.Errorf("begin update customer: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE customers SET name = ?, phone = ?, phone_norm = ?, credit_limit = ?,
		        tax_number = ?, commercial_reg = ?, address = ?, email = ?,
		        whatsapp = ?, whatsapp_norm = ?, notes = ?
		  WHERE public_id = ?`,
		c.Name, c.Phone, phoneNormValue(c.Phone), int64(c.CreditLimit), c.TaxNumber, c.CommercialReg,
		c.Address, c.Email, c.WhatsApp, phoneNormValue(c.WhatsApp), c.Notes, publicID)
	if err != nil {
		return Customer{}, fmt.Errorf("update customer: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return Customer{}, ErrCustomerNotFound
	}
	if err := s.logCreateTx(ctx, tx, actorID, "customer.edit", "customer", publicID, branchID); err != nil {
		return Customer{}, err
	}
	if err := tx.Commit(); err != nil {
		return Customer{}, fmt.Errorf("commit update customer: %w", err)
	}
	return s.CustomerByPublicID(ctx, publicID)
}

// MergeResult counts what a customer merge moved.
type MergeResult struct {
	Target             Customer
	Invoices           int64
	Quotations         int64
	PortalTokens       int64
	StorefrontRequests int64
}

// priceLevelRank orders levels by favourability for merge (keep the
// better of the two duplicates).
func priceLevelRank(level string) int {
	switch level {
	case PriceLevelWholesale:
		return 2
	case PriceLevelTrade:
		return 1
	default:
		return 0
	}
}

// MergeCustomers folds the source customer into the target and
// deletes the source — one transaction, all or nothing:
//
//   - invoices, quotations (snapshot name refreshed to the target),
//     portal tokens and storefront requests move to the target;
//     payments, job cards (orders), proofs and shipments follow
//     through their invoice, so nothing else needs moving.
//   - opening balances ADD (debt/credit is never lost or invented).
//   - credit limit keeps the MAX of the two (0 = unlimited wins) —
//     merging duplicates must not silently expand or shrink credit.
//   - blank company fields on the target fill from the source;
//     non-blank target values win. The better price level wins.
//   - two customer.merge audit rows (source + target public IDs).
//
// Self-merge is refused; an unknown source or target is
// ErrCustomerNotFound with nothing moved. Irreversible by design —
// the handler requires an explicit confirm + customers.delete.
func (s *Store) MergeCustomers(ctx context.Context, sourcePublicID, targetPublicID string, actorID, branchID int64) (MergeResult, error) {
	if sourcePublicID == targetPublicID {
		return MergeResult{}, validationErrorf("ما ينفعش تدمج العميل في نفسه — اختار عميل تاني")
	}
	if branchID <= 0 {
		branchID = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MergeResult{}, fmt.Errorf("begin merge customers: %w", err)
	}
	defer tx.Rollback()

	load := func(publicID string) (Customer, error) {
		var c Customer
		err := tx.QueryRowContext(ctx,
			`SELECT id, public_id, name, phone, balance, created_at, price_level,
			        credit_limit, tax_number, commercial_reg, address, email, whatsapp, notes
			   FROM customers WHERE public_id = ?`, publicID,
		).Scan(&c.ID, &c.PublicID, &c.Name, &c.Phone, &c.Balance, &c.CreatedAt, &c.PriceLevel,
			&c.CreditLimit, &c.TaxNumber, &c.CommercialReg, &c.Address, &c.Email, &c.WhatsApp, &c.Notes)
		if errors.Is(err, sql.ErrNoRows) {
			return Customer{}, ErrCustomerNotFound
		}
		if err != nil {
			return Customer{}, fmt.Errorf("merge load customer: %w", err)
		}
		return c, nil
	}
	src, err := load(sourcePublicID)
	if err != nil {
		return MergeResult{}, err
	}
	dst, err := load(targetPublicID)
	if err != nil {
		return MergeResult{}, err
	}

	move := func(query string, args ...any) (int64, error) {
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	var out MergeResult
	if out.Invoices, err = move(
		`UPDATE invoices SET customer_id = ? WHERE customer_id = ?`, dst.ID, src.ID); err != nil {
		return MergeResult{}, fmt.Errorf("merge invoices: %w", err)
	}
	if out.Quotations, err = move(
		`UPDATE quotations SET customer_id = ?, customer_name = ? WHERE customer_id = ?`,
		dst.ID, dst.Name, src.ID); err != nil {
		return MergeResult{}, fmt.Errorf("merge quotations: %w", err)
	}
	if out.PortalTokens, err = move(
		`UPDATE portal_tokens SET customer_id = ? WHERE customer_id = ?`, dst.ID, src.ID); err != nil {
		return MergeResult{}, fmt.Errorf("merge portal tokens: %w", err)
	}
	if out.StorefrontRequests, err = move(
		`UPDATE storefront_requests SET customer_id = ? WHERE customer_id = ?`, dst.ID, src.ID); err != nil {
		return MergeResult{}, fmt.Errorf("merge storefront requests: %w", err)
	}

	merged := dst
	merged.Balance = dst.Balance + src.Balance
	// 0 = unlimited: if either duplicate was unlimited the merged
	// customer stays unlimited; otherwise keep the larger limit.
	if src.CreditLimit == 0 || dst.CreditLimit == 0 {
		merged.CreditLimit = 0
	} else if src.CreditLimit > merged.CreditLimit {
		merged.CreditLimit = src.CreditLimit
	}
	if merged.Phone == "" {
		merged.Phone = src.Phone
	}
	if merged.TaxNumber == "" {
		merged.TaxNumber = src.TaxNumber
	}
	if merged.CommercialReg == "" {
		merged.CommercialReg = src.CommercialReg
	}
	if merged.Address == "" {
		merged.Address = src.Address
	}
	if merged.Email == "" {
		merged.Email = src.Email
	}
	if merged.WhatsApp == "" {
		merged.WhatsApp = src.WhatsApp
	}
	if merged.Notes == "" {
		merged.Notes = src.Notes
	}
	if priceLevelRank(src.PriceLevel) > priceLevelRank(merged.PriceLevel) {
		merged.PriceLevel = src.PriceLevel
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE customers SET balance = ?, credit_limit = ?, phone = ?, phone_norm = ?,
		        tax_number = ?, commercial_reg = ?, address = ?, email = ?,
		        whatsapp = ?, whatsapp_norm = ?, notes = ?, price_level = ?
		  WHERE id = ?`,
		int64(merged.Balance), int64(merged.CreditLimit), merged.Phone, phoneNormValue(merged.Phone),
		merged.TaxNumber, merged.CommercialReg, merged.Address, merged.Email,
		merged.WhatsApp, phoneNormValue(merged.WhatsApp), merged.Notes, merged.PriceLevel, dst.ID); err != nil {
		return MergeResult{}, fmt.Errorf("merge target update: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM customers WHERE id = ?`, src.ID); err != nil {
		return MergeResult{}, fmt.Errorf("merge delete source: %w", err)
	}
	for _, publicID := range []string{src.PublicID, dst.PublicID} {
		if err := s.logCreateTx(ctx, tx, actorID, "customer.merge", "customer", publicID, branchID); err != nil {
			return MergeResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return MergeResult{}, fmt.Errorf("commit merge customers: %w", err)
	}
	out.Target = merged
	return out, nil
}

// ListCustomerQuotations is the profile quotes tab: the customer's
// quotations in scope sc, newest first (same row shape as
// ListQuotations).
func (s *Store) ListCustomerQuotations(ctx context.Context, sc BranchScope, customerID int64) ([]Quotation, error) {
	query := `SELECT q.id, q.public_id, q.number, q.customer_id, q.customer_name,
	                 q.total, q.valid_until, q.status, q.branch_id, q.created_by,
	                 q.created_at, COALESCE(q.invoice_id, 0), COALESCE(i.public_id, '')
	            FROM quotations q LEFT JOIN invoices i ON i.id = q.invoice_id
	           WHERE q.customer_id = ?`
	args := []any{customerID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND q." + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY q.id DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list customer quotations: %w", err)
	}
	defer rows.Close()
	var out []Quotation
	for rows.Next() {
		var q Quotation
		var custID sql.NullInt64
		if err := rows.Scan(&q.ID, &q.PublicID, &q.Number, &custID, &q.CustomerName,
			&q.Total, &q.ValidUntil, &q.Status, &q.BranchID, &q.CreatedBy, &q.CreatedAt,
			&q.InvoiceID, &q.InvoicePublicID); err != nil {
			return nil, fmt.Errorf("scan customer quotation: %w", err)
		}
		q.CustomerID = custID.Int64
		out = append(out, q)
	}
	return out, rows.Err()
}

// CustomerPayment is one payment row on the profile payments tab.
type CustomerPayment struct {
	Payment
	InvoiceNumber   string
	InvoicePublicID string
}

// ListCustomerPayments is the profile payments tab: every payment
// against the customer's invoices in scope sc, newest first.
func (s *Store) ListCustomerPayments(ctx context.Context, sc BranchScope, customerID int64) ([]CustomerPayment, error) {
	query := `SELECT p.id, p.public_id, p.invoice_id, p.branch_id, p.amount, p.method,
	                 COALESCE(p.wallet_id, 0), p.paid_at, p.created_by,
	                 p.currency_code, p.amount_currency, p.exchange_rate_micro,
	                 COALESCE(i.number, ''), i.public_id
	            FROM payments p JOIN invoices i ON i.id = p.invoice_id
	           WHERE i.customer_id = ?`
	args := []any{customerID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND i." + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY p.paid_at DESC, p.id DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list customer payments: %w", err)
	}
	defer rows.Close()
	var out []CustomerPayment
	for rows.Next() {
		var cp CustomerPayment
		if err := rows.Scan(&cp.ID, &cp.PublicID, &cp.InvoiceID, &cp.BranchID,
			&cp.Amount, &cp.Method, &cp.WalletID, &cp.PaidAt, &cp.CreatedBy,
			&cp.CurrencyCode, &cp.AmountCurrency, &cp.ExchangeRateMicro,
			&cp.InvoiceNumber, &cp.InvoicePublicID); err != nil {
			return nil, fmt.Errorf("scan customer payment: %w", err)
		}
		out = append(out, cp)
	}
	return out, rows.Err()
}

// CustomerJobCard is one work order (job card) on the profile tab,
// reached through its invoice's customer link.
type CustomerJobCard struct {
	PublicID        string
	InvoiceNumber   string
	InvoicePublicID string
	Stage           string
	DueDate         string
	CreatedAt       string
}

// ListCustomerJobCards is the profile job-cards tab: orders whose
// invoice belongs to the customer, in scope sc, newest first.
func (s *Store) ListCustomerJobCards(ctx context.Context, sc BranchScope, customerID int64) ([]CustomerJobCard, error) {
	query := `SELECT o.public_id, COALESCE(i.number, ''), i.public_id, st.name,
	                 COALESCE(o.due_date, ''), o.created_at
	            FROM orders o
	            JOIN invoices i ON i.id = o.invoice_id
	            JOIN stages st ON st.id = o.stage_id
	           WHERE i.customer_id = ?`
	args := []any{customerID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND o." + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY o.id DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list customer job cards: %w", err)
	}
	defer rows.Close()
	var out []CustomerJobCard
	for rows.Next() {
		var j CustomerJobCard
		if err := rows.Scan(&j.PublicID, &j.InvoiceNumber, &j.InvoicePublicID,
			&j.Stage, &j.DueDate, &j.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan customer job card: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// AllocatePaymentInput is one customer payment to split across the
// customer's open invoices. Amount is BASE-currency piasters (the
// allocation is a base-currency act; foreign-currency single-invoice
// payments keep the invoice page path). WalletID 0 = no treasury
// movement; a named wallet must sit in every allocated invoice's
// branch (recordPaymentTx enforces it per invoice), so a wallet
// allocation across branches rolls back whole — allocate per branch
// scope instead. Scope bounds which invoices may receive money.
type AllocatePaymentInput struct {
	CustomerID int64
	Amount     money.Piaster
	Method     string
	WalletID   int64
	PaidAt     time.Time
	Scope      BranchScope
	ActorID    int64
}

// PaymentAllocation is one slice of an allocated payment.
type PaymentAllocation struct {
	Payment       Payment
	InvoiceID     int64
	InvoiceNumber string
	Amount        money.Piaster
	Remaining     money.Piaster // invoice balance after this slice
}

// AllocatePayment splits one payment across the customer's open
// (finalised, balance > 0) invoices in scope, OLDEST issued first,
// atomically: every slice is a normal payment row via
// recordPaymentTx (guarded insert + treasury 'in' movement +
// activity row), all in one transaction — a refusal anywhere
// (amount over the total open balance, wallet in the wrong branch,
// a concurrent payment winning the race) stores NOTHING.
func (s *Store) AllocatePayment(ctx context.Context, in AllocatePaymentInput) ([]PaymentAllocation, error) {
	if in.Amount <= 0 {
		return nil, validationErrorf("مبلغ الدفعة يجب أن يكون أكبر من صفر")
	}
	if in.Method == "" {
		in.Method = PaymentMethodCash
	}
	switch in.Method {
	case PaymentMethodCash, PaymentMethodBank, PaymentMethodCard, PaymentMethodOther:
	default:
		return nil, validationErrorf("طريقة دفع غير معروفة")
	}
	paidAt := in.PaidAt
	if paidAt.IsZero() {
		paidAt = time.Now()
	}
	paidAtStr := isoCutoff(paidAt)
	var walletArg any
	if in.WalletID > 0 {
		walletArg = in.WalletID
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin allocate payment: %w", err)
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM customers WHERE id = ?", in.CustomerID,
	).Scan(&exists); err != nil {
		return nil, fmt.Errorf("allocate customer lookup: %w", err)
	}
	if exists == 0 {
		return nil, ErrCustomerNotFound
	}

	query := `SELECT i.id, COALESCE(i.number, ''),
	                 ` + invoiceGrandBaseExpr + ` - ` + invoicePaidExpr + ` AS balance
	            FROM invoices i
	           WHERE i.customer_id = ? AND i.status = ?`
	args := []any{in.CustomerID, InvoiceStatusFinalised}
	if clause, cargs := BranchScopeClause(in.Scope); clause != "" {
		query += " AND i." + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY " + invoiceIssuedAtExpr + ", i.id"
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("allocate open invoices: %w", err)
	}
	type openInvoice struct {
		id      int64
		number  string
		balance money.Piaster
	}
	var open []openInvoice
	var totalOpen money.Piaster
	for rows.Next() {
		var o openInvoice
		if err := rows.Scan(&o.id, &o.number, &o.balance); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan open invoice: %w", err)
		}
		if o.balance > 0 {
			open = append(open, o)
			totalOpen += o.balance
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("allocate open invoices: %w", err)
	}
	rows.Close()
	if len(open) == 0 {
		return nil, validationErrorf("العميل ده مفيش عليه فواتير مفتوحة في نطاقك")
	}
	if in.Amount > totalOpen {
		return nil, validationErrorf("الدفعة أكبر من إجمالي المتبقي على فواتير العميل المفتوحة")
	}

	remaining := in.Amount
	var allocs []PaymentAllocation
	for _, o := range open {
		if remaining == 0 {
			break
		}
		slice := o.balance
		if remaining < slice {
			slice = remaining
		}
		publicID, err := newPublicID()
		if err != nil {
			return nil, fmt.Errorf("generate allocation payment id: %w", err)
		}
		payment, balance, err := s.recordPaymentTx(ctx, tx, RecordPaymentInput{
			InvoiceID: o.id, Amount: slice, Method: in.Method,
			WalletID: in.WalletID, ActorID: in.ActorID,
			amountBase: slice, exchangeRateMicro: money.RateMicroUnit,
		}, publicID, paidAtStr, walletArg)
		if err != nil {
			return nil, err
		}
		allocs = append(allocs, PaymentAllocation{
			Payment: payment, InvoiceID: o.id, InvoiceNumber: o.number,
			Amount: slice, Remaining: balance,
		})
		remaining -= slice
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit allocate payment: %w", err)
	}
	return allocs, nil
}

// InvoiceListRow is one row of the invoice list (base-currency
// figures, like every balance in the system).
type InvoiceListRow struct {
	PublicID     string
	Number       string
	Status       string
	CustomerName string
	IssuedAt     string
	Grand        money.Piaster
	Paid         money.Piaster
	Balance      money.Piaster
	PayStatus    string
	BranchID     int64
}

// invoiceListWhere builds the shared WHERE for ListInvoices and
// InvoiceCollectionKPIs: branch scope + creator restriction
// (creatorID > 0 = only that creator's invoices, the invoice-page
// access rule for non-management viewers).
func invoiceListWhere(sc BranchScope, creatorID int64) (string, []any) {
	var conds []string
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		conds = append(conds, "i."+clause)
		args = append(args, cargs...)
	}
	if creatorID > 0 {
		conds = append(conds, "i.created_by = ?")
		args = append(args, creatorID)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// ListInvoices returns one page of invoices in scope for a tab —
// all | open (finalised, balance > 0) | paid (finalised, settled) |
// draft | overdue (open and issued more than 30 days before now,
// the aging definition) — optionally searched by invoice number or
// customer name fragment q, newest first, plus the tab total.
func (s *Store) ListInvoices(ctx context.Context, sc BranchScope, tab, q string, creatorID int64, now time.Time, limit, offset int) ([]InvoiceListRow, int, error) {
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	where, args := invoiceListWhere(sc, creatorID)
	add := func(cond string, condArgs ...any) {
		if where == "" {
			where = " WHERE " + cond
		} else {
			where += " AND " + cond
		}
		args = append(args, condArgs...)
	}
	balanceExpr := invoiceGrandBaseExpr + " - " + invoicePaidExpr
	switch tab {
	case "", "all":
	case "open":
		add("i.status = ? AND ("+balanceExpr+") > 0", InvoiceStatusFinalised)
	case "paid":
		add("i.status = ? AND ("+balanceExpr+") <= 0", InvoiceStatusFinalised)
	case "draft":
		add("i.status != ?", InvoiceStatusFinalised)
	case "overdue":
		add("i.status = ? AND ("+balanceExpr+") > 0", InvoiceStatusFinalised)
		// Issued >30 whole days ago: issued_at < now-30d (date compare
		// on the ISO stamp; ageDays buckets use the same boundary).
		add(invoiceIssuedAtExpr+" < ?", isoCutoff(now.AddDate(0, 0, -30)))
	default:
		return nil, 0, validationErrorf("تبويب الفواتير مش معروف")
	}
	if q = strings.TrimSpace(q); q != "" {
		pattern := "%" + escapeLike(q) + "%"
		add(`(COALESCE(i.number, '') LIKE ? ESCAPE '\' OR COALESCE(c.name, '') LIKE ? ESCAPE '\')`,
			pattern, pattern)
	}
	from := ` FROM invoices i LEFT JOIN customers c ON c.id = i.customer_id`
	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*)"+from+where, args...,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count invoices: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT i.public_id, COALESCE(i.number, ''), i.status, COALESCE(c.name, ''),
		        `+invoiceIssuedAtExpr+`, `+invoiceGrandBaseExpr+`, `+invoicePaidExpr+`,
		        i.branch_id`+from+where+`
		  ORDER BY i.id DESC LIMIT ? OFFSET ?`,
		append(args, limit, offset)...,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list invoices: %w", err)
	}
	defer rows.Close()
	var out []InvoiceListRow
	for rows.Next() {
		var r InvoiceListRow
		if err := rows.Scan(&r.PublicID, &r.Number, &r.Status, &r.CustomerName,
			&r.IssuedAt, &r.Grand, &r.Paid, &r.BranchID); err != nil {
			return nil, 0, fmt.Errorf("scan invoice list row: %w", err)
		}
		r.Balance = r.Grand - r.Paid
		r.PayStatus = PayStatus(r.Paid, r.Grand)
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// CollectionKPIs are the invoice-list header figures (base
// piasters): what is still receivable on finalised invoices, what
// was collected against them, and the overdue slice (>30 days).
type CollectionKPIs struct {
	Receivable   money.Piaster
	Collected    money.Piaster
	OpenCount    int
	Overdue      money.Piaster
	OverdueCount int
}

// InvoiceCollectionKPIs computes CollectionKPIs in scope sc (and
// creator restriction) as of now. Drafts never count.
func (s *Store) InvoiceCollectionKPIs(ctx context.Context, sc BranchScope, creatorID int64, now time.Time) (CollectionKPIs, error) {
	where, args := invoiceListWhere(sc, creatorID)
	if where == "" {
		where = " WHERE i.status = ?"
	} else {
		where += " AND i.status = ?"
	}
	args = append(args, InvoiceStatusFinalised)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+invoiceIssuedAtExpr+`, `+invoiceGrandBaseExpr+` - `+invoicePaidExpr+`,
		        `+invoicePaidExpr+`
		   FROM invoices i`+where, args...,
	)
	if err != nil {
		return CollectionKPIs{}, fmt.Errorf("collection kpis: %w", err)
	}
	defer rows.Close()
	var kpi CollectionKPIs
	for rows.Next() {
		var issuedAt string
		var balance, paid int64
		if err := rows.Scan(&issuedAt, &balance, &paid); err != nil {
			return CollectionKPIs{}, fmt.Errorf("scan collection kpi row: %w", err)
		}
		kpi.Collected += money.Piaster(paid)
		if balance > 0 {
			kpi.Receivable += money.Piaster(balance)
			kpi.OpenCount++
			if ageDays(issuedAt, now) > 30 {
				kpi.Overdue += money.Piaster(balance)
				kpi.OverdueCount++
			}
		}
	}
	return kpi, rows.Err()
}
