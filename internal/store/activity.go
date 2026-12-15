package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Activity log (Stage 7, Task 31): read side + the unified writer for
// migration 018's activity_log table. The 018 schema already carries
// everything the plan's table needs under slightly different names —
// entity (the plan's table_name), entity_public_id (record_public_id),
// plus public_id and branch_id — so no new migration is needed.
//
// One row per audited action: who (user_id), what (action, a stable
// code like 'invoice.finalise' — the UI translates it), on which
// entity (entity + entity_public_id, never a row id), in which branch.
// NEVER log secrets: no passwords, tokens, or hashes — action codes
// and public ids only.
//
// Failure policy: EVERY audited business mutation writes its log row
// inside the same store transaction (LogTx — finalise, discount
// set, deletes, convert, stage transition, and the creates: customer, asset,
// employee, expense, quotation, wallet, treasury movement, counter
// reading). A log insert failure fails the whole transaction, so an
// action is never silently unaudited and never half-committed.
// Creates take the actor on their input struct (ActorID, or the
// existing CreatedBy/RecordedBy); actor 0 means a seed/bootstrap/test
// caller with no session user and skips the log row (the users.go
// NewUser pattern) — handlers always pass the session user.
// The only non-transactional writers left are auth login/logout
// (LogActivityDB): there is no business transaction to join — the
// session row is created/deleted by the auth layer, and failing a
// login/logout because the audit insert failed would lock the user
// out / strand a live session; those failures are server-logged.

// ActivityPageSize is the fixed page size of ListActivity (50/page).
const ActivityPageSize = 50

// ActivityEntry is one activity_log row, with the acting user's name
// joined in for display (empty when the user row is gone).
type ActivityEntry struct {
	ID             int64
	PublicID       string
	UserID         int64
	UserName       string
	Action         string
	Entity         string // the plan's "table"
	EntityPublicID string
	BranchID       int64
	CreatedAt      string
}

// ActivityFilter narrows ListActivity. Every non-empty field filters
// server-side; fields AND together. From/To are inclusive YYYY-MM-DD
// calendar days in server-local time (time.Local — the same zone
// display converts to): activityWhere turns them into Go-computed
// UTC bounds [from 00:00 local, to+1day 00:00 local) compared
// against the fixed ISO-UTC created_at strings, so the result does
// not depend on SQLite's localtime/TZ. UserID <= 0,
// empty Action/Table/Q mean "no filter". Page is 1-based; < 1 is 1.
type ActivityFilter struct {
	From   string
	To     string
	UserID int64
	Action string
	Table  string
	Q      string
	Page   int
}

// ActivityUser is one user option for the activity filter form.
type ActivityUser struct {
	ID   int64
	Name string
}

// activityExecer is satisfied by *sql.DB and *sql.Tx.
type activityExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// LogActivityDB writes one activity row outside any transaction,
// against a bare tenant DB handle. It exists ONLY for the auth
// handlers (login/logout — see the failure policy above); business
// mutations must use LogTx inside their own transaction. There is
// deliberately no Store.Log: a log-after-commit helper is how the
// creates lost atomicity. branchID <= 0 defaults to branch 1.
// Tenant DBs only — the system DB has no activity_log table.
func LogActivityDB(ctx context.Context, db *sql.DB, userID int64, action, table, recordID string, branchID int64) error {
	return logActivity(ctx, db, userID, action, table, recordID, branchID)
}

// LogTx writes one activity row inside the caller's transaction: the
// action and its audit row commit or roll back together.
func (s *Store) LogTx(ctx context.Context, tx *sql.Tx, userID int64, action, table, recordID string, branchID int64) error {
	return logActivity(ctx, tx, userID, action, table, recordID, branchID)
}

// logCreateTx writes a create's activity row inside the create's own
// transaction. actorID <= 0 (seed/bootstrap/test, no session user)
// skips the row, matching CreateUser's ActorID rule.
func (s *Store) logCreateTx(ctx context.Context, tx *sql.Tx, actorID int64, action, table, recordID string, branchID int64) error {
	if actorID <= 0 {
		return nil
	}
	return s.LogTx(ctx, tx, actorID, action, table, recordID, branchID)
}

func logActivity(ctx context.Context, q activityExecer, userID int64, action, table, recordID string, branchID int64) error {
	if branchID <= 0 {
		branchID = 1
	}
	publicID, err := newPublicID()
	if err != nil {
		return fmt.Errorf("generate activity log public id: %w", err)
	}
	if _, err := q.ExecContext(ctx,
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		publicID, userID, action, table, recordID, branchID,
	); err != nil {
		return fmt.Errorf("write activity log: %w", err)
	}
	return nil
}

