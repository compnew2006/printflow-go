-- Store admin + storefront polish (EgyPrint gap audit 2026-12-14:
-- store admin banners/works/FAQs/delivery zones/coupons/settings;
-- storefront announcement/hero/categories/works grid/cart+coupon).
--
-- Store content is TENANT-wide (the shop URL names the tenant, not a
-- branch — like org_settings, migration 050), gated by the existing
-- storefront.manage permission. Products are NOT duplicated here:
-- the storefront cart reuses pos_products (039, unit kind only —
-- area/linear need dimensions and stay a custom request).
-- Money is int64 piasters. Coupon value is a percent (1-100) for
-- kind='percent' and piasters for kind='fixed'; max_discount 0 = no
-- cap, max_uses 0 = unlimited, empty starts_on/ends_on = unbounded.
CREATE TABLE IF NOT EXISTS store_settings (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    announcement  TEXT NOT NULL DEFAULT '',
    hero_title    TEXT NOT NULL DEFAULT '',
    hero_subtitle TEXT NOT NULL DEFAULT '',
    open          INTEGER NOT NULL DEFAULT 1 CHECK (open IN (0, 1)),
    min_order     INTEGER NOT NULL DEFAULT 0 CHECK (min_order >= 0),
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
INSERT OR IGNORE INTO store_settings (id) VALUES (1);

CREATE TABLE IF NOT EXISTS store_banners (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    title      TEXT NOT NULL CHECK (length(trim(title)) > 0),
    subtitle   TEXT NOT NULL DEFAULT '',
    image_url  TEXT NOT NULL DEFAULT '',
    link_url   TEXT NOT NULL DEFAULT '',
    sort_order INTEGER NOT NULL DEFAULT 0,
    active     INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS store_works (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id   TEXT NOT NULL UNIQUE,
    title       TEXT NOT NULL CHECK (length(trim(title)) > 0),
    category    TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    image_url   TEXT NOT NULL DEFAULT '',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    active      INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS store_faqs (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    question   TEXT NOT NULL CHECK (length(trim(question)) > 0),
    answer     TEXT NOT NULL CHECK (length(trim(answer)) > 0),
    sort_order INTEGER NOT NULL DEFAULT 0,
    active     INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS store_delivery_zones (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL CHECK (length(trim(name)) > 0),
    fee        INTEGER NOT NULL DEFAULT 0 CHECK (fee >= 0),
    eta_text   TEXT NOT NULL DEFAULT '',
    sort_order INTEGER NOT NULL DEFAULT 0,
    active     INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS store_coupons (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id    TEXT NOT NULL UNIQUE,
    code         TEXT NOT NULL UNIQUE CHECK (length(trim(code)) > 0),
    kind         TEXT NOT NULL CHECK (kind IN ('percent', 'fixed')),
    value        INTEGER NOT NULL CHECK (value > 0),
    min_subtotal INTEGER NOT NULL DEFAULT 0 CHECK (min_subtotal >= 0),
    max_discount INTEGER NOT NULL DEFAULT 0 CHECK (max_discount >= 0),
    starts_on    TEXT NOT NULL DEFAULT '',
    ends_on      TEXT NOT NULL DEFAULT '',
    max_uses     INTEGER NOT NULL DEFAULT 0 CHECK (max_uses >= 0),
    used_count   INTEGER NOT NULL DEFAULT 0 CHECK (used_count >= 0),
    active       INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    CHECK (kind = 'fixed' OR value <= 100)
);

-- Cart/coupon/delivery snapshot on the request (041): computed
-- server-side at submit from pos_products + the coupon + the zone,
-- so later price/coupon edits never move a submitted request.
-- cart_json is [{public_id,name,qty,unit_price}] display data.
-- coupon_discount/delivery_fee are applied server-side at pricing:
-- priced net = staff net - coupon_discount + delivery_fee.
ALTER TABLE storefront_requests ADD COLUMN cart_json TEXT NOT NULL DEFAULT '';
ALTER TABLE storefront_requests ADD COLUMN cart_subtotal INTEGER NOT NULL DEFAULT 0 CHECK (cart_subtotal >= 0);
ALTER TABLE storefront_requests ADD COLUMN coupon_code TEXT NOT NULL DEFAULT '';
ALTER TABLE storefront_requests ADD COLUMN coupon_discount INTEGER NOT NULL DEFAULT 0 CHECK (coupon_discount >= 0);
ALTER TABLE storefront_requests ADD COLUMN delivery_zone_name TEXT NOT NULL DEFAULT '';
ALTER TABLE storefront_requests ADD COLUMN delivery_fee INTEGER NOT NULL DEFAULT 0 CHECK (delivery_fee >= 0);

-- Product category for the storefront grid/chips (the reference
-- catalog groups products by category; pos_products had none).
-- Assigned from store admin; empty = uncategorised.
ALTER TABLE pos_products ADD COLUMN category TEXT NOT NULL DEFAULT '';
