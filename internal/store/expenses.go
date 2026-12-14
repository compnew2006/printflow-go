package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"printflow-go/internal/money"
)

// Expense is one recorded expense. Amount is int64 piasters and always
// positive (the direction is in the row itself, not the sign).
//
// Branch attribution (MT7, extended by migration 048): a wallet
// expense inherits its wallet's branch; an expense whose source
// knows its branch but records no wallet movement (a recurring-
// obligation payment) carries branch_id explicitly; a wallet-less
// expense with branch_id NULL is tenant-level. Visibility is
// COALESCE(wallet branch, branch_id) everywhere. WalletID 0 means
// no wallet (stored
// NULL, no movement). With a wallet, AddExpense enforces existence +
// sufficient computed balance and writes the 'out' movement in the
// same transaction (Task 25); expenses.wallet_id has no FK (SQLite
// cannot add one without a table rebuild), so the store check is the
// enforcement.
type Expense struct {
	ID       int64
	PublicID string
	Label    string
	Amount   money.Piaster
	// VATAmount is the input-VAT portion INCLUDED in Amount, as
	// recorded from the supplier invoice (Stage 10 F7, migration
	// 035). 0 = no input VAT recorded. It is never derived by
	// applying a rate to Amount — the pre-F7 records never stated
	// whether amounts were VAT-inclusive.
	VATAmount money.Piaster
	WalletID  int64 // 0 = no wallet
	// CategoryID is the expense category (migration 053);
	// 0 = uncategorized. CategoryName is filled by the list reads.
	CategoryID   int64
	CategoryName string
	// BranchID is the explicit branch attribution (migration 048),
	// 0 = none (tenant-level when also wallet-less). Read back by
	// ListExpenses as the effective branch (wallet branch first).
	BranchID  int64
	SpentAt   string
	CreatedBy int64
	CreatedAt string
	// ActorBranchID is create-input only: the branch the activity log
	// row carries (the wallet's branch, or the actor's session branch
	// for a wallet-less expense). The actor is CreatedBy; 0 skips the
	// log row.
	ActorBranchID int64
}

