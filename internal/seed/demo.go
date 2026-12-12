package seed

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
)

// Demo seed (Stage 9, Task 37): SeedDemo fills an EMPTY tenant DB
// with demo data matching the original OneClick Print demo audit
// figures exactly (money is int64 piasters everywhere):
//
//   - 15 customers, RECONCILED debt total 6,027,000 (60,270 EGP) —
//     opening + finalised invoice grands − payments, the list
//     formula (profile reconciled in PR #95) — including the one
//     audit-named row كافيه روستري / 01276543210 / 2,986,420; every
//     other name/phone is clearly fake (عميل تجريبي NN,
//     010000000NN). The seed also
//     attaches 16 finalised unpaid invoices (grands totalling
//     8,282,100), so each customer's OPENING balance is their audit
//     debt minus their seeded grands (the wallets' adjustment,
//     mirrored) — otherwise the invoices would double-count on top
//     of the audit debt. Because the seeded grands exceed the audit
//     debt in total, 12 of the 15 openings land negative (credit in
//     the customer's favour, which the schema and sign convention
//     allow); they are NOT clamped — clamping would break the
//     reconciled audit figures. Openings sum to −2,255,100.
//   - 4 suppliers, owed total 3,350,000 (33,500 EGP).
//   - 5 wallets whose COMPUTED balances (opening + in − out, the
//     store's only balance definition) total 20,375,277
//     (203,752.77 EGP). December expenses are paid from these
//     wallets with matching 'out' movements — a wallet-less expense
//     is invisible in a branch scope — so opening balances sum to
//     the audit total plus the expenses, and the computed total is
//     the audit figure.
//   - 11 expenses spent in December 2026, total 3,023,000
//     (30,230 EGP).
//   - 6 quotations, stored total 734,700 (7,347 EGP), in the audit's
//     B7 shape: 5 expired + 1 open as of the demo's frozen date
//     2026-12-10, so the fixed open predicate (status='saved' AND
//     valid_until >= today) reports 1 open / 185,000, never the
//     demo's buggy «عروض مفتوحة: 6». Dates are fixed Dec-2026
//     literals, so the seed is deterministic; viewed after
//     2026-12-24 the last quote expires too, exactly as a real one
//     would.
//   - 4 employees, 16 orders across all six stages (each linked to
//     a finalised customer invoice so tracking shows customer and
//     total; 4 overdue as of 2026-12-10), 77 activity rows using
//     only real action codes from the codebase.
//
// Everything lands on the default branch (id 1) with random 24-hex
// public_ids, in ONE transaction: a refusal or failure leaves the
// DB untouched.
//
// Idempotency vs non-empty (the plan asks for both): the 77th
// activity row is a 'seed.demo' marker written in the same
// transaction as the data. A re-run that finds the marker is a
// no-op success, even though the DB is now non-empty. A DB with
// rows in any seeded table but NO marker holds real data and is
// refused, naming the table. Users/branches/stages/catalog rows do
// not block seeding — a provisioned tenant with its owner seeded
// first is the normal flow (`-seed`, then `-seed-demo`); activity
// and created_by are then attributed to that first user (0 when no
// user exists yet, which every seeded table allows).
func SeedDemo(db *sql.DB) error {
	if db == nil {
		return errors.New("seed demo: tenant database is missing (unknown tenant?)")
	}
	if err := validateDemoData(); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("seed demo: begin: %w", err)
	}
	defer tx.Rollback()

	var markers int
	if err := tx.QueryRow(
		"SELECT COUNT(*) FROM activity_log WHERE action = 'seed.demo'",
	).Scan(&markers); err != nil {
		return fmt.Errorf("seed demo: check marker: %w", err)
	}
	if markers > 0 {
		return nil // already seeded: idempotent no-op
	}
	for _, table := range []string{
		"customers", "suppliers", "wallets", "movements", "expenses",
		"quotations", "employees", "orders", "invoices",
		"invoice_lines", "activity_log",
	} {
		var n int
		if err := tx.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			return fmt.Errorf("seed demo: check %s: %w", table, err)
		}
		if n > 0 {
			return fmt.Errorf("seed demo: refusing to seed a non-empty database: %s already has %d row(s) and no seed.demo marker", table, n)
		}
	}

	// Attribute created_by / activity to the first existing user
	// (the seeded owner in the normal flow), else 0.
	var actorID int64
	err = tx.QueryRow("SELECT id FROM users ORDER BY id LIMIT 1").Scan(&actorID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("seed demo: look up actor: %w", err)
	}

	d := &demoSeeder{tx: tx, actorID: actorID}
	if err := d.run(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("seed demo: commit: %w", err)
	}
	return nil
}

