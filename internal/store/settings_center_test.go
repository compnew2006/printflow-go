package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// Numbering settings are applied: finalised invoices and saved quotes
// take prefix+next, and the counter advances in the same transaction.
func TestNumberingSettingsAppliedToInvoiceAndQuote(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500})

	if err := s.SaveNumbering(ctx, store.NumberingSettings{
		InvoicePrefix: "INV-", InvoiceNext: 100, InvoicePadding: 5,
		QuotePrefix: "Q-", QuoteNext: 50,
	}, 1); err != nil {
		t.Fatal(err)
	}
	got, err := s.Numbering(ctx)
	if err != nil || got.InvoicePrefix != "INV-" || got.InvoiceNext != 100 || got.QuoteNext != 50 {
		t.Fatalf("Numbering = %+v, %v", got, err)
	}

	inv, err := s.CreateDraft(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "طباعة", Qty: 1, UnitPrice: money.Piaster(1000)}); err != nil {
		t.Fatal(err)
	}
	fin, err := s.Finalise(ctx, inv.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if fin.Number != "INV-00100" {
		t.Fatalf("invoice number = %q, want INV-00100 (padding 5)", fin.Number)
	}

	q, err := s.AddQuotation(ctx, store.Quotation{
		CustomerName: "عميل", Total: money.Piaster(5000),
		ValidUntil: time.Now().AddDate(0, 0, 7).Format("2006-01-02"), BranchID: 1, CreatedBy: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if q.Number != "Q-50" {
		t.Fatalf("quote number = %q, want Q-50", q.Number)
	}
	got, _ = s.Numbering(ctx)
	if got.InvoiceNext != 101 || got.QuoteNext != 51 {
		t.Fatalf("counters after use = %+v, want 101/51", got)
	}
	// Going backwards onto an issued number is refused.
	if err := s.SaveNumbering(ctx, store.NumberingSettings{
		InvoicePrefix: "INV-", InvoiceNext: 100, InvoicePadding: 5, QuotePrefix: "Q-", QuoteNext: 51,
	}, 1); err == nil {
		t.Fatal("invoice_next rewound onto issued INV-100 accepted")
	}
	// Whitespace in a prefix is refused.
	if err := s.SaveNumbering(ctx, store.NumberingSettings{
		InvoicePrefix: "IN V-", InvoiceNext: 101, QuotePrefix: "Q-", QuoteNext: 51,
	}, 1); err == nil {
		t.Fatal("prefix with space accepted")
	}
}

// Appearance theme default is stored and validated.
func TestAppearanceThemeStored(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))
	if theme, err := s.ThemeDefault(ctx); err != nil || theme != "light" {
		t.Fatalf("default theme = %q, %v", theme, err)
	}
	if err := s.SaveThemeDefault(ctx, "dark", 1); err != nil {
		t.Fatal(err)
	}
	if theme, _ := s.ThemeDefault(ctx); theme != "dark" {
		t.Fatalf("theme = %q, want dark", theme)
	}
	if err := s.SaveThemeDefault(ctx, "neon", 1); err == nil {
		t.Fatal("invalid theme accepted")
	}
}

