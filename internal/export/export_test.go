// Tests for Task F6 business-record export: the JSON export must
// never carry credentials or session material, must state its
// omitted fields, and must respect branch scope; the CSV exports
// carry recomputed invoice totals and formula-injection-safe text.
package export_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"printflow-go/internal/db"
	"printflow-go/internal/export"
	"printflow-go/internal/store"
)

const (
	secretHash    = "SENTINEL-PASSWORD-HASH"
	secretSession = "SENTINEL-SESSION-TOKEN-HASH"
	secretPortal  = "SENTINEL-PORTAL-TOKEN-HASH"
	secretCSRF    = "SENTINEL-CSRF-TOKEN"
)

// seedExportDB builds a tenant DB with one branch-1 and one branch-2
// invoice, a customer whose name is a spreadsheet formula, and
// credential/session rows carrying sentinel values that must never
// appear in any export.
func seedExportDB(t *testing.T) *sql.DB {
	t.Helper()
	sqldb, err := db.Open(t.TempDir() + "/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqldb.Close() })
	stmts := []string{
		`INSERT INTO users (id, public_id, login, password_hash, name, role, must_change, branch_id)
		 VALUES (1, 'userexport00000000000001', 'boss', '` + secretHash + `', 'المدير', 'owner', 0, 1)`,
		`INSERT INTO sessions (user_id, token_hash, csrf_token, tenant_slug, expires_at)
		 VALUES (1, '` + secretSession + `', '` + secretCSRF + `', 'aa', '2999-01-01T00:00:00Z')`,
		`INSERT INTO branches (id, public_id, name) VALUES (2, 'branchexport000000000002', 'فرع تاني')`,
		`INSERT INTO customers (id, public_id, name, phone, balance)
		 VALUES (1, 'customerexport0000000001', '=SUM(A1:A9)', '01000000001', 12345)`,
		`INSERT INTO portal_tokens (public_id, customer_id, token_hash, branch_id, expires_at)
		 VALUES ('portalexport000000000001', 1, '` + secretPortal + `', 1, '2999-01-01T00:00:00Z')`,
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, branch_id)
		 VALUES (1, 'invoiceexport00000000001', 'INV-1', 1, 'finalised', 1, 1)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (1, 'فلايرز', 2, 5000, 999999, 1)`,
		`INSERT INTO payments (public_id, invoice_id, branch_id, amount, method)
		 VALUES ('paymentexport00000000001', 1, 1, 4000, 'cash')`,
		`INSERT INTO invoices (id, public_id, number, customer_id, status, created_by, branch_id)
		 VALUES (2, 'invoiceexport00000000002', 'INV-FOREIGN-BRANCH', 1, 'finalised', 1, 2)`,
		`INSERT INTO invoice_lines (invoice_id, label, qty, unit_price, line_total, branch_id)
		 VALUES (2, 'شغل فرع تاني', 1, 77700, 77700, 2)`,
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	return sqldb
}

func TestAllJSONOmitsCredentialsAndStatesOmittedFields(t *testing.T) {
	sqldb := seedExportDB(t)
	var buf bytes.Buffer
	sc := store.BranchScope{BranchID: 1}
	if err := export.AllJSON(context.Background(), sqldb, sc, "aa", &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	// The omitted-fields list names the withheld columns, so the
	// banned forms are the JSON keys and the sentinel values —
	// never a credential key with data behind it.
	for _, banned := range []string{
		`"password_hash":`, secretHash, secretSession, secretPortal, secretCSRF,
		`"token_hash":`, `"csrf_token":`, "INV-FOREIGN-BRANCH", "شغل فرع تاني",
	} {
		if strings.Contains(out, banned) {
			t.Fatalf("export JSON contains banned %q", banned)
		}
	}
	var doc struct {
		Format        string                      `json:"format"`
		TenantSlug    string                      `json:"tenant_slug"`
		OmittedFields []string                    `json:"omitted_fields"`
		Tables        map[string][]map[string]any `json:"tables"`
	}
	if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
		t.Fatalf("export is not valid JSON: %v", err)
	}
	if doc.TenantSlug != "aa" {
		t.Fatalf("tenant_slug = %q, want aa", doc.TenantSlug)
	}
	joined := strings.Join(doc.OmittedFields, "\n")
	for _, want := range []string{"users.password_hash", "sessions", "portal_tokens.token_hash"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("omitted_fields missing %q: %v", want, doc.OmittedFields)
		}
	}
	if got := len(doc.Tables["invoices"]); got != 1 {
		t.Fatalf("branch-scoped invoices = %d, want 1", got)
	}
	if got := len(doc.Tables["customers"]); got != 1 {
		t.Fatalf("customers = %d, want 1", got)
	}
	if _, ok := doc.Tables["sessions"]; ok {
		t.Fatal("sessions table exported")
	}
	// Cross-branch scope sees both invoices.
	buf.Reset()
	if err := export.AllJSON(context.Background(), sqldb, store.BranchScope{CrossBranch: true}, "aa", &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "INV-FOREIGN-BRANCH") {
		t.Fatal("cross-branch export missing branch-2 invoice")
	}
}

func TestCustomersCSVFormulaSafeAndMoneyFormatted(t *testing.T) {
	sqldb := seedExportDB(t)
	var buf bytes.Buffer
	if err := export.CustomersCSV(context.Background(), sqldb, &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, secretHash) || strings.Contains(out, "password_hash") {
		t.Fatal("customers CSV leaks credentials")
	}
	// Formula cell neutralised with an apostrophe; balance 12345
	// piasters formatted as 123.45.
	if !strings.Contains(out, "'=SUM(A1:A9)") {
		t.Fatalf("formula name not neutralised: %s", out)
	}
	if !strings.Contains(out, "123.45") {
		t.Fatalf("balance not formatted as EGP: %s", out)
	}
}

func TestInvoicesCSVRecomputedTotalsAndBranchScope(t *testing.T) {
	sqldb := seedExportDB(t)
	var buf bytes.Buffer
	if err := export.InvoicesCSV(context.Background(), sqldb, store.BranchScope{BranchID: 1}, &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	// Subtotal recomputed qty*unit_price = 100.00 (stored line_total
	// 999999 piasters is tampered and must not appear), VAT 14.00,
	// grand 114.00, paid 40.00, remaining 74.00.
	for _, want := range []string{"INV-1", "100.00", "14.00", "114.00", "40.00", "74.00"} {
		if !strings.Contains(out, want) {
			t.Fatalf("invoices CSV missing %q: %s", want, out)
		}
	}
	for _, banned := range []string{"INV-FOREIGN-BRANCH", "9999.99", secretHash} {
		if strings.Contains(out, banned) {
			t.Fatalf("invoices CSV contains banned %q: %s", banned, out)
		}
	}
}

// TestExportCustomerBalanceLabelledOpening: customers.balance is
// the OPENING balance only (invoices/payments never update it), so
// both exports label it honestly as opening — the CSV header
// الرصيد الافتتاحي and the JSON key opening_balance — instead of a
// bare "balance" a reader would take for the reconciled debt. The
// raw opening value itself is preserved (record fidelity: with the
// exported invoices/payments it reconstructs the reconciled debt).
// The key rename is a format change, so format_version is 2 (v1
// exported the same value as customers.balance).
func TestExportCustomerBalanceLabelledOpening(t *testing.T) {
	sqldb := seedExportDB(t)
	var buf bytes.Buffer
	if err := export.CustomersCSV(context.Background(), sqldb, &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "الرصيد الافتتاحي (جنيه)") {
		t.Fatalf("customers CSV header does not label the opening balance honestly: %s", buf.String())
	}
	buf.Reset()
	if err := export.AllJSON(context.Background(), sqldb, store.BranchScope{CrossBranch: true}, "aa", &buf); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		FormatVersion int                         `json:"format_version"`
		Tables        map[string][]map[string]any `json:"tables"`
	}
	if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.FormatVersion != 2 {
		t.Fatalf("format_version = %d, want 2 (customers.balance renamed to opening_balance)", doc.FormatVersion)
	}
	customers := doc.Tables["customers"]
	if len(customers) != 1 {
		t.Fatalf("customers = %d rows, want 1", len(customers))
	}
	if got, ok := customers[0]["opening_balance"]; !ok || got != float64(12345) {
		t.Fatalf("customers[0][opening_balance] = %v (present %v), want 12345; row: %v", got, ok, customers[0])
	}
	if _, ok := customers[0]["balance"]; ok {
		t.Fatalf("customers[0] still carries a bare balance key (opening-only, mislabelled): %v", customers[0])
	}
}

// TestExportProofReadinessBranchScope: proofs.readiness is exported
// with the proof row, and branch scope applies to it like every
// other branch-owned table — a branch-1 export must not carry a
// branch-2 proof's readiness text, a cross-branch export carries
// both.
func TestExportProofReadinessBranchScope(t *testing.T) {
	sqldb := seedExportDB(t)
	stmts := []string{
		`INSERT INTO orders (id, public_id, stage_id, branch_id)
		 SELECT 1, 'orderexport0000000000001', id, 1 FROM stages ORDER BY id LIMIT 1`,
		`INSERT INTO orders (id, public_id, stage_id, branch_id)
		 SELECT 2, 'orderexport0000000000002', id, 2 FROM stages ORDER BY id LIMIT 1`,
		`INSERT INTO proofs (public_id, order_id, version, file_path, ext, readiness, branch_id)
		 VALUES ('proofexport0000000000001', 1, 1, 'a.pdf', '.pdf', 'READINESS-BRANCH-1', 1)`,
		`INSERT INTO proofs (public_id, order_id, version, file_path, ext, readiness, branch_id)
		 VALUES ('proofexport0000000000002', 2, 1, 'b.pdf', '.pdf', 'READINESS-BRANCH-2', 2)`,
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	var buf bytes.Buffer
	if err := export.AllJSON(context.Background(), sqldb, store.BranchScope{BranchID: 1}, "aa", &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "READINESS-BRANCH-1") {
		t.Fatalf("branch-1 export missing its proof readiness: %s", out)
	}
	if strings.Contains(out, "READINESS-BRANCH-2") {
		t.Fatalf("branch-1 export leaked branch-2 proof readiness: %s", out)
	}
	buf.Reset()
	if err := export.AllJSON(context.Background(), sqldb, store.BranchScope{CrossBranch: true}, "aa", &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "READINESS-BRANCH-1") ||
		!strings.Contains(buf.String(), "READINESS-BRANCH-2") {
		t.Fatalf("cross-branch export missing a proof readiness: %s", buf.String())
	}
}

// Review blocker (PR #142): the business export carries the new
// records — recurring_obligations (branch-scoped) and
// orders.installation_date — and declares user_prefs omitted
// (per-user display prefs are not business records).
func TestAllJSONExportsObligationsInstallationDateAndDeclaresUserPrefsOmitted(t *testing.T) {
	sqldb := seedExportDB(t)
	stmts := []string{
		`INSERT INTO recurring_obligations (public_id,label,amount,period,next_due,remind_days,branch_id,created_by) VALUES ('obligationexport00000001','إيجار المحل',500000,'monthly','2027-01-15',7,1,1)`,
		`INSERT INTO recurring_obligations (public_id,label,amount,period,next_due,remind_days,branch_id,created_by) VALUES ('obligationexport00000002','إيجار فرع تاني',600000,'monthly','2027-01-15',7,2,1)`,
		`INSERT INTO orders (id, public_id, stage_id, branch_id, installation_date) SELECT 1,'orderexport0000000000011',id,1,'2027-02-20' FROM stages ORDER BY id LIMIT 1`,
		`INSERT INTO user_prefs (user_id, simple_mode, hide_amounts) VALUES (1,1,1)`,
	}
	for _, stmt := range stmts {
		if _, err := sqldb.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	var buf bytes.Buffer
	if err := export.AllJSON(context.Background(), sqldb, store.BranchScope{BranchID: 1}, "aa", &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	var doc struct {
		OmittedFields []string                    `json:"omitted_fields"`
		Tables        map[string][]map[string]any `json:"tables"`
	}
	if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	obligations := doc.Tables["recurring_obligations"]
	if len(obligations) != 1 || obligations[0]["label"] != "إيجار المحل" || obligations[0]["next_due"] != "2027-01-15" {
		t.Fatalf("branch-1 recurring_obligations = %v, want only branch 1 rent", obligations)
	}
	if strings.Contains(out, "إيجار فرع تاني") {
		t.Fatal("branch-1 export leaked branch-2 obligation")
	}
	orders := doc.Tables["orders"]
	if len(orders) != 1 || orders[0]["installation_date"] != "2027-02-20" {
		t.Fatalf("orders = %v, want installation_date 2027-02-20", orders)
	}
	if _, ok := doc.Tables["user_prefs"]; ok {
		t.Fatal("user_prefs table exported")
	}
	if !strings.Contains(strings.Join(doc.OmittedFields, "\n"), "user_prefs") {
		t.Fatalf("omitted_fields does not declare user_prefs: %v", doc.OmittedFields)
	}
}