// --- demo data (audit totals; validateDemoData pins every sum) ---

type demoParty struct {
	name, phone string
	// balance is piasters: customers — the audit RECONCILED debt
	// owed BY the customer (the stored opening is derived from it,
	// see run); suppliers — owed TO the supplier, stored as-is.
	balance int64
}

var demoCustomers = []demoParty{
	{"كافيه روستري", "01276543210", 2986420}, // the audit-named row
	{"عميل تجريبي 02", "01000000002", 450000},
	{"عميل تجريبي 03", "01000000003", 380000},
	{"عميل تجريبي 04", "01000000004", 320000},
	{"عميل تجريبي 05", "01000000005", 275000},
	{"عميل تجريبي 06", "01000000006", 255580},
	{"عميل تجريبي 07", "01000000007", 240000},
	{"عميل تجريبي 08", "01000000008", 210000},
	{"عميل تجريبي 09", "01000000009", 185000},
	{"عميل تجريبي 10", "01000000010", 160000},
	{"عميل تجريبي 11", "01000000011", 145000},
	{"عميل تجريبي 12", "01000000012", 130000},
	{"عميل تجريبي 13", "01000000013", 115000},
	{"عميل تجريبي 14", "01000000014", 95000},
	{"عميل تجريبي 15", "01000000015", 80000},
} // audit reconciled total 6,027,000; stored openings are lower (see run)

var demoSuppliers = []demoParty{
	{"مورد ورق تجريبي", "01000000101", 1500000},
	{"مورد أحبار تجريبي", "01000000102", 950000},
	{"مورد خامات تجريبي", "01000000103", 600000},
	{"مورد صيانة تجريبي", "01000000104", 300000},
} // total 3,350,000

type demoWallet struct {
	name, kind string
	balance    int64 // target COMPUTED balance, piasters
}

var demoWallets = []demoWallet{
	{"نقدية المحل", "cash", 4525277},
	{"الحساب البنكي", "bank", 12500000},
	{"المحفظة الإلكترونية", "ewallet", 1850000},
	{"خزنة الفرع", "cash", 1200000},
	{"حساب بنكي ثانٍ", "bank", 300000},
} // computed total 20,375,277

type demoExpense struct {
	label  string
	amount int64 // piasters
	wallet int   // index into demoWallets
	day    int   // December 2026 day spent
}

var demoExpenses = []demoExpense{
	{"إيجار المحل", 1000000, 1, 1},
	{"ورق وخامات طباعة", 850000, 1, 2},
	{"أحبار", 320000, 0, 3},
	{"كهرباء ومياه", 145000, 2, 4},
	{"صيانة ماكينات", 310000, 1, 5},
	{"نقل وتوصيل", 98000, 0, 6},
	{"إنترنت واتصالات", 45000, 2, 7},
	{"إعلانات", 120000, 2, 8},
	{"أدوات مكتبية", 67000, 0, 8},
	{"ضيافة", 38000, 0, 9},
	{"رسوم بنكية", 30000, 1, 10},
} // total 3,023,000

type demoQuotation struct {
	customer   int    // index into demoCustomers
	total      int64  // piasters
	validUntil string // YYYY-MM-DD
	createdDay int    // December 2026 day created (November for the oldest)
	createdMon int
}

var demoQuotations = []demoQuotation{
	// The one still open as of the demo date 2026-12-10.
	{0, 185000, "2026-12-24", 9, 12},
	// The five expired ones the demo wrongly counted as open (B7).
	{1, 150000, "2026-12-05", 28, 11},
	{2, 125000, "2026-12-01", 24, 11},
	{3, 98000, "2026-11-27", 20, 11},
	{4, 87600, "2026-11-20", 13, 11},
	{5, 89100, "2026-12-09", 2, 12},
} // stored total 734,700; open as of 2026-12-10: 1 / 185,000

