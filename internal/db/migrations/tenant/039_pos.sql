-- POS cashier (EgyPrint item 1): terminals, shifts, payment methods,
-- POS products and the sale/refund link rows.
--
-- A POS sale is NOT a new invoice system: the cart is a normal draft
-- invoice (017, ADR-5), checkout finalises it (number + work order +
-- activity, the Finalise transaction) and records a normal payment
-- (033, with its treasury movement). pos_sales only links that
-- invoice/payment to the shift and method that took the money, so the
-- shift reconciliation can be computed per payment kind. A refund is
-- a pos_sales row of kind 'refund' against the original sale's
-- invoice plus the matching treasury 'out' movement — there is no
-- credit-note table in the system, so the invoice itself stays paid
-- and the refund lives here + in the treasury ledger + activity log.
--
-- Money is int64 piasters everywhere. fee_bps is the payment-method
-- fee in basis points (250 = 2.5%), integer so no float ever touches
-- money; the fee itself is charged as an invoice line at checkout
-- (server-computed), so totals/VAT/payment all stay the existing
-- invoice maths. Expected shift money is never stored for an open
-- shift — it is computed from pos_sales (cash also + opening_float);
-- at close the expected/actual snapshot is stored for audit and the
-- variance is actual - expected, derived at read time.
--
-- Every table is branch-scoped (MT7): branch_id NOT NULL DEFAULT 1
-- REFERENCES branches(id). One open shift per terminal is a partial
-- UNIQUE index, so two cashiers cannot open the same terminal twice
-- even concurrently. draft_invoice_id is the shift's live cart (a
-- draft invoice); it is cleared at checkout/clear and a shift cannot
-- close while its cart holds lines (store rule).
--
-- Seeds: branch 1 gets one terminal and the three default methods
-- (cash/card/transfer, no fee) with deterministic public ids, the
-- 015/016 convention. Other branches get the same defaults from
-- store.EnsurePOSDefaults on first POS use (unique per branch+name).
CREATE TABLE IF NOT EXISTS pos_terminals (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL CHECK (length(trim(name)) > 0),
    branch_id  INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    active     INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (branch_id, name)
);

CREATE TABLE IF NOT EXISTS pos_payment_methods (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL CHECK (length(trim(name)) > 0),
    kind       TEXT NOT NULL CHECK (kind IN ('cash', 'card', 'transfer')),
    fee_bps    INTEGER NOT NULL DEFAULT 0 CHECK (fee_bps BETWEEN 0 AND 10000),
    wallet_id  INTEGER REFERENCES wallets(id),
    branch_id  INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    active     INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (branch_id, name)
);

-- POS products: the sellable grid items that are not already in the
-- catalog (papers/finishing_services are listed from the catalog
-- itself). kind 'unit' prices per piece; kind 'area' prices per m²
-- and the dimension dialog supplies width x height at sale time
-- (pricing.OutdoorCost, server-side).
CREATE TABLE IF NOT EXISTS pos_products (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL CHECK (length(trim(name)) > 0),
    kind       TEXT NOT NULL DEFAULT 'unit' CHECK (kind IN ('unit', 'area')),
    price      INTEGER NOT NULL CHECK (price >= 0),
    branch_id  INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    active     INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (branch_id, name)
);

CREATE TABLE IF NOT EXISTS pos_shifts (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id          TEXT NOT NULL UNIQUE,
    terminal_id        INTEGER NOT NULL REFERENCES pos_terminals(id),
    branch_id          INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    status             TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'closed')),
    opening_float      INTEGER NOT NULL DEFAULT 0 CHECK (opening_float >= 0),
    opened_by          INTEGER NOT NULL DEFAULT 0,
    opened_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    draft_invoice_id   INTEGER REFERENCES invoices(id),
    expected_cash      INTEGER,
    expected_card      INTEGER,
    expected_transfer  INTEGER,
    actual_cash        INTEGER,
    actual_card        INTEGER,
    actual_transfer    INTEGER,
    closed_by          INTEGER,
    closed_at          TEXT
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_pos_shifts_one_open_per_terminal
    ON pos_shifts (terminal_id) WHERE status = 'open';
CREATE INDEX IF NOT EXISTS idx_pos_shifts_branch ON pos_shifts (branch_id, status);

CREATE TABLE IF NOT EXISTS pos_sales (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id         TEXT NOT NULL UNIQUE,
    shift_id          INTEGER NOT NULL REFERENCES pos_shifts(id),
    invoice_id        INTEGER NOT NULL REFERENCES invoices(id),
    payment_method_id INTEGER REFERENCES pos_payment_methods(id),
    method_kind       TEXT NOT NULL CHECK (method_kind IN ('cash', 'card', 'transfer')),
    kind              TEXT NOT NULL DEFAULT 'sale' CHECK (kind IN ('sale', 'refund')),
    amount            INTEGER NOT NULL CHECK (amount > 0),
    fee_amount        INTEGER NOT NULL DEFAULT 0 CHECK (fee_amount >= 0),
    refund_of_id      INTEGER REFERENCES pos_sales(id),
    branch_id         INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_by        INTEGER NOT NULL DEFAULT 0,
    created_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_pos_sales_shift ON pos_sales (shift_id, id);
CREATE INDEX IF NOT EXISTS idx_pos_sales_invoice ON pos_sales (invoice_id);

INSERT OR IGNORE INTO pos_terminals (public_id, name, branch_id) VALUES
    ('000000000000000000000301', 'كاشير 1', 1);

INSERT OR IGNORE INTO pos_payment_methods (public_id, name, kind, fee_bps, branch_id) VALUES
    ('000000000000000000000311', 'كاش', 'cash', 0, 1),
    ('000000000000000000000312', 'كارت', 'card', 0, 1),
    ('000000000000000000000313', 'تحويل', 'transfer', 0, 1);
