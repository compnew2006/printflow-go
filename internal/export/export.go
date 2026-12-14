// Package export writes a tenant's business records as CSV/JSON
// (Stage 10, Task F6).
//
// The export is an explicit allowlist of tables and columns — never
// SELECT * — so a future credential column cannot leak by being
// added to a table: it is exported only when someone adds it here on
// purpose. Credentials and session material are never exported:
// users.password_hash, the whole sessions table, and
// portal_tokens.token_hash stay out, and the JSON export states the
// full omitted-fields list in the document itself (OmittedFields),
// so a reader of the file knows exactly what it does not contain.
//
// Branch isolation mirrors the pages: branch-scoped tables are
// filtered to the caller's branch unless the caller holds
// branches.cross (store.BranchScope); customers and suppliers are
// tenant-shared by design (MT7, no branch_id) and export whole;
// expenses use their effective branch COALESCE(wallet branch,
// expenses.branch_id) (migration 048 — an obligation payment is
// attributed to the obligation's branch; a wallet-less NULL-branch
// expense is cross-branch only, exactly like the reports/expenses
// pages). Recurring obligations and orders.installation_date are
// business records and export branch-scoped; user_prefs (per-user
// simple-mode/hide-amounts display toggles) is not a business
// record and is declared in OmittedFields instead.
//
// customers.balance is the OPENING balance only (invoices/payments
// never update it), so it exports under the honest name
// opening_balance — never a bare "balance" a reader would take for
// the reconciled debt (opening + finalised grands − payments,
// reconstructable from the exported invoices/payments). The raw
// opening value is preserved for record fidelity. That key rename
// is why format_version is 2: v1 exported the same value as
// customers.balance. (The backup ZIP is a separate format —
// manifest + app.db snapshot — and restore never reads this JSON,
// so the rename cannot affect backup/restore compatibility.)
//
// All reads run in one read-only transaction: a deferred BEGIN in
// WAL mode is a consistent snapshot that never blocks writers
// (the DSN's _txlock=immediate applies to write transactions only;
// the driver skips it for ReadOnly). Money stays integer piasters
// in JSON (money_unit says so) and is formatted as EGP decimals in
// CSV via money.Piaster, never float.
package export

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// formatVersion is the AllJSON document format this build writes.
// v2 renamed customers.balance to customers.opening_balance (the
// value is the opening balance only; see the package comment); v1
// used the bare key. Any future key rename/removal bumps this.
const formatVersion = 2

// OmittedFields is the exact list of data the business export
// deliberately does not contain. AllJSON embeds it verbatim.
var OmittedFields = []string{
	"users.password_hash (credential — never exported)",
	"users.must_change (credential state)",
	"sessions (whole table: token_hash, csrf_token, expiry — never exported)",
	"portal_tokens.token_hash (bearer credential hash — never exported)",
	"uploads.stored_name (random on-disk name; files travel in the backup ZIP, not the export)",
	"proofs.file_path (random on-disk name; files travel in the backup ZIP, not the export)",
	"notifications.recipient (customer phone already in customers; not duplicated)",
	"notifications.error (gateway diagnostics, may name internal endpoints)",
	"user_prefs (whole table: per-user display preferences — simple_mode/hide_amounts toggles, not business records)",
	"schema_migrations (schema bookkeeping; the backup manifest carries the version)",
	"sqlite_sequence (internal AUTOINCREMENT bookkeeping)",
}

// tableSpec is one allowlisted table: the exact columns exported
// and how branch scope filters it. scopeKind: "" = tenant-shared
// (no filter), "branch" = branch_id column, "expense" = inherit
// wallet branch, "po_line" = inherit purchase-order branch.
type tableSpec struct {
	name      string
	columns   []string
	scopeKind string
}

// exportedName is the name a stored column exports under. It is the
// column name itself except where that would mislead:
// customers.balance is the opening balance only, so it exports as
// opening_balance (see the package comment).
func (spec tableSpec) exportedName(column string) string {
	if spec.name == "customers" && column == "balance" {
		return "opening_balance"
	}
	return column
}

