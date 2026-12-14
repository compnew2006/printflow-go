package store

// EgyPrint item 6: simple mode, hide-amounts, setup checklist,
// installation calendar, recurring obligations with reminders.
// Everything reuses what exists: prefs hang off the user, the
// checklist is derived from existing tables (no checklist table to
// drift), an installation is a date on the existing order, and
// paying an obligation records a normal expense row.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"printflow-go/internal/money"
)

// UserPrefs are the per-user display toggles. SimpleMode hides the
// advanced-accounting tiles on the dashboard; HideAmounts masks
// money figures on the dashboard and the obligations page. Neither
// is a permission — server-side gates are unchanged.
type UserPrefs struct {
	SimpleMode  bool
	HideAmounts bool
	Theme       string
	Favorites   string
}

func themeOrLight(t string) string {
	if t == "dark" {
		return "dark"
	}
	return "light"
}
func (s *Store) GetUserPrefs(ctx context.Context, userID int64) (UserPrefs, error) {
	var simple, hide int
	var theme, favorites string
	err := s.db.QueryRowContext(ctx,
		`SELECT simple_mode, hide_amounts, theme, favorites FROM user_prefs WHERE user_id = ?`, userID,
	).Scan(&simple, &hide, &theme, &favorites)
	if errors.Is(err, sql.ErrNoRows) {
		return UserPrefs{Theme: "light"}, nil
	}
	if err != nil {
		return UserPrefs{}, fmt.Errorf("get user prefs: %w", err)
	}
	if theme != "dark" {
		theme = "light"
	}
	return UserPrefs{SimpleMode: simple != 0, HideAmounts: hide != 0, Theme: theme, Favorites: favorites}, nil
}

