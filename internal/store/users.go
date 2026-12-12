package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
)

// Users + permissions persistence (Stage 7, Task 32). The catalogue
// and role defaults live in internal/auth; this file only persists:
// user rows (users limit + duplicate login enforced), per-user
// permission override rows (migration 026), and the branch /
// employee-link assignment. Every mutation writes its activity_log
// row in the same transaction (LogTx policy) — action codes and
// public ids only, never a password or hash.

// ErrUserNotFound: no user with that public id in this tenant.
var ErrUserNotFound = errors.New("المستخدم غير موجود")

// ErrLastPermissionAdmin: the change would leave zero users able to
// administer permissions (lockout guard, review-32). Capable means
// an active owner (deny-immune), or an active admin whose effective
// users.permissions is not denied (role default, or an explicit
// grant row). An explicit grant to a non-admin does NOT count: the
// permissions POST also requires the owner/admin role, so such a
// user could never actually administer.
var ErrLastPermissionAdmin = errors.New("مش هينفع — كده مش هيبقى في حد يقدر يعدّل الصلاحيات خالص والمطبعة هتتقفل على كده. خلّي أدمن تاني أو المالك يقدر يعدّل الأول")

// ErrDuplicateLogin: the login is already taken in this tenant.
var ErrDuplicateLogin = errors.New("اسم الدخول ده مستخدم قبل كده — اختار اسم دخول تاني")

// TenantUser is one login user of the tenant, with its branch and
// linked employee (if any) resolved for display. BranchID is the
// effective branch (NULL stored = default branch 1).
type TenantUser struct {
	ID           int64
	PublicID     string
	Login        string
	Name         string
	Role         string
	Active       bool
	MustChange   bool
	BranchID     int64
	BranchName   string
	EmployeeID   int64 // 0 when unlinked
	EmployeeName string
	CreatedAt    string
}

// NewUser is the create-user input. PasswordHash is already a bcrypt
// hash (the handler hashes; plaintext never reaches the store).
// ActorID/ActorBranchID identify who creates the user, for the
// activity log; ActorID 0 (bootstrap/seed) skips the log row because
// activity_log.user_id must reference a real actor row's id space —
// the handler always passes the session user.
type NewUser struct {
	Login         string
	Name          string
	Role          string
	PasswordHash  string
	BranchID      int64
	ActorID       int64
	ActorBranchID int64
}

