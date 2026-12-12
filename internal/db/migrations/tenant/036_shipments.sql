-- Shipment/delivery tracking (Stage 10, Task F8; the plan's 019
-- renumbered — 035 expense VAT is the latest, so this is 036).
--
-- One row per parcel on a work order (an order may ship in several
-- parcels). method is 'pickup' (customer collects) or 'delivery'
-- (local courier/delivery); tracking_no is the carrier/courier
-- reference (required by the store for delivery, optional for
-- pickup); handed_to names who received the parcel (courier or
-- customer), '' when not recorded yet.
--
-- status is a stable code: 'pending' (being prepared), 'handed_over'
-- (given to the courier / ready at the counter), 'in_transit',
-- 'delivered', 'returned', 'cancelled'. Corrections may move it in
-- any direction — a correction is how a wrong status is fixed — but
-- every change is audited in shipment_events with the old status and
-- old tracking reference kept, plus who changed it. The creation
-- itself is the first event (old values '').
--
-- HARD RULE (plan F8): a shipment change never moves the job stage
-- and never sends a message on its own. Nothing here writes
-- orders.stage_id / ready_for_delivery, and no notification row is
-- created by the shipment store — stage moves stay with
-- store.SetStage (and its order-ready notification), exactly as
-- before.
--
-- MT7 branch rule: branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES
-- branches(id), inherited from the order. shipment_events carries no
-- branch of its own; it inherits through its shipment.
CREATE TABLE IF NOT EXISTS shipments (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id   TEXT NOT NULL UNIQUE,
    order_id    INTEGER NOT NULL REFERENCES orders(id),
    branch_id   INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    method      TEXT NOT NULL CHECK (method IN ('pickup', 'delivery')),
    tracking_no TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'pending'
                CHECK (status IN ('pending', 'handed_over', 'in_transit',
                                  'delivered', 'returned', 'cancelled')),
    handed_to   TEXT NOT NULL DEFAULT '',
    created_by  INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS shipment_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id       TEXT NOT NULL UNIQUE,
    shipment_id     INTEGER NOT NULL REFERENCES shipments(id),
    old_status      TEXT NOT NULL DEFAULT '',
    new_status      TEXT NOT NULL,
    old_tracking_no TEXT NOT NULL DEFAULT '',
    new_tracking_no TEXT NOT NULL DEFAULT '',
    changed_by      INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_shipments_order ON shipments (order_id);
CREATE INDEX IF NOT EXISTS idx_shipments_branch ON shipments (branch_id);
CREATE INDEX IF NOT EXISTS idx_shipment_events_shipment ON shipment_events (shipment_id);
