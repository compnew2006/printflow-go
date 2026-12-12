package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"printflow-go/internal/money"
)

// Fixed assets + external-work costs (Stage 7, Task 33).
//
// Fixed assets are their own table (migration 028), branch-scoped
// (MT7). External-work costs deliberately have NO table of their
// own: the design doc records the original page as listing invoices
// with manual lines in the selected period («لا توجد فواتير بها
// بنود يدوية في الفترة المحددة», empty in December, all zero), and
// the plan says "external-work costs page listing manual invoice
// lines for the selected period" — so the source is invoice lines,
// not a separate entity. A line counts when its pricing_json tab is
// "external" and its invoice is finalised. Honest gap: no pricing
// tab produces tab=external lines yet (the work-order form prices
// offset/digital today; the external tab's formula is still
// [يحتاج تحققًا] in the design doc), so the page reads empty until
// that producer lands — it invents no rows in the meantime.
//
// Amount per line: the recorded cost (pricing_json cost_piasters,
// the calculators' convention — see reports.go) when present and
// valid; otherwise qty x unit_price recomputed. The stored
// line_total is never read (house rule: totals are recomputed).

// FixedAsset is one recorded fixed asset. Value is int64 piasters,
// zero allowed, never negative.
type FixedAsset struct {
	ID         int64
	PublicID   string
	Name       string
	Value      money.Piaster
	AcquiredAt string
	BranchID   int64
	CreatedAt  string
}

// AddAsset inserts one fixed asset, refusing a blank name and a
// negative value with Arabic errors. BranchID <= 0 defaults to the
// default branch (1); an empty AcquiredAt defaults to now.
func (s *Store) AddAsset(ctx context.Context, a FixedAsset) (FixedAsset, error) {
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" {
		return FixedAsset{}, fmt.Errorf("اسم الأصل مطلوب")
	}
	if a.Value < 0 {
		return FixedAsset{}, fmt.Errorf("قيمة الأصل ما ينفعش تكون بالسالب")
	}
	if a.BranchID <= 0 {
		a.BranchID = 1
	}
	publicID, err := newPublicID()
	if err != nil {
		return FixedAsset{}, fmt.Errorf("generate asset public id: %w", err)
	}
	var res interface{ LastInsertId() (int64, error) }
	if strings.TrimSpace(a.AcquiredAt) == "" {
		r, err := s.db.ExecContext(ctx,
			`INSERT INTO fixed_assets (public_id, name, value, branch_id)
			 VALUES (?, ?, ?, ?)`,
			publicID, a.Name, int64(a.Value), a.BranchID,
		)
		if err != nil {
			return FixedAsset{}, fmt.Errorf("insert asset: %w", err)
		}
		res = r
	} else {
		r, err := s.db.ExecContext(ctx,
			`INSERT INTO fixed_assets (public_id, name, value, acquired_at, branch_id)
			 VALUES (?, ?, ?, ?, ?)`,
			publicID, a.Name, int64(a.Value), strings.TrimSpace(a.AcquiredAt), a.BranchID,
		)
		if err != nil {
			return FixedAsset{}, fmt.Errorf("insert asset: %w", err)
		}
		res = r
	}
	id, err := res.LastInsertId()
	if err != nil {
		return FixedAsset{}, fmt.Errorf("asset row id: %w", err)
	}
	a.ID = id
	a.PublicID = publicID
	if err := s.db.QueryRowContext(ctx,
		"SELECT acquired_at, created_at FROM fixed_assets WHERE id = ?", id,
	).Scan(&a.AcquiredAt, &a.CreatedAt); err != nil {
		return FixedAsset{}, fmt.Errorf("read asset timestamps: %w", err)
	}
	return a, nil
}

// ListAssets returns the assets inside sc, newest first, and their
// total value in piasters (scoped the same way).
func (s *Store) ListAssets(ctx context.Context, sc BranchScope) ([]FixedAsset, money.Piaster, error) {
	clause, args := BranchScopeClause(sc)
	where := ""
	if clause != "" {
		where = " WHERE " + clause
	}
	var total int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COALESCE(SUM(value), 0) FROM fixed_assets"+where, args...,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("sum assets: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, public_id, name, value, acquired_at, branch_id, created_at
		 FROM fixed_assets`+where+` ORDER BY id DESC`, args...,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list assets: %w", err)
	}
	defer rows.Close()
	var assets []FixedAsset
	for rows.Next() {
		var a FixedAsset
		var value int64
		if err := rows.Scan(&a.ID, &a.PublicID, &a.Name, &value,
			&a.AcquiredAt, &a.BranchID, &a.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("scan asset: %w", err)
		}
		a.Value = money.Piaster(value)
		assets = append(assets, a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list assets: %w", err)
	}
	return assets, money.Piaster(total), nil
}

// ExternalCost is one external-work invoice line in a period.
type ExternalCost struct {
	InvoicePublicID string
	Label           string
	Qty             int
	// Amount is the line's cost: pricing_json cost_piasters when
	// recorded, else qty x unit_price recomputed.
	Amount   money.Piaster
	Date     string // invoice created_at, as stored
	BranchID int64
}

// ListExternalCosts returns the external-work lines (pricing_json
// tab=external) on finalised invoices whose server-local calendar
// day falls in the inclusive from..to period (reports convention),
// inside sc, newest invoice first, plus their total. Bad dates are
// the same Arabic errors reports use.
func (s *Store) ListExternalCosts(ctx context.Context, sc BranchScope, from, to string) ([]ExternalCost, money.Piaster, error) {
	if _, _, err := parseReportPeriod(from, to); err != nil {
		return nil, 0, err
	}
	query := `SELECT i.public_id, i.created_at, i.branch_id, l.label, l.qty, l.unit_price, l.pricing_json
		 FROM invoice_lines l JOIN invoices i ON i.id = l.invoice_id
		 WHERE i.status = ? AND date(i.created_at, 'localtime') BETWEEN ? AND ?`
	args := []any{InvoiceStatusFinalised, from, to}
	if !sc.CrossBranch {
		query += " AND i.branch_id = ?"
		args = append(args, sc.BranchID)
	}
	query += " ORDER BY i.id DESC, l.id ASC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list external costs: %w", err)
	}
	defer rows.Close()
	var costs []ExternalCost
	var total money.Piaster
	for rows.Next() {
		var c ExternalCost
		var unitPrice int64
		var pricingJSON string
		if err := rows.Scan(&c.InvoicePublicID, &c.Date, &c.BranchID,
			&c.Label, &c.Qty, &unitPrice, &pricingJSON); err != nil {
			return nil, 0, fmt.Errorf("scan external cost: %w", err)
		}
		if pricingJSONTab(pricingJSON) != "external" {
			continue
		}
		if cost, ok := pricingJSONCost(pricingJSON); ok {
			c.Amount = money.Piaster(cost)
		} else {
			if unitPrice > 0 && int64(c.Qty) > math.MaxInt64/unitPrice {
				return nil, 0, fmt.Errorf("external cost line amount overflow")
			}
			c.Amount = money.Piaster(int64(c.Qty) * unitPrice)
		}
		costs = append(costs, c)
		total += c.Amount
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list external costs: %w", err)
	}
	return costs, total, nil
}

// pricingJSONTab extracts the pricing tab from pricing_json; a
// missing/malformed document has no tab.
func pricingJSONTab(pricingJSON string) string {
	var record struct {
		Tab string `json:"tab"`
	}
	if err := json.Unmarshal([]byte(pricingJSON), &record); err != nil {
		return ""
	}
	return record.Tab
}