var tableSpecs = []tableSpec{
	{"branches", []string{"id", "public_id", "name", "address", "phone", "created_at"}, ""},
	{"papers", []string{"id", "public_id", "kind", "gsm", "width_mm", "height_mm", "price_per_sheet", "stock_sheets", "price_trade", "price_wholesale", "unit", "min_stock"}, ""},
	{"machines", []string{"id", "public_id", "name", "plate_price", "impression_price"}, ""},
	{"finishing_services", []string{"id", "public_id", "label", "basis", "rate", "price_trade", "price_wholesale"}, ""},
	{"branch_stock", []string{"paper_id", "branch_id", "qty"}, "branch"},
	{"stock_movements", []string{"id", "public_id", "paper_id", "branch_id", "kind", "delta", "balance_after", "unit_cost", "reason", "created_by", "created_at"}, "branch"},
	{"product_bom_lines", []string{"id", "public_id", "product_id", "paper_id", "basis", "qty_x10000", "waste_pct", "branch_id", "created_at", "active"}, "branch"},
	{"product_ready_sizes", []string{"id", "public_id", "product_id", "label", "width_mm", "height_mm", "price", "price_trade", "price_wholesale", "sort_order", "active", "branch_id", "created_at"}, "branch"},
	{"bom_recipe_snapshots", []string{"id", "invoice_id", "invoice_line_id", "bom_line_id", "product_id", "paper_id", "basis", "qty_x10000", "waste_pct", "branch_id", "created_at"}, "branch"},
	{"stock_consumptions", []string{"id", "public_id", "order_id", "invoice_id", "invoice_line_id", "bom_line_id", "product_id", "paper_id", "branch_id", "basis", "qty_sheets", "unit_cost", "total_cost", "created_at"}, "branch"},
	{"customers", []string{"id", "public_id", "name", "phone", "balance", "created_at", "price_level"}, ""},
	{"suppliers", []string{"id", "public_id", "name", "phone", "balance", "created_at"}, ""},
	{"supplier_transactions", []string{"id", "public_id", "supplier_id", "kind", "amount", "balance_delta", "note", "payment_method", "reference", "note_number", "wallet_id", "branch_id", "created_by", "created_at"}, "branch"},
	{"wallets", []string{"id", "public_id", "name", "kind", "opening_balance", "branch_id", "created_at"}, "branch"},
	{"movements", []string{"id", "wallet_id", "kind", "amount", "label", "branch_id", "created_at", "created_by", "transfer_id"}, "branch"},
	{"expense_categories", []string{"id", "public_id", "name", "is_active", "notes", "created_at"}, ""},
	{"expenses", []string{"id", "public_id", "label", "amount", "vat_amount", "wallet_id", "branch_id", "category_id", "spent_at", "created_by", "created_at"}, "expense"},
	{"recurring_obligations", []string{"id", "public_id", "label", "amount", "period", "next_due", "remind_days", "branch_id", "created_by", "created_at"}, "branch"},
	{"stages", []string{"id", "name", "colour", "position"}, ""},
	{"orders", []string{"id", "public_id", "invoice_id", "stage_id", "assignee_id", "due_date", "installation_date", "branch_id", "ready_for_delivery", "turnaround_days", "created_at"}, "branch"},
	{"employees", []string{"id", "public_id", "name", "salary", "work_start", "work_end", "friday_off", "overtime_x1_5", "grace_minutes", "branch_id", "user_id", "created_at"}, "branch"},
	{"machine_counters", []string{"id", "public_id", "machine_id", "recorded_at", "counter_value", "waste_sheets", "recorded_by", "branch_id"}, "branch"},
	{"quotations", []string{"id", "public_id", "number", "customer_id", "customer_name", "total", "valid_until", "status", "branch_id", "created_by", "created_at"}, "branch"},
	{"quotation_lines", []string{"id", "quotation_id", "label", "qty", "unit_price", "line_total", "pricing_json", "branch_id"}, "branch"},
	{"fixed_assets", []string{"id", "public_id", "name", "value", "acquired_at", "branch_id", "created_at"}, "branch"},
	{"invoices", []string{"id", "public_id", "number", "customer_id", "status", "created_by", "created_at", "branch_id", "discount_pct", "fee_amount"}, "branch"},
	{"invoice_lines", []string{"id", "invoice_id", "label", "qty", "unit_price", "line_total", "pricing_json", "branch_id"}, "branch"},
	{"payments", []string{"id", "public_id", "invoice_id", "branch_id", "amount", "method", "wallet_id", "paid_at", "created_by", "created_at"}, "branch"},
	{"purchase_orders", []string{"id", "public_id", "supplier_id", "branch_id", "status", "confirmation_ref", "created_by", "created_at"}, "branch"},
	{"purchase_order_lines", []string{"id", "public_id", "po_id", "paper_id", "qty_ordered", "qty_received", "unit_price"}, "po_line"},
	{"uploads", []string{"id", "public_id", "kind", "original_name", "ext", "size_bytes", "order_id", "invoice_id", "paper_id", "branch_id", "created_by", "created_at"}, "branch"},
	{"proofs", []string{"id", "public_id", "order_id", "version", "original_name", "ext", "size_bytes", "status", "customer_note", "branch_id", "created_by", "decided_at", "created_at", "readiness"}, "branch"},
	{"portal_tokens", []string{"id", "public_id", "customer_id", "purpose", "branch_id", "expires_at", "revoked_at", "last_used_at", "created_by", "created_at"}, "branch"},
	{"notifications", []string{"id", "public_id", "template", "entity", "entity_public_id", "status", "branch_id", "created_by", "created_at"}, "branch"},
	{"shipments", []string{"id", "public_id", "order_id", "branch_id", "method", "tracking_no", "status", "handed_to", "created_by", "created_at"}, "branch"},
	{"shipment_events", []string{"id", "public_id", "shipment_id", "old_status", "new_status", "old_tracking_no", "new_tracking_no", "changed_by", "created_at"}, "shipment_event"},
	{"storefront_requests", []string{"id", "public_id", "customer_id", "branch_id", "work_type", "description", "dimensions", "qty", "material", "finish", "needed_by", "file_original_name", "file_ext", "file_size_bytes", "status", "quotation_id", "invoice_id", "order_id", "price_approved_at", "created_at", "cart_json", "cart_subtotal", "coupon_code", "coupon_discount", "delivery_zone_name", "delivery_fee"}, "branch"},
	{"store_settings", []string{"id", "announcement", "hero_title", "hero_subtitle", "open", "min_order", "updated_at"}, ""},
	{"store_banners", []string{"id", "public_id", "title", "subtitle", "image_url", "link_url", "sort_order", "active", "created_at"}, ""},
	{"store_works", []string{"id", "public_id", "title", "category", "description", "image_url", "sort_order", "active", "created_at"}, ""},
	{"store_faqs", []string{"id", "public_id", "question", "answer", "sort_order", "active", "created_at"}, ""},
	{"store_delivery_zones", []string{"id", "public_id", "name", "fee", "eta_text", "sort_order", "active", "created_at"}, ""},
	{"store_coupons", []string{"id", "public_id", "code", "kind", "value", "min_subtotal", "max_discount", "starts_on", "ends_on", "max_uses", "used_count", "active", "created_at"}, ""},
	{"floor_scans", []string{"id", "public_id", "order_id", "branch_id", "scanned_by", "scanned_at"}, "branch"},
	{"activity_log", []string{"id", "public_id", "user_id", "action", "entity", "entity_public_id", "branch_id", "created_at"}, "branch"},
	{"users", []string{"id", "public_id", "login", "name", "role", "active", "branch_id", "created_at"}, ""},
	{"permissions", []string{"user_id", "screen", "operation", "allowed"}, ""},
}

