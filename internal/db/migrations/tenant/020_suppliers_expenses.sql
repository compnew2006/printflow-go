-- Suppliers + expenses (Stage 5, Task 24).
--
-- Suppliers mirror customers: one tenant-level record shared across
-- the tenant's branches (MT7) — deliberately NO branch_id. Money is
-- int64 piasters. Sign convention mirrors customers, flipped for the
-- direction of the debt: a POSITIVE supplier balance is the amount
-- owed TO the supplier (the audit: 4 suppliers, 33,500 EGP owed); a
-- negative balance is prepaid credit in the print shop's favour.
-- Hence no CHECK (balance >= 0). phone is optional, stored as given.
--
-- Expenses deliberately carry NO branch_id (MT7 delta): an expense
-- inherits its branch from its wallet. wallet_id has NO foreign key
-- yet — the wallets table lands in Task 25, which also wires the
-- wallet-existence + sufficient-balance check and the wallet movement
-- in one transaction. Until then wallet_id stays NULL; never fake a
-- balance check against a nonexistent table. The CHECKs mirror the
-- store validation as a second line of defence: no blank label, no
-- amount <= 0 can be stored even by a direct insert.
CREATE TABLE IF NOT EXISTS suppliers (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL CHECK (length(trim(name)) > 0),
    phone      TEXT NOT NULL DEFAULT '',
    balance    INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS expenses (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    label      TEXT NOT NULL CHECK (length(trim(label)) > 0),
    amount     INTEGER NOT NULL CHECK (amount > 0),
    wallet_id  INTEGER,
    spent_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    created_by INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
