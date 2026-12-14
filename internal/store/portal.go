package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"printflow-go/internal/money"
	"printflow-go/internal/portal"
)

// Customer portal (Stage 10, Task F1): per-customer no-login link
// tokens (migration 030) and the strictly customer-scoped read model
// behind GET /p/{token}.
//
// Scope rules, enforced here in the data layer (never by hiding UI):
//   - A token names exactly one customer; every portal query filters
//     by that customer_id. There is no parameter that widens it.
//   - branchID > 0 additionally filters quotes/invoices/jobs to that
//     branch (the issuing user's branch); branchID == 0 is the
//     all-branches scope, issued only to branches.cross holders.
//   - Draft invoices never reach the portal (finalised only), and
//     jobs are the customer's orders still in production (not
//     تم التسليم), reached through their invoice's customer link.
//   - Pricing shown is the customer's own quotes/invoices only; jobs
//     carry stage/due/invoice number and no money at all.

// ErrPortalTokenNotFound covers every dead-token lookup the same way:
// unknown hash, unknown public id, another customer's token, or a
// token outside the caller's branch scope are indistinguishable.
var ErrPortalTokenNotFound = errors.New("رابط البوابة غير موجود")

// PortalToken is one issued portal link row. BranchID 0 = every
// branch (stored NULL). The raw token is never on this struct.
type PortalToken struct {
	ID         int64
	PublicID   string
	CustomerID int64
	// TokenHash is populated only by PortalTokenByHash, for the
	// constant-time portal.Verify compare. It is never rendered,
	// logged, or returned to management.
	TokenHash  string
	Purpose    string
	BranchID   int64
	ExpiresAt  string
	RevokedAt  string
	LastUsedAt string
	CreatedBy  int64
	CreatedAt  string
}

