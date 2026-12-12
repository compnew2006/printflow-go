package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"printflow-go/internal/money"
)

// Expense is one recorded expense. Amount is int64 piasters and always
// positive (the direction is in the row itself, not the sign).
//
// There is deliberately NO branch_id (MT7 delta): an expense inherits
// its branch from its wallet. WalletID is 0 until Task 25 lands the
// wallets table — expenses.wallet_id has no FK yet and stays NULL, and
// no wallet-existence or sufficient-balance check is faked here; Task
// 25 wires both plus the wallet movement in one transaction.
type Expense struct {
	ID        int64
	PublicID  string
	Label     string
	Amount    money.Piaster
	WalletID  int64 // 0 = none yet (wallets land in Task 25)
	SpentAt   string
	CreatedBy int64
	CreatedAt string
}

// AddExpense inserts one expense, refusing a blank label and an amount
// <= 0 with Arabic errors. An empty SpentAt defaults to now (the
// column default). WalletID <= 0 is stored as NULL.
func (s *Store) AddExpense(ctx context.Context, e Expense) (Expense, error) {
	e.Label = strings.TrimSpace(e.Label)
	if e.Label == "" {
		return Expense{}, fmt.Errorf("وصف المصروف مطلوب")
	}
	if e.Amount <= 0 {
		return Expense{}, fmt.Errorf("مبلغ المصروف لازم يكون أكبر من صفر")
	}
	publicID, err := newPublicID()
	if err != nil {
		return Expense{}, fmt.Errorf("generate expense public id: %w", err)
	}
	var walletID sql.NullInt64
	if e.WalletID > 0 {
		walletID = sql.NullInt64{Int64: e.WalletID, Valid: true}
	}
	var res sql.Result
	if strings.TrimSpace(e.SpentAt) == "" {
		res, err = s.db.ExecContext(ctx,
			`INSERT INTO expenses (public_id, label, amount, wallet_id, created_by)
			 VALUES (?, ?, ?, ?, ?)`,
			publicID, e.Label, int64(e.Amount), walletID, e.CreatedBy,
		)
	} else {
		res, err = s.db.ExecContext(ctx,
			`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at, created_by)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			publicID, e.Label, int64(e.Amount), walletID, e.SpentAt, e.CreatedBy,
		)
	}
	if err != nil {
		return Expense{}, fmt.Errorf("insert expense: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Expense{}, fmt.Errorf("expense row id: %w", err)
	}
	e.ID = id
	e.PublicID = publicID
	if e.WalletID < 0 {
		e.WalletID = 0
	}
	if err := s.db.QueryRowContext(ctx,
		"SELECT spent_at, created_at FROM expenses WHERE id = ?", id,
	).Scan(&e.SpentAt, &e.CreatedAt); err != nil {
		return Expense{}, fmt.Errorf("read expense timestamps: %w", err)
	}
	return e, nil
}

// ListExpenses returns one page of expenses, newest first, the total
// number of expenses (independent of the page), and the total amount
// across ALL expenses in piasters. A limit <= 0 falls back to 20 and a
// negative offset is treated as 0.
func (s *Store) ListExpenses(ctx context.Context, limit, offset int) ([]Expense, int, money.Piaster, error) {
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	var total int
	var sum int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*), COALESCE(SUM(amount), 0) FROM expenses",
	).Scan(&total, &sum); err != nil {
		return nil, 0, 0, fmt.Errorf("count expenses: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, label, amount, wallet_id, spent_at, created_by, created_at
		 FROM expenses ORDER BY id DESC LIMIT ? OFFSET ?`, limit, offset,
	)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("list expenses: %w", err)
	}
	defer rows.Close()
	var expenses []Expense
	for rows.Next() {
		var e Expense
		var amount int64
		var walletID sql.NullInt64
		if err := rows.Scan(&e.ID, &e.PublicID, &e.Label, &amount, &walletID,
			&e.SpentAt, &e.CreatedBy, &e.CreatedAt); err != nil {
			return nil, 0, 0, fmt.Errorf("scan expense: %w", err)
		}
		e.Amount = money.Piaster(amount)
		e.WalletID = walletID.Int64
		expenses = append(expenses, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, fmt.Errorf("list expenses: %w", err)
	}
	return expenses, total, money.Piaster(sum), nil
}
