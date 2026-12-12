-- Activity log (Stage 3, Task 17): the minimal, real audit trail the
-- plan requires finalise to write into. Stage 7 builds its UI; this
-- migration only creates the table so entries written from now on are
-- not lost.
--
-- One row per audited action: who (user_id), what (action, a stable
-- code like 'invoice.finalise' — the UI translates it), on which entity
-- (entity + entity_public_id, the public id, never the row id), and in
-- which branch (MT7 branch rule, same shape as invoices/invoice_lines).
CREATE TABLE IF NOT EXISTS activity_log (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id        TEXT NOT NULL UNIQUE,
    user_id          INTEGER NOT NULL,
    action           TEXT NOT NULL,
    entity           TEXT NOT NULL,
    entity_public_id TEXT NOT NULL,
    branch_id        INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_activity_log_entity ON activity_log (entity, entity_public_id);
