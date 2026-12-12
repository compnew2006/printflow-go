-- Invoices (Stage 3, Task 15): the draft invoice (the cart) lives in
-- the database, not in the browser (ADR-5) — a stray Enter or a page
-- reload cannot wipe it (audit B13).
--
-- Money is int64 piasters everywhere (unit_price, line_total).
-- line_total is computed server-side from qty × unit_price at insert
-- time and is never taken from the caller; invoice totals are always
-- recomputed from the stored lines (qty × unit_price), so a tampered
-- line_total cannot move a total. pricing_json keeps the calculator
-- inputs that produced the line, for audit/recompute.
--
-- status starts as the stable code 'draft'; later tasks transition it
-- (issue/pay/cancel) and assign number at issue time — number is NULL
-- while the invoice is a draft, and UNIQUE so an issued number can
-- never repeat (SQLite UNIQUE admits any number of NULLs).
--
-- Both tables carry the MT7 branch rule (branch_id INTEGER NOT NULL
-- DEFAULT 1 REFERENCES branches(id)): an invoice is created in its
-- creator's branch and its lines inherit that branch. The
-- invoices/month limit is tenant-wide, not per-branch.
--
-- customer_id / created_by carry no REFERENCES yet: there is no
-- customers table until a later task, and created_by is recorded as
-- the acting user's id without coupling drafts to the users table's
-- lifecycle. The CHECKs mirror the store validation (audit B3/B13) as
-- a second line of defence: no blank label, no qty <= 0, no negative
-- unit price can be stored even by a direct insert.
CREATE TABLE IF NOT EXISTS invoices (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id   TEXT NOT NULL UNIQUE,
    number      TEXT UNIQUE,
    customer_id INTEGER,
    status      TEXT NOT NULL DEFAULT 'draft',
    created_by  INTEGER NOT NULL,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    branch_id   INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id)
);

CREATE TABLE IF NOT EXISTS invoice_lines (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    invoice_id   INTEGER NOT NULL REFERENCES invoices(id),
    label        TEXT NOT NULL CHECK (length(trim(label)) > 0),
    qty          INTEGER NOT NULL CHECK (qty > 0),
    unit_price   INTEGER NOT NULL CHECK (unit_price >= 0),
    line_total   INTEGER NOT NULL CHECK (line_total >= 0),
    pricing_json TEXT NOT NULL DEFAULT '{}',
    branch_id    INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id)
);

CREATE INDEX IF NOT EXISTS idx_invoice_lines_invoice_id ON invoice_lines (invoice_id);