var demoEmployees = []struct {
	name   string
	salary int64 // monthly piasters
}{
	{"موظف تجريبي 01", 700000},
	{"موظف تجريبي 02", 650000},
	{"موظف تجريبي 03", 550000},
	{"موظف تجريبي 04", 450000},
}

type demoOrder struct {
	stageID int64
	dueDate string // YYYY-MM-DD, around the demo date 2026-12-10
	label   string
	qty     int64
	price   int64 // unit price, piasters
}

// 16 orders: stages 3/3/3/2/2/3 across جديد..تم التسليم, 4 overdue
// as of 2026-12-10 (due before it, not delivered).
var demoOrders = []demoOrder{
	{1, "2026-12-09", "كروت شخصية", 500, 300},
	{1, "2026-12-12", "فلاير A5", 1000, 450},
	{1, "2026-12-15", "بنر إعلاني", 2, 75000},
	{2, "2026-12-08", "منيو مطعم", 200, 2500},
	{2, "2026-12-11", "لوجو وهوية بصرية", 1, 150000},
	{2, "2026-12-14", "بروشور ثلاثي", 1000, 900},
	{3, "2026-12-07", "كتيب تعريفي", 300, 4000},
	{3, "2026-12-10", "استيكرات منتجات", 2000, 150},
	{3, "2026-12-13", "أكياس مطبوعة", 1000, 600},
	{4, "2026-12-09", "علب تغليف", 500, 1800},
	{4, "2026-12-12", "دفاتر فواتير", 100, 3500},
	{5, "2026-12-10", "رول أب", 3, 45000},
	{5, "2026-12-11", "شهادات تقدير", 100, 1200},
	{6, "2026-12-02", "كروت شخصية", 1000, 280},
	{6, "2026-12-05", "فلاير A4", 2000, 500},
	{6, "2026-12-08", "ملصقات واجهة", 10, 8000},
}

// demoOrderGrand is a seeded order invoice's grand total in
// piasters: subtotal + 14% VAT rounded half up — the InvoiceTotals
// rule, in the same integer form payments.go uses in SQL.
func demoOrderGrand(o demoOrder) int64 {
	subtotal := o.qty * o.price
	return subtotal + (subtotal*14+50)/100
}

// validateDemoData pins the audit totals in code, so an edit to the
// tables above that breaks a total fails the seed loudly instead of
// silently drifting from the audit.
func validateDemoData() error {
	sum := func(what string, got, want int64, count, wantCount int) error {
		if count != wantCount || got != want {
			return fmt.Errorf("seed demo: internal demo data broken: %s = %d rows / %d piasters, want %d / %d",
				what, count, got, wantCount, want)
		}
		return nil
	}
	var total int64
	for _, c := range demoCustomers {
		total += c.balance
	}
	if err := sum("customers", total, 6027000, len(demoCustomers), 15); err != nil {
		return err
	}
	total = 0
	for _, s := range demoSuppliers {
		total += s.balance
	}
	if err := sum("suppliers", total, 3350000, len(demoSuppliers), 4); err != nil {
		return err
	}
	total = 0
	for _, w := range demoWallets {
		total += w.balance
	}
	if err := sum("wallets", total, 20375277, len(demoWallets), 5); err != nil {
		return err
	}
	total = 0
	for _, e := range demoExpenses {
		total += e.amount
		if e.wallet < 0 || e.wallet >= len(demoWallets) || e.day < 1 || e.day > 31 {
			return fmt.Errorf("seed demo: internal demo data broken: expense %q wallet/day out of range", e.label)
		}
	}
	if err := sum("expenses", total, 3023000, len(demoExpenses), 11); err != nil {
		return err
	}
	total = 0
	for _, q := range demoQuotations {
		total += q.total
	}
	if err := sum("quotations", total, 734700, len(demoQuotations), 6); err != nil {
		return err
	}
	// The seeded finalised invoice grands pin the customer opening
	// adjustment: openings = audit debt − grands must sum to
	// 6,027,000 − 8,282,100 = −2,255,100.
	total = 0
	for _, o := range demoOrders {
		total += demoOrderGrand(o)
	}
	if err := sum("seeded invoice grands", total, 8282100, len(demoOrders), 16); err != nil {
		return err
	}
	if len(demoEmployees) != 4 || len(demoOrders) != 16 {
		return fmt.Errorf("seed demo: internal demo data broken: employees/orders = %d/%d, want 4/16",
			len(demoEmployees), len(demoOrders))
	}
	return nil
}

