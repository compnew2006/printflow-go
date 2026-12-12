// Tests for value-ranked follow-ups (Stage 10, Task F3): quiet
// quotes (open, no activity for 7 days) and unchased overdue
// invoices (finalised 7+ days ago, no successful reminder recorded),
// ranked by value descending, branch-scoped.
package store_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

var followUpNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func seedFollowUpCustomer(t *testing.T, db *sql.DB, publicID, name, phone string) int64 {
	t.Helper()
	res, err := db.Exec(
		`INSERT INTO customers (public_id, name, phone) VALUES (?, ?, ?)`, publicID, name, phone)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func seedFollowUpQuote(t *testing.T, db *sql.DB, publicID, number string, customerID any, name string, total int64, validUntil, status string, branchID int64, createdAt string) {
	t.Helper()
	if _, err := db.Exec(
		`INSERT INTO quotations (public_id, number, customer_id, customer_name, total, valid_until, status, branch_id, created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?)`,
		publicID, number, customerID, name, total, validUntil, status, branchID, createdAt,
	); err != nil {
		t.Fatal(err)
	}
}

func seedFollowUpInvoice(t *testing.T, db *sql.DB, publicID, number string, customerID int64, status string, branchID int64, createdAt string, lineTotal int64) {
	t.Helper()
	res, err := db.Exec(
		`INSERT INTO invoices (public_id, number, customer_id, status, created_by, branch_id, created_at)
		 VALUES (?, ?, ?, ?, 1, ?, ?)`,
		publicID, number, customerID, status, branchID, createdAt,
	)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if lineTotal > 0 {
		if _, err := db.Exec(
			`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
			 VALUES (?, 'شغل', 1, ?, ?, ?)`, id, lineTotal, lineTotal, branchID,
		); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFollowUpsRankingAndExclusions(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500})
	if _, err := db.Exec(`INSERT INTO branches (public_id, name) VALUES ('branch000000000000000002', 'الفرع الثاني')`); err != nil {
		t.Fatal(err)
	}
	cust := seedFollowUpCustomer(t, db, "custfollowup000000000001", "عميل المتابعة", "201001234567")

	// Quiet open quote, highest value: created 10 days ago, still valid.
	seedFollowUpQuote(t, db, "quotequietbig00000000001", "1", cust, "عميل المتابعة", 900000, "2026-12-31", "saved", 1, "2026-12-02T12:00:00.000Z")
	// Quiet open quote, smaller.
	seedFollowUpQuote(t, db, "quotequietsmall000000001", "2", cust, "عميل المتابعة", 100000, "2026-12-31", "saved", 1, "2026-12-01T12:00:00.000Z")
	// Fresh quote (2 days): not quiet yet.
	seedFollowUpQuote(t, db, "quotefresh00000000000001", "3", cust, "عميل المتابعة", 999999, "2026-12-31", "saved", 1, "2026-12-10T12:00:00.000Z")
	// Expired quote: not open, excluded however quiet/valuable.
	seedFollowUpQuote(t, db, "quoteexpired000000000001", "4", cust, "عميل المتابعة", 888888, "2026-12-01", "saved", 1, "2026-11-01T12:00:00.000Z")
	// Converted quote: excluded.
	seedFollowUpQuote(t, db, "quoteconverted0000000001", "5", cust, "عميل المتابعة", 777777, "2026-12-31", "converted", 1, "2026-11-01T12:00:00.000Z")
	// Quiet quote with recent activity (activity_log yesterday): not quiet.
	seedFollowUpQuote(t, db, "quoteactive0000000000001", "6", cust, "عميل المتابعة", 666666, "2026-12-31", "saved", 1, "2026-11-01T12:00:00.000Z")
	if _, err := db.Exec(
		`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
		 VALUES ('actfollowup0000000000001', 1, 'quotation.create', 'quotation', 'quoteactive0000000000001', 1, '2026-12-11T12:00:00.000Z')`,
	); err != nil {
		t.Fatal(err)
	}
	// Quiet quote in branch 2: invisible to branch-1 scope.
	seedFollowUpQuote(t, db, "quotebranch2000000000001", "7", cust, "عميل المتابعة", 555555, "2026-12-31", "saved", 2, "2026-11-01T12:00:00.000Z")

	// Overdue unchased invoice: finalised 9 days ago, subtotal
	// 5000.00 EGP => grand 5700.00 with 14% VAT = 570000 piasters,
	// ranking between the two quiet quotes.
	seedFollowUpInvoice(t, db, "invoverdue00000000000001", "10", cust, "finalised", 1, "2026-12-03T12:00:00.000Z", 500000)
	// Fresh finalised invoice (1 day): not overdue yet.
	seedFollowUpInvoice(t, db, "invfresh0000000000000001", "11", cust, "finalised", 1, "2026-12-11T12:00:00.000Z", 999999)
	// Draft invoice, old: never issued, excluded.
	seedFollowUpInvoice(t, db, "invdraft0000000000000001", "12", cust, "draft", 1, "2026-11-01T12:00:00.000Z", 999999)
	// Overdue but already chased (successful reminder recorded).
	seedFollowUpInvoice(t, db, "invchased000000000000001", "13", cust, "finalised", 1, "2026-11-20T12:00:00.000Z", 999999)
	if err := s.RecordNotification(ctx, store.NotificationRecord{
		Template: "invoice_reminder", Entity: "invoice", EntityPublicID: "invchased000000000000001",
		Recipient: "201001234567", Status: store.NotificationSent, BranchID: 1, CreatedBy: 1,
	}); err != nil {
		t.Fatal(err)
	}
	// Overdue with only a FAILED reminder: still unchased, included.
	seedFollowUpInvoice(t, db, "invfailedremind000000001", "14", cust, "finalised", 1, "2026-12-04T12:00:00.000Z", 10000)
	if err := s.RecordNotification(ctx, store.NotificationRecord{
		Template: "invoice_reminder", Entity: "invoice", EntityPublicID: "invfailedremind000000001",
		Recipient: "201001234567", Status: store.NotificationFailed, Error: "gateway down", BranchID: 1, CreatedBy: 1,
	}); err != nil {
		t.Fatal(err)
	}
	// Overdue invoice in branch 2: invisible to branch-1 scope.
	seedFollowUpInvoice(t, db, "invbranch200000000000001", "15", cust, "finalised", 2, "2026-11-01T12:00:00.000Z", 999999)

	rows, err := s.FollowUps(ctx, store.BranchScope{BranchID: 1}, followUpNow)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		publicID string
		kind     string
		value    int64
	}{
		{"quotequietbig00000000001", store.FollowUpQuotation, 900000},
		{"invoverdue00000000000001", store.FollowUpInvoice, 570000},
		{"quotequietsmall000000001", store.FollowUpQuotation, 100000},
		{"invfailedremind000000001", store.FollowUpInvoice, 11400},
	}
	if len(rows) != len(want) {
		t.Fatalf("follow-ups = %+v, want %d rows", rows, len(want))
	}
	for i, w := range want {
		if rows[i].PublicID != w.publicID || rows[i].Kind != w.kind || int64(rows[i].Value) != w.value {
			t.Fatalf("row %d = %+v, want %s/%s/%d (value-desc ranking)", i, rows[i], w.publicID, w.kind, w.value)
		}
		if rows[i].CustomerPhone != "201001234567" || rows[i].CustomerName != "عميل المتابعة" {
			t.Fatalf("row %d contact = %q/%q", i, rows[i].CustomerName, rows[i].CustomerPhone)
		}
		if rows[i].AgeDays < 7 {
			t.Fatalf("row %d age = %d days, want >= 7", i, rows[i].AgeDays)
		}
	}

	// Cross-branch scope sees the branch-2 rows too.
	all, err := s.FollowUps(ctx, store.BranchScope{CrossBranch: true}, followUpNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(want)+2 {
		t.Fatalf("cross-branch follow-ups = %d rows, want %d", len(all), len(want)+2)
	}
}

// A sent quote follow-up counts as activity: the quote stops being
// quiet for the next 7 days.
func TestFollowUpsQuoteChaseResetsQuiet(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	cust := seedFollowUpCustomer(t, db, "custfollowup000000000002", "عميل", "201001234567")
	seedFollowUpQuote(t, db, "quotechased0000000000001", "1", cust, "عميل", 100000, "2026-12-31", "saved", 1, "2026-11-01T12:00:00.000Z")
	if err := s.RecordNotification(ctx, store.NotificationRecord{
		Template: "quote_followup", Entity: "quotation", EntityPublicID: "quotechased0000000000001",
		Recipient: "201001234567", Status: store.NotificationSent, BranchID: 1, CreatedBy: 1,
	}); err != nil {
		t.Fatal(err)
	}
	// RecordNotification stamps now (real clock, after followUpNow in
	// test time) — query a day after the real stamp instead: use a
	// now far in the future relative to the quote but check the
	// recorded chase is what resets it by querying at real now.
	rows, err := s.FollowUps(ctx, store.BranchScope{BranchID: 1}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.PublicID == "quotechased0000000000001" {
			t.Fatalf("chased quote still quiet: %+v", row)
		}
	}
}

// Regression: overdue age is measured from the invoice.finalise
// activity timestamp (when the invoice was issued), not from
// invoices.created_at (when the draft was started). An old draft
// finalised yesterday is not overdue; an invoice finalised 9 days
// ago is, with Since/AgeDays counted from the finalise time. When
// several finalise rows exist the latest (MAX) wins.
func TestFollowUpsOverdueUsesFinaliseTime(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500})
	cust := seedFollowUpCustomer(t, db, "custfollowup000000000003", "عميل", "201001234567")

	seedFinalise := func(publicID, invoicePublicID, at string) {
		t.Helper()
		if _, err := db.Exec(
			`INSERT INTO activity_log (public_id, user_id, action, entity, entity_public_id, branch_id, created_at)
			 VALUES (?, 1, 'invoice.finalise', 'invoice', ?, 1, ?)`,
			publicID, invoicePublicID, at,
		); err != nil {
			t.Fatal(err)
		}
	}

	// Old draft (created 2026-11-01) finalised recently
	// (2026-12-11, 1 day before followUpNow): not overdue, even
	// though created_at is 41 days old. An earlier finalise row
	// must not win over the latest one.
	seedFollowUpInvoice(t, db, "involdrecentfin000000001", "20", cust, "finalised", 1, "2026-11-01T12:00:00.000Z", 999999)
	seedFinalise("actfinrecent000000000001", "involdrecentfin000000001", "2026-11-05T12:00:00.000Z")
	seedFinalise("actfinrecent000000000002", "involdrecentfin000000001", "2026-12-11T12:00:00.000Z")

	// Old draft finalised 9 days ago (2026-12-03): overdue, and
	// Since/AgeDays come from the finalise time, not created_at.
	seedFollowUpInvoice(t, db, "involdfin000000000000001", "21", cust, "finalised", 1, "2026-11-01T12:00:00.000Z", 100000)
	seedFinalise("actfinold000000000000001", "involdfin000000000000001", "2026-12-03T12:00:00.000Z")

	rows, err := s.FollowUps(ctx, store.BranchScope{BranchID: 1}, followUpNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("follow-ups = %+v, want exactly the old-finalise invoice", rows)
	}
	row := rows[0]
	if row.PublicID != "involdfin000000000000001" || row.Kind != store.FollowUpInvoice {
		t.Fatalf("row = %+v, want involdfin000000000000001 invoice", row)
	}
	if row.Since != "2026-12-03T12:00:00.000Z" {
		t.Fatalf("Since = %q, want finalise time 2026-12-03T12:00:00.000Z", row.Since)
	}
	if row.AgeDays != 9 {
		t.Fatalf("AgeDays = %d, want 9 (from finalise, not 41 from draft creation)", row.AgeDays)
	}
}
