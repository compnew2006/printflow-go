-- EgyPrint gap audit 2026-12-14: inventory items/units + stock
-- movements ledger, supplier payments/adjustment notes, treasury
-- transfer between wallets, expense categories.
--
-- Inventory reuses papers/branch_stock (016) — no second stock
-- system. papers.unit is the counting unit of the item (sheet is
-- the historic default every existing row keeps); branch_stock.qty
-- is counted in that unit. stock_movements is the append-only
-- ledger behind every branch_stock change the store makes
-- (opening, manual in/out/adjustment, branch transfer pair,
-- purchase-order receiving, BOM consumption): delta is signed,
-- balance_after is the branch balance right after the movement,
-- so the ledger alone can audit a balance. Rows seeded by direct
-- SQL before this migration have no ledger history — the ledger
-- starts at migration time, it does not invent a past.
ALTER TABLE papers ADD COLUMN unit TEXT NOT NULL DEFAULT 'sheet'
    CHECK (unit IN ('sheet', 'ream', 'pack', 'roll', 'kg',
                    'meter', 'square_meter', 'piece', 'liter'));
-- Low-stock threshold in the same unit; 0 = no threshold set.
ALTER TABLE papers ADD COLUMN min_stock INTEGER NOT NULL DEFAULT 0
    CHECK (min_stock >= 0);

CREATE TABLE IF NOT EXISTS stock_movements (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id     TEXT NOT NULL UNIQUE,
    paper_id      INTEGER NOT NULL REFERENCES papers(id),
    branch_id     INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    kind          TEXT NOT NULL CHECK (kind IN
        ('opening', 'in', 'out', 'adjustment',
         'transfer_in', 'transfer_out', 'purchase', 'consumption')),
    delta         INTEGER NOT NULL CHECK (delta <> 0),
    balance_after INTEGER NOT NULL CHECK (balance_after >= 0),
    unit_cost     INTEGER NOT NULL DEFAULT 0 CHECK (unit_cost >= 0),
    reason        TEXT NOT NULL DEFAULT '',
    created_by    INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_stock_movements_paper ON stock_movements (paper_id);
CREATE INDEX IF NOT EXISTS idx_stock_movements_branch ON stock_movements (branch_id);

-- Supplier payments + adjustment notes. suppliers.balance stays the
-- stored owed amount (020: positive = owed TO the supplier,
-- negative = prepaid credit); every change through the store now
-- also writes one supplier_transactions row in the same
-- transaction: payment (balance_delta = -amount, optionally paid
-- from a wallet whose 'out' movement commits with it),
-- credit_note (-amount: مرتجع/خصم), debit_note (+amount: فرق/إضافة).
-- note is required by the store for adjustment notes.
CREATE TABLE IF NOT EXISTS supplier_transactions (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id     TEXT NOT NULL UNIQUE,
    supplier_id   INTEGER NOT NULL REFERENCES suppliers(id),
    kind          TEXT NOT NULL CHECK (kind IN ('payment', 'credit_note', 'debit_note')),
    amount        INTEGER NOT NULL CHECK (amount > 0),
    balance_delta INTEGER NOT NULL CHECK (balance_delta <> 0),
    note          TEXT NOT NULL DEFAULT '',
    payment_method TEXT NOT NULL DEFAULT ''
        CHECK (payment_method IN ('', 'cash', 'card', 'bank_transfer')),
    reference     TEXT NOT NULL DEFAULT '',
    note_number   TEXT NOT NULL DEFAULT '',
    wallet_id     INTEGER REFERENCES wallets(id),
    branch_id     INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_by    INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_supplier_transactions_supplier ON supplier_transactions (supplier_id);

-- Treasury transfer between wallets: the paired out/in movements
-- share one transfer_id (a generated public id), so the pair is
-- identifiable in the ledger and can never half-exist — both rows
-- commit in one transaction behind a balance guard on the source.
ALTER TABLE movements ADD COLUMN transfer_id TEXT;
CREATE INDEX IF NOT EXISTS idx_movements_transfer ON movements (transfer_id);

-- Expense categories: tenant-level labels (like suppliers, no
-- branch_id); expenses.category_id NULL = uncategorized (every
-- pre-053 row). Seeded defaults use deterministic public_ids and
-- INSERT OR IGNORE, same convention as 016; tenants add their own.
CREATE TABLE IF NOT EXISTS expense_categories (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL UNIQUE CHECK (length(trim(name)) > 0),
    is_active  INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    notes      TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
INSERT OR IGNORE INTO expense_categories (public_id, name) VALUES
    ('000000000000000000000301', 'إيجار'),
    ('000000000000000000000302', 'مرتبات'),
    ('000000000000000000000303', 'كهرباء ومياه'),
    ('000000000000000000000304', 'نقل وشحن'),
    ('000000000000000000000305', 'صيانة'),
    ('000000000000000000000306', 'تسويق'),
    ('000000000000000000000307', 'أخرى');

ALTER TABLE expenses ADD COLUMN category_id INTEGER REFERENCES expense_categories(id);
CREATE INDEX IF NOT EXISTS idx_expenses_category ON expenses (category_id);
