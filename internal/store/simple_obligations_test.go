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

// EgyPrint item 6 store tests: per-user simple/hide prefs, derived
// setup checklist, installation dates on existing orders, recurring
// obligations that advance one period per payment and record the
// payment as a normal expense (no parallel accounting).

func TestUserPrefsDefaultAndRoundTrip(t *testing.T) {
	db := openTenantDB(t)
	st := store.NewStore(db, limits.Limits{})
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO users (id, public_id, login, password_hash, name, role) VALUES (42,'u42','u42','x','U','employee'), (43,'u43','u43','x','V','employee')`); err != nil {
		t.Fatal(err)
	}
	p, err := st.GetUserPrefs(ctx, 42)
	if err != nil || p.SimpleMode || p.HideAmounts {
		t.Fatalf("default prefs = %+v, %v; want both off", p, err)
	}
	if err := st.SetUserPrefs(ctx, 42, store.UserPrefs{SimpleMode: true, HideAmounts: true}); err != nil {
		t.Fatal(err)
	}
	p, err = st.GetUserPrefs(ctx, 42)
	if err != nil || !p.SimpleMode || !p.HideAmounts {
		t.Fatalf("saved prefs = %+v, %v; want both on", p, err)
	}
	// Another user is unaffected.
	p, _ = st.GetUserPrefs(ctx, 43)
	if p.SimpleMode || p.HideAmounts {
		t.Fatalf("other user prefs = %+v, want off", p)
	}
}

func TestSetupChecklistDerivedFromExistingData(t *testing.T) {
	db := openTenantDB(t)
	st := store.NewStore(db, limits.Limits{})
	ctx := context.Background()
	items, err := st.SetupChecklist(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) < 6 {
		t.Fatalf("checklist items = %d, want >= 6", len(items))
	}
	for _, it := range items {
		if it.Done {
			t.Fatalf("fresh tenant item %q done, want pending", it.Label)
		}
		if it.Href == "" {
			t.Fatalf("item %q has no href", it.Label)
		}
	}
	if _, err := db.Exec(`INSERT INTO customers (public_id, name) VALUES ('c1','عميل')`); err != nil {
		t.Fatal(err)
	}
	items, _ = st.SetupChecklist(ctx)
	done := 0
	for _, it := range items {
		if it.Done {
			done++
		}
	}
	if done != 1 {
		t.Fatalf("done after one customer = %d, want 1 (%+v)", done, items)
	}
}

func TestInstallationCalendarSetAndList(t *testing.T) {
	db := openTenantDB(t)
	st := store.NewStore(db, limits.Limits{})
	ctx := context.Background()
	cust := seedFollowUpCustomer(t, db, "cust-inst", "كافيه النور", "0100")
	seedFollowUpInvoice(t, db, "inv-inst", "INV-1", cust, "finalised", 1, "2026-12-01T10:00:00.000Z", 10000)
	var invID int64
	if err := db.QueryRow(`SELECT id FROM invoices WHERE public_id='inv-inst'`).Scan(&invID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO orders (public_id, invoice_id, stage_id, branch_id) VALUES ('ord-inst', ?, 1, 1)`, invID); err != nil {
		t.Fatal(err)
	}
	sc := store.BranchScope{BranchID: 1}
	if err := st.SetInstallationDate(ctx, sc, "ord-inst", "2026-12-20"); err != nil {
		t.Fatal(err)
	}
	entries, err := st.ListInstallations(ctx, sc, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Date != "2026-12-20" || entries[0].CustomerName != "كافيه النور" {
		t.Fatalf("installations = %+v", entries)
	}
	// Other month / other branch see nothing; bad date rejected.
	if e, _ := st.ListInstallations(ctx, sc, "2027-01"); len(e) != 0 {
		t.Fatalf("other month = %+v", e)
	}
	if err := st.SetInstallationDate(ctx, store.BranchScope{BranchID: 2}, "ord-inst", "2026-12-21"); err == nil {
		t.Fatal("cross-branch set accepted")
	}
	if err := st.SetInstallationDate(ctx, sc, "ord-inst", "20/12/2026"); err == nil {
		t.Fatal("bad date accepted")
	}
	// Clearing works.
	if err := st.SetInstallationDate(ctx, sc, "ord-inst", ""); err != nil {
		t.Fatal(err)
	}
	if e, _ := st.ListInstallations(ctx, sc, "2026-12"); len(e) != 0 {
		t.Fatalf("after clear = %+v", e)
	}
	unscheduled, err := st.UnscheduledInstallations(ctx, sc)
	if err != nil || len(unscheduled) != 1 {
		t.Fatalf("unscheduled = %+v, %v", unscheduled, err)
	}
}