// AllJSON writes the full business-record export for one tenant as
// JSON: format metadata, the omitted-fields list, the branch scope
// the export was taken under, and every allowlisted table's rows.
// slug is the session tenant slug ("" in legacy single-DB mode),
// recorded for provenance only — it never selects data; db does.
func AllJSON(ctx context.Context, sqldb *sql.DB, sc store.BranchScope, slug string, w io.Writer) error {
	tx, err := sqldb.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("export begin: %w", err)
	}
	defer tx.Rollback()

	tables := make(map[string][]map[string]any, len(tableSpecs))
	for _, spec := range tableSpecs {
		rows, err := exportTable(ctx, tx, spec, sc)
		if err != nil {
			return err
		}
		tables[spec.name] = rows
	}
	doc := map[string]any{
		"format":         "printflow-business-export",
		"format_version": formatVersion,
		"exported_at":    time.Now().UTC().Format(time.RFC3339),
		"tenant_slug":    slug,
		"branch_scope": map[string]any{
			"cross_branch": sc.CrossBranch,
			"branch_id":    sc.BranchID,
		},
		"money_unit":     "integer piasters (قرش); 100 piasters = 1 EGP",
		"omitted_fields": OmittedFields,
		"tables":         tables,
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return fmt.Errorf("export encode: %w", err)
	}
	return nil
}