// --- seeding ---

type demoActivity struct {
	action, entity, publicID, createdAt string
}

type demoSeeder struct {
	tx       *sql.Tx
	actorID  int64
	activity []demoActivity
}

func demoPublicID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("seed demo: generate public id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// demoTS is a fixed Nov/Dec-2026 timestamp in the schema's
// strftime('%Y-%m-%dT%H:%M:%fZ') shape.
func demoTS(month, day, hour int) string {
	return fmt.Sprintf("2026-%02d-%02dT%02d:00:00.000Z", month, day, hour)
}

func (d *demoSeeder) log(action, entity, publicID, createdAt string) {
	d.activity = append(d.activity, demoActivity{action, entity, publicID, createdAt})
}

func (d *demoSeeder) insert(query string, args ...any) (int64, error) {
	res, err := d.tx.Exec(query, args...)
	if err != nil {
		return 0, fmt.Errorf("seed demo: %w", err)
	}
	return res.LastInsertId()
}

func (d *demoSeeder) run() error {
	// Customers + suppliers (tenant-level, no branch_id by design).
	// A customer's stored balance is the OPENING balance, so it is
	// the audit reconciled debt minus the grands of the finalised
	// invoices seeded for them below (order i lands on customer
	// i%len(demoCustomers), unpaid) — reconciled then equals the
	// audit figure exactly instead of double-counting the invoices.
	// Most openings land negative (see the package comment); that
	// is credit in the customer's favour, never clamped.
	customerIDs := make([]int64, len(demoCustomers))
	for i, c := range demoCustomers {
		opening := c.balance
		for j, o := range demoOrders {
			if j%len(demoCustomers) == i {
				opening -= demoOrderGrand(o)
			}
		}
		publicID, err := demoPublicID()
		if err != nil {
			return err
		}
		created := demoTS(11, 15+i%15, 10)
		id, err := d.insert(
			"INSERT INTO customers (public_id, name, phone, balance, created_at) VALUES (?, ?, ?, ?, ?)",
			publicID, c.name, c.phone, opening, created)
		if err != nil {
			return err
		}
		customerIDs[i] = id
		d.log("customer.create", "customer", publicID, created)
	}
	for i, s := range demoSuppliers {
		publicID, err := demoPublicID()
		if err != nil {
			return err
		}
		if _, err := d.insert(
			"INSERT INTO suppliers (public_id, name, phone, balance, created_at) VALUES (?, ?, ?, ?, ?)",
			publicID, s.name, s.phone, s.balance, demoTS(11, 16+i, 11)); err != nil {
			return err
		}
		// No supplier.create activity: the app itself logs none for
		// supplier creation, so the seed invents no code for it.
	}

	// Wallets: opening = target computed balance + the December
	// expenses paid from the wallet, so after the 'out' movements
	// below the computed balance is exactly the audit figure.
	walletIDs := make([]int64, len(demoWallets))
	walletPublicIDs := make([]string, len(demoWallets))
	for i, w := range demoWallets {
		opening := w.balance
		for _, e := range demoExpenses {
			if e.wallet == i {
				opening += e.amount
			}
		}
		publicID, err := demoPublicID()
		if err != nil {
			return err
		}
		created := demoTS(11, 20+i, 9)
		id, err := d.insert(
			"INSERT INTO wallets (public_id, name, kind, opening_balance, branch_id, created_at) VALUES (?, ?, ?, ?, 1, ?)",
			publicID, w.name, w.kind, opening, created)
		if err != nil {
			return err
		}
		walletIDs[i], walletPublicIDs[i] = id, publicID
		d.log("wallet.create", "wallet", publicID, created)
	}

	// Expenses + their 'out' movements, same shape AddExpense writes
	// (movement label «مصروف: …», branch inherited from the wallet).
	for _, e := range demoExpenses {
		publicID, err := demoPublicID()
		if err != nil {
			return err
		}
		spent := demoTS(12, e.day, 12)
		if _, err := d.insert(
			"INSERT INTO movements (wallet_id, kind, amount, label, branch_id, created_at, created_by) VALUES (?, 'out', ?, ?, 1, ?, ?)",
			walletIDs[e.wallet], e.amount, "مصروف: "+e.label, spent, d.actorID); err != nil {
			return err
		}
		if _, err := d.insert(
			"INSERT INTO expenses (public_id, label, amount, wallet_id, spent_at, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			publicID, e.label, e.amount, walletIDs[e.wallet], spent, d.actorID, spent); err != nil {
			return err
		}
		d.log("expense.create", "expense", publicID, spent)
	}

	// Quotations: all 'saved' (expiry is computed, never stored),
	// numbered 1..6 like the store assigns.
	for i, q := range demoQuotations {
		publicID, err := demoPublicID()
		if err != nil {
			return err
		}
		created := demoTS(q.createdMon, q.createdDay, 13)
		if _, err := d.insert(
			`INSERT INTO quotations (public_id, number, customer_id, customer_name, total, valid_until, status, branch_id, created_by, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, 'saved', 1, ?, ?)`,
			publicID, strconv.Itoa(i+1), customerIDs[q.customer],
			demoCustomers[q.customer].name, q.total, q.validUntil, d.actorID, created); err != nil {
			return err
		}
		d.log("quotation.create", "quotation", publicID, created)
	}

	for i, e := range demoEmployees {
		publicID, err := demoPublicID()
		if err != nil {
			return err
		}
		created := demoTS(11, 25+i, 9)
		if _, err := d.insert(
			"INSERT INTO employees (public_id, name, salary, branch_id, created_at) VALUES (?, ?, ?, 1, ?)",
			publicID, e.name, e.salary, created); err != nil {
			return err
		}
		d.log("employee.create", "employee", publicID, created)
	}

	// Orders, each on a finalised invoice with one line (the shape
	// Finalise + ensureOrderForInvoiceTx produces, then advanced to
	// its stage; ready flag mirrors store.SetStage's rule).
	for i, o := range demoOrders {
		created := demoTS(12, 1+i%9, 10)
		invoicePublicID, err := demoPublicID()
		if err != nil {
			return err
		}
		invoiceID, err := d.insert(
			`INSERT INTO invoices (public_id, number, customer_id, status, created_by, created_at, branch_id)
			 VALUES (?, ?, ?, 'finalised', ?, ?, 1)`,
			invoicePublicID, strconv.Itoa(i+1), customerIDs[i%len(customerIDs)],
			d.actorID, created)
		if err != nil {
			return err
		}
		if _, err := d.insert(
			`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
			 VALUES (?, ?, ?, ?, ?, 1)`,
			invoiceID, o.label, o.qty, o.price, o.qty*o.price); err != nil {
			return err
		}
		d.log("invoice.finalise", "invoice", invoicePublicID, created)

		orderPublicID, err := demoPublicID()
		if err != nil {
			return err
		}
		ready := 0
		if o.stageID == 5 { // جاهز للتسليم
			ready = 1
		}
		if _, err := d.insert(
			`INSERT INTO orders (public_id, invoice_id, stage_id, due_date, branch_id, ready_for_delivery, created_at)
			 VALUES (?, ?, ?, ?, 1, ?, ?)`,
			orderPublicID, invoiceID, o.stageID, o.dueDate, ready, created); err != nil {
			return err
		}
		d.log("order.stage", "order", orderPublicID, demoTS(12, 10, 9))
	}

	// Three treasury movements on top of the expense ones, then the
	// seed.demo marker: 15+5+11+6+4+16+16+3+1 = 77 activity rows.
	for i := 0; i < 3; i++ {
		d.log("treasury.movement.create", "wallet", walletPublicIDs[i], demoTS(12, 10, 8))
	}
	d.log("seed.demo", "tenant", "demo", demoTS(12, 10, 9))
	if len(d.activity) != 77 {
		return fmt.Errorf("seed demo: internal demo data broken: %d activity rows, want 77", len(d.activity))
	}
	for _, a := range d.activity {
		publicID, err := demoPublicID()
		if err != nil {
			return err
		}
		if _, err := d.insert(
			`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
			 VALUES (?, ?, ?, ?, ?, 1, ?)`,
			publicID, d.actorID, a.action, a.entity, a.publicID, a.createdAt); err != nil {
			return err
		}
	}
	return nil
}
