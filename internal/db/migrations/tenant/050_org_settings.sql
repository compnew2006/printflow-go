-- Organization settings (owner order 2026-12-14, EgyPrint-style):
-- one singleton row per tenant (id = 1) with the shop identity shown
-- on invoices/print, the public storefront and the customer portal:
-- org name, tax/VAT number, phone, mobile, address and an optional
-- logo. The logo is stored as a small validated PNG/JPG blob
-- (handler caps it at 512 KB and magic-checks via internal/upload)
-- instead of a file in the uploads tree: it is served inline on
-- public pages, unlike uploads which are attachment-only by design,
-- and a blob can never orphan or escape the tenant directory.
-- Empty strings = not set yet; surfaces hide unset fields.
CREATE TABLE IF NOT EXISTS org_settings (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    name        TEXT NOT NULL DEFAULT '',
    tax_number  TEXT NOT NULL DEFAULT '',
    phone       TEXT NOT NULL DEFAULT '',
    mobile      TEXT NOT NULL DEFAULT '',
    address     TEXT NOT NULL DEFAULT '',
    logo        BLOB,
    logo_type   TEXT NOT NULL DEFAULT '',
    updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
INSERT OR IGNORE INTO org_settings (id) VALUES (1);
