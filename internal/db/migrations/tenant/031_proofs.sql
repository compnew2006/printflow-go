-- Versioned proof approval (Stage 10, Task F2; the plan's 016
-- renumbered — 030 portal tokens is the latest tenant migration, so
-- this is 031).
--
-- One row per proof version of a work order: version = max+1 per
-- order (UNIQUE(order_id, version) is the backstop; SubmitProof
-- computes it inside the insert transaction). file_path is the
-- random stored name in the tenant uploads dir (upload.Store, the
-- Task 34/35 pipeline: allowlist + magic bytes + SVG sanitising) —
-- never a URL, never user-supplied; original_name/ext/size_bytes are
-- display data, exactly like migration 029's uploads rows. The proof
-- file deliberately does NOT reuse the uploads table: its kind CHECK
-- admits only die_cut/photo, and a proof has its own lifecycle
-- (pending → approved/rejected/superseded) that a generic link row
-- cannot express.
--
-- status: pending (awaiting the customer), approved, rejected
-- (customer_note required — enforced in DecideProof, the CHECK here
-- is the second line of defence), superseded (a newer version was
-- submitted while this one was still pending, so stale art can never
-- be approved). decided_at stamps the customer's decision.
--
-- orders.turnaround_days is the promised production time after proof
-- approval: approval recomputes due_date = approval date +
-- turnaround_days (DecideProof). It is set by management/designer on
-- the proof upload form; 0 (the default for orders that predate F2)
-- means due on the approval date itself. Bounded 0..365.
--
-- MT7 branch rule: branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES
-- branches(id); serving/deciding is branch-scoped like the order.
ALTER TABLE orders ADD COLUMN turnaround_days INTEGER NOT NULL DEFAULT 0
    CHECK (turnaround_days >= 0 AND turnaround_days <= 365);

CREATE TABLE IF NOT EXISTS proofs (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id     TEXT NOT NULL UNIQUE,
    order_id      INTEGER NOT NULL REFERENCES orders(id),
    version       INTEGER NOT NULL CHECK (version >= 1),
    file_path     TEXT NOT NULL,
    original_name TEXT NOT NULL DEFAULT '',
    ext           TEXT NOT NULL DEFAULT '',
    size_bytes    INTEGER NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    status        TEXT NOT NULL DEFAULT 'pending'
                  CHECK (status IN ('pending', 'approved', 'rejected', 'superseded')),
    customer_note TEXT NOT NULL DEFAULT '',
    branch_id     INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_by    INTEGER NOT NULL DEFAULT 0,
    decided_at    TEXT,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (order_id, version),
    CHECK (status != 'rejected' OR length(trim(customer_note)) > 0)
);

CREATE INDEX IF NOT EXISTS idx_proofs_order ON proofs (order_id);
CREATE INDEX IF NOT EXISTS idx_proofs_branch ON proofs (branch_id);
