-- Ready sizes for catalog products (EgyPrint gap audit 2026-12-14:
-- product form tabs + ready sizes + availability toggle).
--
-- A ready size is a preset dimension of an existing pos_products row
-- (the one product table — no parallel catalog product system), e.g.
-- «A5» 148x210mm or a 200x100cm banner. Dimensions are whole mm
-- (integer, the papers width_mm/height_mm convention). price is an
-- optional override in piasters; NULL = computed server-side from
-- the product price/kind at display time (area: price/m² x size,
-- linear: price/m x width, unit: the unit price), never taken from
-- a form at sale time. branch_id is the product's branch (MT7 rule,
-- same as product_bom_lines).
--
-- Availability needs no new column: pos_products.active (migration
-- 039) is the toggle — ListPOSProducts and ResolveCatalogPrice
-- already refuse inactive products, and the shop list reads the
-- same flag.
CREATE TABLE IF NOT EXISTS product_ready_sizes (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    product_id INTEGER NOT NULL REFERENCES pos_products(id),
    label      TEXT NOT NULL CHECK (length(trim(label)) > 0),
    width_mm   INTEGER NOT NULL CHECK (width_mm > 0),
    height_mm  INTEGER NOT NULL CHECK (height_mm > 0),
    price      INTEGER CHECK (price IS NULL OR price >= 0),
    price_trade     INTEGER CHECK (price_trade IS NULL OR price_trade >= 0),
    price_wholesale INTEGER CHECK (price_wholesale IS NULL OR price_wholesale >= 0),
    sort_order INTEGER NOT NULL DEFAULT 0,
    active     INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    branch_id  INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (product_id, label)
);
CREATE INDEX IF NOT EXISTS idx_product_ready_sizes_product ON product_ready_sizes (product_id);
CREATE INDEX IF NOT EXISTS idx_product_ready_sizes_branch ON product_ready_sizes (branch_id);
