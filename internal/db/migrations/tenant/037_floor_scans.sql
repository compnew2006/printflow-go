-- Barcode/QR job tracking (Stage 10, Task F9; 036 shipments is the
-- latest, so this is 037).
--
-- One row per workshop floor scan of a work order's JOB-<public_id>
-- code (internal/barcode). scanned_at is the SERVER timestamp
-- (strftime default) — the client never supplies a time, so a scan
-- cannot be backdated from the browser. Measured labour minutes are
-- derived from these rows at read time (start/stop pairs,
-- barcode.LabourMinutes); nothing is stored precomputed and no
-- price is ever derived from them automatically — scans are
-- measurements a manager compares against the estimate.
--
-- HARD RULE (plan F9): recording a scan never moves the job stage,
-- never sends a message, and never changes a price. Nothing here
-- writes orders.stage_id / ready_for_delivery, notifications, or
-- any invoice/pricing column.
--
-- MT7 branch rule: branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES
-- branches(id), inherited from the order. scanned_by is the acting
-- user's id (0 only for seed/test rows inserted directly).
CREATE TABLE IF NOT EXISTS floor_scans (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    order_id   INTEGER NOT NULL REFERENCES orders(id),
    branch_id  INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    scanned_by INTEGER NOT NULL DEFAULT 0,
    scanned_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_floor_scans_order ON floor_scans (order_id, scanned_at);
CREATE INDEX IF NOT EXISTS idx_floor_scans_branch ON floor_scans (branch_id);
