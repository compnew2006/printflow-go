// Package store is the tenant-database data layer: one Store per tenant
// DB handle, holding the tenant's effective limits (MT4) so creates can
// enforce them. The Store is the only place branch-scoped queries are
// built — every query over a branch-scoped table goes through
// BranchScopeClause, so a branch user can never see another branch's
// rows by forgetting a WHERE clause (that would be an IDOR-equivalent
// leak; MT7's visibility test pins it).
//
// Branch-scoped tables rule (MT7, binding for all later tasks): every
// branch-scoped table (invoices, orders, wallets, movements, branch
// stock) carries `branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES
// branches(id)`, so a row with no branch belongs to the default branch
// (id = 1, "الفرع الرئيسي"). Customers are shared across branches (one
// record per tenant); branch-scoped balances are computed per branch
// from that branch's invoices/payments. Stock lives in
// branch_stock(paper_id, branch_id, qty, UNIQUE(paper_id, branch_id))
// (Task 14) — it is NOT created here.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"

	"printflow-go/internal/limits"
)

// Store is a tenant's data layer: the tenant DB handle plus the
// tenant's effective limits, resolved by the caller via limits.For
// (system DB + tenant id) and passed in once. Limits are a snapshot
// taken at construction; a caller that needs fresh overrides
// re-resolves them and builds a new Store.
type Store struct {
	db  *sql.DB
	lim limits.Limits
}

// NewStore returns a Store over the tenant database db, enforcing lim.
func NewStore(db *sql.DB, lim limits.Limits) *Store {
	return &Store{db: db, lim: lim}
}

// Branch is one physical print-shop branch of the tenant.
type Branch struct {
	ID        int64
	PublicID  string
	Name      string
	Address   string
	Phone     string
	CreatedAt string
}

// CreateBranch inserts a new branch, enforcing the branches limit FIRST
// via limits.CheckBranches (which produces the friendly limit error).
// The insert itself is a guarded single statement — INSERT ... SELECT
// ... WHERE (SELECT COUNT(*) FROM branches) < MaxBranches — so it is
// atomic under SQLite's write lock: two concurrent creates at the limit
// cannot both insert. Since Task 38 the DSN sets _txlock=immediate, so
// the preceding check also runs under the write lock; the guarded
// insert stays as belt-and-braces. An empty name is rejected.
func (s *Store) CreateBranch(ctx context.Context, name string) (Branch, error) {
	return s.createBranch(ctx, name, "", "", 0)
}

// CreateBranchDetails is CreateBranch with address/phone (settings
// center branches page), same limit enforcement, activity-logged.
func (s *Store) CreateBranchDetails(ctx context.Context, name, address, phone string, actorID int64) (Branch, error) {
	return s.createBranch(ctx, name, address, phone, actorID)
}