// exportTable reads one allowlisted table under the branch scope.
// Table and column names come only from tableSpecs (static), never
// from input; the branch id is a bound parameter.
func exportTable(ctx context.Context, tx *sql.Tx, spec tableSpec, sc store.BranchScope) ([]map[string]any, error) {
	cols := make([]string, len(spec.columns))
	for i, c := range spec.columns {
		cols[i] = "t." + c
		if exported := spec.exportedName(c); exported != c {
			cols[i] += " AS " + exported
		}
	}
	query := "SELECT " + strings.Join(cols, ", ") + " FROM " + spec.name + " t"
	var args []any
	if !sc.CrossBranch {
		switch spec.scopeKind {
		case "branch":
			query += " WHERE t.branch_id = ?"
			args = append(args, sc.BranchID)
		case "expense":
			// Effective branch COALESCE(wallet branch, branch_id)
			// (migration 048); tenant-level expenses (both NULL)
			// are cross-branch only (reports rule).
			query += " LEFT JOIN wallets w ON w.id = t.wallet_id WHERE COALESCE(w.branch_id, t.branch_id) = ?"
			args = append(args, sc.BranchID)
		case "po_line":
			query += " JOIN purchase_orders po ON po.id = t.po_id WHERE po.branch_id = ?"
			args = append(args, sc.BranchID)
		case "shipment_event":
			query += " JOIN shipments sh ON sh.id = t.shipment_id WHERE sh.branch_id = ?"
			args = append(args, sc.BranchID)
		}
	}
	query += " ORDER BY t.rowid"
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("export %s: %w", spec.name, err)
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(spec.columns))
		ptrs := make([]any, len(spec.columns))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("export %s scan: %w", spec.name, err)
		}
		row := make(map[string]any, len(spec.columns))
		for i, c := range spec.columns {
			row[spec.exportedName(c)] = jsonValue(values[i])
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("export %s: %w", spec.name, err)
	}
	return out, nil
}

// jsonValue converts a scanned SQLite value to a JSON-safe value:
// TEXT may arrive as []byte from the driver; numbers and NULL pass
// through as int64/float64/nil.
func jsonValue(v any) any {
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return v
}

// CustomersCSV writes the tenant's customers (tenant-shared, MT7 —
// no branch filter exists for them) as CSV with a UTF-8 BOM for
// Excel, formula-injection-safe text cells, and the OPENING balance
// (customers.balance — invoices/payments never update it, so it is
// labelled الرصيد الافتتاحي, never the reconciled debt) formatted
// as EGP decimals.
func CustomersCSV(ctx context.Context, sqldb *sql.DB, w io.Writer) error {
	tx, err := sqldb.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("export customers begin: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx,
		`SELECT public_id, name, phone, balance, created_at
		   FROM customers ORDER BY id`)
	if err != nil {
		return fmt.Errorf("export customers: %w", err)
	}
	defer rows.Close()

	if _, err := w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"الرقم التعريفي", "الاسم", "الهاتف", "الرصيد الافتتاحي (جنيه)", "تاريخ الإنشاء"}); err != nil {
		return err
	}
	for rows.Next() {
		var publicID, name, phone, createdAt string
		var balance int64
		if err := rows.Scan(&publicID, &name, &phone, &balance, &createdAt); err != nil {
			return fmt.Errorf("export customers scan: %w", err)
		}
		rec := []string{
			csvTextCell(publicID), csvTextCell(name), csvTextCell(phone),
			money.Piaster(balance).String(), csvTextCell(createdAt),
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("export customers: %w", err)
	}
	cw.Flush()
	return cw.Error()
}