func TestRecurringObligationReminderAndPayAdvances(t *testing.T) {
	db := openTenantDB(t)
	st := store.NewStore(db, limits.Limits{})
	ctx := context.Background()
	sc := store.BranchScope{BranchID: 1}
	ob, err := st.CreateObligation(ctx, store.Obligation{
		Label: "إيجار المحل", Amount: money.Piaster(500000), Period: "monthly",
		NextDue: "2026-12-15", RemindDays: 7, BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	today := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	list, err := st.ListObligations(ctx, sc, today)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if !list[0].DueSoon || list[0].Overdue || list[0].DaysUntil != 2 {
		t.Fatalf("reminder flags = %+v, want due-soon in 2d", list[0])
	}
	// Pay: advances exactly one month from the due date (not today)
	// and records a normal expense row for the amount.
	paid, err := st.PayObligation(ctx, sc, ob.PublicID, "2026-12-15", 1)
	if err != nil {
		t.Fatal(err)
	}
	if paid.NextDue != "2027-01-15" {
		t.Fatalf("next due after pay = %q, want 2027-01-15", paid.NextDue)
	}
	var n int
	var amt int64
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(amount),0) FROM expenses`).Scan(&n, &amt); err != nil {
		t.Fatal(err)
	}
	if n != 1 || amt != 500000 {
		t.Fatalf("expenses = %d rows %d piasters, want 1 / 500000", n, amt)
	}
	// Validation.
	if _, err := st.CreateObligation(ctx, store.Obligation{Label: "x", Amount: 0, Period: "monthly", NextDue: "2026-12-15", BranchID: 1}); err == nil {
		t.Fatal("zero amount accepted")
	}
	if _, err := st.CreateObligation(ctx, store.Obligation{Label: "x", Amount: 100, Period: "daily", NextDue: "2026-12-15", BranchID: 1}); err == nil {
		t.Fatal("bad period accepted")
	}
	// Month-end clamp: Jan 31 monthly -> Feb 28 (2027 not leap).
	ob2, err := st.CreateObligation(ctx, store.Obligation{Label: "اشتراك", Amount: 100, Period: "monthly", NextDue: "2027-01-31", BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	paid2, err := st.PayObligation(ctx, sc, ob2.PublicID, "2027-01-31", 1)
	if err != nil || paid2.NextDue != "2027-02-28" {
		t.Fatalf("month-end advance = %+v, %v; want 2027-02-28", paid2, err)
	}
}

// Review blocker (PR #142): paying must produce an expense the
// obligation's own branch can see (a wallet-less expense is
// tenant-level / cross-branch only), must write the activity log,
// and a double-click / replay of the same due period must not pay
// twice (expected-due guard).
func TestPayObligationBranchVisibleLoggedAndIdempotent(t *testing.T) {
	db := openTenantDB(t)
	st := store.NewStore(db, limits.Limits{})
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO users (id, public_id, login, password_hash, name, role) VALUES (1,'u1','u1','x','U','admin')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO branches (id, public_id, name) VALUES (2,'branch2','فرع تاني')`); err != nil {
		t.Fatal(err)
	}
	sc := store.BranchScope{BranchID: 1}
	ob, err := st.CreateObligation(ctx, store.Obligation{
		Label: "إيجار المحل", Amount: money.Piaster(500000), Period: "monthly",
		NextDue: "2026-12-15", RemindDays: 7, BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	paid, err := st.PayObligation(ctx, sc, ob.PublicID, "2026-12-15", 1)
	if err != nil {
		t.Fatal(err)
	}
	if paid.NextDue != "2027-01-15" {
		t.Fatalf("next due = %q, want 2027-01-15", paid.NextDue)
	}
	// Visible in its own branch's expense list, invisible in another.
	rows, total, sum, err := st.ListExpenses(ctx, sc, 20, 0)
	if err != nil || total != 1 || len(rows) != 1 || sum != 500000 {
		t.Fatalf("branch-1 expenses = %d rows total %d sum %d, %v; want the obligation expense", len(rows), total, sum, err)
	}
	if _, total2, _, err := st.ListExpenses(ctx, store.BranchScope{BranchID: 2}, 20, 0); err != nil || total2 != 0 {
		t.Fatalf("branch-2 expenses total = %d, %v; want 0", total2, err)
	}
	// Activity log: the payment and the expense it created, branch 1.
	var payLogs, expenseLogs int
	if err := db.QueryRow(`SELECT COUNT(*) FROM activity_log WHERE action='obligation.pay' AND entity='recurring_obligation' AND entity_public_id=? AND branch_id=1 AND user_id=1`, ob.PublicID).Scan(&payLogs); err != nil || payLogs != 1 {
		t.Fatalf("obligation.pay activity rows = %d, %v; want 1", payLogs, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM activity_log WHERE action='expense.create' AND entity='expense' AND branch_id=1 AND user_id=1`).Scan(&expenseLogs); err != nil || expenseLogs != 1 {
		t.Fatalf("expense.create activity rows = %d, %v; want 1", expenseLogs, err)
	}
	// Double-click / replay of the same period: refused, nothing moves.
	if _, err := st.PayObligation(ctx, sc, ob.PublicID, "2026-12-15", 1); err == nil {
		t.Fatal("replay of the same due period accepted (double pay)")
	} else if !errors.Is(err, store.ErrObligationAlreadyPaid) {
		t.Fatalf("replay err = %v, want ErrObligationAlreadyPaid", err)
	}
	var expenses int
	var nextDue string
	if err := db.QueryRow(`SELECT COUNT(*) FROM expenses`).Scan(&expenses); err != nil || expenses != 1 {
		t.Fatalf("expenses after replay = %d, %v; want 1", expenses, err)
	}
	if err := db.QueryRow(`SELECT next_due FROM recurring_obligations WHERE public_id=?`, ob.PublicID).Scan(&nextDue); err != nil || nextDue != "2027-01-15" {
		t.Fatalf("next_due after replay = %q, %v; want 2027-01-15", nextDue, err)
	}
}
