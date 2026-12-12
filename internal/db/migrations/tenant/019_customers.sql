-- Customers (Stage 5, Task 22): one record per tenant, shared across
-- the tenant's branches (MT7) — deliberately NO branch_id here.
-- Branch-scoped balances are computed per branch from that branch's
-- invoices/payments; the balance column is the tenant-level figure.
--
-- Money is int64 piasters. Sign convention: a POSITIVE balance is the
-- amount owed BY the customer (their debt — the audit presented total
-- customer debt of 60,270 EGP this way); a negative balance is credit
-- in the customer's favour. Hence no CHECK (balance >= 0).
--
-- phone is optional and stored as given (trimmed by the store); no
-- format is enforced. The name CHECK mirrors the store validation as
-- a second line of defence, same as invoice_lines.label.
CREATE TABLE IF NOT EXISTS customers (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL CHECK (length(trim(name)) > 0),
    phone      TEXT NOT NULL DEFAULT '',
    balance    INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
