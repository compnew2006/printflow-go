-- EgyPrint item 6: simple mode + hide-amounts (per-user prefs),
-- installation calendar (a date on the existing order — no parallel
-- job system), recurring obligations with reminders (paying one
-- records a normal expense; no parallel accounting). The setup
-- checklist is derived from existing tables, so it needs no table.
CREATE TABLE IF NOT EXISTS user_prefs (
    user_id      INTEGER PRIMARY KEY REFERENCES users(id),
    simple_mode  INTEGER NOT NULL DEFAULT 0 CHECK (simple_mode IN (0, 1)),
    hide_amounts INTEGER NOT NULL DEFAULT 0 CHECK (hide_amounts IN (0, 1))
);

ALTER TABLE orders ADD COLUMN installation_date TEXT;
CREATE INDEX IF NOT EXISTS idx_orders_installation ON orders (installation_date);

CREATE TABLE IF NOT EXISTS recurring_obligations (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id   TEXT NOT NULL UNIQUE,
    label       TEXT NOT NULL CHECK (length(trim(label)) > 0),
    amount      INTEGER NOT NULL CHECK (amount > 0),
    period      TEXT NOT NULL CHECK (period IN ('weekly', 'monthly', 'quarterly', 'yearly')),
    next_due    TEXT NOT NULL,
    remind_days INTEGER NOT NULL DEFAULT 7 CHECK (remind_days BETWEEN 0 AND 90),
    branch_id   INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_by  INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_obligations_branch_due ON recurring_obligations (branch_id, next_due);
