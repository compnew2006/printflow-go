package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"printflow-go/internal/money"
)

// Treasury (Stage 5, Task 25): wallets and their movements. Money is
// int64 piasters and a wallet's balance is ALWAYS computed —
// opening_balance + SUM(in) - SUM(out) — never a stored column, so it
// cannot drift from the ledger. Both tables carry branch_id (MT7); a
// movement inherits its branch from its wallet.
//
// Invoice payments (Task F4) record the payment row and call
// AddMovementTx with kind 'in' inside the SAME transaction, so the
// wallet ledger and the payment commit or roll back together.

// ErrWalletNotFound is returned when a wallet id / public id does not
// exist. The message is the Arabic user-facing refusal.
var ErrWalletNotFound = errors.New("المحفظة غير موجودة")

// ErrInsufficientWalletBalance is returned when an expense paid from a
// wallet exceeds the wallet's computed balance. Nothing is stored.
var ErrInsufficientWalletBalance = errors.New("رصيد المحفظة مش كافي للمصروف ده")

// Movement kinds. Amount is always positive; direction is the kind.
const (
	MovementIn  = "in"
	MovementOut = "out"
)

// Wallet is one treasury wallet (cash box, bank account, e-wallet…).
// Balance is the computed balance, filled by ListWallets /
// WalletByPublicID; it is never stored. OpeningBalance is the balance
// the wallet started with, before any movement.
type Wallet struct {
	ID             int64
	PublicID       string
	Name           string
	Kind           string
	OpeningBalance money.Piaster
	Balance        money.Piaster // computed: opening + in - out
	BranchID       int64
	CreatedAt      string
	// ActorID is create-input only: who creates the wallet, for the
	// in-transaction activity log. 0 skips the log row.
	ActorID int64
}

// Movement is one ledger entry against a wallet. BranchID is inherited
// from the wallet at insert time. WalletName is filled by
// ListMovements for display only.
type Movement struct {
	ID         int64
	WalletID   int64
	WalletName string
	Kind       string // MovementIn or MovementOut
	Amount     money.Piaster
	Label      string
	BranchID   int64
	CreatedAt  string
	CreatedBy  int64
	// TransferID links the paired out/in rows of a wallet
	// transfer (migration 053); '' for ordinary movements.
	TransferID string
}

// walletBalanceExpr is the computed-balance SQL for a wallets row
// aliased w. It is the ONLY balance definition in the codebase.
const walletBalanceExpr = `w.opening_balance + COALESCE((
	SELECT SUM(CASE m.kind WHEN 'in' THEN m.amount ELSE -m.amount END)
	FROM movements m WHERE m.wallet_id = w.id), 0)`

