package store_test

import (
	"context"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// True-cost defect, historical data: an external line bought in for
// 1010.00 with a 20% margin was stored by the old write path with
// cost_piasters = 121200 (margin baked into "cost"). Reports and job
// profitability must read the true cost (external_cost_piasters
// 101000) so no backfill is needed: with 10% discount the net revenue
// is 1090.80, VAT 14% makes the grand 1243.51, known cost is 1010.00
// and gross/job profit is 1090.80 - 1010.00 = 80.80 — never the old
// 1212.00 cost / -121.20 profit.
func TestExternalLineTrueCostReportsAndJobProfit(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	stmts := []string{
		`INSERT INTO invoices (id, public_id, number, status, discount_pct, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 'finalised', 10, 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'طباعة عند الغير', 1, 121200, 121200,
		         '{"tab":"external","qty":1,"external_cost_piasters":101000,"margin_pct":20,"profit_pct":0,"cost_piasters":121200,"after_profit_piasters":121200}', 1)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	scope := store.BranchScope{BranchID: 1}

	sum, err := s.MonthlySummary(ctx, scope, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if sum.SalesSubtotal != 109080 || sum.VAT != 15271 || sum.SalesGrand != 124351 {
		t.Fatalf("sales = subtotal %d vat %d grand %d, want 109080/15271/124351",
			sum.SalesSubtotal, sum.VAT, sum.SalesGrand)
	}
	if sum.CostKnown != 101000 || sum.CostKnownLines != 1 || sum.CostUnknownLines != 0 {
		t.Fatalf("known cost = %d lines %d unknown %d, want 101000/1/0",
			sum.CostKnown, sum.CostKnownLines, sum.CostUnknownLines)
	}
	if sum.GrossProfit != 8080 {
		t.Fatalf("gross profit = %d, want 8080 (109080 - 101000)", sum.GrossProfit)
	}

	jobs, totals, err := s.JobProfitability(ctx, scope, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v, want exactly 1", jobs)
	}
	job := jobs[0]
	if job.Revenue != 109080 || job.OtherCost != 101000 || job.Profit != 8080 ||
		job.OtherUnknownLines != 0 {
		t.Fatalf("job = revenue %d otherCost %d profit %d unknown %d, want 109080/101000/8080/0",
			job.Revenue, job.OtherCost, job.Profit, job.OtherUnknownLines)
	}
	if totals.OtherCost != 101000 || totals.Profit != 8080 {
		t.Fatalf("job totals = otherCost %d profit %d, want 101000/8080",
			totals.OtherCost, totals.Profit)
	}
}
