package store

// Settings center (EgyPrint gap audit 2026-12-14): numbering,
// appearance, WhatsApp templates, branch update/delete and the setup
// wizard's progress. The org identity itself stays in org_settings.go
// and users/activity/backup keep their own pages — the hub only links
// them, nothing is duplicated here.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// NumberingSettings is the invoice/quote numbering configuration
// (migration 053, on the org_settings singleton).
type NumberingSettings struct {
	InvoicePrefix  string
	InvoiceNext    int64
	InvoicePadding int
	QuotePrefix    string
	QuoteNext      int64
	QuotePadding   int
}

// Preview renders the next document number as it will be issued.
func (n NumberingSettings) Preview(kind string) string {
	if kind == "quote" {
		return n.QuotePrefix + padNumber(n.QuoteNext, n.QuotePadding)
	}
	return n.InvoicePrefix + padNumber(n.InvoiceNext, n.InvoicePadding)
}

func padNumber(next int64, padding int) string {
	text := strconv.FormatInt(next, 10)
	for len(text) < padding {
		text = "0" + text
	}
	return text
}

// Numbering returns the stored numbering settings (defaults: empty
// prefixes, counters seeded past existing documents by migration 053).
func (s *Store) Numbering(ctx context.Context) (NumberingSettings, error) {
	var n NumberingSettings
	err := s.db.QueryRowContext(ctx,
		`SELECT invoice_prefix, invoice_next, invoice_padding,
		        quote_prefix, quote_next, quote_padding
		 FROM org_settings WHERE id = 1`,
	).Scan(&n.InvoicePrefix, &n.InvoiceNext, &n.InvoicePadding,
		&n.QuotePrefix, &n.QuoteNext, &n.QuotePadding)
	if errors.Is(err, sql.ErrNoRows) {
		return NumberingSettings{InvoiceNext: 1, QuoteNext: 1}, nil
	}
	if err != nil {
		return NumberingSettings{}, fmt.Errorf("numbering settings: %w", err)
	}
	return n, nil
}

func validatePrefix(label, prefix string) error {
	if utf8.RuneCountInString(prefix) > 12 {
		return validationErrorf("%s طويل زيادة — 12 حرف بالكتير", label)
	}
	for _, r := range prefix {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return validationErrorf("%s ما ينفعش يكون فيه مسافات — زي INV- أو ف-", label)
		}
	}
	return nil
}

