-- Quotations (Stage 7, Task 29; the plan's 011 renumbered).
-- Audit B7: 5 of 6 quotes were expired yet counted as «عروض مفتوحة: 6»,
-- and the مفتوح/اتحوّل filter disagreed with rows labelled «محفوظ».
-- Fix: expiry is COMPUTED from valid_until, never stored — status is
-- only 'saved' or 'converted' (CHECK below), and open count/total/
-- filter/display all derive from the same predicate
-- (status='saved' AND valid_until >= today).
--
-- customer_id is nullable (a quote may be for a walk-in with no
-- customer record yet); customer_name is a required snapshot so the
-- quote still says who it was for if the customer is later renamed
-- or deleted. When customer_id is given the store verifies the
-- customer exists and fills the snapshot from it if omitted.
-- total is int64 piasters. number is the next integer per tenant as
-- text (same scheme as invoice numbers), assigned by the store.
CREATE TABLE IF NOT EXISTS quotations (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id     TEXT NOT NULL UNIQUE,
    number        TEXT NOT NULL UNIQUE,
    customer_id   INTEGER REFERENCES customers(id),
    customer_name TEXT NOT NULL CHECK (length(trim(customer_name)) > 0),
    total         INTEGER NOT NULL CHECK (total >= 0),
    valid_until   TEXT NOT NULL,
    status        TEXT NOT NULL DEFAULT 'saved' CHECK (status IN ('saved', 'converted')),
    branch_id     INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_by    INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_quotations_branch_status ON quotations (branch_id, status, valid_until);
