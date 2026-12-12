package store_test

import (
	"context"
	"strings"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// TestAddAndListAssetsScoped: assets are branch-scoped (MT7); the
// total is the scoped sum in piasters; cross-branch sees everything.
func TestAddAndListAssetsScoped(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	if _, err := db.Exec(
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')`,
	); err != nil {
		t.Fatal(err)
	}
	for _, a := range []store.FixedAsset{
		{Name: "ماكينة قص", Value: money.Piaster(12500050), AcquiredAt: "2026-01-15", BranchID: 1},
		{Name: "كمبيوتر", Value: money.Piaster(3000000), BranchID: 1},
		{Name: "ماكينة فرع تاني", Value: money.Piaster(99900), BranchID: 2},
	} {
		got, err := s.AddAsset(ctx, a)
		if err != nil {
			t.Fatalf("AddAsset(%+v): %v", a, err)
		}
		if got.ID == 0 || got.PublicID == "" || got.CreatedAt == "" || got.AcquiredAt == "" {
			t.Fatalf("AddAsset returned incomplete row: %+v", got)
		}
	}

	assets, total, err := s.ListAssets(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(assets) != 2 || total != money.Piaster(15500050) {
		t.Fatalf("branch 1: %d assets total %d, want 2 / 15500050", len(assets), total)
	}
	assets, total, err = s.ListAssets(ctx, store.BranchScope{BranchID: 1, CrossBranch: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(assets) != 3 || total != money.Piaster(15599950) {
		t.Fatalf("cross-branch: %d assets total %d, want 3 / 15599950", len(assets), total)
	}
}

// TestAddAssetRejectsBlankNameAndNegativeValue: Arabic errors, and a
// zero value is allowed (CHECK >= 0 in the migration).
func TestAddAssetRejectsBlankNameAndNegativeValue(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	if _, err := s.AddAsset(ctx, store.FixedAsset{Name: "   ", Value: 100}); err == nil ||
		!strings.Contains(err.Error(), "اسم الأصل مطلوب") {
		t.Fatalf("blank name err = %v, want Arabic اسم الأصل مطلوب", err)
	}
	if _, err := s.AddAsset(ctx, store.FixedAsset{Name: "أصل", Value: -1}); err == nil ||
		!strings.Contains(err.Error(), "قيمة الأصل") {
		t.Fatalf("negative value err = %v, want Arabic قيمة الأصل", err)
	}
	if _, err := s.AddAsset(ctx, store.FixedAsset{Name: "أصل صفر", Value: 0}); err != nil {
		t.Fatalf("zero value refused: %v", err)
	}
	assets, total, err := s.ListAssets(ctx, store.BranchScope{BranchID: 1})
	if err != nil || len(assets) != 1 || total != 0 {
		t.Fatalf("after rejects: %d assets total %d err %v, want 1 / 0", len(assets), total, err)
	}
}

// TestListExternalCosts: only finalised invoices' tab=external lines
// inside the period and branch scope. The amount prefers
// external_cost_piasters (the bought-in cost) over cost_piasters
// (margin-inflated); qty comes from pricing_json (stored qty is 1);
// a line with neither cost field is Unknown and excluded from the
// total — never qty x unit_price, never the stored line_total.
func TestListExternalCosts(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)
	stmts := []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')`,
		// In period, branch 1, external with recorded cost; line_total tampered.
		`INSERT INTO invoices (id, public_id, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000101', 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'طباعة خارجية', 1, 50000, 999, '{"tab":"external","qty":500,"external_cost_piasters":100000,"cost_piasters":125000}', 1)`,
		// In period, branch 1, external with NO cost fields: unknown,
		// excluded from the total (not 2 x 100.00).
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'تجليد خارجي', 2, 10000, 999, '{"tab":"external"}', 1)`,
		// Offset line on the same invoice: not external.
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'أوفست', 1, 70000, 70000, '{"tab":"offset","cost_piasters":60000}', 1)`,
		// Draft invoice: excluded.
		`INSERT INTO invoices (id, public_id, status, created_by, created_at, branch_id)
		 VALUES (2, 'inv000000000000000000102', 'draft', 1, '2026-12-11T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (2, 'مسودة خارجية', 1, 80000, 80000, '{"tab":"external","cost_piasters":80000}', 1)`,
		// Outside the period: excluded.
		`INSERT INTO invoices (id, public_id, status, created_by, created_at, branch_id)
		 VALUES (3, 'inv000000000000000000103', 'finalised', 1, '2026-11-20T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (3, 'خارجي نوفمبر', 1, 90000, 90000, '{"tab":"external","qty":10,"external_cost_piasters":90000,"cost_piasters":99000}', 1)`,
		// Other branch: excluded unless cross-branch.
		`INSERT INTO invoices (id, public_id, status, created_by, created_at, branch_id)
		 VALUES (4, 'inv000000000000000000104', 'finalised', 1, '2026-12-12T12:00:00.000Z', 2)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (4, 'خارجي فرع تاني', 1, 11000, 11000, '{"tab":"external","qty":7,"external_cost_piasters":11000,"cost_piasters":12100}', 2)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}

	costs, total, err := s.ListExternalCosts(ctx, store.BranchScope{BranchID: 1}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if len(costs) != 2 || total != money.Piaster(100000) {
		t.Fatalf("branch 1 Dec: %d costs total %d, want 2 / 100000 (%+v)", len(costs), total, costs)
	}
	// external_cost_piasters 100000 wins over margin-inflated
	// cost_piasters 125000; qty 500 from pricing_json, not stored 1.
	if costs[0].Amount != money.Piaster(100000) || costs[0].Qty != 500 || costs[0].Unknown {
		t.Fatalf("first cost = %+v, want amount 100000 qty 500 known", costs[0])
	}
	if !costs[1].Unknown || costs[1].Amount != 0 {
		t.Fatalf("costless line = %+v, want Unknown with amount 0 excluded", costs[1])
	}
	costs, total, err = s.ListExternalCosts(ctx, store.BranchScope{BranchID: 1, CrossBranch: true}, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	if len(costs) != 3 || total != money.Piaster(111000) {
		t.Fatalf("cross-branch Dec: %d costs total %d, want 3 / 111000", len(costs), total)
	}
	if _, _, err := s.ListExternalCosts(ctx, store.BranchScope{BranchID: 1}, "2026-13-01", "2026-12-31"); err == nil {
		t.Fatal("bad from date accepted")
	}
	if _, _, err := s.ListExternalCosts(ctx, store.BranchScope{BranchID: 1}, "2026-12-31", "2026-12-01"); err == nil {
		t.Fatal("from after to accepted")
	}
}