// maxIssuedSuffix returns the highest trailing number already issued
// in table (invoices/quotations — internal literals only), so a
// counter can never be rewound onto a live document number whatever
// prefix it carried.
func maxIssuedSuffix(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, table string) (int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT number FROM `+table+` WHERE number IS NOT NULL AND number <> ''`)
	if err != nil {
		return 0, fmt.Errorf("scan %s numbers: %w", table, err)
	}
	defer rows.Close()
	var max int64
	for rows.Next() {
		var number string
		if err := rows.Scan(&number); err != nil {
			return 0, fmt.Errorf("scan %s number: %w", table, err)
		}
		if suffix, ok := trailingNumber(number); ok && suffix > max {
			max = suffix
		}
	}
	return max, rows.Err()
}

func trailingNumber(number string) (int64, bool) {
	i := len(number)
	for i > 0 && number[i-1] >= '0' && number[i-1] <= '9' {
		i--
	}
	if i == len(number) {
		return 0, false
	}
	n, err := strconv.ParseInt(number[i:], 10, 64)
	return n, err == nil
}

// SaveNumbering persists prefixes + next counters. A next at or below
// an already-issued number is refused (it would collide on the UNIQUE
// number column at issue time); raising it (skipping numbers) is fine.
func (s *Store) SaveNumbering(ctx context.Context, n NumberingSettings, actorID int64) error {
	n.InvoicePrefix = strings.TrimSpace(n.InvoicePrefix)
	n.QuotePrefix = strings.TrimSpace(n.QuotePrefix)
	if err := validatePrefix("بادئة الفاتورة", n.InvoicePrefix); err != nil {
		return err
	}
	if err := validatePrefix("بادئة عرض السعر", n.QuotePrefix); err != nil {
		return err
	}
	if n.InvoiceNext < 1 || n.QuoteNext < 1 {
		return validationErrorf("الرقم الجاي لازم يكون 1 أو أكتر")
	}
	if n.InvoicePadding < 0 || n.InvoicePadding > 10 || n.QuotePadding < 0 || n.QuotePadding > 10 {
		return validationErrorf("عدد الأصفار قبل الرقم من 0 لـ 10 — 0 يعني من غير أصفار")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save numbering: %w", err)
	}
	defer tx.Rollback()
	for _, check := range []struct {
		table, label string
		next         int64
	}{
		{"invoices", "الفاتورة", n.InvoiceNext},
		{"quotations", "عرض السعر", n.QuoteNext},
	} {
		max, err := maxIssuedSuffix(ctx, tx, check.table)
		if err != nil {
			return err
		}
		if check.next <= max {
			return validationErrorf("الرقم الجاي لـ%s لازم يكون أكبر من آخر رقم صادر (%d) — ماينفعش نرجع بالترقيم لورا", check.label, max)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO org_settings (id, invoice_prefix, invoice_next, invoice_padding,
		   quote_prefix, quote_next, quote_padding)
		 VALUES (1, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET invoice_prefix = excluded.invoice_prefix,
		   invoice_next = excluded.invoice_next, invoice_padding = excluded.invoice_padding,
		   quote_prefix = excluded.quote_prefix, quote_next = excluded.quote_next,
		   quote_padding = excluded.quote_padding,
		   updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
		n.InvoicePrefix, n.InvoiceNext, n.InvoicePadding,
		n.QuotePrefix, n.QuoteNext, n.QuotePadding,
	); err != nil {
		return fmt.Errorf("save numbering: %w", err)
	}
	if err := s.LogTx(ctx, tx, actorID, "settings.numbering", "org_settings", "1", 1); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit numbering: %w", err)
	}
	return nil
}

// claimNumberTx assigns the next document number inside the caller's
// issuing transaction (invoice finalise, quotation create, storefront
// pricing): prefix + MAX(stored next, highest issued suffix + 1), and
// advances the stored counter past it. The MAX guard means seeded or
// imported numbers (written before/without the counter) are never
// reissued, and the whole claim rolls back with the issue.
func claimNumberTx(ctx context.Context, tx *sql.Tx, kind string) (string, error) {
	var prefixCol, nextCol, paddingCol, table string
	switch kind {
	case "invoice":
		prefixCol, nextCol, paddingCol, table = "invoice_prefix", "invoice_next", "invoice_padding", "invoices"
	case "quote":
		prefixCol, nextCol, paddingCol, table = "quote_prefix", "quote_next", "quote_padding", "quotations"
	default:
		return "", fmt.Errorf("claim number: unknown kind %q", kind)
	}
	var prefix string
	var next int64
	var padding int
	err := tx.QueryRowContext(ctx,
		`SELECT `+prefixCol+`, `+nextCol+`, `+paddingCol+` FROM org_settings WHERE id = 1`,
	).Scan(&prefix, &next, &padding)
	if errors.Is(err, sql.ErrNoRows) {
		prefix, next = "", 1
	} else if err != nil {
		return "", fmt.Errorf("read %s numbering: %w", kind, err)
	}
	max, err := maxIssuedSuffix(ctx, tx, table)
	if err != nil {
		return "", err
	}
	if next <= max {
		next = max + 1
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO org_settings (id, `+nextCol+`) VALUES (1, ?)
		 ON CONFLICT(id) DO UPDATE SET `+nextCol+` = excluded.`+nextCol,
		next+1,
	); err != nil {
		return "", fmt.Errorf("advance %s counter: %w", kind, err)
	}
	return prefix + padNumber(next, padding), nil
}

// ThemeDefault returns the tenant's stored default theme
// (light/dark/system). Stored only for now: the shell does not read
// it yet (layout/style owned by another workstream).
func (s *Store) ThemeDefault(ctx context.Context) (string, error) {
	var theme string
	err := s.db.QueryRowContext(ctx,
		`SELECT theme_default FROM org_settings WHERE id = 1`).Scan(&theme)
	if errors.Is(err, sql.ErrNoRows) {
		return "light", nil
	}
	if err != nil {
		return "", fmt.Errorf("theme default: %w", err)
	}
	return theme, nil
}

