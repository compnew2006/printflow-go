-- Customer notifications log (Stage 10, Task F3; the plan's F3 had
-- no migration number — 031 proofs is the latest, so this is 032).
--
-- One row per attempted WhatsApp send (order_ready, invoice_issued,
-- invoice_reminder, quote_followup): which entity it was about
-- (entity + entity_public_id, the public id, never the row id), the
-- recipient phone as dialled, and whether the gateway accepted it
-- (sent) or not (failed, with the gateway error kept for the log).
-- Disabled notifications write NO row — nothing was attempted, and
-- a chase must never read as done when no message left the shop.
--
-- The follow-ups query reads this table twice: an invoice is
-- "unchased" while no sent invoice_reminder row exists for it, and
-- a sent quote_followup counts as activity that resets a quote's
-- 7-day quiet clock. Failed rows count for neither — a failed send
-- is not a chase.
--
-- MT7 branch rule: branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES
-- branches(id), inherited from the order/invoice/quotation the
-- message was about. created_by is the acting user (0 = system).
CREATE TABLE IF NOT EXISTS notifications (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id        TEXT NOT NULL UNIQUE,
    template         TEXT NOT NULL,
    entity           TEXT NOT NULL,
    entity_public_id TEXT NOT NULL,
    recipient        TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL CHECK (status IN ('sent', 'failed')),
    error            TEXT NOT NULL DEFAULT '',
    branch_id        INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_by       INTEGER NOT NULL DEFAULT 0,
    created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_notifications_entity
    ON notifications (entity, entity_public_id, template, status);
CREATE INDEX IF NOT EXISTS idx_notifications_branch ON notifications (branch_id);