// AddExpense inserts one expense, refusing a blank label and an amount
// <= 0 with Arabic errors. An empty SpentAt defaults to now (the
// column default). WalletID <= 0 is stored as NULL with no movement,
// exactly the pre-Task-25 behaviour.
//
// With WalletID > 0 the wallet must exist (ErrWalletNotFound) and its
// computed balance must cover the amount
// (ErrInsufficientWalletBalance); the 'out' movement and the expense
// commit together or not at all. The movement insert is guarded —
// INSERT ... SELECT ... WHERE computed balance >= amount — so the
// check holds atomically under SQLite's write lock even if two
// expenses race (the CreateBranch guarded-insert pattern): a plain
// check-then-insert in a deferred transaction would let both pass.
func (s *Store) AddExpense(ctx context.Context, e Expense) (Expense, error) {
	e.Label = strings.TrimSpace(e.Label)
	if e.Label == "" {
		return Expense{}, validationErrorf("وصف المصروف مطلوب")
	}
	if e.Amount <= 0 {
		return Expense{}, validationErrorf("مبلغ المصروف لازم يكون أكبر من صفر")
	}
	if e.VATAmount < 0 || e.VATAmount > e.Amount {
		return Expense{}, validationErrorf("ضريبة القيمة المضافة اللي في المصروف لازم تكون من صفر لحد مبلغ المصروف نفسه")
	}
	if e.WalletID <= 0 {
		e.WalletID = 0
	}

	// One transaction for movement (if any) + expense + activity log:
	// a log failure rolls the whole create back.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Expense{}, fmt.Errorf("begin add expense: %w", err)
	}
	defer tx.Rollback()
	if e.CategoryID > 0 {
		var exists int
		err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM expense_categories WHERE id = ?`, e.CategoryID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return Expense{}, validationErrorf("تصنيف المصروف غير موجود — اختار تصنيف من القائمة")
		}
		if err != nil {
			return Expense{}, fmt.Errorf("expense category lookup: %w", err)
		}
	}
	if e.WalletID == 0 {
		e, err = s.insertExpense(ctx, tx, e)
		if err != nil {
			return Expense{}, err
		}
		if err := s.logCreateTx(ctx, tx, e.CreatedBy, "expense.create", "expense", e.PublicID, e.ActorBranchID); err != nil {
			return Expense{}, err
		}
		if err := tx.Commit(); err != nil {
			return Expense{}, fmt.Errorf("commit add expense: %w", err)
		}
		return e, nil
	}

	// Guarded 'out' movement: inserted only when the wallet exists AND
	// its computed balance covers the amount. The movement inherits
	// the wallet's branch (and so, by MT7, does the expense).
	res, err := tx.ExecContext(ctx,
		`INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_by)
		 SELECT w.id, 'out', ?, ?, w.branch_id, ?
		 FROM wallets w
		 WHERE w.id = ? AND (`+walletBalanceExpr+`) >= ?`,
		int64(e.Amount), "مصروف: "+e.Label, e.CreatedBy, e.WalletID, int64(e.Amount),
	)
	if err != nil {
		return Expense{}, fmt.Errorf("insert expense movement: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Expense{}, fmt.Errorf("expense movement rows affected: %w", err)
	}
	if affected == 0 {
		// Distinguish the two refusals; either way nothing is stored.
		var exists int
		err := tx.QueryRowContext(ctx,
			"SELECT 1 FROM wallets WHERE id = ?", e.WalletID,
		).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return Expense{}, ErrWalletNotFound
		}
		if err != nil {
			return Expense{}, fmt.Errorf("expense wallet lookup: %w", err)
		}
		return Expense{}, ErrInsufficientWalletBalance
	}

	e, err = s.insertExpense(ctx, tx, e)
	if err != nil {
		return Expense{}, err
	}
	if err := s.logCreateTx(ctx, tx, e.CreatedBy, "expense.create", "expense", e.PublicID, e.ActorBranchID); err != nil {
		return Expense{}, err
	}
	if err := tx.Commit(); err != nil {
		return Expense{}, fmt.Errorf("commit add expense: %w", err)
	}
	return e, nil
}

// expenseQuerier is satisfied by *sql.Tx (both paths now run in the
// create transaction, with the movement and the activity log).
type expenseQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Store) insertExpense(ctx context.Context, q expenseQuerier, e Expense) (Expense, error) {
	publicID, err := newPublicID()
	if err != nil {
		return Expense{}, fmt.Errorf("generate expense public id: %w", err)
	}
	var walletID, categoryID sql.NullInt64
	if e.WalletID > 0 {
		walletID = sql.NullInt64{Int64: e.WalletID, Valid: true}
	}
	if e.CategoryID > 0 {
		categoryID = sql.NullInt64{Int64: e.CategoryID, Valid: true}
	}
	var res sql.Result
	if strings.TrimSpace(e.SpentAt) == "" {
		res, err = q.ExecContext(ctx,
			`INSERT INTO expenses (public_id, label, amount, vat_amount, wallet_id, category_id, created_by)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			publicID, e.Label, int64(e.Amount), int64(e.VATAmount), walletID, categoryID, e.CreatedBy,
		)
	} else {
		res, err = q.ExecContext(ctx,
			`INSERT INTO expenses (public_id, label, amount, vat_amount, wallet_id, category_id, spent_at, created_by)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			publicID, e.Label, int64(e.Amount), int64(e.VATAmount), walletID, categoryID, e.SpentAt, e.CreatedBy,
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
	if err := q.QueryRowContext(ctx,
		"SELECT spent_at, created_at FROM expenses WHERE id = ?", id,
	).Scan(&e.SpentAt, &e.CreatedAt); err != nil {
		return Expense{}, fmt.Errorf("read expense timestamps: %w", err)
	}
	return e, nil
}

// ListExpenses returns one page of the expenses visible under sc,
// newest first, the total number visible (independent of the page),
// and their total amount in piasters — count and sum cover the
// visible set only, never the whole tenant. Visibility is the
// effective branch COALESCE(wallet branch, expenses.branch_id)
// (MT7 + migration 048): a wallet expense belongs to its wallet's
// branch, an obligation-payment expense to the obligation's branch,
// and a wallet-less NULL-branch expense is tenant-level, visible
// only cross-branch (branches.cross). This is exactly the rule the
// reports expense
// total uses (summaryExpenses in reports.go), so the page and the
// report never diverge; the report additionally surfaces the
// wallet-less subset separately. A limit <= 0 falls back to 20 and a
// negative offset is treated as 0.
func (s *Store) ListExpenses(ctx context.Context, sc BranchScope, limit, offset int) ([]Expense, int, money.Piaster, error) {
	return s.listExpenses(ctx, sc, nil, limit, offset)
}

// ListExpensesByCategory is ListExpenses filtered to one category;
// categoryID 0 means uncategorized only. Count and sum cover the
// filtered visible set, so the page total follows the filter.
func (s *Store) ListExpensesByCategory(ctx context.Context, sc BranchScope, categoryID int64, limit, offset int) ([]Expense, int, money.Piaster, error) {
	return s.listExpenses(ctx, sc, &categoryID, limit, offset)
}

func (s *Store) listExpenses(ctx context.Context, sc BranchScope, categoryID *int64, limit, offset int) ([]Expense, int, money.Piaster, error) {
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	// LEFT JOIN + COALESCE(w.branch_id, e.branch_id) = ? drops
	// tenant-level rows (NULL effective branch) in a branch scope
	// and keeps them cross-branch, as in reports.
	var conds []string
	var args []any
	if !sc.CrossBranch {
		conds = append(conds, "COALESCE(w.branch_id, e.branch_id) = ?")
		args = append(args, sc.BranchID)
	}
	if categoryID != nil {
		if *categoryID > 0 {
			conds = append(conds, "e.category_id = ?")
			args = append(args, *categoryID)
		} else {
			conds = append(conds, "e.category_id IS NULL")
		}
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var total int
	var sum int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(e.amount), 0)
		 FROM expenses e LEFT JOIN wallets w ON w.id = e.wallet_id`+where,
		args...,
	).Scan(&total, &sum); err != nil {
		return nil, 0, 0, fmt.Errorf("count expenses: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT e.id, e.public_id, e.label, e.amount, e.vat_amount, e.wallet_id, e.spent_at, e.created_by, e.created_at, COALESCE(w.branch_id, e.branch_id, 0), e.category_id, COALESCE(c.name, '')
		 FROM expenses e LEFT JOIN wallets w ON w.id = e.wallet_id
		 LEFT JOIN expense_categories c ON c.id = e.category_id`+where+`
		 ORDER BY e.id DESC LIMIT ? OFFSET ?`,
		append(args, limit, offset)...,
	)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("list expenses: %w", err)
	}
	defer rows.Close()
	var expenses []Expense
	for rows.Next() {
		var e Expense
		var amount, vatAmount int64
		var walletID, catID sql.NullInt64
		if err := rows.Scan(&e.ID, &e.PublicID, &e.Label, &amount, &vatAmount, &walletID,
			&e.SpentAt, &e.CreatedBy, &e.CreatedAt, &e.BranchID, &catID, &e.CategoryName); err != nil {
			return nil, 0, 0, fmt.Errorf("scan expense: %w", err)
		}
		e.Amount = money.Piaster(amount)
		e.VATAmount = money.Piaster(vatAmount)
		e.WalletID = walletID.Int64
		e.CategoryID = catID.Int64
		expenses = append(expenses, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, fmt.Errorf("list expenses: %w", err)
	}
	return expenses, total, money.Piaster(sum), nil
}

// ExpenseCategory is one tenant-level expense label (migration
// 053; seeded defaults plus tenant-added ones).
type ExpenseCategory struct {
	ID        int64
	PublicID  string
	Name      string
	IsActive  bool
	Notes     string
	CreatedAt string
}

// ErrExpenseCategoryNotFound is returned for an unknown category
// public id.
var ErrExpenseCategoryNotFound = errors.New("تصنيف المصروف غير موجود")

// ListExpenseCategories returns all categories in id order
// (seeded defaults first).
func (s *Store) ListExpenseCategories(ctx context.Context) ([]ExpenseCategory, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, name, is_active, notes, created_at FROM expense_categories ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list expense categories: %w", err)
	}
	defer rows.Close()
	var cats []ExpenseCategory
	for rows.Next() {
		var c ExpenseCategory
		var active int
		if err := rows.Scan(&c.ID, &c.PublicID, &c.Name, &active, &c.Notes, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan expense category: %w", err)
		}
		c.IsActive = active == 1
		cats = append(cats, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list expense categories: %w", err)
	}
	return cats, nil
}

// AddExpenseCategory adds one category; blank and duplicate names
// are Arabic ErrValidation refusals.
func (s *Store) AddExpenseCategory(ctx context.Context, name string) (ExpenseCategory, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return ExpenseCategory{}, validationErrorf("اسم تصنيف المصروف مطلوب")
	}
	publicID, err := newPublicID()
	if err != nil {
		return ExpenseCategory{}, fmt.Errorf("generate expense category public id: %w", err)
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO expense_categories (public_id, name) VALUES (?, ?)`, publicID, name)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: expense_categories.name") {
			return ExpenseCategory{}, validationErrorf("التصنيف ده موجود أصلًا — اختاره من القائمة")
		}
		return ExpenseCategory{}, fmt.Errorf("insert expense category: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return ExpenseCategory{}, fmt.Errorf("expense category row id: %w", err)
	}
	c := ExpenseCategory{ID: id, PublicID: publicID, Name: name, IsActive: true}
	if err := s.db.QueryRowContext(ctx,
		`SELECT created_at FROM expense_categories WHERE id = ?`, id).Scan(&c.CreatedAt); err != nil {
		return ExpenseCategory{}, fmt.Errorf("read expense category created_at: %w", err)
	}
	return c, nil
}

// ExpenseCategoryByPublicID resolves a category by public id (the
// only id forms carry), or ErrExpenseCategoryNotFound.
func (s *Store) ExpenseCategoryByPublicID(ctx context.Context, publicID string) (ExpenseCategory, error) {
	var c ExpenseCategory
	var active int
	err := s.db.QueryRowContext(ctx,
		`SELECT id, public_id, name, is_active, notes, created_at FROM expense_categories WHERE public_id = ?`,
		publicID).Scan(&c.ID, &c.PublicID, &c.Name, &active, &c.Notes, &c.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ExpenseCategory{}, ErrExpenseCategoryNotFound
	}
	if err != nil {
		return ExpenseCategory{}, fmt.Errorf("expense category by public id: %w", err)
	}
	c.IsActive = active == 1
	return c, nil
}
