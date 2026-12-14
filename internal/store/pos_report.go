package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"printflow-go/internal/money"
)

// POS report aggregates (EgyPrint gap audit 2026-12-14): sales,
// refunds, fees and net from the existing pos_sales rows, grouped
// by payment method, terminal and day. No new tables — a refund
// subtracts from the group it was recorded in (its own shift/day),
// matching shift reconciliation. Branch-scoped like every POS read;
// from/to are inclusive YYYY-MM-DD bounds on the sale day (empty =
// unbounded on that side).

// POSReportRow is one group line. Net = Sales - Refunds (fees are
// already inside the sale amount, shown separately for reference).
type POSReportRow struct {
	Label      string
	Kind       string // method kind / "" for terminal and day rows
	SalesCount int
	Sales      money.Piaster
	Refunds    money.Piaster
	Fees       money.Piaster
	Net        money.Piaster
}

// POSReport is the three groupings over one period.
type POSReport struct {
	ByMethod   []POSReportRow
	ByTerminal []POSReportRow
	ByDay      []POSReportRow
}

// POSSalesReport aggregates pos_sales in scope between from and to
// (inclusive days; "" = open-ended). A malformed date or from after
// to is a validation error, never a silent empty report.
func (s *Store) POSSalesReport(ctx context.Context, sc BranchScope, from, to string) (POSReport, error) {
	from, to = strings.TrimSpace(from), strings.TrimSpace(to)
	for _, d := range []string{from, to} {
		if d != "" {
			if _, err := time.Parse("2006-01-02", d); err != nil {
				return POSReport{}, validationErrorf("التاريخ لازم يكون بصيغة سنة-شهر-يوم")
			}
		}
	}
	if from != "" && to != "" && from > to {
		return POSReport{}, validationErrorf("تاريخ البداية بعد تاريخ النهاية")
	}
	where := "1 = 1"
	var args []any
	if clause, cargs := BranchScopeClause(sc); clause != "" {
		where += " AND ps." + clause
		args = append(args, cargs...)
	}
	if from != "" {
		where += " AND substr(ps.created_at, 1, 10) >= ?"
		args = append(args, from)
	}
	if to != "" {
		where += " AND substr(ps.created_at, 1, 10) <= ?"
		args = append(args, to)
	}
	agg := `
		COALESCE(SUM(CASE WHEN ps.kind = 'sale' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN ps.kind = 'sale' THEN ps.amount ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN ps.kind = 'refund' THEN ps.amount ELSE 0 END), 0),
		COALESCE(SUM(ps.fee_amount), 0)`
	var report POSReport
	for _, group := range []struct {
		dst   *[]POSReportRow
		query string
	}{
		{&report.ByMethod, `SELECT COALESCE(m.name, ps.method_kind), ps.method_kind, ` + agg + `
			FROM pos_sales ps LEFT JOIN pos_payment_methods m ON m.id = ps.payment_method_id
			WHERE ` + where + ` GROUP BY ps.payment_method_id, ps.method_kind ORDER BY 4 DESC, 1`},
		{&report.ByTerminal, `SELECT t.name, '', ` + agg + `
			FROM pos_sales ps
			JOIN pos_shifts sh ON sh.id = ps.shift_id
			JOIN pos_terminals t ON t.id = sh.terminal_id
			WHERE ` + where + ` GROUP BY t.id ORDER BY 4 DESC, 1`},
		{&report.ByDay, `SELECT substr(ps.created_at, 1, 10), '', ` + agg + `
			FROM pos_sales ps
			WHERE ` + where + ` GROUP BY 1 ORDER BY 1 DESC`},
	} {
		rows, err := s.db.QueryContext(ctx, group.query, args...)
		if err != nil {
			return POSReport{}, fmt.Errorf("pos sales report: %w", err)
		}
		for rows.Next() {
			var row POSReportRow
			var sales, refunds, fees int64
			if err := rows.Scan(&row.Label, &row.Kind, &row.SalesCount, &sales, &refunds, &fees); err != nil {
				rows.Close()
				return POSReport{}, fmt.Errorf("scan pos sales report: %w", err)
			}
			row.Sales, row.Refunds, row.Fees = money.Piaster(sales), money.Piaster(refunds), money.Piaster(fees)
			row.Net = row.Sales - row.Refunds
			*group.dst = append(*group.dst, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return POSReport{}, fmt.Errorf("pos sales report: %w", err)
		}
		rows.Close()
	}
	return report, nil
}