// InvoicesCSV writes invoices in the caller's branch scope with
// totals recomputed from the lines (qty × unit_price — a tampered
// stored line_total cannot move them, audit B13) and the stored
// discount percent: gross, discount %/amount, net before VAT, VAT
// on the net exactly like store.InvoiceTotals (store.TotalsWithFee),
// the stored POS fee, and paid/remaining from payments. Every
// amount column is BASE currency (foreign invoices convert at
// their snapshot rate, migration 052) and the columns foot exactly
// — gross − discount = net, net + VAT + fee = grand, grand − paid
// = remaining — because net and gross are derived from the
// converted grand/VAT/fee/discount instead of converting each
// component independently (which can drift a piaster). The
// invoice's own currency code and grand ride along in their own
// columns so a foreign invoice stays readable as issued.
func InvoicesCSV(ctx context.Context, sqldb *sql.DB, sc store.BranchScope, w io.Writer) error {
	tx, err := sqldb.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("export invoices begin: %w", err)
	}
	defer tx.Rollback()
	query := `SELECT i.public_id, COALESCE(i.number, ''), i.status,
	                 COALESCE(c.name, ''), COALESCE(b.name, ''),
	                 COALESCE((SELECT SUM(qty * unit_price) FROM invoice_lines WHERE invoice_id = i.id), 0), i.discount_pct, i.fee_amount, i.vat_bps, i.currency_code, i.exchange_rate_micro,
	                 COALESCE((SELECT SUM(amount) FROM payments WHERE invoice_id = i.id), 0),
	                 COALESCE((SELECT base_currency FROM org_settings WHERE id = 1), 'EGP'),
	                 i.created_at
	            FROM invoices i
	            LEFT JOIN customers c ON c.id = i.customer_id
	            LEFT JOIN branches b ON b.id = i.branch_id`
	var args []any
	if !sc.CrossBranch {
		query += " WHERE i.branch_id = ?"
		args = append(args, sc.BranchID)
	}
	query += " ORDER BY i.id"
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("export invoices: %w", err)
	}
	defer rows.Close()

	if _, err := w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	header := []string{"الرقم التعريفي", "رقم الفاتورة", "الحالة", "العميل", "الفرع",
		"قبل الخصم (جنيه)", "نسبة الخصم %", "الخصم (جنيه)", "قبل الضريبة (جنيه)",
		"الضريبة (جنيه)", "رسوم دفع (جنيه)", "الإجمالي (جنيه)", "العملة", "الإجمالي بعملة الفاتورة",
		"المدفوع (جنيه)", "المتبقي (جنيه)", "تاريخ الإنشاء"}
	if err := cw.Write(header); err != nil {
		return err
	}
	for rows.Next() {
		var publicID, number, status, customer, branch, createdAt string
		var subtotal, paid, feeAmount int64
		var discountPct, vatBps int
		var currencyCode, baseCurrency string
		var rateMicro int64
		if err := rows.Scan(&publicID, &number, &status, &customer, &branch, &subtotal, &discountPct, &feeAmount, &vatBps, &currencyCode, &rateMicro, &paid, &baseCurrency, &createdAt); err != nil {
			return fmt.Errorf("export invoices scan: %w", err)
		}
		totals := store.TotalsWithFeeVAT(money.Piaster(subtotal), discountPct, money.Piaster(feeAmount), vatBps)
		// All amount columns are base currency. Convert grand, VAT,
		// fee and discount at the invoice snapshot rate, then derive
		// net (grand − VAT − fee) and gross (net + discount) so the
		// columns foot exactly; paid is already base (payments.amount).
		grandBase := money.ConvertMinor(totals.Grand, rateMicro)
		vatBase := money.ConvertMinor(totals.VAT, rateMicro)
		feeBase := money.ConvertMinor(totals.Fee, rateMicro)
		discountBase := money.ConvertMinor(totals.Discount, rateMicro)
		netBase := grandBase - vatBase - feeBase
		grossBase := netBase + discountBase
		code := currencyCode
		if code == "" {
			code = baseCurrency
		}
		rec := []string{
			csvTextCell(publicID), csvTextCell(number), csvTextCell(status),
			csvTextCell(customer), csvTextCell(branch),
			grossBase.String(), fmt.Sprint(totals.DiscountPct), discountBase.String(),
			netBase.String(), vatBase.String(), feeBase.String(),
			grandBase.String(), csvTextCell(code), totals.Grand.String(),
			money.Piaster(paid).String(),
			money.Piaster(int64(grandBase) - paid).String(), csvTextCell(createdAt),
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("export invoices: %w", err)
	}
	cw.Flush()
	return cw.Error()
}

// csvTextCell neutralises spreadsheet formula injection in a text
// cell (same rule as the reports CSV in handler/export.go): a
// leading =, +, -, @, tab or CR after any leading spaces gets an
// apostrophe prefix so the cell displays as text.
func csvTextCell(s string) string {
	trimmed := strings.TrimLeft(s, " ")
	if trimmed == "" {
		return s
	}
	switch trimmed[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}
