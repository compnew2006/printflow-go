-- Job stages + tracking list (Stage 6, Task 26; the plan's 008
-- renumbered). This closes Instinct blocker 4: the workshop /
-- management order views go live on real orders.
--
-- stages is the DISPLAY side of the one shared state machine
-- (workshop.Stages, MT8): the seed below must match it exactly —
-- جديد، تصميم، طباعة، تشطيب، جاهز للتسليم، تم التسليم at positions
-- 1-6 — and a store test pins the two together. Stage identity is the
-- seeded id (1-6, matching the workshop.Stages index): name, colour
-- and position are display settings a manager may rename/reorder/
-- recolour without breaking workshop.ValidTransition, which keeps
-- deciding moves by canonical stage name. Seeded colours: grey
-- (جديد), violet (تصميم), blue (طباعة), amber (تشطيب), emerald
-- (جاهز للتسليم), dark grey (تم التسليم).
--
-- orders is one work order. invoice_id is nullable (an order may
-- exist before/without an invoice) and UNIQUE where present, so an
-- invoice can never grow two orders — finalise creates its order
-- idempotently inside its own transaction. due_date is a plain
-- YYYY-MM-DD date (NULL = no promised date); overdue is computed
-- against it, never stored. ready_for_delivery rises when the stage
-- becomes جاهز للتسليم and clears when the order leaves that stage —
-- store.SetStage owns the flag, nothing else writes it.
--
-- MT7 branch rule: branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES
-- branches(id). An order created from an invoice inherits the
-- invoice's branch.
CREATE TABLE IF NOT EXISTS stages (
    id       INTEGER PRIMARY KEY,
    name     TEXT NOT NULL UNIQUE CHECK (length(trim(name)) > 0),
    colour   TEXT NOT NULL DEFAULT '#6b7280',
    position INTEGER NOT NULL UNIQUE
);

INSERT OR IGNORE INTO stages (id, name, colour, position) VALUES
    (1, 'جديد',          '#6b7280', 1),
    (2, 'تصميم',         '#8b5cf6', 2),
    (3, 'طباعة',         '#2563eb', 3),
    (4, 'تشطيب',         '#d97706', 4),
    (5, 'جاهز للتسليم',  '#059669', 5),
    (6, 'تم التسليم',    '#374151', 6);

CREATE TABLE IF NOT EXISTS orders (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id          TEXT NOT NULL UNIQUE,
    invoice_id         INTEGER REFERENCES invoices(id),
    stage_id           INTEGER NOT NULL REFERENCES stages(id),
    assignee_id        INTEGER REFERENCES users(id),
    due_date           TEXT,
    branch_id          INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    ready_for_delivery INTEGER NOT NULL DEFAULT 0 CHECK (ready_for_delivery IN (0, 1)),
    created_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_orders_invoice
    ON orders (invoice_id) WHERE invoice_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_orders_branch ON orders (branch_id);
CREATE INDEX IF NOT EXISTS idx_orders_stage ON orders (stage_id);
CREATE INDEX IF NOT EXISTS idx_orders_due ON orders (due_date);
