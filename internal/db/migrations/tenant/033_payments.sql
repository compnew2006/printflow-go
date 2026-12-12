-- Partial payments (Stage 10, Task F4; the plan's 017 renumbered —
-- 032 notifications is the latest, so this is 033).
--
-- One row per payment against a finalised invoice. Money is int64
-- piasters; amount > 0 always (direction is implied: a payment only
-- ever reduces the balance). There is deliberately NO stored balance
-- or paid column on invoices: balance = grand total (recomputed from
-- lines + 14% VAT) - SUM(payments.amount), computed at read time so
-- it can never drift from the payment rows. Overpayment is refused
-- by the store's guarded insert (amount <= remaining balance,
-- evaluated inside the INSERT statement under SQLite's write lock).
--
-- method is a stable code (cash/bank/card/other), translated by the
-- UI. wallet_id optionally names the treasury wallet the money
-- landed in; when set, the store writes the matching 'in' movement
-- in the same transaction (the hook treasury.go reserved for this
-- task). paid_at is when the money was received (defaults to now;
-- backdating is allowed for a payment recorded late). created_by is
-- the acting user (0 = seed/test).
--
-- MT7 branch rule: branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES
-- branches(id), inherited from the invoice. The customer delete
-- guard (store/customers.go) already refuses a customer whose
-- invoices carry payments, via payments.invoice_id.
CREATE TABLE IF NOT EXISTS payments (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    invoice_id INTEGER NOT NULL REFERENCES invoices(id),
    branch_id  INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    amount     INTEGER NOT NULL CHECK (amount > 0),
    method     TEXT NOT NULL DEFAULT 'cash'
               CHECK (method IN ('cash', 'bank', 'card', 'other')),
    wallet_id  INTEGER REFERENCES wallets(id),
    paid_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    created_by INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_payments_invoice ON payments (invoice_id);
CREATE INDEX IF NOT EXISTS idx_payments_branch ON payments (branch_id);
