-- Product BOM + stock consumption ledger (EgyPrint item 4).
--
-- A BOM line attaches ONE stocked material to ONE sellable product:
-- product = pos_products (the only product table; papers/finishing
-- are catalog rows sold directly), material = papers (the only
-- stocked material — branch_stock holds paper sheets, migration
-- 016; there is no second stock system to deduct from). Consumption
-- basis: fixed (per job line), per_unit, per_m2, per_linear.
-- qty_x10000 is sheets per basis unit x 10000 (integer, the
-- min_area_x10000 convention — no float in the schema); waste_pct is
-- whole percent added before rounding UP to whole sheets.
-- branch_id is the product's branch (MT7); deduction always debits
-- the JOB's branch_stock row, never another branch's.
--
-- stock_consumptions is the idempotency + cost-snapshot ledger: one
-- row per (invoice_line, bom_line), UNIQUE, so finalise and the
-- produced stage (جاهز للتسليم / تم التسليم) can both attempt the
-- deduction and the second is a no-op, and rework back-and-forward
-- never double-deducts. unit_cost snapshots papers.price_per_sheet
-- (the same per-sheet cost basis the offset calculator uses) at
-- deduction time, so later catalog price edits never rewrite a past
-- job's profitability. Guard decision (documented): insufficient
-- branch stock BLOCKS the finalise/stage move atomically (guarded
-- debit like TransferStock) — stock never goes negative; the
-- branch_stock CHECK (qty >= 0) is the backstop.
CREATE TABLE IF NOT EXISTS product_bom_lines (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id   TEXT NOT NULL UNIQUE,
    product_id  INTEGER NOT NULL REFERENCES pos_products(id),
    paper_id    INTEGER NOT NULL REFERENCES papers(id),
    basis       TEXT NOT NULL CHECK (basis IN ('fixed', 'per_unit', 'per_m2', 'per_linear')),
    qty_x10000  INTEGER NOT NULL CHECK (qty_x10000 > 0),
    waste_pct   INTEGER NOT NULL DEFAULT 0 CHECK (waste_pct BETWEEN 0 AND 1000),
    branch_id   INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (product_id, paper_id, basis)
);
CREATE INDEX IF NOT EXISTS idx_product_bom_product ON product_bom_lines (product_id);
CREATE INDEX IF NOT EXISTS idx_product_bom_branch ON product_bom_lines (branch_id);

CREATE TABLE IF NOT EXISTS stock_consumptions (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id       TEXT NOT NULL UNIQUE,
    order_id        INTEGER REFERENCES orders(id),
    invoice_id      INTEGER NOT NULL REFERENCES invoices(id),
    invoice_line_id INTEGER NOT NULL REFERENCES invoice_lines(id),
    bom_line_id     INTEGER NOT NULL REFERENCES product_bom_lines(id),
    product_id      INTEGER NOT NULL REFERENCES pos_products(id),
    paper_id        INTEGER NOT NULL REFERENCES papers(id),
    branch_id       INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    basis           TEXT NOT NULL CHECK (basis IN ('fixed', 'per_unit', 'per_m2', 'per_linear')),
    qty_sheets      INTEGER NOT NULL CHECK (qty_sheets > 0),
    unit_cost       INTEGER NOT NULL CHECK (unit_cost >= 0),
    total_cost      INTEGER NOT NULL CHECK (total_cost >= 0),
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (invoice_line_id, bom_line_id)
);
CREATE INDEX IF NOT EXISTS idx_stock_consumptions_invoice ON stock_consumptions (invoice_id);
CREATE INDEX IF NOT EXISTS idx_stock_consumptions_branch ON stock_consumptions (branch_id);
