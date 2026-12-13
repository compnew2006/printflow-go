-- BOM recipe freeze + edit/disable (Instinct follow-up 2).
--
-- product_bom_lines.active: a used line can be disabled instead of
-- deleted (delete stays refused once consumed, so the ledger FK and
-- the delete+recreate double-deduction guard hold). Disabled lines
-- are excluded from new recipe snapshots; past jobs are untouched.
--
-- bom_recipe_snapshots freezes the recipe of a job AT FINALISE:
-- one row per (invoice_line, bom_line) copying paper/basis/qty/waste
-- as they were when the invoice finalised. Consumption (finalise
-- and the produced stage) reads ONLY the snapshot, so a BOM line
-- added or edited after finalise no longer deducts/changes at
-- جاهز للتسليم — it applies to the next job. Before this, the
-- produced stage re-read the live recipe.
--
-- Backfill: invoices already finalised freeze with the recipe as of
-- this migration (the best available record; their already-consumed
-- pairs stay consumed via the ledger UNIQUE). Lines without a
-- product link (pre-BOM POS carts) get no snapshot and stay skipped.
ALTER TABLE product_bom_lines ADD COLUMN active INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1));

CREATE TABLE IF NOT EXISTS bom_recipe_snapshots (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    invoice_id      INTEGER NOT NULL REFERENCES invoices(id),
    invoice_line_id INTEGER NOT NULL REFERENCES invoice_lines(id),
    bom_line_id     INTEGER NOT NULL REFERENCES product_bom_lines(id),
    product_id      INTEGER NOT NULL REFERENCES pos_products(id),
    paper_id        INTEGER NOT NULL REFERENCES papers(id),
    basis           TEXT NOT NULL CHECK (basis IN ('fixed', 'per_unit', 'per_m2', 'per_linear')),
    qty_x10000      INTEGER NOT NULL CHECK (qty_x10000 > 0),
    waste_pct       INTEGER NOT NULL DEFAULT 0 CHECK (waste_pct BETWEEN 0 AND 1000),
    branch_id       INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (invoice_line_id, bom_line_id)
);
CREATE INDEX IF NOT EXISTS idx_bom_snapshots_invoice ON bom_recipe_snapshots (invoice_id);

INSERT OR IGNORE INTO bom_recipe_snapshots
    (invoice_id, invoice_line_id, bom_line_id, product_id, paper_id, basis, qty_x10000, waste_pct, branch_id)
SELECT i.id, l.id, b.id, b.product_id, b.paper_id, b.basis, b.qty_x10000, b.waste_pct, i.branch_id
FROM invoice_lines l
JOIN invoices i ON i.id = l.invoice_id AND i.status = 'finalised'
JOIN pos_products p
  ON p.public_id = json_extract(l.pricing_json, '$.product_public_id')
 AND json_extract(l.pricing_json, '$.product_source') = 'product'
JOIN product_bom_lines b ON b.product_id = p.id AND b.active = 1;
