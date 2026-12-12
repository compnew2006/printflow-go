// Tests for partial payments, aging buckets and customer statements
// (Stage 10, Task F4). Money is int64 piasters throughout.
package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

var paymentNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

// seedPayInvoice inserts one invoice with a single line of subtotal
// piasters (grand = subtotal + 14% VAT rounded half up) and returns
// its id. createdAt doubles as the finalise-time fallback.
func seedPayInvoice(t *testing.T, db *sql.DB, publicID, number string, customerID int64, status string, branchID int64, createdAt string, subtotal int64) int64 {
	t.Helper()
	var cust any
	if customerID > 0 {
		cust = customerID
	}
	var num any
	if number != "" {
		num = number
	}
	res, err := db.Exec(
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id, created_at)
		 VALUES (?, ?, ?, ?, 1, ?, ?)`,
		publicID, num, cust, status, branchID, createdAt,
	)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if subtotal > 0 {
		if _, err := db.Exec(
			`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
			 VALUES (?, 'شغل', 1, ?, ?, ?)`, id, subtotal, subtotal, branchID,
		); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func TestPaymentPartialOverpayAndFull(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500})
	cust := seedFollowUpCustomer(t, db, "custpay00000000000000001", "عميل الدفع", "201001234567")
	// Subtotal 109080 + VAT 15271 = grand 124351 (the plan's example).
	inv := seedPayInvoice(t, db, "invpay000000000000000001", "1", cust, "finalised", 1, "2026-12-01T12:00:00.000Z", 109080)

	balance, err := s.RecordPayment(ctx, inv, 500)
	if err != nil {
		t.Fatalf("pay 500: %v", err)
	}
	if balance != 123851 {
		t.Fatalf("balance after paying 500 of 124351 = %d, want 123851", balance)
	}
	paid, bal, err := s.InvoiceBalance(ctx, inv)
	if err != nil || paid != 500 || bal != 123851 {
		t.Fatalf("InvoiceBalance = paid %d bal %d err %v, want 500/123851", paid, bal, err)
	}
	if got := store.PayStatus(paid, 124351); got != store.PayStatusPartial {
		t.Fatalf("pay status = %q, want partial", got)
	}

	// Overpayment, zero and negative are all rejected, nothing stored.
	if _, err := s.RecordPayment(ctx, inv, 123852); !errors.Is(err, store.ErrOverpayment) {
		t.Fatalf("overpay err = %v, want ErrOverpayment", err)
	}
	for _, amt := range []money.Piaster{0, -100} {
		if _, err := s.RecordPayment(ctx, inv, amt); err == nil {
			t.Fatalf("pay %d accepted, want error", amt)
		}
	}
	if paid, _, _ := s.InvoiceBalance(ctx, inv); paid != 500 {
		t.Fatalf("paid after rejected payments = %d, want 500", paid)
	}

	// Paying the rest exactly settles it; any further payment overpays.
	if balance, err = s.RecordPayment(ctx, inv, 123851); err != nil || balance != 0 {
		t.Fatalf("settle: balance %d err %v, want 0", balance, err)
	}
	if _, err := s.RecordPayment(ctx, inv, 1); !errors.Is(err, store.ErrOverpayment) {
		t.Fatalf("pay after settled err = %v, want ErrOverpayment", err)
	}
	payments, err := s.ListPayments(ctx, inv)
	if err != nil || len(payments) != 2 || payments[0].Amount != 500 || payments[1].Amount != 123851 {
		t.Fatalf("ListPayments = %+v err %v", payments, err)
	}
	if payments[0].BranchID != 1 || payments[0].PublicID == "" || payments[0].PaidAt == "" {
		t.Fatalf("payment row missing branch/public id/paid_at: %+v", payments[0])
	}
}

func TestPaymentRejectsDraftUnknownAndBadMethod(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	draft := seedPayInvoice(t, db, "invpaydraft0000000000001", "", 0, "draft", 1, "2026-12-01T12:00:00.000Z", 100000)
	if _, err := s.RecordPayment(ctx, draft, 100); err == nil {
		t.Fatal("payment on draft accepted")
	}
	if _, err := s.RecordPayment(ctx, 99999, 100); !errors.Is(err, store.ErrInvoiceNotFound) {
		t.Fatalf("unknown invoice err = %v, want ErrInvoiceNotFound", err)
	}
	fin := seedPayInvoice(t, db, "invpayfin000000000000001", "2", 0, "finalised", 1, "2026-12-01T12:00:00.000Z", 100000)
	if _, _, err := s.RecordPaymentWith(ctx, store.RecordPaymentInput{
		InvoiceID: fin, Amount: 100, Method: "cheque-please",
	}); err == nil {
		t.Fatal("unknown method accepted")
	}
}

func TestPaymentWalletMovementAtomic(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	if _, err := db.Exec(`INSERT INTO branches (public_id, name) VALUES ('branchpay00000000000002', 'الفرع الثاني')`); err != nil {
		t.Fatal(err)
	}
	inv := seedPayInvoice(t, db, "invpaywallet000000000001", "3", 0, "finalised", 1, "2026-12-01T12:00:00.000Z", 100000) // grand 114000
	wallet, err := s.AddWallet(ctx, store.Wallet{Name: "كاش", Kind: "cash", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := s.AddWallet(ctx, store.Wallet{Name: "فرع تاني", Kind: "cash", BranchID: 2})
	if err != nil {
		t.Fatal(err)
	}
	// A wallet from another branch refuses the whole payment.
	if _, _, err := s.RecordPaymentWith(ctx, store.RecordPaymentInput{
		InvoiceID: inv, Amount: 1000, Method: store.PaymentMethodCash, WalletID: foreign.ID,
	}); err == nil {
		t.Fatal("cross-branch wallet payment accepted")
	}
	if paid, _, _ := s.InvoiceBalance(ctx, inv); paid != 0 {
		t.Fatalf("paid after refused wallet payment = %d, want 0 (rolled back)", paid)
	}
	// Same-branch wallet: payment + 'in' movement commit together.
	if _, balance, err := s.RecordPaymentWith(ctx, store.RecordPaymentInput{
		InvoiceID: inv, Amount: 14000, Method: store.PaymentMethodBank, WalletID: wallet.ID, ActorID: 1,
	}); err != nil || balance != 100000 {
		t.Fatalf("wallet payment balance %d err %v, want 100000", balance, err)
	}
	got, err := s.WalletByPublicID(ctx, wallet.PublicID)
	if err != nil || got.Balance != 14000 {
		t.Fatalf("wallet balance = %d err %v, want 14000", got.Balance, err)
	}
	var movements int
	if err := db.QueryRow(`SELECT COUNT(*) FROM movements WHERE wallet_id = ? AND kind = 'in' AND amount = 14000`, wallet.ID).Scan(&movements); err != nil || movements != 1 {
		t.Fatalf("in movements = %d err %v, want 1", movements, err)
	}
}

func TestAgingBuckets(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	if _, err := db.Exec(`INSERT INTO branches (public_id, name) VALUES ('branchage00000000000002', 'الفرع الثاني')`); err != nil {
		t.Fatal(err)
	}
	// One invoice per boundary age; subtotal 100000 -> grand 114000.
	ages := []struct {
		days   int
		bucket int // 0 current, 1 d30, 2 d60, 3 d90plus
	}{{0, 0}, {30, 0}, {31, 1}, {60, 1}, {61, 2}, {90, 2}, {91, 3}, {200, 3}}
	for i, a := range ages {
		created := paymentNow.AddDate(0, 0, -a.days).Format("2006-01-02T15:04:05.000Z")
		seedPayInvoice(t, db, "invage00000000000000000"+string(rune('1'+i)), string(rune('1'+i)), 0, "finalised", 1, created, 100000)
	}
	// Fully paid old invoice contributes nothing; draft neither;
	// another branch is out of a branch-1 scope.
	paidInv := seedPayInvoice(t, db, "invagepaid00000000000001", "9", 0, "finalised", 1, "2026-06-01T12:00:00.000Z", 100000)
	if _, err := s.RecordPayment(ctx, paidInv, 114000); err != nil {
		t.Fatal(err)
	}
	seedPayInvoice(t, db, "invagedraft0000000000001", "", 0, "draft", 1, "2026-06-01T12:00:00.000Z", 100000)
	seedPayInvoice(t, db, "invagebranch200000000001", "10", 0, "finalised", 2, "2026-06-01T12:00:00.000Z", 100000)
	// Partially paid current invoice: only its balance ages.
	partial := seedPayInvoice(t, db, "invagepartial00000000001", "11", 0, "finalised", 1, "2026-12-10T12:00:00.000Z", 100000)
	if _, err := s.RecordPayment(ctx, partial, 14000); err != nil {
		t.Fatal(err)
	}

	current, d30, d60, d90, err := s.AgingBuckets(ctx, store.BranchScope{BranchID: 1}, paymentNow)
	if err != nil {
		t.Fatal(err)
	}
	want := [4]money.Piaster{2*114000 + 100000, 2 * 114000, 2 * 114000, 2 * 114000}
	got := [4]money.Piaster{current, d30, d60, d90}
	if got != want {
		t.Fatalf("aging = %v, want %v", got, want)
	}
	if sum := current + d30 + d60 + d90; sum != 8*114000+100000 {
		t.Fatalf("aging sum = %d, want total receivables %d", sum, 8*114000+100000)
	}
	// Cross-branch scope includes branch 2's old invoice in 90+.
	_, _, _, d90All, err := s.AgingBuckets(ctx, store.BranchScope{CrossBranch: true}, paymentNow)
	if err != nil || d90All != 3*114000 {
		t.Fatalf("cross-branch d90 = %d err %v, want %d", d90All, err, 3*114000)
	}
}

func TestStatementRunningBalance(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	cust := seedFollowUpCustomer(t, db, "custstmt0000000000000001", "عميل الكشف", "201001234567")
	other := seedFollowUpCustomer(t, db, "custstmtother00000000001", "عميل تاني", "201001234568")
	inv1 := seedPayInvoice(t, db, "invstmt00000000000000001", "1", cust, "finalised", 1, "2026-11-01T12:00:00.000Z", 100000) // 114000
	inv2 := seedPayInvoice(t, db, "invstmt00000000000000002", "2", cust, "finalised", 1, "2026-11-20T12:00:00.000Z", 50000)  // 57000
	seedPayInvoice(t, db, "invstmtother000000000001", "3", other, "finalised", 1, "2026-11-05T12:00:00.000Z", 999999)
	seedPayInvoice(t, db, "invstmtdraft000000000001", "", cust, "draft", 1, "2026-11-03T12:00:00.000Z", 777777)

	pay := func(inv int64, amt money.Piaster, at string) {
		t.Helper()
		when, _ := time.Parse(time.RFC3339, at)
		if _, _, err := s.RecordPaymentWith(ctx, store.RecordPaymentInput{
			InvoiceID: inv, Amount: amt, Method: store.PaymentMethodCash, PaidAt: when,
		}); err != nil {
			t.Fatal(err)
		}
	}
	pay(inv1, 14000, "2026-11-10T12:00:00Z")
	pay(inv2, 57000, "2026-11-25T12:00:00Z")

	lines, err := s.Statement(ctx, cust, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	type want struct {
		kind    string
		debit   money.Piaster
		credit  money.Piaster
		running money.Piaster
	}
	wants := []want{
		{store.StatementInvoice, 114000, 0, 114000},
		{store.StatementPayment, 0, 14000, 100000},
		{store.StatementInvoice, 57000, 0, 157000},
		{store.StatementPayment, 0, 57000, 100000},
	}
	if len(lines) != len(wants) {
		t.Fatalf("statement lines = %d (%+v), want %d", len(lines), lines, len(wants))
	}
	for i, w := range wants {
		l := lines[i]
		if l.Kind != w.kind || l.Debit != w.debit || l.Credit != w.credit || l.RunningBalance != w.running {
			t.Fatalf("line %d = %+v, want %+v", i, l, w)
		}
	}
	if lines[0].InvoiceNumber != "1" || lines[3].InvoiceNumber != "2" {
		t.Fatalf("statement invoice numbers = %q/%q", lines[0].InvoiceNumber, lines[3].InvoiceNumber)
	}
	if _, err := s.Statement(ctx, 99999, store.BranchScope{BranchID: 1}); err == nil {
		t.Fatal("statement for unknown customer accepted")
	}
}

func TestFollowUpsExcludeFullyPaidAndRankByBalance(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	cust := seedFollowUpCustomer(t, db, "custfupay000000000000001", "عميل المتابعة", "201001234567")
	old := "2026-11-20T12:00:00.000Z" // 22 days before paymentNow
	settled := seedPayInvoice(t, db, "invfupsettled00000000001", "1", cust, "finalised", 1, old, 200000)
	partial := seedPayInvoice(t, db, "invfuppartial00000000001", "2", cust, "finalised", 1, old, 100000)
	seedPayInvoice(t, db, "invfupunpaid000000000001", "3", cust, "finalised", 1, old, 50000)
	if _, err := s.RecordPayment(ctx, settled, 228000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordPayment(ctx, partial, 14000); err != nil { // balance 100000
		t.Fatal(err)
	}
	rows, err := s.FollowUps(ctx, store.BranchScope{BranchID: 1}, paymentNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("follow-ups = %+v, want 2 (settled excluded)", rows)
	}
	if rows[0].Number != "2" || rows[0].Value != 100000 {
		t.Fatalf("first follow-up = %+v, want invoice 2 at remaining balance 100000", rows[0])
	}
	if rows[1].Number != "3" || rows[1].Value != 57000 {
		t.Fatalf("second follow-up = %+v, want invoice 3 at 57000", rows[1])
	}
}

func TestPortalInvoiceShowsPayStatusAndBalance(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	cust := seedFollowUpCustomer(t, db, "custportalpay00000000001", "عميل البوابة", "201001234567")
	other := seedFollowUpCustomer(t, db, "custportalpayother000001", "غيره", "201001234568")
	inv := seedPayInvoice(t, db, "invportalpay000000000001", "1", cust, "finalised", 1, "2026-12-01T12:00:00.000Z", 100000)
	seedPayInvoice(t, db, "invportalpayother0000001", "2", other, "finalised", 1, "2026-12-01T12:00:00.000Z", 100000)
	if _, err := s.RecordPayment(ctx, inv, 14000); err != nil {
		t.Fatal(err)
	}
	data, err := s.PortalDataFor(ctx, cust, 1)
	if err != nil || len(data.Invoices) != 1 {
		t.Fatalf("portal invoices = %+v err %v", data.Invoices, err)
	}
	got := data.Invoices[0]
	if got.Paid != 14000 || got.Balance != 100000 || got.PayStatus != store.PayStatusPartial {
		t.Fatalf("portal pay state = paid %d balance %d status %q", got.Paid, got.Balance, got.PayStatus)
	}
	detail, _, err := s.PortalInvoiceDetail(ctx, cust, 1, got.PublicID)
	if err != nil || detail.Balance != 100000 || detail.PayStatus != store.PayStatusPartial {
		t.Fatalf("portal detail = %+v err %v", detail, err)
	}
}
