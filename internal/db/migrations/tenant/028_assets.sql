-- Fixed assets (Stage 7, Task 33; plan migration 014 renumbered).
--
-- The original's fixed-assets page was empty (0 assets) with a clean
-- empty state; this table is its real backing store. Money is int64
-- piasters; value may be 0 (a fully depreciated / gifted asset) but
-- never negative — the CHECK mirrors the store validation as a second
-- line of defence, and no blank name can be stored even by a direct
-- insert. MT7 branch rule: an asset belongs to the branch it was
-- recorded in (branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES
-- branches(id)); lists are branch-scoped unless branches.cross.
-- acquired_at is the acquisition date (YYYY-MM-DD from the form, or
-- the insert timestamp when not given).
CREATE TABLE IF NOT EXISTS fixed_assets (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id   TEXT NOT NULL UNIQUE,
    name        TEXT NOT NULL CHECK (length(trim(name)) > 0),
    value       INTEGER NOT NULL CHECK (value >= 0),
    acquired_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    branch_id   INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