// ListActivity returns one page (ActivityPageSize) of activity rows
// visible under sc (branch-scoped unless branches.cross), newest
// first, plus the total matching the same predicate. All filter
// values are parameter-bound; Q is a LIKE substring over
// action/entity/entity_public_id with %, _ and \ escaped (Task 22
// pattern), so searching "%" matches nothing but a literal percent.
// Bad From/To dates (or From after To) are an Arabic error, never a
// silently ignored filter.
func (s *Store) ListActivity(ctx context.Context, sc BranchScope, f ActivityFilter) ([]ActivityEntry, int, error) {
	where, args, err := activityWhere(sc, f)
	if err != nil {
		return nil, 0, err
	}
	page := f.Page
	if page < 1 {
		page = 1
	}

	var total int
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM activity_log a"+where, args...,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count activity: %w", err)
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT a.id, a.public_id, a.user_id, COALESCE(u.name, ''),
		        a.action, a.entity, a.entity_public_id, a.branch_id, a.created_at
		 FROM activity_log a
		 LEFT JOIN users u ON u.id = a.user_id`+where+`
		 ORDER BY a.id DESC LIMIT ? OFFSET ?`,
		append(args, ActivityPageSize, (page-1)*ActivityPageSize)...,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list activity: %w", err)
	}
	defer rows.Close()
	var entries []ActivityEntry
	for rows.Next() {
		var e ActivityEntry
		if err := rows.Scan(&e.ID, &e.PublicID, &e.UserID, &e.UserName,
			&e.Action, &e.Entity, &e.EntityPublicID, &e.BranchID, &e.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("scan activity: %w", err)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list activity: %w", err)
	}
	return entries, total, nil
}

// activityWhere builds the shared WHERE fragment (with leading
// " WHERE", or "" when nothing filters) and its bound args. Only
// fixed clause strings are concatenated; every value is a parameter.
func activityWhere(sc BranchScope, f ActivityFilter) (string, []any, error) {
	var conds []string
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		conds = append(conds, "a."+clause)
		args = append(args, cargs...)
	}
	from := strings.TrimSpace(f.From)
	to := strings.TrimSpace(f.To)
	// Local calendar days -> UTC instant bounds. created_at is
	// stored in one fixed ISO-UTC format
	// (strftime '%Y-%m-%dT%H:%M:%fZ'), so lexicographic string
	// comparison against bounds in the same format is exact,
	// millisecond boundaries included.
	parseLocalDay := func(d string) (time.Time, error) {
		return time.ParseInLocation("2006-01-02", d, time.Local)
	}
	utcBound := func(t time.Time) string {
		return t.UTC().Format("2006-01-02T15:04:05.000") + "Z"
	}
	var fromDay, toDay, toNextDay time.Time
	var err error
	if from != "" {
		if fromDay, err = parseLocalDay(from); err != nil {
			return "", nil, validationErrorf("اكتب التاريخ صح بصيغة سنة-شهر-يوم، زي 2026-12-01")
		}
	}
	if to != "" {
		if toDay, err = parseLocalDay(to); err != nil {
			return "", nil, validationErrorf("اكتب التاريخ صح بصيغة سنة-شهر-يوم، زي 2026-12-01")
		}
		// Next calendar date FIRST, then resolve its local
		// midnight: toDay.AddDate would preserve a normalized
		// wall time when To's own midnight does not exist (DST
		// starts at midnight, e.g. Egypt 2026-04-24 00:00 ->
		// 01:00), putting the bound an hour late and letting
		// the next day's first hour match.
		toDate, err := time.Parse("2006-01-02", to)
		if err != nil {
			return "", nil, validationErrorf("اكتب التاريخ صح بصيغة سنة-شهر-يوم، زي 2026-12-01")
		}
		if toNextDay, err = parseLocalDay(toDate.AddDate(0, 0, 1).Format("2006-01-02")); err != nil {
			return "", nil, validationErrorf("اكتب التاريخ صح بصيغة سنة-شهر-يوم، زي 2026-12-01")
		}
	}
	if from != "" && to != "" && fromDay.After(toDay) {
		return "", nil, validationErrorf("تاريخ البداية بعد تاريخ النهاية — راجع الفترة")
	}
	if from != "" {
		conds = append(conds, "a.created_at >= ?")
		args = append(args, utcBound(fromDay))
	}
	if to != "" {
		conds = append(conds, "a.created_at < ?")
		args = append(args, utcBound(toNextDay))
	}
	if f.UserID > 0 {
		conds = append(conds, "a.user_id = ?")
		args = append(args, f.UserID)
	}
	if action := strings.TrimSpace(f.Action); action != "" {
		conds = append(conds, "a.action = ?")
		args = append(args, action)
	}
	if table := strings.TrimSpace(f.Table); table != "" {
		conds = append(conds, "a.entity = ?")
		args = append(args, table)
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		pattern := "%" + escapeLike(q) + "%"
		conds = append(conds,
			`(a.action LIKE ? ESCAPE '\' OR a.entity LIKE ? ESCAPE '\'
			  OR a.entity_public_id LIKE ? ESCAPE '\')`)
		args = append(args, pattern, pattern, pattern)
	}
	if len(conds) == 0 {
		return "", args, nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args, nil
}

// ActivityFacets returns the filter-form options visible under sc:
// distinct actions, distinct entities, and the users who appear in
// the (scoped) log, name-joined. Sorted for a stable form.
func (s *Store) ActivityFacets(ctx context.Context, sc BranchScope) (actions, tables []string, users []ActivityUser, err error) {
	where, args, err := activityWhere(sc, ActivityFilter{})
	if err != nil {
		return nil, nil, nil, err
	}
	distinct := func(column string) ([]string, error) {
		rows, err := s.db.QueryContext(ctx,
			"SELECT DISTINCT a."+column+" FROM activity_log a"+where+" ORDER BY 1", args...)
		if err != nil {
			return nil, fmt.Errorf("activity facets: %w", err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return nil, fmt.Errorf("scan activity facet: %w", err)
			}
			out = append(out, v)
		}
		return out, rows.Err()
	}
	if actions, err = distinct("action"); err != nil {
		return nil, nil, nil, err
	}
	if tables, err = distinct("entity"); err != nil {
		return nil, nil, nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT a.user_id, COALESCE(u.name, '')
		 FROM activity_log a LEFT JOIN users u ON u.id = a.user_id`+where+`
		 ORDER BY 2, 1`, args...)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("activity facet users: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var u ActivityUser
		if err := rows.Scan(&u.ID, &u.Name); err != nil {
			return nil, nil, nil, fmt.Errorf("scan activity facet user: %w", err)
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("activity facet users: %w", err)
	}
	return actions, tables, users, nil
}
