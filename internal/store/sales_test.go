package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// Sales gaps (EgyPrint audit 2026-12-14): customer company/credit
// fields, merge, profile tab data, invoice list/KPIs, payment
// allocation across open invoices.

func TestCustomerCompanyCreditFieldsRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := customerStore(t, db, 500)
	c := mustAddCustomer(t, s, store.Customer{
		Name: "شركة النور", Phone: "0100", CreditLimit: 500000,
		TaxNumber: "123-456-789", CommercialReg: "CR-99",
		Address: "القاهرة", Email: "a@b.example", WhatsApp: "0100999", Notes: "عميل مهم",
	})
	got, err := s.CustomerByPublicID(ctx, c.PublicID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CreditLimit != 500000 || got.TaxNumber != "123-456-789" ||
		got.CommercialReg != "CR-99" || got.Address != "القاهرة" || got.Email != "a@b.example" ||
		got.WhatsApp != "0100999" || got.Notes != "عميل مهم" {
		t.Fatalf("company fields lost: %+v", got)
	}
	// Invalid: negative credit, malformed email — nothing stored.
	if _, err := s.AddCustomer(ctx, store.Customer{Name: "x", CreditLimit: -1}); err == nil {
		t.Fatal("negative credit limit accepted")
	}
	if _, err := s.AddCustomer(ctx, store.Customer{Name: "x", Email: "not-an-email"}); err == nil {
		t.Fatal("malformed email accepted")
	}
	// Edit updates details + audit.
	upd, err := s.UpdateCustomerDetails(ctx, c.PublicID, store.Customer{
		Name: "شركة النور الجديدة", Phone: "0111", CreditLimit: 750000,
		TaxNumber: "999", CommercialReg: "CR-100", Address: "الجيزة", Email: "c@d.example",
	}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if upd.Name != "شركة النور الجديدة" || upd.CreditLimit != 750000 || upd.TaxNumber != "999" {
		t.Fatalf("edit not applied: %+v", upd)
	}
	var audits int
	if err := db.QueryRow(`SELECT COUNT(*) FROM activity_log WHERE action='customer.edit' AND entity_public_id=?`, c.PublicID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("customer.edit audits=%d err=%v", audits, err)
	}
	if _, err := s.UpdateCustomerDetails(ctx, "nope", store.Customer{Name: "x"}, 1, 1); !errors.Is(err, store.ErrCustomerNotFound) {
		t.Fatalf("unknown edit err=%v", err)
	}
}

func TestMergeCustomersMovesEverythingAtomically(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxCustomers: 500})
	src := mustAddCustomer(t, s, store.Customer{Name: "مكرر", Phone: "0100", Balance: 10000,
		CreditLimit: 900000, TaxNumber: "111", PriceLevel: store.PriceLevelWholesale})
	dst := mustAddCustomer(t, s, store.Customer{Name: "الأصلي", Balance: 5000, CreditLimit: 100000})
	inv := seedPayInvoice(t, db, "invmerge0000000000000001", "7", src.ID, "finalised", 1, "2026-12-01T12:00:00.000Z", 10000)
	if _, err := s.RecordPayment(ctx, inv, 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO quotations (public_id,number,customer_id,customer_name,total,valid_until,status,branch_id)
		VALUES ('quotemerge00000000000001','1',?,'مكرر',5000,'2027-01-01','saved',1)`, src.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO portal_tokens (public_id,customer_id,token_hash,purpose,branch_id,expires_at,created_by)
		VALUES ('portalmerge0000000000001',?,'hash','portal',1,'2027-01-01T00:00:00.000Z',1)`, src.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO storefront_requests (public_id,customer_id,branch_id,work_type,description,qty,needed_by)
		VALUES ('sfmerge00000000000000001',?,1,'كروت','طلب',1,'2027-01-01')`, src.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO orders (public_id,invoice_id,stage_id,branch_id) VALUES ('ordermerge00000000000001',?,1,1)`, inv); err != nil {
		t.Fatal(err)
	}

	// Self-merge and unknown target refused, source untouched.
	if _, err := s.MergeCustomers(ctx, src.PublicID, src.PublicID, 1, 1); err == nil {
		t.Fatal("self merge accepted")
	}
	if _, err := s.MergeCustomers(ctx, src.PublicID, "nope", 1, 1); !errors.Is(err, store.ErrCustomerNotFound) {
		t.Fatalf("unknown target err=%v", err)
	}

	res, err := s.MergeCustomers(ctx, src.PublicID, dst.PublicID, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Invoices != 1 || res.Quotations != 1 || res.PortalTokens != 1 || res.StorefrontRequests != 1 {
		t.Fatalf("merge counts %+v", res)
	}
	if _, err := s.CustomerByPublicID(ctx, src.PublicID); !errors.Is(err, store.ErrCustomerNotFound) {
		t.Fatalf("source still exists err=%v", err)
	}
	got, err := s.CustomerByPublicID(ctx, dst.PublicID)
	if err != nil {
		t.Fatal(err)
	}
	// Opening balances add; credit = max (never silently expanded);
	// blank company fields filled from source; better price level kept.
	if got.Balance != 15000 || got.CreditLimit != 900000 || got.TaxNumber != "111" ||
		got.Phone != "0100" || got.PriceLevel != store.PriceLevelWholesale {
		t.Fatalf("merged customer wrong: %+v", got)
	}
	for table, col := range map[string]string{
		"invoices": "customer_id", "quotations": "customer_id",
		"portal_tokens": "customer_id", "storefront_requests": "customer_id",
	} {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE "+col+"=?", dst.ID).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s rows on target=%d err=%v", table, n, err)
		}
	}
	var qname string
	_ = db.QueryRow(`SELECT customer_name FROM quotations`).Scan(&qname)
	if qname != "الأصلي" {
		t.Fatalf("quote snapshot=%q want target name", qname)
	}
	var audits int
	if err := db.QueryRow(`SELECT COUNT(*) FROM activity_log WHERE action='customer.merge'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("merge audits=%d err=%v want 2 (source+target)", audits, err)
	}
	// Job card follows via invoice.
	jobs, err := s.ListCustomerJobCards(ctx, store.BranchScope{CrossBranch: true}, dst.ID)
	if err != nil || len(jobs) != 1 || jobs[0].InvoiceNumber != "7" {
		t.Fatalf("job cards %+v err=%v", jobs, err)
	}
}

func TestCustomerTabDataBranchScoped(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxCustomers: 500})
	c := mustAddCustomer(t, s, store.Customer{Name: "عميل التبويبات"})
	inv := seedPayInvoice(t, db, "invtab000000000000000001", "3", c.ID, "finalised", 1, "2026-12-01T12:00:00.000Z", 10000)
	if _, err := s.RecordPayment(ctx, inv, 2000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO quotations (public_id,number,customer_id,customer_name,total,valid_until,status,branch_id)
		VALUES ('quotetab0000000000000001','9',?,'عميل التبويبات',7000,'2027-01-01','saved',1)`, c.ID); err != nil {
		t.Fatal(err)
	}
	sc := store.BranchScope{BranchID: 1}
	quotes, err := s.ListCustomerQuotations(ctx, sc, c.ID)
	if err != nil || len(quotes) != 1 || quotes[0].Number != "9" {
		t.Fatalf("quotes %+v err=%v", quotes, err)
	}
	pays, err := s.ListCustomerPayments(ctx, sc, c.ID)
	if err != nil || len(pays) != 1 || pays[0].Amount != 2000 || pays[0].InvoiceNumber != "3" {
		t.Fatalf("payments %+v err=%v", pays, err)
	}
	other := store.BranchScope{BranchID: 2}
	if q, _ := s.ListCustomerQuotations(ctx, other, c.ID); len(q) != 0 {
		t.Fatalf("other-branch quotes leaked: %+v", q)
	}
	if p, _ := s.ListCustomerPayments(ctx, other, c.ID); len(p) != 0 {
		t.Fatalf("other-branch payments leaked: %+v", p)
	}
}