func (s *Store) SetUserPrefs(ctx context.Context, userID int64, p UserPrefs) error {
	b := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO user_prefs (user_id, simple_mode, hide_amounts, theme, favorites) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET simple_mode = excluded.simple_mode,
		                                   hide_amounts = excluded.hide_amounts, theme = excluded.theme, favorites = excluded.favorites`,
		userID, b(p.SimpleMode), b(p.HideAmounts), themeOrLight(p.Theme), p.Favorites)
	if err != nil {
		return fmt.Errorf("set user prefs: %w", err)
	}
	return nil
}

// ChecklistItem is one derived setup step. Screen/Operation name
// the catalogue permission that gates the step's target screen: the
// dashboard shows a step only to a user who may open that screen
// (PR #142 review — a workshop user must not be handed checklist
// links, or setup state, for treasury/users/expenses).
type ChecklistItem struct {
	Label     string
	Href      string
	Done      bool
	Screen    string
	Operation string
}

// SetupChecklist derives setup progress from existing data: a step
// is done exactly when the thing it asks for exists, so it can never
// claim setup that is not there. Tenant-wide by design (setup is a
// shop-level state, not a branch one).
func (s *Store) SetupChecklist(ctx context.Context) ([]ChecklistItem, error) {
	steps := []struct {
		label, href, screen, operation, query string
	}{
		{"ضيف أول عميل", "/customers", "customers", "view", `SELECT COUNT(*) FROM customers`},
		{"ضيف خامة (ورق) في الكتالوج", "/catalog/papers", "inventory", "view", `SELECT COUNT(*) FROM papers`},
		{"ضيف منتج لنقطة البيع", "/pos", "pos", "view", `SELECT COUNT(*) FROM pos_products`},
		{"ضيف محفظة خزينة", "/treasury", "treasury", "view", `SELECT COUNT(*) FROM wallets`},
		{"ضيف مستخدم تاني معاك", "/users", "users", "view", `SELECT COUNT(*) - 1 FROM users`},
		{"اعمل أول أمر شغل", "/work-orders/new", "work_orders", "view", `SELECT COUNT(*) FROM orders`},
		{"سجّل التزام متكرر (إيجار/اشتراك)", "/obligations", "expenses", "view", `SELECT COUNT(*) FROM recurring_obligations`},
	}
	items := make([]ChecklistItem, 0, len(steps))
	for _, step := range steps {
		var n int64
		if err := s.db.QueryRowContext(ctx, step.query).Scan(&n); err != nil {
			return nil, fmt.Errorf("setup checklist %q: %w", step.label, err)
		}
		items = append(items, ChecklistItem{Label: step.label, Href: step.href, Done: n > 0, Screen: step.screen, Operation: step.operation})
	}
	return items, nil
}

// InstallationEntry is one scheduled installation: the existing
// order plus its customer and stage.
type InstallationEntry struct {
	OrderPublicID string
	InvoiceNumber string
	CustomerName  string
	Stage         string
	Date          string // YYYY-MM-DD, "" when unscheduled
	BranchID      int64
}

func (s *Store) listInstallations(ctx context.Context, sc BranchScope, cond string, args ...any) ([]InstallationEntry, error) {
	query := `
		SELECT o.public_id, COALESCE(i.number, ''), COALESCE(c.name, ''),
		       st.name, COALESCE(o.installation_date, ''), o.branch_id
		FROM orders o
		JOIN stages st ON st.id = o.stage_id
		LEFT JOIN invoices i ON i.id = o.invoice_id
		LEFT JOIN customers c ON c.id = i.customer_id
		WHERE ` + cond
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND o." + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY o.installation_date IS NULL, o.installation_date, o.id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list installations: %w", err)
	}
	defer rows.Close()
	var out []InstallationEntry
	for rows.Next() {
		var e InstallationEntry
		if err := rows.Scan(&e.OrderPublicID, &e.InvoiceNumber, &e.CustomerName,
			&e.Stage, &e.Date, &e.BranchID); err != nil {
			return nil, fmt.Errorf("scan installation: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListInstallations returns installations scheduled in month
// (YYYY-MM), branch-scoped.
func (s *Store) ListInstallations(ctx context.Context, sc BranchScope, month string) ([]InstallationEntry, error) {
	if _, err := time.Parse("2006-01", month); err != nil {
		return nil, validationErrorf("الشهر لازم يكون بصيغة سنة-شهر")
	}
	return s.listInstallations(ctx, sc,
		"o.installation_date IS NOT NULL AND substr(o.installation_date, 1, 7) = ?", month)
}

// UnscheduledInstallations returns open orders (not delivered) with
// no installation date yet, branch-scoped.
func (s *Store) UnscheduledInstallations(ctx context.Context, sc BranchScope) ([]InstallationEntry, error) {
	return s.listInstallations(ctx, sc,
		"o.installation_date IS NULL AND o.stage_id != ?", deliveredStageID())
}

// SetInstallationDate schedules (date YYYY-MM-DD) or clears ("") an
// order's installation. An order outside the caller's branch scope
// is reported exactly like an unknown one.
func (s *Store) SetInstallationDate(ctx context.Context, sc BranchScope, orderPublicID, date string) error {
	date = strings.TrimSpace(date)
	var value any
	if date == "" {
		value = nil
	} else {
		if _, err := time.Parse("2006-01-02", date); err != nil {
			return validationErrorf("تاريخ التركيب لازم يكون بصيغة سنة-شهر-يوم")
		}
		value = date
	}
	query := "UPDATE orders SET installation_date = ? WHERE public_id = ?"
	args := []any{value, orderPublicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("set installation date: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// Obligation is one recurring obligation (rent, subscription, …).
// DaysUntil/DueSoon/Overdue are computed against the caller's today
// in ListObligations.
type Obligation struct {
	ID         int64
	PublicID   string
	Label      string
	Amount     money.Piaster
	Period     string // weekly | monthly | quarterly | yearly
	NextDue    string // YYYY-MM-DD
	RemindDays int
	BranchID   int64
	CreatedBy  int64

	DaysUntil int
	DueSoon   bool
	Overdue   bool
}

var obligationPeriods = map[string]bool{
	"weekly": true, "monthly": true, "quarterly": true, "yearly": true,
}

func (s *Store) CreateObligation(ctx context.Context, o Obligation) (Obligation, error) {
	o.Label = strings.TrimSpace(o.Label)
	if o.Label == "" {
		return Obligation{}, validationErrorf("اسم الالتزام مطلوب")
	}
	if o.Amount <= 0 {
		return Obligation{}, validationErrorf("مبلغ الالتزام لازم يكون أكبر من صفر")
	}
	if !obligationPeriods[o.Period] {
		return Obligation{}, validationErrorf("تكرار الالتزام لازم يكون أسبوعي أو شهري أو ربع سنوي أو سنوي")
	}
	if _, err := time.Parse("2006-01-02", o.NextDue); err != nil {
		return Obligation{}, validationErrorf("تاريخ الاستحقاق لازم يكون بصيغة سنة-شهر-يوم")
	}
	if o.RemindDays < 0 || o.RemindDays > 90 {
		return Obligation{}, validationErrorf("التنبيه قبل الاستحقاق من صفر لحد 90 يوم")
	}
	if o.BranchID <= 0 {
		o.BranchID = 1
	}
	publicID, err := newPublicID()
	if err != nil {
		return Obligation{}, err
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO recurring_obligations
			(public_id, label, amount, period, next_due, remind_days, branch_id, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, o.Label, int64(o.Amount), o.Period, o.NextDue, o.RemindDays, o.BranchID, o.CreatedBy)
	if err != nil {
		return Obligation{}, fmt.Errorf("create obligation: %w", err)
	}
	o.ID, _ = res.LastInsertId()
	o.PublicID = publicID
	return o, nil
}

// ListObligations returns obligations branch-scoped, soonest due
// first, with reminder flags computed against today.
func (s *Store) ListObligations(ctx context.Context, sc BranchScope, today time.Time) ([]Obligation, error) {
	query := `
		SELECT id, public_id, label, amount, period, next_due, remind_days, branch_id, created_by
		FROM recurring_obligations`
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " WHERE " + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY next_due, id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list obligations: %w", err)
	}
	defer rows.Close()
	todayDate := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	var out []Obligation
	for rows.Next() {
		var o Obligation
		var amount int64
		if err := rows.Scan(&o.ID, &o.PublicID, &o.Label, &amount, &o.Period,
			&o.NextDue, &o.RemindDays, &o.BranchID, &o.CreatedBy); err != nil {
			return nil, fmt.Errorf("scan obligation: %w", err)
		}
		o.Amount = money.Piaster(amount)
		if due, err := time.Parse("2006-01-02", o.NextDue); err == nil {
			o.DaysUntil = int(due.Sub(todayDate).Hours() / 24)
			o.Overdue = o.DaysUntil < 0
			o.DueSoon = !o.Overdue && o.DaysUntil <= o.RemindDays
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// advanceObligationDate moves a due date one period forward,
// clamping month-end (Jan 31 monthly -> Feb 28/29, never Mar 3).
func advanceObligationDate(due time.Time, period string) time.Time {
	switch period {
	case "weekly":
		return due.AddDate(0, 0, 7)
	case "yearly":
		return addMonthsClamped(due, 12)
	case "quarterly":
		return addMonthsClamped(due, 3)
	default: // monthly
		return addMonthsClamped(due, 1)
	}
}

func addMonthsClamped(d time.Time, months int) time.Time {
	y, m, day := d.Date()
	total := int(m) - 1 + months
	y += total / 12
	m = time.Month(total%12 + 1)
	// Last day of the target month.
	last := time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day > last {
		day = last
	}
	return time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
}

// ErrObligationAlreadyPaid refuses a payment replay: the due
// period the caller meant to pay (expectedDue, carried by the pay
// form) is no longer the obligation's next_due — a double-click,
// a second tab, or a refreshed POST already paid it. Arabic, shown
// to the user as-is (422).
var ErrObligationAlreadyPaid = errors.New("الالتزام ده اتدفع خلاص للفترة دي — الاستحقاق الجاي اتقدّم، حدّث الصفحة وشوف التاريخ الجديد")

// PayObligation records one period's payment: a normal expense row
// for the amount (labelled with the obligation, attributed to the
// obligation's branch via expenses.branch_id, migration 048, so the
// branch that paid sees it in its own expense list/reports/export
// even though no wallet movement is recorded) and next_due advanced
// exactly one period from the previous due date — paying late does
// not skip or shift the schedule. The expense, the advance, and the
// activity rows (expense.create + obligation.pay) commit together
// or not at all. Out-of-scope is reported like unknown.
//
// expectedDue is the next_due the pay form was rendered with — the
// idempotency/due guard: if it no longer matches the stored
// next_due, this exact period was already paid and the replay is
// refused with ErrObligationAlreadyPaid, recording nothing. The
// advance UPDATE is additionally guarded on next_due = expectedDue
// so two concurrent pays of one period cannot both commit (the
// loser rolls its expense back). Paying the NEXT period afterwards
// is a fresh form with the new expectedDue and works normally.
func (s *Store) PayObligation(ctx context.Context, sc BranchScope, publicID, expectedDue string, actorID int64) (Obligation, error) {
	expectedDue = strings.TrimSpace(expectedDue)
	if _, err := time.Parse("2006-01-02", expectedDue); err != nil {
		return Obligation{}, validationErrorf("تاريخ الاستحقاق اللي بتدفعه مش واضح — حدّث الصفحة وحاول تاني")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Obligation{}, fmt.Errorf("begin pay obligation: %w", err)
	}
	defer tx.Rollback()

	query := `SELECT id, label, amount, period, next_due, remind_days, branch_id
	          FROM recurring_obligations WHERE public_id = ?`
	args := []any{publicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	var o Obligation
	var amount int64
	err = tx.QueryRowContext(ctx, query, args...).Scan(
		&o.ID, &o.Label, &amount, &o.Period, &o.NextDue, &o.RemindDays, &o.BranchID)
	if err != nil {
		return Obligation{}, err // sql.ErrNoRows passes through
	}
	o.PublicID = publicID
	o.Amount = money.Piaster(amount)
	if o.NextDue != expectedDue {
		return Obligation{}, ErrObligationAlreadyPaid
	}
	due, err := time.Parse("2006-01-02", o.NextDue)
	if err != nil {
		return Obligation{}, fmt.Errorf("obligation due date: %w", err)
	}
	next := advanceObligationDate(due, o.Period).Format("2006-01-02")

	expenseID, err := newPublicID()
	if err != nil {
		return Obligation{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO expenses (public_id, label, amount, branch_id, created_by)
		VALUES (?, ?, ?, ?, ?)`,
		expenseID, "التزام متكرر: "+o.Label, amount, o.BranchID, actorID); err != nil {
		return Obligation{}, fmt.Errorf("record obligation expense: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE recurring_obligations SET next_due = ? WHERE id = ? AND next_due = ?`,
		next, o.ID, expectedDue)
	if err != nil {
		return Obligation{}, fmt.Errorf("advance obligation: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return Obligation{}, fmt.Errorf("advance obligation rows affected: %w", err)
	} else if n == 0 {
		// A concurrent pay of the same period won; roll the
		// expense back with the rest of this transaction.
		return Obligation{}, ErrObligationAlreadyPaid
	}
	if err := s.logCreateTx(ctx, tx, actorID, "expense.create", "expense", expenseID, o.BranchID); err != nil {
		return Obligation{}, err
	}
	if err := s.logCreateTx(ctx, tx, actorID, "obligation.pay", "recurring_obligation", publicID, o.BranchID); err != nil {
		return Obligation{}, err
	}
	if err := tx.Commit(); err != nil {
		return Obligation{}, fmt.Errorf("commit pay obligation: %w", err)
	}
	o.NextDue = next
	return o, nil
}

// DeleteObligation removes an obligation (branch-scoped; unknown
// and out-of-scope look the same). Past expense rows stay.
func (s *Store) DeleteObligation(ctx context.Context, sc BranchScope, publicID string) error {
	query := "DELETE FROM recurring_obligations WHERE public_id = ?"
	args := []any{publicID}
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND " + clause
		args = append(args, cargs...)
	}
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("delete obligation: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