// IssuePortalToken mints a portal link for customerID in branch
// scope branchID (0 = every branch; the handler only passes 0 for a
// branches.cross holder) and returns the raw token — shown once to
// management, stored only as its hash. Issuing supersedes the
// customer's previous live link OF THE SAME SCOPE (revoked in the
// same transaction), so re-issuing is also how a leaked link is
// killed; a differently-scoped link (branch vs all-branches) is
// untouched. The activity log records portal.issue against the
// customer — never the token or its hash. actorID 0 (seed/test)
// skips the log row, like the other creates.
func (s *Store) IssuePortalToken(ctx context.Context, customerID, branchID, actorID, actorBranchID int64) (string, PortalToken, error) {
	raw, err := portal.NewToken()
	if err != nil {
		return "", PortalToken{}, fmt.Errorf("generate portal token: %w", err)
	}
	publicID, err := newPublicID()
	if err != nil {
		return "", PortalToken{}, fmt.Errorf("generate portal token public id: %w", err)
	}
	now := time.Now().UTC()
	expiresAt := now.Add(portal.TTL).Format(time.RFC3339Nano)
	var branchArg any
	if branchID > 0 {
		branchArg = branchID
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", PortalToken{}, fmt.Errorf("begin issue portal token: %w", err)
	}
	defer tx.Rollback()

	var customerPublicID string
	err = tx.QueryRowContext(ctx,
		"SELECT public_id FROM customers WHERE id = ?", customerID,
	).Scan(&customerPublicID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", PortalToken{}, ErrCustomerNotFound
	}
	if err != nil {
		return "", PortalToken{}, fmt.Errorf("look up portal customer: %w", err)
	}
	// Supersede same-scope live links. `branch_id IS ?` matches NULL
	// for the all-branches scope and the id for a branch scope.
	if _, err := tx.ExecContext(ctx,
		`UPDATE portal_tokens SET revoked_at = ?
		  WHERE customer_id = ? AND branch_id IS ? AND revoked_at IS NULL`,
		now.Format(time.RFC3339Nano), customerID, branchArg,
	); err != nil {
		return "", PortalToken{}, fmt.Errorf("supersede portal tokens: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO portal_tokens
		   (public_id, customer_id, token_hash, purpose, branch_id, expires_at, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		publicID, customerID, portal.HashToken(raw), portal.Purpose,
		branchArg, expiresAt, actorID,
	)
	if err != nil {
		return "", PortalToken{}, fmt.Errorf("insert portal token: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return "", PortalToken{}, fmt.Errorf("portal token row id: %w", err)
	}
	logBranch := branchID
	if logBranch <= 0 {
		logBranch = actorBranchID
	}
	if err := s.logCreateTx(ctx, tx, actorID, "portal.issue", "customer", customerPublicID, logBranch); err != nil {
		return "", PortalToken{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", PortalToken{}, fmt.Errorf("commit issue portal token: %w", err)
	}
	return raw, PortalToken{
		ID: id, PublicID: publicID, CustomerID: customerID,
		Purpose: portal.Purpose, BranchID: branchID,
		ExpiresAt: expiresAt, CreatedBy: actorID,
	}, nil
}

// RevokePortalToken revokes one live token of the named customer.
// Scope: a cross-branch caller may revoke any of the customer's
// tokens; a branch caller only tokens scoped to their own branch
// (an all-branches token is foreign to them). Anything else —
// unknown id, another customer's token, foreign scope, already
// revoked — is ErrPortalTokenNotFound, so existence never leaks
// across scopes. The revoke and its activity row commit together.
func (s *Store) RevokePortalToken(ctx context.Context, customerPublicID, tokenPublicID string, sc BranchScope, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin revoke portal token: %w", err)
	}
	defer tx.Rollback()

	query := `UPDATE portal_tokens SET revoked_at = ?
	           WHERE public_id = ? AND revoked_at IS NULL
	             AND customer_id = (SELECT id FROM customers WHERE public_id = ?)`
	args := []any{time.Now().UTC().Format(time.RFC3339Nano), tokenPublicID, customerPublicID}
	if !sc.CrossBranch {
		query += " AND branch_id = ?"
		args = append(args, sc.BranchID)
	}
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("revoke portal token: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("revoke portal token rows affected: %w", err)
	}
	if affected == 0 {
		return ErrPortalTokenNotFound
	}
	if err := s.logCreateTx(ctx, tx, actorID, "portal.revoke", "customer", customerPublicID, sc.BranchID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit revoke portal token: %w", err)
	}
	return nil
}

// ListPortalTokens returns the customer's live (unrevoked, unexpired)
// tokens visible under sc, newest first — for the customer profile's
// portal section. A branch caller sees only their branch's tokens; a
// cross-branch caller sees all scopes.
func (s *Store) ListPortalTokens(ctx context.Context, customerID int64, sc BranchScope) ([]PortalToken, error) {
	query := `SELECT id, public_id, customer_id, purpose, branch_id,
	                 expires_at, revoked_at, last_used_at, created_by, created_at
	            FROM portal_tokens
	           WHERE customer_id = ? AND revoked_at IS NULL`
	args := []any{customerID}
	if !sc.CrossBranch {
		query += " AND branch_id = ?"
		args = append(args, sc.BranchID)
	}
	query += " ORDER BY id DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list portal tokens: %w", err)
	}
	defer rows.Close()
	now := time.Now().UTC()
	var tokens []PortalToken
	for rows.Next() {
		tok, err := scanPortalToken(rows)
		if err != nil {
			return nil, err
		}
		// Expiry is parsed, never string-compared: RFC3339Nano's
		// variable fractional digits do not sort lexicographically.
		// An unparseable expiry fails closed (hidden, like Verify).
		if exp, err := time.Parse(time.RFC3339Nano, tok.ExpiresAt); err == nil && now.Before(exp) {
			tokens = append(tokens, tok)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list portal tokens: %w", err)
	}
	return tokens, nil
}

// HasOtherScopeLivePortalToken reports whether the customer has a
// live (unrevoked, unexpired) portal token OUTSIDE sc — a scope the
// caller can neither list nor revoke (another branch's link, or an
// all-branches link seen by a branch caller). Existence only: no
// count, expiry, scope, public id or hash leaves this function, so
// the profile can warn "another live link exists, revoking it needs
// branches.cross" without leaking anything about that link. A
// cross-branch caller has no outside scope and always gets false.
func (s *Store) HasOtherScopeLivePortalToken(ctx context.Context, customerID int64, sc BranchScope) (bool, error) {
	if sc.CrossBranch {
		return false, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT expires_at FROM portal_tokens
		  WHERE customer_id = ? AND revoked_at IS NULL
		    AND (branch_id IS NULL OR branch_id != ?)`,
		customerID, sc.BranchID,
	)
	if err != nil {
		return false, fmt.Errorf("check other-scope portal tokens: %w", err)
	}
	defer rows.Close()
	now := time.Now().UTC()
	for rows.Next() {
		var expiresAt string
		if err := rows.Scan(&expiresAt); err != nil {
			return false, fmt.Errorf("scan other-scope portal token: %w", err)
		}
		// Same expiry rule as ListPortalTokens: parsed, never
		// string-compared; unparseable fails closed (not live).
		if exp, err := time.Parse(time.RFC3339Nano, expiresAt); err == nil && now.Before(exp) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("check other-scope portal tokens: %w", err)
	}
	return false, nil
}

// PortalTokenByHash resolves a presented token's hash to its row and
// customer, whatever state the row is in (live, expired, revoked) —
// portal.Verify in the handler decides, and every failure renders
// the same generic 404. An unknown hash is ErrPortalTokenNotFound.
func (s *Store) PortalTokenByHash(ctx context.Context, tokenHash string) (PortalToken, Customer, error) {
	var tok PortalToken
	var cust Customer
	var branchID sql.NullInt64
	var revokedAt, lastUsedAt sql.NullString
	var balance int64
	err := s.db.QueryRowContext(ctx,
		`SELECT t.id, t.public_id, t.customer_id, t.token_hash, t.purpose, t.branch_id,
		        t.expires_at, t.revoked_at, t.last_used_at, t.created_by, t.created_at,
		        c.id, c.public_id, c.name, c.phone, c.balance, c.created_at
		   FROM portal_tokens t JOIN customers c ON c.id = t.customer_id
		  WHERE t.token_hash = ?`, tokenHash,
	).Scan(&tok.ID, &tok.PublicID, &tok.CustomerID, &tok.TokenHash, &tok.Purpose, &branchID,
		&tok.ExpiresAt, &revokedAt, &lastUsedAt, &tok.CreatedBy, &tok.CreatedAt,
		&cust.ID, &cust.PublicID, &cust.Name, &cust.Phone, &balance, &cust.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PortalToken{}, Customer{}, ErrPortalTokenNotFound
	}
	if err != nil {
		return PortalToken{}, Customer{}, fmt.Errorf("look up portal token: %w", err)
	}
	tok.BranchID = branchID.Int64
	tok.RevokedAt = revokedAt.String
	tok.LastUsedAt = lastUsedAt.String
	cust.Balance = money.Piaster(balance)
	return tok, cust, nil
}

// portalTouchThrottle bounds last_used_at writes to one per token
// per hour: the portal is unauthenticated, so an unthrottled touch
// would let anyone holding (or replaying) a live link force a DB
// write per request. An hour's granularity is all the bookkeeping
// needs.
const portalTouchThrottle = time.Hour

// TouchPortalToken records a successful portal visit, at most once
// per portalTouchThrottle: a stamp younger than that (or in the
// future, clock skew) is left untouched. Best-effort by contract:
// the handler logs a failure and still renders — a bookkeeping write
// must never lock the customer out.
//
// One conditional UPDATE, never SELECT-then-UPDATE: the predicate is
// re-evaluated under SQLite's write lock, so a concurrent burst on a
// stale stamp produces exactly one write — the winner refreshes the
// stamp and every loser then matches no row. julianday() parses the
// stored RFC3339Nano stamp (never string-compared: its variable
// fractional digits do not sort lexicographically) and yields NULL
// for a NULL or unparseable stamp, both of which refresh, replacing
// the stamp with a well-formed one. A missing row (deleted between
// verify and touch) matches nothing and is a silent no-op.
func (s *Store) TouchPortalToken(ctx context.Context, tokenID int64) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	throttle := fmt.Sprintf("-%d seconds", int64(portalTouchThrottle/time.Second))
	if _, err := s.db.ExecContext(ctx,
		`UPDATE portal_tokens SET last_used_at = ?
		  WHERE id = ?
		    AND (julianday(last_used_at) IS NULL
		         OR julianday(last_used_at) <= julianday(?, ?))`,
		now, tokenID, now, throttle,
	); err != nil {
		return fmt.Errorf("touch portal token: %w", err)
	}
	return nil
}

func scanPortalToken(rows *sql.Rows) (PortalToken, error) {
	var tok PortalToken
	var branchID sql.NullInt64
	var revokedAt, lastUsedAt sql.NullString
	if err := rows.Scan(&tok.ID, &tok.PublicID, &tok.CustomerID, &tok.Purpose,
		&branchID, &tok.ExpiresAt, &revokedAt, &lastUsedAt, &tok.CreatedBy,
		&tok.CreatedAt); err != nil {
		return PortalToken{}, fmt.Errorf("scan portal token: %w", err)
	}
	tok.BranchID = branchID.Int64
	tok.RevokedAt = revokedAt.String
	tok.LastUsedAt = lastUsedAt.String
	return tok, nil
}

// PortalInvoice is one finalised invoice with its recomputed totals
// (gross - discount = Subtotal/net, + VAT on the net, int64 piasters
// — the InvoiceTotals rule) and its
// payment state (Task F4): Paid = SUM(payments), Balance = Grand -
// Paid, PayStatus derived. The customer's own invoices only — the
// queries below filter by customer_id, so no other customer's
// balance can ever render here.
type PortalInvoice struct {
	Invoice
	Gross     money.Piaster // before discount
	Discount  money.Piaster // derived amount; DiscountPct is on Invoice
	Subtotal  money.Piaster // net after discount, before VAT
	VAT       money.Piaster
	Fee       money.Piaster // stored POS surcharge (migration 042), 0 normally
	Grand     money.Piaster
	GrandBase money.Piaster // grand converted to base (migration 052)
	Paid      money.Piaster
	Balance   money.Piaster
	PayStatus string
}

// PortalJob is one in-production order: stage display name, due date
// and its invoice number. No money, no assignee, no branch internals.
// PublicID + CanonicalStage/StageColour carry the live row (Task
// F10): the same data-order-id / stage-badge shape the tracking page
// renders, so the shared live.js client can re-render the cell.
type PortalJob struct {
	PublicID       string
	Stage          string
	CanonicalStage string
	StageColour    string
	DueDate        string
	InvoiceNumber  string
	Ready          bool
	CreatedAt      string
}

// PortalData is everything the portal page renders for one customer.
type PortalData struct {
	Quotes   []Quotation
	Invoices []PortalInvoice
	Jobs     []PortalJob
}

// portalBranchClause is the branch filter for portal queries:
// branchID 0 (all-branches token) adds nothing; otherwise the
// aliased branch_id must equal it.
func portalBranchClause(alias string, branchID int64) (string, []any) {
	if branchID <= 0 {
		return "", nil
	}
	return " AND " + alias + ".branch_id = ?", []any{branchID}
}

// PortalDataFor loads the customer's quotes, finalised invoices and
// in-production jobs under the token's branch scope. Proofs load
// separately via PortalProofs (Task F2).
func (s *Store) PortalDataFor(ctx context.Context, customerID, branchID int64) (PortalData, error) {
	var data PortalData

	// Quotes: the customer's own, newest first. Expiry stays computed
	// (Quotation.DisplayStatus), never stored.
	clause, args := portalBranchClause("q", branchID)
	rows, err := s.db.QueryContext(ctx,
		`SELECT q.id, q.public_id, q.number, q.customer_id, q.customer_name,
		        q.total, q.valid_until, q.status, q.branch_id, q.created_by, q.created_at
		   FROM quotations q WHERE q.customer_id = ?`+clause+` ORDER BY q.id DESC`,
		append([]any{customerID}, args...)...,
	)
	if err != nil {
		return PortalData{}, fmt.Errorf("portal quotes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var q Quotation
		var custID sql.NullInt64
		var total int64
		if err := rows.Scan(&q.ID, &q.PublicID, &q.Number, &custID, &q.CustomerName,
			&total, &q.ValidUntil, &q.Status, &q.BranchID, &q.CreatedBy, &q.CreatedAt); err != nil {
			return PortalData{}, fmt.Errorf("scan portal quote: %w", err)
		}
		q.CustomerID = custID.Int64
		q.Total = money.Piaster(total)
		data.Quotes = append(data.Quotes, q)
	}
	if err := rows.Err(); err != nil {
		return PortalData{}, fmt.Errorf("portal quotes: %w", err)
	}
	rows.Close()

	// Invoices: finalised only, totals recomputed from stored lines.
	clause, args = portalBranchClause("i", branchID)
	rows, err = s.db.QueryContext(ctx,
		`SELECT i.id, i.public_id, i.number, i.customer_id, i.status,
		        i.created_by, i.created_at, i.branch_id, i.discount_pct, i.fee_amount, i.vat_bps, i.currency_code, i.exchange_rate_micro,
		        COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines
		                   WHERE invoice_id = i.id), 0),
		        `+invoicePaidExpr+`
		   FROM invoices i
		  WHERE i.customer_id = ? AND i.status = ?`+clause+` ORDER BY i.id DESC`,
		append([]any{customerID, InvoiceStatusFinalised}, args...)...,
	)
	if err != nil {
		return PortalData{}, fmt.Errorf("portal invoices: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		inv, err := scanPortalInvoice(rows)
		if err != nil {
			return PortalData{}, err
		}
		data.Invoices = append(data.Invoices, inv)
	}
	if err := rows.Err(); err != nil {
		return PortalData{}, fmt.Errorf("portal invoices: %w", err)
	}
	rows.Close()

	// Jobs: orders on the customer's invoices, still in production
	// (stage is not تم التسليم), soonest due first.
	clause, args = portalBranchClause("o", branchID)
	rows, err = s.db.QueryContext(ctx,
		`SELECT o.public_id, st.name, st.colour, o.stage_id,
		        COALESCE(o.due_date, ''),
		        COALESCE(i.number, ''), o.ready_for_delivery, o.created_at
		   FROM orders o
		   JOIN stages st ON st.id = o.stage_id
		   JOIN invoices i ON i.id = o.invoice_id
		  WHERE i.customer_id = ? AND o.stage_id != ?`+clause+`
		  ORDER BY o.due_date IS NULL, o.due_date, o.id`,
		append([]any{customerID, deliveredStageID()}, args...)...,
	)
	if err != nil {
		return PortalData{}, fmt.Errorf("portal jobs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var job PortalJob
		var ready int
		var stageID int64
		if err := rows.Scan(&job.PublicID, &job.Stage, &job.StageColour,
			&stageID, &job.DueDate,
			&job.InvoiceNumber, &ready, &job.CreatedAt); err != nil {
			return PortalData{}, fmt.Errorf("scan portal job: %w", err)
		}
		job.Ready = ready != 0
		if canonical, ok := canonicalStageName(stageID); ok {
			job.CanonicalStage = canonical
		}
		data.Jobs = append(data.Jobs, job)
	}
	if err := rows.Err(); err != nil {
		return PortalData{}, fmt.Errorf("portal jobs: %w", err)
	}
	return data, nil
}

// PortalOrderStatus is one order's current stage for the live portal
// surface (Task F10): the SSE subscription gate and the status
// fragment both read it. Stage only — no money, no assignee.
type PortalOrderStatus struct {
	Stage          string
	CanonicalStage string
	StageColour    string
	Ready          bool
}

// PortalOrderStatus returns the stage of ONE of the customer's own
// orders under the token's branch scope, or sql.ErrNoRows when the
// order is unknown, another customer's, or outside the branch scope —
// indistinguishable, so the handler's generic 404 leaks nothing.
// Unlike PortalDataFor's jobs it does not hide delivered orders: a
// portal page open while the job is delivered must still re-render
// تم التسليم live (the row leaves the list on the next page load).
func (s *Store) PortalOrderStatus(ctx context.Context, customerID, branchID int64, publicID string) (PortalOrderStatus, error) {
	clause, args := portalBranchClause("o", branchID)
	var status PortalOrderStatus
	var ready int
	var stageID int64
	err := s.db.QueryRowContext(ctx,
		`SELECT st.name, st.colour, o.stage_id, o.ready_for_delivery
		   FROM orders o
		   JOIN stages st ON st.id = o.stage_id
		   JOIN invoices i ON i.id = o.invoice_id
		  WHERE o.public_id = ? AND i.customer_id = ?`+clause,
		append([]any{publicID, customerID}, args...)...,
	).Scan(&status.Stage, &status.StageColour, &stageID, &ready)
	if err == nil {
		status.Ready = ready != 0
		if canonical, ok := canonicalStageName(stageID); ok {
			status.CanonicalStage = canonical
		}
	}
	return status, err
}

func scanPortalInvoice(rows *sql.Rows) (PortalInvoice, error) {
	var inv PortalInvoice
	var number sql.NullString
	var custID sql.NullInt64
	var subtotal, paid int64
	if err := rows.Scan(&inv.ID, &inv.PublicID, &number, &custID, &inv.Status,
		&inv.CreatedBy, &inv.CreatedAt, &inv.BranchID, &inv.DiscountPct, &inv.FeeAmount, &inv.VATBps, &inv.CurrencyCode, &inv.ExchangeRateMicro, &subtotal, &paid); err != nil {
		return PortalInvoice{}, fmt.Errorf("scan portal invoice: %w", err)
	}
	fillPortalInvoiceTotals(&inv, number, custID, subtotal, paid)
	return inv, nil
}

// PortalLine is one invoice line as the customer sees it: label, qty,
// unit price and the server-computed line total (qty × unit_price,
// never the stored line_total column).
type PortalLine struct {
	Label     string
	Qty       int
	UnitPrice money.Piaster
	Total     money.Piaster
}

// PortalInvoiceDetail loads one finalised invoice of the customer
// (branch-scoped) with its lines. A foreign, draft, out-of-branch or
// unknown invoice is ErrInvoiceNotFound — indistinguishable, so the
// handler's generic 404 leaks nothing.
func (s *Store) PortalInvoiceDetail(ctx context.Context, customerID, branchID int64, publicID string) (PortalInvoice, []PortalLine, error) {
	clause, args := portalBranchClause("i", branchID)
	var inv PortalInvoice
	var number sql.NullString
	var custID sql.NullInt64
	var subtotal, paid int64
	err := s.db.QueryRowContext(ctx,
		`SELECT i.id, i.public_id, i.number, i.customer_id, i.status,
		        i.created_by, i.created_at, i.branch_id, i.discount_pct, i.fee_amount, i.vat_bps, i.currency_code, i.exchange_rate_micro,
		        COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines
		                   WHERE invoice_id = i.id), 0),
		        `+invoicePaidExpr+`
		   FROM invoices i
		  WHERE i.public_id = ? AND i.customer_id = ? AND i.status = ?`+clause,
		append([]any{publicID, customerID, InvoiceStatusFinalised}, args...)...,
	).Scan(&inv.ID, &inv.PublicID, &number, &custID, &inv.Status,
		&inv.CreatedBy, &inv.CreatedAt, &inv.BranchID, &inv.DiscountPct, &inv.FeeAmount, &inv.VATBps, &inv.CurrencyCode, &inv.ExchangeRateMicro, &subtotal, &paid)
	if errors.Is(err, sql.ErrNoRows) {
		return PortalInvoice{}, nil, ErrInvoiceNotFound
	}
	if err != nil {
		return PortalInvoice{}, nil, fmt.Errorf("portal invoice detail: %w", err)
	}
	fillPortalInvoiceTotals(&inv, number, custID, subtotal, paid)

	rows, err := s.db.QueryContext(ctx,
		`SELECT label, qty, unit_price FROM invoice_lines
		  WHERE invoice_id = ? ORDER BY id`, inv.ID,
	)
	if err != nil {
		return PortalInvoice{}, nil, fmt.Errorf("portal invoice lines: %w", err)
	}
	defer rows.Close()
	var lines []PortalLine
	for rows.Next() {
		var line PortalLine
		var unit int64
		if err := rows.Scan(&line.Label, &line.Qty, &unit); err != nil {
			return PortalInvoice{}, nil, fmt.Errorf("scan portal invoice line: %w", err)
		}
		line.UnitPrice = money.Piaster(unit)
		line.Total = money.Piaster(int64(line.Qty) * unit)
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return PortalInvoice{}, nil, fmt.Errorf("portal invoice lines: %w", err)
	}
	return inv, lines, nil
}

// fillPortalInvoiceTotals derives a PortalInvoice's money fields
// from its stored-line subtotal and payments sum (InvoiceTotals +
// Task F4 balance rules).
func fillPortalInvoiceTotals(inv *PortalInvoice, number sql.NullString, custID sql.NullInt64, subtotal, paid int64) {
	inv.Number = number.String
	inv.CustomerID = custID.Int64
	totals := TotalsWithFeeVAT(money.Piaster(subtotal), inv.DiscountPct, inv.FeeAmount, inv.VATBps)
	inv.Gross = totals.Gross
	inv.Discount = totals.Discount
	inv.Subtotal = totals.Net
	inv.VAT = totals.VAT
	inv.Fee = totals.Fee
	inv.Grand = totals.Grand
	// Paid/Balance are BASE minor units (payments.amount); pay
	// status compares against the base-converted grand.
	inv.GrandBase = money.ConvertMinor(totals.Grand, inv.ExchangeRateMicro)
	inv.Paid = money.Piaster(paid)
	inv.Balance = inv.GrandBase - inv.Paid
	inv.PayStatus = PayStatus(inv.Paid, inv.GrandBase)
}