// CreateUser inserts one user with must_change = 1 (the temporary
// password must be changed at first login), enforcing the users limit
// FIRST via limits.CheckUsers (sentinel limits.ErrUsersLimit) and then
// with a guarded single-statement insert — INSERT ... SELECT ...
// WHERE (SELECT COUNT(*) FROM users) < MaxUsers — so two concurrent
// creates at the limit cannot both insert (MT4 pattern). A duplicate
// login is ErrDuplicateLogin. Role must be a catalogue role and the
// branch must exist; BranchID <= 0 means the default branch (1),
// stored explicitly for new users.
func (s *Store) CreateUser(ctx context.Context, in NewUser) (TenantUser, error) {
	in.Login = strings.TrimSpace(in.Login)
	in.Name = strings.TrimSpace(in.Name)
	if in.Login == "" {
		return TenantUser{}, validationErrorf("اسم الدخول مطلوب")
	}
	if in.Name == "" {
		return TenantUser{}, validationErrorf("اسم المستخدم مطلوب")
	}
	if !auth.ValidRole(in.Role) {
		return TenantUser{}, validationErrorf("اختار دور صحيح من القايمة")
	}
	if in.PasswordHash == "" {
		return TenantUser{}, validationErrorf("كلمة المرور المؤقتة مطلوبة")
	}
	if in.BranchID <= 0 {
		in.BranchID = 1
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TenantUser{}, fmt.Errorf("begin create user: %w", err)
	}
	defer tx.Rollback()

	var branchExists int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM branches WHERE id = ?", in.BranchID,
	).Scan(&branchExists); err != nil {
		return TenantUser{}, fmt.Errorf("check user branch: %w", err)
	}
	if branchExists == 0 {
		return TenantUser{}, validationErrorf("اختار فرع موجود من القايمة")
	}
	var duplicate int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users WHERE login = ?", in.Login,
	).Scan(&duplicate); err != nil {
		return TenantUser{}, fmt.Errorf("check duplicate login: %w", err)
	}
	if duplicate > 0 {
		return TenantUser{}, ErrDuplicateLogin
	}
	if err := limits.CheckUsers(tx, s.lim); err != nil {
		return TenantUser{}, err
	}
	publicID, err := newPublicID()
	if err != nil {
		return TenantUser{}, fmt.Errorf("generate user public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users
		   (public_id, login, password_hash, name, role, active, must_change, branch_id)
		 SELECT ?, ?, ?, ?, ?, 1, 1, ?
		 WHERE (SELECT COUNT(*) FROM users) < ?`,
		publicID, in.Login, in.PasswordHash, in.Name, in.Role, in.BranchID, s.lim.MaxUsers,
	)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: users.login") {
			return TenantUser{}, ErrDuplicateLogin
		}
		return TenantUser{}, fmt.Errorf("insert user: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return TenantUser{}, fmt.Errorf("user insert rows affected: %w", err)
	}
	if affected == 0 {
		if err := limits.CheckUsers(tx, s.lim); err != nil {
			return TenantUser{}, err
		}
		return TenantUser{}, fmt.Errorf("%w (%d) — تواصل مع الإدارة لزيادة الحد",
			limits.ErrUsersLimit, s.lim.MaxUsers)
	}
	if _, err := res.LastInsertId(); err != nil {
		return TenantUser{}, fmt.Errorf("user row id: %w", err)
	}
	if in.ActorID > 0 {
		if err := s.LogTx(ctx, tx, in.ActorID, "user.create", "user", publicID, in.ActorBranchID); err != nil {
			return TenantUser{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return TenantUser{}, fmt.Errorf("commit create user: %w", err)
	}
	return s.UserByPublicID(ctx, publicID)
}

// ListUsers returns every user of the tenant in id order, with branch
// name and linked employee resolved.
func (s *Store) ListUsers(ctx context.Context) ([]TenantUser, error) {
	rows, err := s.db.QueryContext(ctx, userSelect+` ORDER BY u.id`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()
	var users []TenantUser
	for rows.Next() {
		u, err := scanTenantUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	return users, nil
}

// UserByPublicID resolves one user by public id (ErrUserNotFound).
func (s *Store) UserByPublicID(ctx context.Context, publicID string) (TenantUser, error) {
	row := s.db.QueryRowContext(ctx, userSelect+` WHERE u.public_id = ?`, publicID)
	u, err := scanTenantUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantUser{}, ErrUserNotFound
	}
	if err != nil {
		return TenantUser{}, err
	}
	return u, nil
}

const userSelect = `SELECT u.id, u.public_id, u.login, u.name, u.role, u.active,
		u.must_change, COALESCE(u.branch_id, 1), COALESCE(b.name, ''),
		COALESCE(e.id, 0), COALESCE(e.name, ''), u.created_at
	FROM users u
	LEFT JOIN branches b ON b.id = COALESCE(u.branch_id, 1)
	LEFT JOIN employees e ON e.user_id = u.id`

type userScanner interface {
	Scan(dest ...any) error
}

func scanTenantUser(sc userScanner) (TenantUser, error) {
	var u TenantUser
	var active, mustChange int
	if err := sc.Scan(&u.ID, &u.PublicID, &u.Login, &u.Name, &u.Role, &active,
		&mustChange, &u.BranchID, &u.BranchName, &u.EmployeeID, &u.EmployeeName,
		&u.CreatedAt); err != nil {
		return TenantUser{}, err
	}
	u.Active = active != 0
	u.MustChange = mustChange != 0
	return u, nil
}

// SetUserPermissions upserts the given catalogue switches for the
// user (key = dotted "screen.operation"): true grants, false denies.
// Keys outside the catalogue are refused, so a forged form cannot
// invent permission keys. Only the keys present in the map change —
// the handler's full form submits every switch (seen + perm), a
// partial submit touches only what it names. The change and its
// activity row commit together; enforcement reads these rows on the
// target's very next request (auth.HasPermission). Lockout guard:
// a change leaving zero users capable of users.permissions (see
// ErrLastPermissionAdmin) is refused and rolled back — checked
// inside the transaction, after the upserts, so the count is the
// post-change state and concurrent edits cannot both slip through.
func (s *Store) SetUserPermissions(ctx context.Context, actorID, actorBranchID int64, publicID string, switches map[string]bool) error {
	type kv struct {
		screen, op string
		allowed    bool
	}
	parsed := make([]kv, 0, len(switches))
	for key, allowed := range switches {
		screen, op, ok := strings.Cut(key, ".")
		if !ok || !auth.IsCatalogueKey(screen, op) {
			return validationErrorf("مفتاح صلاحية غير معروف: %s", key)
		}
		parsed = append(parsed, kv{screen, op, allowed})
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set permissions: %w", err)
	}
	defer tx.Rollback()
	var userID int64
	err = tx.QueryRowContext(ctx,
		"SELECT id FROM users WHERE public_id = ?", publicID,
	).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUserNotFound
	}
	if err != nil {
		return fmt.Errorf("lookup user for permissions: %w", err)
	}
	for _, p := range parsed {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO permissions (user_id, screen, operation, allowed)
			 VALUES (?, ?, ?, ?)
			 ON CONFLICT(user_id, screen, operation)
			 DO UPDATE SET allowed = excluded.allowed`,
			userID, p.screen, p.op, boolInt(p.allowed),
		); err != nil {
			return fmt.Errorf("upsert permission %s.%s: %w", p.screen, p.op, err)
		}
	}
	var capable int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users u
		 WHERE u.active = 1 AND (
		   u.role = 'owner'
		   OR (u.role = 'admin' AND NOT EXISTS (
		     SELECT 1 FROM permissions p
		     WHERE p.user_id = u.id AND p.screen = 'users'
		       AND p.operation = 'permissions' AND p.allowed = 0)))`,
	).Scan(&capable); err != nil {
		return fmt.Errorf("count permission admins: %w", err)
	}
	if capable == 0 {
		return ErrLastPermissionAdmin
	}
	if actorID > 0 {
		if err := s.LogTx(ctx, tx, actorID, "user.permissions", "user", publicID, actorBranchID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit set permissions: %w", err)
	}
	return nil
}

// AssignUserBranch sets the user's branch and employee link in one
// transaction. branchID must be an existing branch. employeePublicID
// "" unlinks any employee currently linked to the user; otherwise the
// employee must exist and must not already be linked to a DIFFERENT
// user (one login ↔ one employee record; the partial UNIQUE index on
// employees.user_id is the second line of defence). The assignment
// and its activity row commit together.
func (s *Store) AssignUserBranch(ctx context.Context, actorID, actorBranchID int64, publicID string, branchID int64, employeePublicID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin assign user branch: %w", err)
	}
	defer tx.Rollback()

	var userID int64
	err = tx.QueryRowContext(ctx,
		"SELECT id FROM users WHERE public_id = ?", publicID,
	).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUserNotFound
	}
	if err != nil {
		return fmt.Errorf("lookup user for branch assign: %w", err)
	}
	var branchExists int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM branches WHERE id = ?", branchID,
	).Scan(&branchExists); err != nil {
		return fmt.Errorf("check assign branch: %w", err)
	}
	if branchExists == 0 {
		return validationErrorf("اختار فرع موجود من القايمة")
	}

	employeePublicID = strings.TrimSpace(employeePublicID)
	if employeePublicID != "" {
		var employeeID int64
		var linkedUser sql.NullInt64
		err := tx.QueryRowContext(ctx,
			"SELECT id, user_id FROM employees WHERE public_id = ?", employeePublicID,
		).Scan(&employeeID, &linkedUser)
		if errors.Is(err, sql.ErrNoRows) {
			return validationErrorf("الموظف المختار غير موجود — اختار من القايمة")
		}
		if err != nil {
			return fmt.Errorf("lookup employee for link: %w", err)
		}
		if linkedUser.Valid && linkedUser.Int64 != userID {
			return validationErrorf("الموظف ده مربوط بمستخدم تاني أصلًا — فك الربط الأول")
		}
		// Clear any previous link of this user, then link the chosen one.
		if _, err := tx.ExecContext(ctx,
			"UPDATE employees SET user_id = NULL WHERE user_id = ?", userID,
		); err != nil {
			return fmt.Errorf("clear previous employee link: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE employees SET user_id = ? WHERE id = ?", userID, employeeID,
		); err != nil {
			return fmt.Errorf("link employee to user: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx,
			"UPDATE employees SET user_id = NULL WHERE user_id = ?", userID,
		); err != nil {
			return fmt.Errorf("unlink employee from user: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE users SET branch_id = ? WHERE id = ?", branchID, userID,
	); err != nil {
		return fmt.Errorf("assign user branch: %w", err)
	}
	if actorID > 0 {
		if err := s.LogTx(ctx, tx, actorID, "user.assign", "user", publicID, actorBranchID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit assign user branch: %w", err)
	}
	return nil
}