// WhatsApp templates: seeded defaults exist, CRUD works, duplicate
// code refused, active lookup returns the edited body.
func TestWhatsAppTemplatesCRUD(t *testing.T) {
	ctx := context.Background()
	s := newStore(t, openTenantDB(t))

	list, err := s.ListWhatsAppTemplates(ctx)
	if err != nil || len(list) != 4 {
		t.Fatalf("seeded templates = %d, %v", len(list), err)
	}
	active, ok, err := s.ActiveWhatsAppTemplate(ctx, "invoice_reminder")
	if err != nil || !ok || !strings.Contains(active.Body, "{invoice_number}") {
		t.Fatalf("active invoice_reminder = %+v ok=%v err=%v", active, ok, err)
	}

	created, err := s.CreateWhatsAppTemplate(ctx, store.WhatsAppTemplate{
		Code: "welcome", Name: "ترحيب", Body: "أهلًا {customer_name}", Active: true,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWhatsAppTemplate(ctx, store.WhatsAppTemplate{
		Code: "welcome", Name: "مكرر", Body: "x", Active: true,
	}, 1); err == nil {
		t.Fatal("duplicate template code accepted")
	}
	if err := s.UpdateWhatsAppTemplate(ctx, created.PublicID, store.WhatsAppTemplate{
		Code: "welcome", Name: "ترحيب جديد", Body: "مرحبًا {customer_name}", Active: false,
	}, 1); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ActiveWhatsAppTemplate(ctx, "welcome"); ok {
		t.Fatal("inactive template returned as active")
	}
	if err := s.DeleteWhatsAppTemplate(ctx, created.PublicID, 1); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.ListWhatsAppTemplates(ctx); len(list) != 4 {
		t.Fatalf("after delete = %d templates, want 4", len(list))
	}
	if err := s.DeleteWhatsAppTemplate(ctx, created.PublicID, 1); err == nil {
		t.Fatal("delete of missing template accepted")
	}
}

// Branches UI store side: create with details (limit enforced),
// update, delete unused; default branch and in-use branch refused.
func TestBranchesCRUDAndGuards(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db) // limit 3

	b, err := s.CreateBranchDetails(ctx, "فرع قنا", "شارع الجمهورية", "01012345678", 1)
	if err != nil {
		t.Fatal(err)
	}
	if b.Address == "" || b.Phone == "" {
		t.Fatalf("created branch lost details: %+v", b)
	}
	if err := s.UpdateBranch(ctx, b.PublicID, "فرع قنا الجديد", "عنوان تاني", "0111", 1); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListBranches(ctx)
	if len(list) != 2 || list[1].Name != "فرع قنا الجديد" || list[1].Address != "عنوان تاني" {
		t.Fatalf("branches = %+v", list)
	}
	// Default branch can be renamed but never deleted.
	if err := s.DeleteBranch(ctx, list[0].PublicID, 1); err == nil {
		t.Fatal("default branch deleted")
	}
	// In-use branch (a user assigned) cannot be deleted.
	if _, err := db.Exec(`INSERT INTO users (public_id, login, name, role, password_hash, branch_id)
		VALUES ('aaaaaaaaaaaaaaaaaaaaaaaa', 'branch-user', 'موظف فرع', 'employee', 'x', ?)`, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteBranch(ctx, b.PublicID, 1); err == nil {
		t.Fatal("in-use branch deleted")
	}
	if _, err := db.Exec(`DELETE FROM users WHERE login = 'branch-user'`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteBranch(ctx, b.PublicID, 1); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.ListBranches(ctx); len(list) != 1 {
		t.Fatalf("after delete branches = %d, want 1", len(list))
	}
	// Limit still enforced through the details path (limit 3).
	for _, name := range []string{"فرع ٢", "فرع ٣"} {
		if _, err := s.CreateBranchDetails(ctx, name, "", "", 1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateBranchDetails(ctx, "فرع زيادة", "", "", 1); err == nil {
		t.Fatal("branch past limit accepted")
	}
}

// Setup wizard progress derives from real data.
func TestSetupProgressFromData(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)

	steps, err := s.SetupProgress(ctx)
	if err != nil || len(steps) == 0 {
		t.Fatalf("steps = %v, %v", steps, err)
	}
	byKey := map[string]store.SetupStep{}
	for _, st := range steps {
		byKey[st.Key] = st
		if st.Href == "" || st.Label == "" {
			t.Fatalf("step missing label/href: %+v", st)
		}
	}
	if byKey["org"].Done {
		t.Fatal("org step done with empty org settings")
	}
	if !byKey["whatsapp"].Done {
		t.Fatal("whatsapp step not done despite seeded active templates")
	}
	if err := s.SaveOrgSettings(ctx, store.OrgSettings{Name: "مطبعة", Mobile: "0101"}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO customers (public_id, name) VALUES ('bbbbbbbbbbbbbbbbbbbbbbbb', 'عميل')`); err != nil {
		t.Fatal(err)
	}
	steps, _ = s.SetupProgress(ctx)
	for _, st := range steps {
		byKey[st.Key] = st
	}
	if !byKey["org"].Done || !byKey["customers"].Done {
		t.Fatalf("org/customers not done after data: %+v", byKey)
	}
	done, total, pct := store.SetupProgressSummary(steps)
	if total != len(steps) || done == 0 || pct != done*100/total {
		t.Fatalf("summary = %d/%d %d%%", done, total, pct)
	}
}
