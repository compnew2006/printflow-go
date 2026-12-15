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
// UTC bounds [first instant of From's local day, first instant of
// the local day after To) compared against the fixed ISO-UTC
// created_at strings, so the result does not depend on SQLite's
// localtime/TZ. UserID <= 0, empty Action/Table/Q mean "no filter".
// Page is 1-based; < 1 is 1.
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
	// millisecond boundaries included. Both bounds are the TRUE
	// first instant of a local calendar day (localDayStart), not
	// a ParseInLocation midnight: when DST starts at midnight
	// that midnight does not exist and Go normalizes it forward
	// in positive-offset zones (Africa/Cairo 2026-04-24 ->
	// 01:00 +03) but BACKWARD in negative-offset zones
	// (America/Santiago 2026-09-06 -> 2026-09-05 23:00 -04,
	// America/Havana 2026-03-08 -> 2026-03-07 23:00 -05), which
	// would cut the previous day's last hour off a To bound and
	// start a From bound an hour early.
	utcBound := func(t time.Time) string {
		return t.UTC().Format("2006-01-02T15:04:05.000") + "Z"
	}
	// Calendar dates parse in UTC purely as (year, month, day)
	// carriers for validation and comparison; localDayStart
	// resolves them against time.Local.
	var fromDate, toDate time.Time
	var err error
	if from != "" {
		if fromDate, err = time.Parse("2006-01-02", from); err != nil {
			return "", nil, validationErrorf("اكتب التاريخ صح بصيغة سنة-شهر-يوم، زي 2026-12-01")
		}
	}
	if to != "" {
		if toDate, err = time.Parse("2006-01-02", to); err != nil {
			return "", nil, validationErrorf("اكتب التاريخ صح بصيغة سنة-شهر-يوم، زي 2026-12-01")
		}
	}
	if from != "" && to != "" && fromDate.After(toDate) {
		return "", nil, validationErrorf("تاريخ البداية بعد تاريخ النهاية — راجع الفترة")
	}
	if from != "" {
		conds = append(conds, "a.created_at >= ?")
		args = append(args, utcBound(localDayStart(fromDate, time.Local)))
	}
	if to != "" {
		// Next CALENDAR date first, then its true local-day
		// start: adding a day to To's own resolved start would
		// preserve a normalized wall time when To's midnight
		// does not exist (Egypt 2026-04-24 starts 01:00).
		conds = append(conds, "a.created_at < ?")
		args = append(args, utcBound(localDayStart(toDate.AddDate(0, 0, 1), time.Local)))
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

// localDayStart returns the first instant (millisecond precision,
// matching created_at) whose calendar date in loc is the requested
// date — day carries that date as a UTC-midnight (year, month, day).
// Local midnight itself may not exist (DST spring-forward at
// midnight) or may occur twice (fall-back over midnight), and
// time.ParseInLocation's normalization of a nonexistent midnight is
// direction-dependent (forward in Africa/Cairo, backward into the
// previous day in America/Santiago and America/Havana), so the
// start is found by binary-searching the first instant whose local
// date is >= the requested date instead of trusting a parsed
// midnight. The >= (not ==) also handles a wholly skipped local
// date (Pacific/Apia 2011-12-30): it resolves to the next existing
// day's start, so From=To=<skipped> is an empty range and
// To=<day before skipped> still ends at the first instant after it.
func localDayStart(day time.Time, loc *time.Location) time.Time {
	year, month, date := day.Date()
	atLeast := func(ms int64) bool {
		y, m, d := time.UnixMilli(ms).In(loc).Date()
		if y != year {
			return y > year
		}
		if m != month {
			return m > month
		}
		return d >= date
	}
	// Bracket: no zone offset comes near 48h, so the local date at
	// lo is before the requested date and at hi after it.
	utcMidnight := time.Date(year, month, date, 0, 0, 0, 0, time.UTC)
	lo := utcMidnight.Add(-48 * time.Hour).UnixMilli() // atLeast(lo) == false
	hi := utcMidnight.Add(48 * time.Hour).UnixMilli()  // atLeast(hi) == true
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if atLeast(mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	start := time.UnixMilli(hi).In(loc)
	// A fall-back crossing midnight can make the local date briefly
	// regress (requested date, then previous date, then requested
	// again), so the binary search may land on the second segment
	// while ParseInLocation lands on the first. Prefer the parsed
	// candidate when it is inside the requested date and earlier;
	// in ordinary zones the searched start is <= the candidate
	// (equal, or the first of an ambiguous midnight), so this
	// changes nothing there. A candidate normalized backward into
	// the previous day (Santiago/Havana) is never preferred.
	if candidate, err := time.ParseInLocation("2006-01-02",
		utcMidnight.Format("2006-01-02"), loc); err == nil && candidate.Before(start) {
		if y, m, d := candidate.Date(); y == year && m == month && d == date {
			return candidate
		}
	}
	return start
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