func TestAllocatePaymentSplitsOldestFirstAtomically(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxCustomers: 500})
	c := mustAddCustomer(t, s, store.Customer{Name: "عميل التوزيع"})
	// grand = 11400 each (10000 + 14% VAT).
	old := seedPayInvoice(t, db, "invalloc0000000000000001", "1", c.ID, "finalised", 1, "2026-11-01T12:00:00.000Z", 10000)
	newer := seedPayInvoice(t, db, "invalloc0000000000000002", "2", c.ID, "finalised", 1, "2026-12-01T12:00:00.000Z", 10000)
	seedPayInvoice(t, db, "invalloc0000000000000003", "", c.ID, "draft", 1, "2026-12-02T12:00:00.000Z", 10000)
	w, err := s.AddWallet(ctx, store.Wallet{Name: "الخزنة", Kind: "cash", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Over total open (22800): refused, nothing stored.
	if _, err := s.AllocatePayment(ctx, store.AllocatePaymentInput{
		CustomerID: c.ID, Amount: 22801, Method: "cash", WalletID: w.ID,
		Scope: store.BranchScope{BranchID: 1}, ActorID: 1,
	}); err == nil {
		t.Fatal("over-allocation accepted")
	}
	if _, bal, _ := s.InvoiceBalance(ctx, old); bal != 11400 {
		t.Fatalf("old balance after refused allocation=%d", bal)
	}
	allocs, err := s.AllocatePayment(ctx, store.AllocatePaymentInput{
		CustomerID: c.ID, Amount: 15000, Method: "cash", WalletID: w.ID,
		Scope: store.BranchScope{BranchID: 1}, ActorID: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(allocs) != 2 || allocs[0].InvoiceID != old || allocs[0].Amount != 11400 ||
		allocs[1].InvoiceID != newer || allocs[1].Amount != 3600 || allocs[1].Remaining != 7800 {
		t.Fatalf("allocations %+v", allocs)
	}
	// Treasury got matching 'in' movements totalling the payment.
	var moved int64
	if err := db.QueryRow(`SELECT COALESCE(SUM(amount),0) FROM movements WHERE wallet_id=? AND kind='in'`, w.ID).Scan(&moved); err != nil || moved != 15000 {
		t.Fatalf("treasury in=%d err=%v", moved, err)
	}
	// No open invoices left in another branch scope: refused.
	if _, err := s.AllocatePayment(ctx, store.AllocatePaymentInput{
		CustomerID: c.ID, Amount: 100, Scope: store.BranchScope{BranchID: 2}, ActorID: 1,
	}); err == nil {
		t.Fatal("allocation with no open invoices in scope accepted")
	}
}

func TestInvoiceListTabsAndCollectionKPIs(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxCustomers: 500})
	c := mustAddCustomer(t, s, store.Customer{Name: "عميل التحصيل"})
	open := seedPayInvoice(t, db, "invkpi000000000000000001", "1", c.ID, "finalised", 1, "2026-10-01T12:00:00.000Z", 10000) // old: overdue
	paid := seedPayInvoice(t, db, "invkpi000000000000000002", "2", c.ID, "finalised", 1, "2026-12-01T12:00:00.000Z", 10000)
	seedPayInvoice(t, db, "invkpi000000000000000003", "", c.ID, "draft", 1, "2026-12-02T12:00:00.000Z", 10000)
	if _, err := s.RecordPayment(ctx, paid, 11400); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordPayment(ctx, open, 1400); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	sc := store.BranchScope{BranchID: 1}
	kpi, err := s.InvoiceCollectionKPIs(ctx, sc, 0, now)
	if err != nil {
		t.Fatal(err)
	}
	// receivable 10000, collected 12800, open 1, overdue 10000 (issued >30d).
	if kpi.Receivable != 10000 || kpi.Collected != 12800 || kpi.OpenCount != 1 ||
		kpi.Overdue != 10000 || kpi.OverdueCount != 1 {
		t.Fatalf("kpi %+v", kpi)
	}
	for tab, want := range map[string]int{"all": 3, "open": 1, "paid": 1, "draft": 1, "overdue": 1} {
		rows, total, err := s.ListInvoices(ctx, sc, tab, "", 0, now, 20, 0)
		if err != nil || total != want || len(rows) != want {
			t.Fatalf("tab %s rows=%d total=%d err=%v want %d", tab, len(rows), total, err, want)
		}
		if tab == "open" && (rows[0].Balance != money.Piaster(10000) || rows[0].CustomerName != "عميل التحصيل") {
			t.Fatalf("open row %+v", rows[0])
		}
	}
	// Creator filter: invoices seeded with created_by=1; creator 99 sees none.
	if _, total, _ := s.ListInvoices(ctx, sc, "all", "", 99, now, 20, 0); total != 0 {
		t.Fatalf("creator-filtered total=%d want 0", total)
	}
	// Search by customer name fragment.
	if _, total, _ := s.ListInvoices(ctx, sc, "all", "التحصيل", 0, now, 20, 0); total != 3 {
		t.Fatalf("search total=%d want 3", total)
	}
}
