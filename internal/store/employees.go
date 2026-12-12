package store

import (
	"context"
	"fmt"
	"strings"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
)

// Employees + payroll settings (Stage 6, Task 27). Salary is int64
// piasters (monthly); the hourly rate is computed, never stored:
// salary / 30 days / 8 hours, half-up (audit: 7000 EGP -> 29.17 EGP).
// Payroll defaults (migration 023): 09:00-17:00, Friday off, overtime
// x1.5, 15-minute grace. Employees are branch-scoped (MT7).

// Employee is one employee record. HourlyRate is a computed field
// filled by AddEmployee / ListEmployees; it is not a stored column.
// OrderCount is filled by ListEmployees through the explicit
// employees.user_id link only (Task 32): orders are assigned to
// login users (orders.assignee_id -> users.id), so a count keyed by
// employees.id would attribute one person's orders to another
// (FIX-EMP-COUNT). See AssigneeOrderCounts for the user-labelled
// count.
type Employee struct {
	ID           int64
	PublicID     string
	Name         string
	Salary       money.Piaster
	HourlyRate   money.Piaster // computed: HourlyRate(Salary)
	WorkStart    string        // HH:MM
	WorkEnd      string        // HH:MM
	FridayOff    bool
	OvertimeX15  bool
	GraceMinutes int
	BranchID     int64
	// UserID is the linked login user (employees.user_id, migration
	// 026); 0 = unlinked. OrderCount is computed by ListEmployees
	// through this link only and is meaningful only when UserID != 0
	// — an unlinked employee's count is displayed as —, never as
	// another user's number.
	UserID     int64
	OrderCount int
	CreatedAt  string
	// ActorID is create-input only: who adds the employee, for the
	// in-transaction activity log. 0 skips the log row.
	ActorID int64
}

// HourlyRate returns the hourly rate for a monthly salary in piasters:
// salary / 30 / 8, rounded half-up to the piaster. 700000 -> 2917.
func HourlyRate(salary money.Piaster) money.Piaster {
	return money.Piaster(money.RoundHalfUp(int64(salary), 30*8))
}

