package store

import (
	"context"
	"encoding/json"
	"fmt"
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
// "external" and its invoice is finalised. The producer exists on
// main: the work-order external tab (priceExternalLine) records
// external_cost_piasters (the bought-in cost) and margin_pct, and
// the finish pipeline adds qty plus cost_piasters — the true cost
// on new records, but margin-inflated on historical ones (the old
// write path stored cost+margin there), so external_cost_piasters
// is the one that always says what was paid outside.
//
// Amount per line: external_cost_piasters when present and valid,
// else cost_piasters (older/manual records), else UNKNOWN: the
// line is listed, labelled unknown, and excluded from the total.
// qty x unit_price is never invented as a cost, and the stored
// line_total is never read (house rule: totals are recomputed).
// Qty comes from pricing_json qty (the producer stores qty=1 in
// the column); the stored qty is only a fallback for records
// without one.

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
	// ActorID is create-input only: who records the asset, for the
	// in-transaction activity log. 0 skips the log row.
	ActorID int64
}

// AddAsset inserts one fixed asset, refusing a blank name and a
// negative value with Arabic errors. BranchID <= 0 defaults to the
// default branch (1); an empty AcquiredAt defaults to now.
func (s *Store) AddAsset(ctx context.Context, a FixedAsset) (FixedAsset, error) {
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" {
		return FixedAsset{}, validationErrorf("اسم الأصل مطلوب")
	}
	if a.Value < 0 {
		return FixedAsset{}, validationErrorf("قيمة الأصل ما ينفعش تكون بالسالب")
	}
	if a.BranchID <= 0 {
		a.BranchID = 1
	}
	publicID, err := newPublicID()
	if err != nil {
		return FixedAsset{}, fmt.Errorf("generate asset public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return FixedAsset{}, fmt.Errorf("begin add asset: %w", err)
	}
	defer tx.Rollback()
	var res interface{ LastInsertId() (int64, error) }
	if strings.TrimSpace(a.AcquiredAt) == "" {
		r, err := tx.ExecContext(ctx,
			`INSERT INTO fixed_assets (public_id, name, value, branch_id)
			 VALUES (?, ?, ?, ?)`,
			publicID, a.Name, int64(a.Value), a.BranchID,
		)
		if err != nil {
			return FixedAsset{}, fmt.Errorf("insert asset: %w", err)
		}
		res = r
	} else {
		r, err := tx.ExecContext(ctx,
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
	if err := tx.QueryRowContext(ctx,
		"SELECT acquired_at, created_at FROM fixed_assets WHERE id = ?", id,
	).Scan(&a.AcquiredAt, &a.CreatedAt); err != nil {
		return FixedAsset{}, fmt.Errorf("read asset timestamps: %w", err)
	}
	if err := s.logCreateTx(ctx, tx, a.ActorID, "asset.create", "asset", publicID, a.BranchID); err != nil {
		return FixedAsset{}, err
	}
	if err := tx.Commit(); err != nil {
		return FixedAsset{}, fmt.Errorf("commit add asset: %w", err)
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
	// Amount is the line's external cost: pricing_json
	// external_cost_piasters preferred over cost_piasters
	// (margin-inflated on historical records). Unknown lines
	// carry Amount 0 and are excluded from the total.
	Amount   money.Piaster
	Unknown  bool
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
	query := `SELECT i.public_id, i.created_at, i.branch_id, l.label, l.qty, l.pricing_json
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
		var pricingJSON string
		if err := rows.Scan(&c.InvoicePublicID, &c.Date, &c.BranchID,
			&c.Label, &c.Qty, &pricingJSON); err != nil {
			return nil, 0, fmt.Errorf("scan external cost: %w", err)
		}
		record, ok := parseExternalPricing(pricingJSON)
		if !ok {
			continue
		}
		if record.Qty != nil && *record.Qty > 0 {
			c.Qty = *record.Qty
		}
		switch {
		case record.ExternalCostPiasters != nil && *record.ExternalCostPiasters >= 0:
			c.Amount = money.Piaster(*record.ExternalCostPiasters)
		case record.CostPiasters != nil && *record.CostPiasters >= 0:
			c.Amount = money.Piaster(*record.CostPiasters)
		default:
			c.Unknown = true
		}
		costs = append(costs, c)
		if !c.Unknown {
			total += c.Amount
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list external costs: %w", err)
	}
	return costs, total, nil
}

// externalPricing is the tab=external pricing_json record as the
// producer writes it (priceExternalLine + finishBasisLine).
type externalPricing struct {
	Tab                  string `json:"tab"`
	Qty                  *int   `json:"qty"`
	ExternalCostPiasters *int64 `json:"external_cost_piasters"`
	CostPiasters         *int64 `json:"cost_piasters"`
}

// parseExternalPricing returns the record only for a well-formed
// tab=external document; anything else is not an external line.
func parseExternalPricing(pricingJSON string) (externalPricing, bool) {
	var record externalPricing
	if err := json.Unmarshal([]byte(pricingJSON), &record); err != nil {
		return externalPricing{}, false
	}
	return record, record.Tab == "external"
}
