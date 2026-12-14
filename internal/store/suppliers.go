package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"printflow-go/internal/money"
)

// Supplier is one tenant-level supplier record, shared across the
// tenant's branches (MT7: no branch_id, same as customers).
//
// Balance is int64 piasters with this sign convention: a POSITIVE
// balance is the amount owed TO the supplier (the audit's presentation
// — 4 suppliers, 33,500 EGP owed); a negative balance is prepaid
// credit in the print shop's favour.
type Supplier struct {
	ID        int64
	PublicID  string
	Name      string
	Phone     string
	Balance   money.Piaster
	CreatedAt string
}

// AddSupplier inserts one supplier. The name must be non-empty after
// trimming; the phone is optional and stored as given (trimmed only).
// Balance is the opening balance in piasters (positive = owed to the
// supplier) — seeding/import only; the create form never binds it
// (Task 23 pattern).
func (s *Store) AddSupplier(ctx context.Context, sup Supplier) (Supplier, error) {
	sup.Name = strings.TrimSpace(sup.Name)
	if sup.Name == "" {
		return Supplier{}, validationErrorf("اسم المورد مطلوب")
	}
	sup.Phone = strings.TrimSpace(sup.Phone)
	publicID, err := newPublicID()
	if err != nil {
		return Supplier{}, fmt.Errorf("generate supplier public id: %w", err)
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO suppliers (public_id, name, phone, balance) VALUES (?, ?, ?, ?)`,
		publicID, sup.Name, sup.Phone, int64(sup.Balance),
	)
	if err != nil {
		return Supplier{}, fmt.Errorf("insert supplier: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Supplier{}, fmt.Errorf("supplier row id: %w", err)
	}
	sup.ID = id
	sup.PublicID = publicID
	if err := s.db.QueryRowContext(ctx,
		"SELECT created_at FROM suppliers WHERE id = ?", id,
	).Scan(&sup.CreatedAt); err != nil {
		return Supplier{}, fmt.Errorf("read supplier created_at: %w", err)
	}
	return sup, nil
}

// ListSuppliers returns one page of suppliers in id order, the total
// number of suppliers (independent of the page), and the total owed:
// the sum of POSITIVE balances only, in piasters — a prepaid supplier
// does not offset what is owed to the others (same convention as
// TotalCustomerDebt). A limit <= 0 falls back to 20 and a negative
// offset is treated as 0.
func (s *Store) ListSuppliers(ctx context.Context, limit, offset int) ([]Supplier, int, money.Piaster, error) {
	return s.SearchSuppliers(ctx, "", limit, offset)
}

// SearchSuppliers is ListSuppliers filtered by q (name OR phone
// contains q, LIKE-escaped like SearchCustomers). The total counts
// matching suppliers only; total owed stays tenant-wide, matching
// the customers page where total debt ignores the search.
func (s *Store) SearchSuppliers(ctx context.Context, q string, limit, offset int) ([]Supplier, int, money.Piaster, error) {
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	pattern := "%" + escapeLike(strings.TrimSpace(q)) + "%"
	var total int
	var owed int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*),
		        COALESCE((SELECT SUM(balance) FROM suppliers WHERE balance > 0), 0)
		 FROM suppliers
		 WHERE name LIKE ? ESCAPE '\' OR phone LIKE ? ESCAPE '\'`,
		pattern, pattern,
	).Scan(&total, &owed); err != nil {
		return nil, 0, 0, fmt.Errorf("count suppliers: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, name, phone, balance, created_at
		 FROM suppliers
		 WHERE name LIKE ? ESCAPE '\' OR phone LIKE ? ESCAPE '\'
		 ORDER BY id LIMIT ? OFFSET ?`, pattern, pattern, limit, offset,
	)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("list suppliers: %w", err)
	}
	defer rows.Close()
	var suppliers []Supplier
	for rows.Next() {
		var sup Supplier
		var balance int64
		if err := rows.Scan(&sup.ID, &sup.PublicID, &sup.Name, &sup.Phone, &balance, &sup.CreatedAt); err != nil {
			return nil, 0, 0, fmt.Errorf("scan supplier: %w", err)
		}
		sup.Balance = money.Piaster(balance)
		suppliers = append(suppliers, sup)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, fmt.Errorf("list suppliers: %w", err)
	}
	return suppliers, total, money.Piaster(owed), nil
}

// ErrSupplierNotFound is returned by SupplierByPublicID for an unknown
// supplier public id.
var ErrSupplierNotFound = errors.New("supplier not found")

// SupplierByPublicID resolves a supplier by its public id (the only id
// a form may name), or ErrSupplierNotFound.
func (s *Store) SupplierByPublicID(ctx context.Context, publicID string) (Supplier, error) {
	var sup Supplier
	var balance int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, public_id, name, phone, balance, created_at
		 FROM suppliers WHERE public_id = ?`, publicID,
	).Scan(&sup.ID, &sup.PublicID, &sup.Name, &sup.Phone, &balance, &sup.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Supplier{}, ErrSupplierNotFound
		}
		return Supplier{}, fmt.Errorf("load supplier: %w", err)
	}
	sup.Balance = money.Piaster(balance)
	return sup, nil
}
