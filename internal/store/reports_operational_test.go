package store_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

// Operational reports (reports index): each slug is one uniform
// table set computed from existing rows only, branch-scoped like
// MonthlySummary. Seed: branch 1 + 2, customers with opening +
// finalised invoice - payment, supplier with open PO, papers with
// branch stock (one paper has no stock row at all), orders in
// stages (one overdue), POS sales/refund, expenses by label.
func seedOperationalReports(t *testing.T, db *sql.DB) {
	t.Helper()
	stmts := []string{
		`INSERT INTO branches (id, public_id, name) VALUES (2, '000000000000000000000002', 'فرع تاني')`,
		// Customer A: opening 100.00 + finalised grand 114.00 (100 + 14% VAT)
		// - payment 14.00 = 200.00 owed. Customer B: opening -50.00 credit.
		// Customer C: zero, excluded.
		`INSERT INTO customers (id, public_id, name, phone, balance) VALUES (1, 'cust00000000000000000001', 'عميل أ', '0100', 10000)`,
		`INSERT INTO customers (id, public_id, name, phone, balance) VALUES (2, 'cust00000000000000000002', 'عميل ب', '0200', -5000)`,
		`INSERT INTO customers (id, public_id, name, phone, balance) VALUES (3, 'cust00000000000000000003', 'عميل ج', '', 0)`,
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (1, 'inv000000000000000000001', '1', 1, 'finalised', 1, '2026-12-10T12:00:00.000Z', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'طباعة', 2, 5000, 10000, '{}', 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (1, 'تصميم', 1, 3000, 3000, '{}', 1)`,
		// Branch-2 finalised invoice: only cross-branch / branch-2 scope.
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, created_at, branch_id)
		 VALUES (2, 'inv000000000000000000002', '2', NULL, 'finalised', 1, '2026-12-11T12:00:00.000Z', 2)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, pricing_json, branch_id)
		 VALUES (2, 'طباعة', 1, 7000, 7000, '{}', 2)`,
		`INSERT INTO payments (public_id, invoice_id, branch_id, amount, method, paid_at)
		 VALUES ('pay000000000000000000001', 1, 1, 1400, 'cash', '2026-12-12T12:00:00.000Z')`,
		// Supplier owed 300.00 with an open PO: 10 ordered, 4 received @ 20.00
		// => 120.00 still to receive. Supplier 2: prepaid, no PO.
		`INSERT INTO suppliers (id, public_id, name, phone, balance) VALUES (1, 'sup000000000000000000001', 'مورد أ', '0300', 30000)`,
		`INSERT INTO suppliers (id, public_id, name, phone, balance) VALUES (2, 'sup000000000000000000002', 'مورد ب', '', -1000)`,
		`INSERT INTO papers (id, public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets)
		 VALUES (1, 'pap000000000000000000001', 'كوشيه', 300, 700, 1000, 500, 5)`,
		`INSERT INTO papers (id, public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets)
		 VALUES (2, 'pap000000000000000000002', 'دوبلكس', 350, 700, 1000, 600, 0)`,
		`INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (1, 1, 5)`,
		`INSERT INTO branch_stock (paper_id, branch_id, qty) VALUES (1, 2, 99)`,
		// Paper 2 has NO branch_stock row: honestly zero everywhere.
		`INSERT INTO users (id, public_id, login, password_hash, name, role)
		 VALUES (1, 'usr000000000000000000001', 'seller1', 'x', 'بائع أ', 'management')`,
		`INSERT INTO purchase_orders (id, public_id, supplier_id, branch_id, status, created_at)
		 VALUES (1, 'po0000000000000000000001', 1, 1, 'partial', '2026-12-09T12:00:00.000Z')`,
		`INSERT INTO purchase_order_lines (public_id, po_id, paper_id, qty_ordered, qty_received, unit_price)
		 VALUES ('pol000000000000000000001', 1, 1, 10, 4, 2000)`,
		// Orders: 2 in stage 1 (one overdue), 1 delivered overdue-date
		// (never counts late), 1 in stage 3 branch 2.
		`INSERT INTO orders (public_id, stage_id, branch_id, due_date) VALUES ('ord000000000000000000001', 1, 1, '2026-12-01')`,
		`INSERT INTO orders (public_id, stage_id, branch_id, due_date) VALUES ('ord000000000000000000002', 1, 1, '2027-01-01')`,
		`INSERT INTO orders (public_id, stage_id, branch_id, due_date) VALUES ('ord000000000000000000003', 6, 1, '2026-11-01')`,
		`INSERT INTO orders (public_id, stage_id, branch_id) VALUES ('ord000000000000000000004', 3, 2)`,
		`INSERT INTO pos_shifts (id, public_id, terminal_id, branch_id, status)
		 VALUES (1, 'shf000000000000000000001', 1, 1, 'closed')`,
		// POS: cash sale 114.00 fee 0, card sale 228.00 fee 5.70,
		// cash refund 20.00 — all branch 1 in December; one branch-2 sale.
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, fee_amount, branch_id, created_at)
		 VALUES ('pos000000000000000000001', 1, 1, 'cash', 'sale', 11400, 0, 1, '2026-12-10T12:00:00.000Z')`,
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, fee_amount, branch_id, created_at)
		 VALUES ('pos000000000000000000002', 1, 1, 'card', 'sale', 22800, 570, 1, '2026-12-10T13:00:00.000Z')`,
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, fee_amount, branch_id, created_at)
		 VALUES ('pos000000000000000000003', 1, 1, 'cash', 'refund', 2000, 0, 1, '2026-12-11T12:00:00.000Z')`,
		`INSERT INTO pos_sales (public_id, shift_id, invoice_id, method_kind, kind, amount, fee_amount, branch_id, created_at)
		 VALUES ('pos000000000000000000004', 1, 2, 'cash', 'sale', 99900, 0, 2, '2026-12-10T12:00:00.000Z')`,
		// Expenses: ورق x2 (80+20, VAT 11.20 recorded on one), حبر 10,
		// wallet-less tenant expense 30 (cross-branch only), Nov outside.
		`INSERT INTO wallets (id, public_id, name, kind, opening_balance, branch_id)
		 VALUES (1, 'wal000000000000000000001', 'خزينة', 'cash', 0, 1)`,
		`INSERT INTO expenses (public_id, label, amount, wallet_id, vat_amount, spent_at)
		 VALUES ('exp000000000000000000001', 'ورق', 8000, 1, 1120, '2026-12-13T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000002', 'ورق', 2000, 1, '2026-12-14T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000003', 'حبر', 1000, 1, '2026-12-15T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000004', 'نثريات', 3000, NULL, '2026-12-16T12:00:00.000Z')`,
		`INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at)
		 VALUES ('exp000000000000000000005', 'ورق', 50000, 1, '2026-11-13T12:00:00.000Z')`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
}

func operational(t *testing.T, s *store.Store, sc store.BranchScope, slug string) store.OperationalReport {
	t.Helper()
	rep, found, err := s.OperationalReport(context.Background(), sc, slug,
		"2026-12-01", "2026-12-31", time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("%s: %v", slug, err)
	}
	if !found {
		t.Fatalf("%s: not found", slug)
	}
	if len(rep.Tables) == 0 {
		t.Fatalf("%s: no tables", slug)
	}
	return rep
}

func rowsContain(rows [][]string, want ...string) bool {
	for _, row := range rows {
		if strings.Join(row, "|") == strings.Join(want, "|") {
			return true
		}
	}
	return false
}

func TestOperationalReportUnknownSlug(t *testing.T) {
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	_, found, err := s.OperationalReport(context.Background(), store.BranchScope{BranchID: 1},
		"nope", "2026-12-01", "2026-12-31", time.Now())
	if err != nil || found {
		t.Fatalf("unknown slug = found %v err %v, want false/nil", found, err)
	}
	// Period reports reject a bad period instead of guessing one.
	if _, _, err := s.OperationalReport(context.Background(), store.BranchScope{BranchID: 1},
		"top-products", "2026-12-31", "2026-12-01", time.Now()); err == nil {
		t.Fatal("top-products accepted from>to")
	}
}

func TestOperationalCustomerBalancesAndAging(t *testing.T) {
	db := openTenantDB(t)
	seedOperationalReports(t, db)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	rep := operational(t, s, store.BranchScope{BranchID: 1}, "customer-balances")
	// Invoice grand is 130.00 lines + 14% = 148.20; opening 100.00
	// + 148.20 - 14.00 paid = 234.20 owed by A. B is -50.00 credit.
	// C (zero) is excluded; total owed counts positives only.
	if !rowsContain(rep.Tables[0].Rows, "عميل أ", "0100", "234.20") {
		t.Fatalf("customer rows = %v, want عميل أ 234.20", rep.Tables[0].Rows)
	}
	if !rowsContain(rep.Tables[0].Rows, "عميل ب", "0200", "-50.00") {
		t.Fatalf("customer rows = %v, want عميل ب -50.00", rep.Tables[0].Rows)
	}
	if len(rep.Tables[0].Rows) != 2 {
		t.Fatalf("customer rows = %v, want 2 (zero excluded)", rep.Tables[0].Rows)
	}
	if got := rep.Tables[0].Total; len(got) != 3 || got[2] != "234.20" {
		t.Fatalf("total owed = %v, want 234.20 (credit never offsets)", got)
	}
	// Aging second table: invoice balance 148.20-14.00 = 134.20,
	// issued 2026-12-10, now 2026-12-20 => current bucket.
	if len(rep.Tables) < 2 || !rowsContain(rep.Tables[1].Rows, "لحد 30 يوم", "134.20") {
		t.Fatalf("aging table = %+v, want current 134.20", rep.Tables)
	}
}

func TestOperationalTopProductsPOSExpenses(t *testing.T) {
	db := openTenantDB(t)
	seedOperationalReports(t, db)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	sc := store.BranchScope{BranchID: 1}

	top := operational(t, s, sc, "top-products")
	// Branch 1 only: طباعة 2x50=100.00 qty 2, تصميم 30.00. Gross
	// before discount/VAT, like TopServices in the summary.
	if !rowsContain(top.Tables[0].Rows, "طباعة", "2", "1", "100.00") ||
		!rowsContain(top.Tables[0].Rows, "تصميم", "1", "1", "30.00") {
		t.Fatalf("top-products rows = %v", top.Tables[0].Rows)
	}
	if top.Tables[0].Rows[0][0] != "طباعة" {
		t.Fatalf("top-products not ranked by amount: %v", top.Tables[0].Rows)
	}

	pos := operational(t, s, sc, "pos-summary")
	if !rowsContain(pos.Tables[0].Rows, "بيع", "كاش", "1", "114.00", "0.00") ||
		!rowsContain(pos.Tables[0].Rows, "بيع", "كارت", "1", "228.00", "5.70") ||
		!rowsContain(pos.Tables[0].Rows, "استرداد", "كاش", "1", "20.00", "0.00") {
		t.Fatalf("pos rows = %v", pos.Tables[0].Rows)
	}
	// Net = 114+228-20 = 322.00, fees 5.70. Branch-2 sale excluded.
	if got := pos.Tables[0].Total; len(got) != 5 || got[3] != "322.00" || got[4] != "5.70" {
		t.Fatalf("pos total = %v, want net 322.00 fees 5.70", got)
	}

	exp := operational(t, s, sc, "expenses-summary")
	if !rowsContain(exp.Tables[0].Rows, "ورق", "2", "100.00", "11.20") ||
		!rowsContain(exp.Tables[0].Rows, "حبر", "1", "10.00", "0.00") {
		t.Fatalf("expense rows = %v", exp.Tables[0].Rows)
	}
	// Wallet-less tenant expense joins only cross-branch (reports rule).
	if rowsContain(exp.Tables[0].Rows, "نثريات", "1", "30.00", "0.00") {
		t.Fatalf("branch scope leaked wallet-less expense: %v", exp.Tables[0].Rows)
	}
	cross := operational(t, s, store.BranchScope{CrossBranch: true}, "expenses-summary")
	if !rowsContain(cross.Tables[0].Rows, "نثريات", "1", "30.00", "0.00") {
		t.Fatalf("cross-branch expense rows = %v, want نثريات", cross.Tables[0].Rows)
	}
}

// Reference-mined operational reports (sales by day/user, payments
// by method, purchases by supplier) from existing rows only.
func TestOperationalSalesDayUserPaymentsPurchases(t *testing.T) {
	db := openTenantDB(t)
	seedOperationalReports(t, db)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	sc := store.BranchScope{BranchID: 1}

	day := operational(t, s, sc, "sales-by-day")
	if !rowsContain(day.Tables[0].Rows, "2026-12-10", "1", "148.20") ||
		len(day.Tables[0].Rows) != 1 {
		t.Fatalf("sales-by-day rows = %v, want 2026-12-10 1 148.20", day.Tables[0].Rows)
	}

	user := operational(t, s, sc, "sales-by-user")
	if !rowsContain(user.Tables[0].Rows, "بائع أ", "1", "148.20", "14.00", "134.20") {
		t.Fatalf("sales-by-user rows = %v, want بائع أ 1 148.20 14.00 134.20", user.Tables[0].Rows)
	}

	pay := operational(t, s, sc, "payments-summary")
	if !rowsContain(pay.Tables[0].Rows, "كاش", "1", "14.00") {
		t.Fatalf("payments rows = %v, want كاش 1 14.00", pay.Tables[0].Rows)
	}
	if got := pay.Tables[0].Total; len(got) != 3 || got[2] != "14.00" {
		t.Fatalf("payments total = %v, want 14.00", got)
	}

	pur := operational(t, s, sc, "purchases-summary")
	if !rowsContain(pur.Tables[0].Rows, "مورد أ", "1", "200.00", "80.00", "120.00") {
		t.Fatalf("purchases rows = %v, want مورد أ 1 200.00 80.00 120.00", pur.Tables[0].Rows)
	}
}

func TestOperationalSupplierLowStockStageCounts(t *testing.T) {
	db := openTenantDB(t)
	seedOperationalReports(t, db)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	sc := store.BranchScope{BranchID: 1}

	sup := operational(t, s, sc, "supplier-balances")
	if !rowsContain(sup.Tables[0].Rows, "مورد أ", "0300", "300.00", "1", "120.00", "") ||
		!rowsContain(sup.Tables[0].Rows, "مورد ب", "", "-10.00", "0", "0.00", "رصيد مقدم لصالحنا") {
		t.Fatalf("supplier rows = %v", sup.Tables[0].Rows)
	}
	if got := sup.Tables[0].Total; len(got) != 6 || got[2] != "300.00" || got[4] != "120.00" {
		t.Fatalf("supplier total = %v, want owed 300.00 open 120.00", got)
	}

	low := operational(t, s, sc, "low-stock")
	// دوبلكس has no stock row => 0 نفد, ranked first; كوشيه 5 sheets
	// branch 1 (branch-2's 99 never leaks), value 5 x 5.00 = 25.00.
	if len(low.Tables[0].Rows) != 2 {
		t.Fatalf("low-stock rows = %v, want 2 papers branch 1", low.Tables[0].Rows)
	}
	first := low.Tables[0].Rows[0]
	if !strings.Contains(first[0], "دوبلكس") || first[2] != "0" || first[5] != "نفد" {
		t.Fatalf("low-stock first = %v, want دوبلكس 0 نفد", first)
	}
	second := low.Tables[0].Rows[1]
	if !strings.Contains(second[0], "كوشيه") || second[2] != "5" || second[4] != "25.00" {
		t.Fatalf("low-stock second = %v, want كوشيه 5 value 25.00", second)
	}

	stages := operational(t, s, sc, "stage-counts")
	// Stage 1: 2 orders, 1 overdue. Delivered: 1 order, 0 overdue
	// (delivered never counts late). Branch-2 stage-3 order excluded.
	if !rowsContain(stages.Tables[0].Rows, "جديد", "2", "1") ||
		!rowsContain(stages.Tables[0].Rows, "تم التسليم", "1", "0") ||
		!rowsContain(stages.Tables[0].Rows, "طباعة", "0", "0") {
		t.Fatalf("stage rows = %v", stages.Tables[0].Rows)
	}
	if got := stages.Tables[0].Total; len(got) != 3 || got[1] != "3" || got[2] != "1" {
		t.Fatalf("stage total = %v, want 3 orders 1 overdue", got)
	}
}