func (s *Store) createBranch(ctx context.Context, name, address, phone string, actorID int64) (Branch, error) {
	name = strings.TrimSpace(name)
	address = strings.TrimSpace(address)
	phone = strings.TrimSpace(phone)
	if name == "" {
		return Branch{}, validationErrorf("اسم الفرع مطلوب")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Branch{}, fmt.Errorf("begin create branch: %w", err)
	}
	defer tx.Rollback()
	if err := limits.CheckBranches(tx, s.lim); err != nil {
		return Branch{}, err
	}
	publicID, err := newPublicID()
	if err != nil {
		return Branch{}, fmt.Errorf("generate branch public id: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO branches (public_id, name, address, phone)
		 SELECT ?, ?, ?, ? WHERE (SELECT COUNT(*) FROM branches) < ?`,
		publicID, name, address, phone, s.lim.MaxBranches,
	)
	if err != nil {
		return Branch{}, fmt.Errorf("insert branch: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Branch{}, fmt.Errorf("branch insert rows affected: %w", err)
	}
	if affected == 0 {
		// The guarded insert refused: the branch count reached the
		// limit after CheckBranches passed (a concurrent create filled
		// the last slot). Re-derive the limit error from CheckBranches
		// so the message stays in one place.
		if err := limits.CheckBranches(tx, s.lim); err != nil {
			return Branch{}, err
		}
		return Branch{}, limits.NewLimitError("وصلت للحد الأقصى لعدد الفروع (%d) — تواصل مع الإدارة لزيادة الحد", s.lim.MaxBranches)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Branch{}, fmt.Errorf("branch row id: %w", err)
	}
	if actorID > 0 {
		// Audit under branch 1: an audit row in the new branch would
		// FK-block deleting it while it is still unused.
		if err := s.LogTx(ctx, tx, actorID, "settings.branch.create", "branch", publicID, 1); err != nil {
			return Branch{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Branch{}, fmt.Errorf("commit create branch: %w", err)
	}
	return Branch{ID: id, PublicID: publicID, Name: name, Address: address, Phone: phone}, nil
}

// ListBranches returns all of the tenant's branches in id order — the
// seeded default branch (id = 1) first.
func (s *Store) ListBranches(ctx context.Context) ([]Branch, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, name, COALESCE(address, ''), COALESCE(phone, ''),
		        created_at FROM branches ORDER BY id`,
	)
	if err != nil {
		return nil, fmt.Errorf("list branches: %w", err)
	}
	defer rows.Close()
	var branches []Branch
	for rows.Next() {
		var b Branch
		if err := rows.Scan(&b.ID, &b.PublicID, &b.Name, &b.Address, &b.Phone, &b.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan branch: %w", err)
		}
		branches = append(branches, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list branches: %w", err)
	}
	return branches, nil
}

// BranchScope selects which branch's rows a query may see. CrossBranch
// is the management view (permission branches.cross): every branch.
// Otherwise only BranchID's rows are visible.
type BranchScope struct {
	BranchID    int64
	CrossBranch bool
}

// BranchScopeClause returns the WHERE clause fragment for sc (without
// the WHERE keyword) plus its arguments: "branch_id = ?" with the
// branch id when the scope is a single branch, and "" (no filter) when
// the scope is cross-branch. Callers append " WHERE " + clause only
// when the clause is non-empty.
func BranchScopeClause(sc BranchScope) (clause string, args []any) {
	if sc.CrossBranch {
		return "", nil
	}
	return "branch_id = ?", []any{sc.BranchID}
}

// Order is the branch-visibility shape of a work order: identity and
// branch only. The full tracking row is TrackingOrder (Task 26,
// tracking.go); this stays minimal so the MT7 visibility test pins
// exactly the branch rule.
type Order struct {
	ID       int64
	PublicID string
	BranchID int64
}

// ListOrdersScoped returns the orders visible under sc: only BranchID's
// orders for a branch scope, every order for a cross-branch scope,
// from the real orders table (Task 26).
func (s *Store) ListOrdersScoped(ctx context.Context, sc BranchScope) ([]Order, error) {
	query := "SELECT id, public_id, branch_id FROM orders"
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		query += " WHERE " + clause
		args = append(args, cargs...)
	}
	query += " ORDER BY id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list scoped orders: %w", err)
	}
	defer rows.Close()
	var orders []Order
	for rows.Next() {
		var o Order
		if err := rows.Scan(&o.ID, &o.PublicID, &o.BranchID); err != nil {
			return nil, fmt.Errorf("scan order: %w", err)
		}
		orders = append(orders, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list scoped orders: %w", err)
	}
	return orders, nil
}

// BranchOrderCounts is the consolidated management view: the order count
// per branch plus the tenant total (the sum across branches), from the
// real orders table (Task 26).
func (s *Store) BranchOrderCounts(ctx context.Context) (map[int64]int, int, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT branch_id, COUNT(*) FROM orders GROUP BY branch_id",
	)
	if err != nil {
		return nil, 0, fmt.Errorf("branch order counts: %w", err)
	}
	defer rows.Close()
	perBranch := make(map[int64]int)
	total := 0
	for rows.Next() {
		var branchID int64
		var count int
		if err := rows.Scan(&branchID, &count); err != nil {
			return nil, 0, fmt.Errorf("scan branch order count: %w", err)
		}
		perBranch[branchID] = count
		total += count
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("branch order counts: %w", err)
	}
	return perBranch, total, nil
}

// newPublicID returns 12 random bytes, hex-encoded to 24 chars — the
// system-wide public-ID convention (same as tenant.newPublicID).
func newPublicID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