// validHHMM reports whether s is a strict HH:MM 24-hour time.
func validHHMM(s string) bool {
	if len(s) != 5 || s[2] != ':' {
		return false
	}
	for _, i := range []int{0, 1, 3, 4} {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	hour := int(s[0]-'0')*10 + int(s[1]-'0')
	minute := int(s[3]-'0')*10 + int(s[4]-'0')
	return hour <= 23 && minute <= 59
}

// AddEmployee inserts one employee in BranchID (the session branch,
// passed in by the caller; <= 0 defaults to the default branch 1),
// enforcing the employees limit FIRST via limits.CheckEmployees (the
// friendly Arabic error) and then with a guarded single-statement
// insert — INSERT ... SELECT ... WHERE (SELECT COUNT(*) FROM
// employees) < MaxEmployees — so two concurrent creates at the limit
// cannot both insert (MT4 pattern, same as CreateBranch). Empty work
// times fall back to the audit defaults 09:00 / 17:00; the Friday-off,
// overtime and grace values are stored as given (the create form
// pre-fills Friday off, overtime x1.5 and grace 15).
func (s *Store) AddEmployee(ctx context.Context, emp Employee) (Employee, error) {
	emp.Name = strings.TrimSpace(emp.Name)
	if emp.Name == "" {
		return Employee{}, validationErrorf("اسم الموظف مطلوب")
	}
	if emp.Salary < 0 {
		return Employee{}, validationErrorf("المرتب ما ينفعش يكون بالسالب")
	}
	emp.WorkStart = strings.TrimSpace(emp.WorkStart)
	if emp.WorkStart == "" {
		emp.WorkStart = "09:00"
	}
	emp.WorkEnd = strings.TrimSpace(emp.WorkEnd)
	if emp.WorkEnd == "" {
		emp.WorkEnd = "17:00"
	}
	if !validHHMM(emp.WorkStart) || !validHHMM(emp.WorkEnd) {
		return Employee{}, validationErrorf("وقت الشغل لازم يكون بصيغة HH:MM — زي 09:00 و 17:00")
	}
	if emp.GraceMinutes < 0 || emp.GraceMinutes > 120 {
		return Employee{}, validationErrorf("دقايق السماح لازم تكون من 0 لـ 120 دقيقة")
	}
	if emp.BranchID <= 0 {
		emp.BranchID = 1
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Employee{}, fmt.Errorf("begin add employee: %w", err)
	}
	defer tx.Rollback()
	if err := limits.CheckEmployees(tx, s.lim); err != nil {
		return Employee{}, err
	}
	publicID, err := newPublicID()
	if err != nil {
		return Employee{}, fmt.Errorf("generate employee public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO employees
		   (public_id, name, salary, work_start, work_end, friday_off,
		    overtime_x1_5, grace_minutes, branch_id)
		 SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?
		 WHERE (SELECT COUNT(*) FROM employees) < ?`,
		publicID, emp.Name, int64(emp.Salary), emp.WorkStart, emp.WorkEnd,
		boolInt(emp.FridayOff), boolInt(emp.OvertimeX15), emp.GraceMinutes,
		emp.BranchID, s.lim.MaxEmployees,
	)
	if err != nil {
		return Employee{}, fmt.Errorf("insert employee: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Employee{}, fmt.Errorf("employee insert rows affected: %w", err)
	}
	if affected == 0 {
		// The guarded insert refused: the count reached the limit after
		// CheckEmployees passed (a concurrent create filled the last
		// slot). Re-derive the limit error so the message stays in one
		// place.
		if err := limits.CheckEmployees(tx, s.lim); err != nil {
			return Employee{}, err
		}
		return Employee{}, limits.NewLimitError("وصلت للحد الأقصى لعدد الموظفين (%d) — تواصل مع الإدارة لزيادة الحد", s.lim.MaxEmployees)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Employee{}, fmt.Errorf("employee row id: %w", err)
	}
	emp.ID = id
	emp.PublicID = publicID
	emp.HourlyRate = HourlyRate(emp.Salary)
	if err := tx.QueryRowContext(ctx,
		"SELECT created_at FROM employees WHERE id = ?", id,
	).Scan(&emp.CreatedAt); err != nil {
		return Employee{}, fmt.Errorf("read employee created_at: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, emp.ActorID, "employee.create", "employee", publicID, emp.BranchID); err != nil {
		return Employee{}, err
	}
	if err := tx.Commit(); err != nil {
		return Employee{}, fmt.Errorf("commit add employee: %w", err)
	}
	return emp, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ListEmployees returns the employees visible under sc (the session
// branch only, or every branch for a branches.cross scope) in id
// order, each with its computed hourly rate and assigned-order count.
// The count joins through the explicit employees.user_id link
// (FIX-EMP-COUNT): orders.assignee_id references users(id), so only a
// linked employee has a count; an unlinked employee counts 0 here and
// the UI shows — (UserID == 0), never a coinciding user id's orders.
func (s *Store) ListEmployees(ctx context.Context, sc BranchScope) ([]Employee, error) {
	query := `SELECT e.id, e.public_id, e.name, e.salary, e.work_start, e.work_end,
	                 e.friday_off, e.overtime_x1_5, e.grace_minutes, e.branch_id,
	                 e.created_at, COALESCE(e.user_id, 0),
	                 (SELECT COUNT(*) FROM orders o
	                   WHERE e.user_id IS NOT NULL AND o.assignee_id = e.user_id)
	          FROM employees e`
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " WHERE e." + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY e.id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list employees: %w", err)
	}
	defer rows.Close()
	var employees []Employee
	for rows.Next() {
		var emp Employee
		var salary int64
		var fridayOff, overtime int
		if err := rows.Scan(&emp.ID, &emp.PublicID, &emp.Name, &salary,
			&emp.WorkStart, &emp.WorkEnd, &fridayOff, &overtime,
			&emp.GraceMinutes, &emp.BranchID, &emp.CreatedAt, &emp.UserID,
			&emp.OrderCount); err != nil {
			return nil, fmt.Errorf("scan employee: %w", err)
		}
		emp.Salary = money.Piaster(salary)
		emp.HourlyRate = HourlyRate(emp.Salary)
		emp.FridayOff = fridayOff == 1
		emp.OvertimeX15 = overtime == 1
		employees = append(employees, emp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list employees: %w", err)
	}
	return employees, nil
}

// EmployeeOrderCounts returns the assigned-order count per assignee
// (login user) id, from the real orders table (fix B9: employee
// performance showed 0 despite assigned orders). Unassigned orders
// are not counted. The map is keyed by USER id — orders.assignee_id
// references users(id) (migration 022) — and callers may only join it
// onto an employee through the explicit employees.user_id link
// (Task 32, FIX-EMP-COUNT), never by employee-id equality.
func (s *Store) EmployeeOrderCounts(ctx context.Context) (map[int64]int, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT assignee_id, COUNT(*) FROM orders
		 WHERE assignee_id IS NOT NULL GROUP BY assignee_id`,
	)
	if err != nil {
		return nil, fmt.Errorf("employee order counts: %w", err)
	}
	defer rows.Close()
	counts := map[int64]int{}
	for rows.Next() {
		var assigneeID int64
		var n int
		if err := rows.Scan(&assigneeID, &n); err != nil {
			return nil, fmt.Errorf("scan employee order count: %w", err)
		}
		counts[assigneeID] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("employee order counts: %w", err)
	}
	return counts, nil
}

// AssigneeOrderCount is one login USER's assigned-order count.
// orders.assignee_id references users(id) (migration 022): an order
// is assigned to a user account. The employees.user_id link (Task 32)
// lets ListEmployees show the same count on the linked employee, but
// this type stays named and labelled as a user count everywhere it
// surfaces — it must never be joined onto employees by numeric id
// equality (FIX-EMP-COUNT: user wael id=2 showed his count on
// unrelated employee Sara id=2).
type AssigneeOrderCount struct {
	UserID     int64
	Name       string // the user account's display name
	OrderCount int
}

// AssigneeOrderCounts returns every user account with its
// assigned-order count under branch scope sc (orders counted only in
// the scoped branch; cross-branch counts all), busiest first, then by
// name. Users with no assigned orders in scope appear with 0;
// unassigned orders are not counted.
func (s *Store) AssigneeOrderCounts(ctx context.Context, sc BranchScope) ([]AssigneeOrderCount, error) {
	query := `SELECT u.id, u.name, COUNT(o.id)
	          FROM users u
	          LEFT JOIN orders o ON o.assignee_id = u.id`
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " AND o." + clause
		args = append(args, cargs...)
	}
	query += " GROUP BY u.id, u.name ORDER BY COUNT(o.id) DESC, u.name, u.id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("assignee order counts: %w", err)
	}
	defer rows.Close()
	var counts []AssigneeOrderCount
	for rows.Next() {
		var c AssigneeOrderCount
		if err := rows.Scan(&c.UserID, &c.Name, &c.OrderCount); err != nil {
			return nil, fmt.Errorf("scan assignee order count: %w", err)
		}
		counts = append(counts, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("assignee order counts: %w", err)
	}
	return counts, nil
}