// AddWallet inserts one wallet. Name and kind must be non-empty after
// trimming and the opening balance must not be negative. A BranchID
// <= 0 defaults to the default branch (1), matching the column
// default.
func (s *Store) AddWallet(ctx context.Context, w Wallet) (Wallet, error) {
	w.Name = strings.TrimSpace(w.Name)
	if w.Name == "" {
		return Wallet{}, validationErrorf("اسم المحفظة مطلوب")
	}
	w.Kind = strings.TrimSpace(w.Kind)
	if w.Kind == "" {
		return Wallet{}, validationErrorf("نوع المحفظة مطلوب")
	}
	if w.OpeningBalance < 0 {
		return Wallet{}, validationErrorf("الرصيد الافتتاحي ما ينفعش يكون بالسالب")
	}
	if w.BranchID <= 0 {
		w.BranchID = 1
	}
	publicID, err := newPublicID()
	if err != nil {
		return Wallet{}, fmt.Errorf("generate wallet public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Wallet{}, fmt.Errorf("begin add wallet: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO wallets (public_id, name, kind, opening_balance, branch_id)
		 VALUES (?, ?, ?, ?, ?)`,
		publicID, w.Name, w.Kind, int64(w.OpeningBalance), w.BranchID,
	)
	if err != nil {
		return Wallet{}, fmt.Errorf("insert wallet: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Wallet{}, fmt.Errorf("wallet row id: %w", err)
	}
	w.ID = id
	w.PublicID = publicID
	w.Balance = w.OpeningBalance
	if err := tx.QueryRowContext(ctx,
		"SELECT created_at FROM wallets WHERE id = ?", id,
	).Scan(&w.CreatedAt); err != nil {
		return Wallet{}, fmt.Errorf("read wallet created_at: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, w.ActorID, "wallet.create", "wallet", publicID, w.BranchID); err != nil {
		return Wallet{}, err
	}
	if err := tx.Commit(); err != nil {
		return Wallet{}, fmt.Errorf("commit add wallet: %w", err)
	}
	return w, nil
}

// ListWallets returns the wallets visible under sc (the session branch
// only, or every branch for a branches.cross scope) in id order, each
// with its computed balance, plus the total of those balances.
func (s *Store) ListWallets(ctx context.Context, sc BranchScope) ([]Wallet, money.Piaster, error) {
	query := `SELECT w.id, w.public_id, w.name, w.kind, w.opening_balance,
		` + walletBalanceExpr + `, w.branch_id, w.created_at
		FROM wallets w`
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " WHERE w." + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY w.id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list wallets: %w", err)
	}
	defer rows.Close()
	var wallets []Wallet
	var total money.Piaster
	for rows.Next() {
		var w Wallet
		var opening, balance int64
		if err := rows.Scan(&w.ID, &w.PublicID, &w.Name, &w.Kind, &opening,
			&balance, &w.BranchID, &w.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("scan wallet: %w", err)
		}
		w.OpeningBalance = money.Piaster(opening)
		w.Balance = money.Piaster(balance)
		total += w.Balance
		wallets = append(wallets, w)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list wallets: %w", err)
	}
	return wallets, total, nil
}

// WalletByPublicID resolves a wallet by its public id (the only id
// forms ever carry), with its computed balance. An unknown public id
// is ErrWalletNotFound.
func (s *Store) WalletByPublicID(ctx context.Context, publicID string) (Wallet, error) {
	var w Wallet
	var opening, balance int64
	err := s.db.QueryRowContext(ctx,
		`SELECT w.id, w.public_id, w.name, w.kind, w.opening_balance,
			`+walletBalanceExpr+`, w.branch_id, w.created_at
		 FROM wallets w WHERE w.public_id = ?`, publicID,
	).Scan(&w.ID, &w.PublicID, &w.Name, &w.Kind, &opening, &balance, &w.BranchID, &w.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Wallet{}, ErrWalletNotFound
	}
	if err != nil {
		return Wallet{}, fmt.Errorf("wallet by public id: %w", err)
	}
	w.OpeningBalance = money.Piaster(opening)
	w.Balance = money.Piaster(balance)
	return w, nil
}

// WalletBalance returns the wallet's computed balance
// (opening + in - out). An unknown wallet is ErrWalletNotFound.
func (s *Store) WalletBalance(ctx context.Context, walletID int64) (money.Piaster, error) {
	var balance int64
	err := s.db.QueryRowContext(ctx,
		"SELECT "+walletBalanceExpr+" FROM wallets w WHERE w.id = ?", walletID,
	).Scan(&balance)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrWalletNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("wallet balance: %w", err)
	}
	return money.Piaster(balance), nil
}

// validateMovement applies the movement rules shared by every insert
// path: kind in/out, amount > 0, non-blank label (trimmed in place).
func validateMovement(m *Movement) error {
	if m.Kind != MovementIn && m.Kind != MovementOut {
		return validationErrorf("نوع الحركة لازم يكون داخل أو خارج")
	}
	if m.Amount <= 0 {
		return validationErrorf("مبلغ الحركة لازم يكون أكبر من صفر")
	}
	m.Label = strings.TrimSpace(m.Label)
	if m.Label == "" {
		return validationErrorf("وصف الحركة مطلوب")
	}
	return nil
}

// AddMovement records one movement against a wallet in its own
// transaction. The movement inherits the wallet's branch. A manual
// 'out' movement is not balance-checked (it may record an overdraft
// or a correction); the sufficient-balance rule applies to expenses
// (AddExpense), where the brief puts it.
func (s *Store) AddMovement(ctx context.Context, walletID int64, m Movement) (Movement, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Movement{}, fmt.Errorf("begin add movement: %w", err)
	}
	defer tx.Rollback()
	m, err = addMovementTx(ctx, tx, walletID, m)
	if err != nil {
		return Movement{}, err
	}
	// Movements have no public id of their own; the wallet's is the
	// record the movement belongs to (same fields the handler used to
	// log after the commit). AddMovementTx deliberately does NOT log:
	// its caller owns the transaction and its audit row.
	if m.CreatedBy > 0 {
		var walletPublicID string
		if err := tx.QueryRowContext(ctx,
			"SELECT public_id FROM wallets WHERE id = ?", walletID,
		).Scan(&walletPublicID); err != nil {
			return Movement{}, fmt.Errorf("movement wallet public id: %w", err)
		}
		if err := s.LogTx(ctx, tx, m.CreatedBy, "treasury.movement.create", "wallet", walletPublicID, m.BranchID); err != nil {
			return Movement{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Movement{}, fmt.Errorf("commit add movement: %w", err)
	}
	return m, nil
}

// AddMovementTx records one movement inside the caller's transaction —
// the hook the invoice-payment flow (Task F4) uses to write its 'in'
// movement atomically with the payment row. The wallet must exist
// (ErrWalletNotFound); the movement inherits the wallet's branch.
func (s *Store) AddMovementTx(ctx context.Context, tx *sql.Tx, walletID int64, m Movement) (Movement, error) {
	return addMovementTx(ctx, tx, walletID, m)
}

func addMovementTx(ctx context.Context, tx *sql.Tx, walletID int64, m Movement) (Movement, error) {
	if err := validateMovement(&m); err != nil {
		return Movement{}, err
	}
	var branchID int64
	err := tx.QueryRowContext(ctx,
		"SELECT branch_id FROM wallets WHERE id = ?", walletID,
	).Scan(&branchID)
	if errors.Is(err, sql.ErrNoRows) {
		return Movement{}, ErrWalletNotFound
	}
	if err != nil {
		return Movement{}, fmt.Errorf("movement wallet lookup: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_by)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		walletID, m.Kind, int64(m.Amount), m.Label, branchID, m.CreatedBy,
	)
	if err != nil {
		return Movement{}, fmt.Errorf("insert movement: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Movement{}, fmt.Errorf("movement row id: %w", err)
	}
	m.ID = id
	m.WalletID = walletID
	m.BranchID = branchID
	if err := tx.QueryRowContext(ctx,
		"SELECT created_at FROM movements WHERE id = ?", id,
	).Scan(&m.CreatedAt); err != nil {
		return Movement{}, fmt.Errorf("read movement created_at: %w", err)
	}
	return m, nil
}

// ListMovements returns one page of the movements visible under sc
// (the session branch only, or every branch for a branches.cross
// scope), newest first, plus the total count under the same scope. A
// limit <= 0 falls back to 100 and a negative offset is treated as 0.
func (s *Store) ListMovements(ctx context.Context, sc BranchScope, limit, offset int) ([]Movement, int, error) {
	return s.SearchMovements(ctx, sc, "", limit, offset)
}

// SearchMovements is ListMovements filtered by q (movement label OR
// wallet name contains q, LIKE-escaped like SearchCustomers). The
// branch scope still applies first — search never widens it.
func (s *Store) SearchMovements(ctx context.Context, sc BranchScope, q string, limit, offset int) ([]Movement, int, error) {
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	where := ""
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		where = " WHERE movements." + clause
		args = append(args, cargs...)
	}
	pattern := "%" + escapeLike(strings.TrimSpace(q)) + "%"
	search := `(movements.label LIKE ? ESCAPE '\' OR wallets.name LIKE ? ESCAPE '\')`
	if where == "" {
		where = " WHERE " + search
	} else {
		where += " AND " + search
	}
	args = append(args, pattern, pattern)
	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM movements JOIN wallets ON wallets.id = movements.wallet_id"+where, args...,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count movements: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT movements.id, movements.wallet_id, wallets.name, movements.kind,
			movements.amount, movements.label, movements.branch_id,
			movements.created_at, movements.created_by, COALESCE(movements.transfer_id, '')
		 FROM movements JOIN wallets ON wallets.id = movements.wallet_id`+
			where+` ORDER BY movements.id DESC LIMIT ? OFFSET ?`,
		append(args, limit, offset)...,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list movements: %w", err)
	}
	defer rows.Close()
	var movements []Movement
	for rows.Next() {
		var m Movement
		var amount int64
		if err := rows.Scan(&m.ID, &m.WalletID, &m.WalletName, &m.Kind,
			&amount, &m.Label, &m.BranchID, &m.CreatedAt, &m.CreatedBy, &m.TransferID); err != nil {
			return nil, 0, fmt.Errorf("scan movement: %w", err)
		}
		m.Amount = money.Piaster(amount)
		movements = append(movements, m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list movements: %w", err)
	}
	return movements, total, nil
}

// WalletTransfer is the TransferWallet input.
type WalletTransfer struct {
	FromWalletID int64
	ToWalletID   int64
	Amount       money.Piaster
	Label        string // optional; a default naming both wallets is used
	CreatedBy    int64
}

// WalletTransferResult identifies the paired movements.
type WalletTransferResult struct {
	TransferID    string
	OutMovementID int64
	InMovementID  int64
}

// TransferWallet moves amount between two wallets atomically
// (EgyPrint gap audit 2026-12-14): a guarded 'out' on the source
// (computed balance must cover it — ErrInsufficientWalletBalance,
// nothing written) and the matching 'in' on the target, both
// carrying one shared transfer_id, in ONE transaction. Same-wallet
// and non-positive amounts are ErrValidation; an unknown wallet on
// either side is ErrWalletNotFound. Each movement inherits its own
// wallet's branch, so a cross-branch transfer is visible in both.
func (s *Store) TransferWallet(ctx context.Context, tr WalletTransfer) (WalletTransferResult, error) {
	if tr.Amount <= 0 {
		return WalletTransferResult{}, validationErrorf("مبلغ التحويل لازم يكون أكبر من صفر")
	}
	if tr.FromWalletID == tr.ToWalletID {
		return WalletTransferResult{}, validationErrorf("ما ينفعش تحوّل لنفس المحفظة — اختار محفظة تانية")
	}
	tr.Label = strings.TrimSpace(tr.Label)
	transferID, err := newPublicID()
	if err != nil {
		return WalletTransferResult{}, fmt.Errorf("generate transfer id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WalletTransferResult{}, fmt.Errorf("begin wallet transfer: %w", err)
	}
	defer tx.Rollback()
	// Resolve both wallets first (names for the default label,
	// branch for the 'in' row) so an unknown target refuses
	// before any movement is written.
	var fromName, toName string
	var toBranchID int64
	err = tx.QueryRowContext(ctx, `SELECT name FROM wallets WHERE id = ?`, tr.FromWalletID).Scan(&fromName)
	if errors.Is(err, sql.ErrNoRows) {
		return WalletTransferResult{}, ErrWalletNotFound
	}
	if err != nil {
		return WalletTransferResult{}, fmt.Errorf("transfer source lookup: %w", err)
	}
	err = tx.QueryRowContext(ctx, `SELECT name, branch_id FROM wallets WHERE id = ?`, tr.ToWalletID).Scan(&toName, &toBranchID)
	if errors.Is(err, sql.ErrNoRows) {
		return WalletTransferResult{}, ErrWalletNotFound
	}
	if err != nil {
		return WalletTransferResult{}, fmt.Errorf("transfer target lookup: %w", err)
	}
	label := tr.Label
	if label == "" {
		label = "تحويل من " + fromName + " إلى " + toName
	}
	if err := guardedWalletOutTransferTx(ctx, tx, tr.FromWalletID, tr.Amount, label, tr.CreatedBy, transferID); err != nil {
		return WalletTransferResult{}, err
	}
	var outID int64
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM movements WHERE transfer_id = ? AND kind = 'out'`, transferID).Scan(&outID); err != nil {
		return WalletTransferResult{}, fmt.Errorf("read transfer out movement: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_by, transfer_id)
		 VALUES (?, 'in', ?, ?, ?, ?, ?)`,
		tr.ToWalletID, int64(tr.Amount), label, toBranchID, tr.CreatedBy, transferID)
	if err != nil {
		return WalletTransferResult{}, fmt.Errorf("insert transfer in movement: %w", err)
	}
	inID, err := res.LastInsertId()
	if err != nil {
		return WalletTransferResult{}, fmt.Errorf("transfer in movement id: %w", err)
	}
	if tr.CreatedBy > 0 {
		var fromPublicID string
		if err := tx.QueryRowContext(ctx,
			`SELECT public_id FROM wallets WHERE id = ?`, tr.FromWalletID).Scan(&fromPublicID); err != nil {
			return WalletTransferResult{}, fmt.Errorf("transfer source public id: %w", err)
		}
		var fromBranchID int64
		if err := tx.QueryRowContext(ctx,
			`SELECT branch_id FROM wallets WHERE id = ?`, tr.FromWalletID).Scan(&fromBranchID); err != nil {
			return WalletTransferResult{}, fmt.Errorf("transfer source branch: %w", err)
		}
		if err := s.LogTx(ctx, tx, tr.CreatedBy, "treasury.transfer", "wallet", fromPublicID, fromBranchID); err != nil {
			return WalletTransferResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return WalletTransferResult{}, fmt.Errorf("commit wallet transfer: %w", err)
	}
	return WalletTransferResult{TransferID: transferID, OutMovementID: outID, InMovementID: inID}, nil
}
