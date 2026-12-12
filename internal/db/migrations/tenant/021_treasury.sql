-- Treasury: wallets + movements (Stage 5, Task 25; the plan's 007
-- renumbered).
--
-- Money is int64 piasters. There is deliberately NO stored balance
-- column anywhere: a wallet's balance is always computed as
-- opening_balance + SUM(in) - SUM(out) from its movement rows, so the
-- balance can never drift from the ledger (the audit: 5 wallets,
-- 203,752.77 EGP total, 136 movements — seeded later; the UI shows
-- computed totals only, never faked ones).
--
-- Both tables are branch-scoped (MT7): branch_id NOT NULL DEFAULT 1
-- REFERENCES branches(id). A movement inherits its branch from its
-- wallet. An expense inherits its branch from its wallet too —
-- expenses itself carries no branch_id (020); expenses.wallet_id has
-- no FK because SQLite cannot add one to an existing table without a
-- rebuild, so the store enforces wallet existence + sufficient
-- balance and writes the 'out' movement in the same transaction as
-- the expense. The CHECKs mirror the store validation as a second
-- line of defence.
CREATE TABLE IF NOT EXISTS wallets (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id       TEXT NOT NULL UNIQUE,
    name            TEXT NOT NULL CHECK (length(trim(name)) > 0),
    kind            TEXT NOT NULL CHECK (length(trim(kind)) > 0),
    opening_balance INTEGER NOT NULL DEFAULT 0 CHECK (opening_balance >= 0),
    branch_id       INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS movements (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    wallet_id  INTEGER NOT NULL REFERENCES wallets(id),
    kind       TEXT NOT NULL CHECK (kind IN ('in', 'out')),
    amount     INTEGER NOT NULL CHECK (amount > 0),
    label      TEXT NOT NULL CHECK (length(trim(label)) > 0),
    branch_id  INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    created_by INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_movements_wallet ON movements (wallet_id);
CREATE INDEX IF NOT EXISTS idx_movements_branch ON movements (branch_id);