// SaveThemeDefault stores the default theme (light/dark/system).
func (s *Store) SaveThemeDefault(ctx context.Context, theme string, actorID int64) error {
	theme = strings.TrimSpace(theme)
	if theme != "light" && theme != "dark" && theme != "system" {
		return validationErrorf("اختار المظهر من القايمة: فاتح أو غامق أو حسب الجهاز")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save theme: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO org_settings (id, theme_default) VALUES (1, ?)
		 ON CONFLICT(id) DO UPDATE SET theme_default = excluded.theme_default,
		   updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`, theme,
	); err != nil {
		return fmt.Errorf("save theme: %w", err)
	}
	if err := s.LogTx(ctx, tx, actorID, "settings.appearance", "org_settings", "1", 1); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit theme: %w", err)
	}
	return nil
}

// WhatsAppTemplate is one editable message template (migration 053).
// Body placeholders: {customer_name} {invoice_number} {quote_number}
// {total}. An active template overrides the built-in notify text for
// its code; inactive/deleted falls back to the built-in.
type WhatsAppTemplate struct {
	ID        int64
	PublicID  string
	Code      string
	Name      string
	Body      string
	Active    bool
	UpdatedAt string
}

func validateWhatsAppTemplate(t WhatsAppTemplate) (WhatsAppTemplate, error) {
	t.Code = strings.TrimSpace(t.Code)
	t.Name = strings.TrimSpace(t.Name)
	t.Body = strings.TrimSpace(t.Body)
	if t.Code == "" || len(t.Code) > 50 {
		return t, validationErrorf("كود القالب مطلوب وقصير — زي invoice_reminder")
	}
	for _, r := range t.Code {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return t, validationErrorf("كود القالب حروف إنجليزية صغيرة وأرقام و_ بس — زي invoice_reminder")
		}
	}
	if t.Name == "" || utf8.RuneCountInString(t.Name) > 100 {
		return t, validationErrorf("اسم القالب مطلوب وقصير")
	}
	if t.Body == "" || utf8.RuneCountInString(t.Body) > 1000 {
		return t, validationErrorf("نص الرسالة مطلوب و1000 حرف بالكتير")
	}
	return t, nil
}

const whatsAppTemplateCols = `id, public_id, code, name, body, is_active, updated_at`

func scanWhatsAppTemplate(scan func(...any) error) (WhatsAppTemplate, error) {
	var t WhatsAppTemplate
	var active int
	err := scan(&t.ID, &t.PublicID, &t.Code, &t.Name, &t.Body, &active, &t.UpdatedAt)
	t.Active = active == 1
	return t, err
}

// ListWhatsAppTemplates returns all templates, code order.
func (s *Store) ListWhatsAppTemplates(ctx context.Context) ([]WhatsAppTemplate, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+whatsAppTemplateCols+` FROM whatsapp_templates ORDER BY code`)
	if err != nil {
		return nil, fmt.Errorf("list whatsapp templates: %w", err)
	}
	defer rows.Close()
	var out []WhatsAppTemplate
	for rows.Next() {
		t, err := scanWhatsAppTemplate(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan whatsapp template: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ActiveWhatsAppTemplate returns the active stored template for code,
// ok=false when none is stored/active (caller falls back to the
// built-in notify text).
func (s *Store) ActiveWhatsAppTemplate(ctx context.Context, code string) (WhatsAppTemplate, bool, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+whatsAppTemplateCols+` FROM whatsapp_templates WHERE code = ? AND is_active = 1`, code)
	t, err := scanWhatsAppTemplate(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return WhatsAppTemplate{}, false, nil
	}
	if err != nil {
		return WhatsAppTemplate{}, false, fmt.Errorf("active whatsapp template: %w", err)
	}
	return t, true, nil
}

// CreateWhatsAppTemplate adds a template; a duplicate code is a
// validation error (edit the existing one instead).
func (s *Store) CreateWhatsAppTemplate(ctx context.Context, t WhatsAppTemplate, actorID int64) (WhatsAppTemplate, error) {
	t, err := validateWhatsAppTemplate(t)
	if err != nil {
		return WhatsAppTemplate{}, err
	}
	publicID, err := newPublicID()
	if err != nil {
		return WhatsAppTemplate{}, fmt.Errorf("generate template public id: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WhatsAppTemplate{}, fmt.Errorf("begin create template: %w", err)
	}
	defer tx.Rollback()
	var dup int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM whatsapp_templates WHERE code = ?`, t.Code).Scan(&dup); err != nil {
		return WhatsAppTemplate{}, fmt.Errorf("check template code: %w", err)
	}
	if dup > 0 {
		return WhatsAppTemplate{}, validationErrorf("في قالب بالكود %s من قبل — عدّل الموجود بدل ما تعمل واحد تاني", t.Code)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO whatsapp_templates (public_id, code, name, body, is_active) VALUES (?, ?, ?, ?, ?)`,
		publicID, t.Code, t.Name, t.Body, boolInt(t.Active))
	if err != nil {
		return WhatsAppTemplate{}, fmt.Errorf("insert whatsapp template: %w", err)
	}
	t.ID, _ = res.LastInsertId()
	t.PublicID = publicID
	if err := s.LogTx(ctx, tx, actorID, "settings.whatsapp_template.create", "whatsapp_template", publicID, 1); err != nil {
		return WhatsAppTemplate{}, err
	}
	if err := tx.Commit(); err != nil {
		return WhatsAppTemplate{}, fmt.Errorf("commit template: %w", err)
	}
	return t, nil
}

// UpdateWhatsAppTemplate edits one template by public id. The code may
// change only to a code no other template holds.
func (s *Store) UpdateWhatsAppTemplate(ctx context.Context, publicID string, t WhatsAppTemplate, actorID int64) error {
	t, err := validateWhatsAppTemplate(t)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update template: %w", err)
	}
	defer tx.Rollback()
	var dup int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM whatsapp_templates WHERE code = ? AND public_id <> ?`,
		t.Code, publicID).Scan(&dup); err != nil {
		return fmt.Errorf("check template code: %w", err)
	}
	if dup > 0 {
		return validationErrorf("في قالب تاني بالكود %s — اختار كود مختلف", t.Code)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE whatsapp_templates SET code = ?, name = ?, body = ?, is_active = ?,
		   updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE public_id = ?`,
		t.Code, t.Name, t.Body, boolInt(t.Active), publicID)
	if err != nil {
		return fmt.Errorf("update whatsapp template: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return validationErrorf("القالب ده مش موجود")
	}
	if err := s.LogTx(ctx, tx, actorID, "settings.whatsapp_template.update", "whatsapp_template", publicID, 1); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteWhatsAppTemplate removes one template; sends for its code
// fall back to the built-in text.
func (s *Store) DeleteWhatsAppTemplate(ctx context.Context, publicID string, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete template: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM whatsapp_templates WHERE public_id = ?`, publicID)
	if err != nil {
		return fmt.Errorf("delete whatsapp template: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return validationErrorf("القالب ده مش موجود")
	}
	if err := s.LogTx(ctx, tx, actorID, "settings.whatsapp_template.delete", "whatsapp_template", publicID, 1); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateBranch renames a branch and sets its address/phone.
func (s *Store) UpdateBranch(ctx context.Context, publicID, name, address, phone string, actorID int64) error {
	name = strings.TrimSpace(name)
	address = strings.TrimSpace(address)
	phone = strings.TrimSpace(phone)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return validationErrorf("اسم الفرع مطلوب وقصير")
	}
	if utf8.RuneCountInString(address) > 500 || utf8.RuneCountInString(phone) > 30 {
		return validationErrorf("العنوان أو التليفون طويل زيادة عن اللازم")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update branch: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE branches SET name = ?, address = ?, phone = ? WHERE public_id = ?`,
		name, address, phone, publicID)
	if err != nil {
		return fmt.Errorf("update branch: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return validationErrorf("الفرع ده مش موجود")
	}
	if err := s.LogTx(ctx, tx, actorID, "settings.branch.update", "branch", publicID, 1); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteBranch removes an unused branch. The default branch (id 1,
// every branch-scoped table defaults to it) can never be deleted, and
// a branch with users/documents/stock is refused with the reason —
// the FK constraints are the backstop, the explicit checks name what
// blocks it.
func (s *Store) DeleteBranch(ctx context.Context, publicID string, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete branch: %w", err)
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM branches WHERE public_id = ?`, publicID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return validationErrorf("الفرع ده مش موجود")
	}
	if err != nil {
		return fmt.Errorf("look up branch: %w", err)
	}
	if id == 1 {
		return validationErrorf("الفرع الرئيسي ما ينفعش يتحذف — هو الفرع الافتراضي لكل الشغل")
	}
	for _, ref := range []struct{ table, label string }{
		{"users", "مستخدمين مربوطين بيه"},
		{"invoices", "فواتير"},
		{"orders", "أوامر شغل"},
		{"quotations", "عروض أسعار"},
		{"employees", "موظفين"},
		{"branch_stock", "مخزون"},
		{"wallets", "خزن"},
		{"payments", "مدفوعات"},
	} {
		var n int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM `+ref.table+` WHERE branch_id = ?`, id).Scan(&n); err != nil {
			return fmt.Errorf("check branch %s: %w", ref.table, err)
		}
		if n > 0 {
			return validationErrorf("ما ينفعش تحذف الفرع: عليه %s (%d) — انقلها أو عطّل الفرع بدل الحذف", ref.label, n)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM branches WHERE id = ?`, id); err != nil {
		// Some other branch-scoped table still references it (FK).
		return validationErrorf("ما ينفعش تحذف الفرع: لسه عليه بيانات مربوطة بيه")
	}
	if err := s.LogTx(ctx, tx, actorID, "settings.branch.delete", "branch", publicID, 1); err != nil {
		return err
	}
	return tx.Commit()
}

// SetupStep is one setup-wizard checklist item, derived from real
// tenant data (never a stored "done" flag that can drift).
type SetupStep struct {
	Key   string
	Label string
	Hint  string
	Href  string
	Done  bool
}

// SetupProgress builds the wizard checklist from current data. The
// operational steps reuse SetupChecklist (the dashboard checklist) so
// the two surfaces can never disagree; this adds the settings-side
// steps the dashboard does not track (org, logo, branches, employees,
// WhatsApp templates, numbering).
func (s *Store) SetupProgress(ctx context.Context) ([]SetupStep, error) {
	org, err := s.OrgSettings(ctx)
	if err != nil {
		return nil, err
	}
	checklist, err := s.SetupChecklist(ctx)
	if err != nil {
		return nil, err
	}
	doneByHref := map[string]bool{}
	for _, item := range checklist {
		doneByHref[item.Href] = doneByHref[item.Href] || item.Done
	}
	count := func(query string) (int, error) {
		var n int
		err := s.db.QueryRowContext(ctx, query).Scan(&n)
		return n, err
	}
	queries := map[string]string{
		"branches":  `SELECT COUNT(*) FROM branches WHERE id > 1 OR COALESCE(phone,'') <> '' OR COALESCE(address,'') <> ''`,
		"employees": `SELECT COUNT(*) FROM employees`,
		"whatsapp":  `SELECT COUNT(*) FROM whatsapp_templates WHERE is_active = 1`,
	}
	counts := map[string]int{}
	for key, query := range queries {
		n, err := count(query)
		if err != nil {
			return nil, fmt.Errorf("setup progress %s: %w", key, err)
		}
		counts[key] = n
	}
	numbering, err := s.Numbering(ctx)
	if err != nil {
		return nil, err
	}
	return []SetupStep{
		{Key: "org", Label: "بيانات المنظمة", Hint: "الاسم ورقم التواصل اللي بيظهروا على الفواتير والمتجر", Href: "/settings",
			Done: org.Name != "" && (org.Phone != "" || org.Mobile != "")},
		{Key: "logo", Label: "شعار المنظمة", Hint: "صورة PNG أو JPG بتظهر على الفاتورة والمتجر", Href: "/settings",
			Done: org.HasLogo},
		{Key: "branches", Label: "الفروع", Hint: "بيانات الفرع الرئيسي أو إضافة فرع تاني", Href: "/settings/branches",
			Done: counts["branches"] > 0},
		{Key: "users", Label: "المستخدمون والصلاحيات", Hint: "حساب لكل موظف بدل مشاركة حساب واحد", Href: "/users",
			Done: doneByHref["/users"]},
		{Key: "customers", Label: "العملاء", Hint: "أول عميل على الأقل عشان الفواتير تتربط بيه", Href: "/customers",
			Done: doneByHref["/customers"]},
		{Key: "catalog", Label: "الكتالوج والورق", Hint: "أصناف الورق أو منتجات نقطة البيع", Href: "/catalog/papers",
			Done: doneByHref["/catalog/papers"] || doneByHref["/pos"]},
		{Key: "treasury", Label: "الخزينة", Hint: "خزنة واحدة على الأقل لاستلام المدفوعات", Href: "/treasury",
			Done: doneByHref["/treasury"]},
		{Key: "employees", Label: "الموظفون", Hint: "فريق الشغل ومرتباتهم", Href: "/employees",
			Done: counts["employees"] > 0},
		{Key: "whatsapp", Label: "قوالب واتساب", Hint: "نصوص الرسايل اللي بتتبعت للعملاء", Href: "/settings/whatsapp-templates",
			Done: counts["whatsapp"] > 0},
		{Key: "numbering", Label: "ترقيم الفواتير والعروض", Hint: "بادئة والرقم الجاي لكل نوع", Href: "/settings/numbering",
			Done: numbering.InvoicePrefix != "" || numbering.QuotePrefix != ""},
	}, nil
}

// SetupProgressSummary counts done/total and the whole percent.
func SetupProgressSummary(steps []SetupStep) (done, total, percent int) {
	total = len(steps)
	for _, st := range steps {
		if st.Done {
			done++
		}
	}
	if total > 0 {
		percent = done * 100 / total
	}
	return done, total, percent
}
