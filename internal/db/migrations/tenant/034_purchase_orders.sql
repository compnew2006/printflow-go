-- Purchase orders with partial receiving (Stage 10, Task F5; the
-- plan's 018 renumbered — 033 payments is the latest, so this is 034).
--
-- One PO per order placed with a supplier, for one branch (MT7
-- branch rule: branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES
-- branches(id)); received stock lands in that branch's branch_stock
-- only. Suppliers themselves stay tenant-level (no branch_id, 020).
--
-- status is a stable code: 'ordered' (nothing received yet),
-- 'partial' (some but not all received), 'received' (every line
-- fully received). The store recomputes it from the lines inside the
-- receiving transaction, so it can never disagree with them.
-- confirmation_ref is the supplier's confirmation reference for the
-- order (their order/confirmation number), recorded per PO; '' when
-- the supplier has not confirmed with a reference yet.
--
-- Lines name a catalog paper (the stock that receiving increments),
-- qty_ordered > 0, qty_received cumulative with the hard CHECK
-- qty_received <= qty_ordered as a second line of defence behind the
-- store's guarded update (over-receiving is refused, never clamped).
-- unit_price is int64 piasters per sheet, >= 0 (a free/seeded line is
-- allowed; a negative price is not). One line per paper per PO
-- (UNIQUE (po_id, paper_id)) — the same paper twice would split the
-- receiving state for one stock item.
CREATE TABLE IF NOT EXISTS purchase_orders (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id        TEXT NOT NULL UNIQUE,
    supplier_id      INTEGER NOT NULL REFERENCES suppliers(id),
    branch_id        INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    status           TEXT NOT NULL DEFAULT 'ordered'
                     CHECK (status IN ('ordered', 'partial', 'received')),
    confirmation_ref TEXT NOT NULL DEFAULT '',
    created_by       INTEGER NOT NULL DEFAULT 0,
    created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS purchase_order_lines (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id    TEXT NOT NULL UNIQUE,
    po_id        INTEGER NOT NULL REFERENCES purchase_orders(id),
    paper_id     INTEGER NOT NULL REFERENCES papers(id),
    qty_ordered  INTEGER NOT NULL CHECK (qty_ordered > 0),
    qty_received INTEGER NOT NULL DEFAULT 0
                 CHECK (qty_received >= 0 AND qty_received <= qty_ordered),
    unit_price   INTEGER NOT NULL DEFAULT 0 CHECK (unit_price >= 0),
    UNIQUE (po_id, paper_id)
);

CREATE INDEX IF NOT EXISTS idx_purchase_orders_branch ON purchase_orders (branch_id);
CREATE INDEX IF NOT EXISTS idx_purchase_orders_supplier ON purchase_orders (supplier_id);
CREATE INDEX IF NOT EXISTS idx_purchase_order_lines_po ON purchase_order_lines (po_id);
