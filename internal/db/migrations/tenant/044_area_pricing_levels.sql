-- Area/linear pricing + price levels (EgyPrint item 3).
--
-- Price levels: retail (قطاعي) / trade (تجاري) / wholesale (جملة).
-- The customer carries their level; catalog rows carry optional
-- trade/wholesale prices next to the existing retail price (NULL =
-- fall back to retail, resolved server-side at line-add time, never
-- taken from a form). Papers are per size row already (kind/gsm/
-- width/height), so their level prices are per product/size.
-- pos_products additionally gains kind 'linear' (per linear metre)
-- and an optional minimum billable area (min_area_x10000: m² x 10000,
-- integer so no float touches the schema; 0 = none).
--
-- quotation_lines: quotations previously stored only a caller total.
-- Lines now store label/qty/unit_price/line_total + pricing_json
-- (mode/dimensions/level inputs, the invoice_lines convention), and
-- the quotation total is computed server-side from them when lines
-- are present. Legacy total-only quotations keep working (no lines).
-- branch_id follows the MT7 rule like quotations itself.
ALTER TABLE customers ADD COLUMN price_level TEXT NOT NULL DEFAULT 'retail'
    CHECK (price_level IN ('retail', 'trade', 'wholesale'));

ALTER TABLE papers ADD COLUMN price_trade INTEGER CHECK (price_trade IS NULL OR price_trade >= 0);
ALTER TABLE papers ADD COLUMN price_wholesale INTEGER CHECK (price_wholesale IS NULL OR price_wholesale >= 0);
ALTER TABLE finishing_services ADD COLUMN price_trade INTEGER CHECK (price_trade IS NULL OR price_trade >= 0);
ALTER TABLE finishing_services ADD COLUMN price_wholesale INTEGER CHECK (price_wholesale IS NULL OR price_wholesale >= 0);

-- pos_products kind CHECK gains 'linear': recreate (no FK references
-- pos_products, verified against migrations 039-043).
CREATE TABLE pos_products_new (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id       TEXT NOT NULL UNIQUE,
    name            TEXT NOT NULL CHECK (length(trim(name)) > 0),
    kind            TEXT NOT NULL DEFAULT 'unit' CHECK (kind IN ('unit', 'area', 'linear')),
    price           INTEGER NOT NULL CHECK (price >= 0),
    price_trade     INTEGER CHECK (price_trade IS NULL OR price_trade >= 0),
    price_wholesale INTEGER CHECK (price_wholesale IS NULL OR price_wholesale >= 0),
    min_area_x10000 INTEGER NOT NULL DEFAULT 0 CHECK (min_area_x10000 >= 0),
    branch_id       INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    active          INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (branch_id, name)
);
INSERT INTO pos_products_new (id, public_id, name, kind, price, branch_id, active, created_at)
    SELECT id, public_id, name, kind, price, branch_id, active, created_at FROM pos_products;
DROP TABLE pos_products;
ALTER TABLE pos_products_new RENAME TO pos_products;

CREATE TABLE IF NOT EXISTS quotation_lines (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    quotation_id INTEGER NOT NULL REFERENCES quotations(id),
    label        TEXT NOT NULL CHECK (length(trim(label)) > 0),
    qty          INTEGER NOT NULL CHECK (qty > 0),
    unit_price   INTEGER NOT NULL CHECK (unit_price >= 0),
    line_total   INTEGER NOT NULL CHECK (line_total >= 0),
    pricing_json TEXT NOT NULL DEFAULT '{}',
    branch_id    INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id)
);
CREATE INDEX IF NOT EXISTS idx_quotation_lines_quotation_id ON quotation_lines (quotation_id);
