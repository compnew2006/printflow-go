-- Settings center (EgyPrint gap audit 2026-12-14): numbering,
-- appearance and WhatsApp message templates.
--
-- Numbering lives on the org_settings singleton: invoice/quote prefix
-- + next counter. The claim path (store.claimNumberTx) takes
-- MAX(next, highest numeric suffix already issued + 1) inside the
-- issuing transaction, so seeded/imported numbers can never collide
-- with the counter and a prefix change never rewinds numbering.
-- Empty prefix + next seeded from existing rows = today's plain
-- integer numbering, unchanged for existing tenants.
ALTER TABLE org_settings ADD COLUMN invoice_prefix TEXT NOT NULL DEFAULT '';
ALTER TABLE org_settings ADD COLUMN invoice_next INTEGER NOT NULL DEFAULT 1
    CHECK (invoice_next >= 1);
ALTER TABLE org_settings ADD COLUMN quote_prefix TEXT NOT NULL DEFAULT '';
ALTER TABLE org_settings ADD COLUMN quote_next INTEGER NOT NULL DEFAULT 1
    CHECK (quote_next >= 1);
-- Zero-padding width for the numeric part (0 = none, 4 = INV-0100).
ALTER TABLE org_settings ADD COLUMN invoice_padding INTEGER NOT NULL DEFAULT 0
    CHECK (invoice_padding BETWEEN 0 AND 10);
ALTER TABLE org_settings ADD COLUMN quote_padding INTEGER NOT NULL DEFAULT 0
    CHECK (quote_padding BETWEEN 0 AND 10);
-- Appearance: the tenant's default theme, stored here. The shell's
-- per-user theme (user_prefs.theme, migration 070) overrides it for
-- that user; layout/style/shell are not touched by this feature.
ALTER TABLE org_settings ADD COLUMN theme_default TEXT NOT NULL DEFAULT 'light'
    CHECK (theme_default IN ('light', 'dark', 'system'));

UPDATE org_settings SET
    invoice_next = COALESCE((SELECT MAX(CAST(number AS INTEGER)) FROM invoices
                             WHERE number IS NOT NULL), 0) + 1,
    quote_next   = COALESCE((SELECT MAX(CAST(number AS INTEGER)) FROM quotations), 0) + 1
WHERE id = 1;

-- WhatsApp message templates: editable bodies for the four notify
-- codes (order_ready / invoice_issued / invoice_reminder /
-- quote_followup) plus any custom code the shop adds. Placeholders:
-- {customer_name} {invoice_number} {quote_number} {total}. An active
-- stored template wins over the built-in notify.Render text; deleting
-- or deactivating one falls back to the built-in. Seeded below with
-- the built-in wording so the page shows exactly what sends today.
CREATE TABLE IF NOT EXISTS whatsapp_templates (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    code       TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL,
    body       TEXT NOT NULL,
    is_active  INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

INSERT OR IGNORE INTO whatsapp_templates (public_id, code, name, body) VALUES
    ('wa0000000000000000000001', 'order_ready', 'الطلب جاهز للتسليم',
     'أهلًا {customer_name}، طلبك (فاتورة رقم {invoice_number}) بقى جاهز للتسليم. تقدر تستلمه من المطبعة في أي وقت يناسبك. شكرًا لثقتك فينا.'),
    ('wa0000000000000000000002', 'invoice_issued', 'صدور فاتورة',
     'أهلًا {customer_name}، صدرت فاتورتك رقم {invoice_number} بإجمالي {total} جنيه. شكرًا لتعاملك معانا.'),
    ('wa0000000000000000000003', 'invoice_reminder', 'تذكير بفاتورة مستحقة',
     'أهلًا {customer_name}، ده تذكير ودي بفاتورتك رقم {invoice_number} بإجمالي {total} جنيه اللي لسه مستحقة. لو دفعتها خلاص، تجاهل الرسالة دي. شكرًا ليك.'),
    ('wa0000000000000000000004', 'quote_followup', 'متابعة عرض سعر',
     'أهلًا {customer_name}، بنتابع معاك عرض السعر رقم {quote_number} بإجمالي {total} جنيه. لو حابب نبدأ الشغل أو عندك أي استفسار، رد علينا هنا.');
