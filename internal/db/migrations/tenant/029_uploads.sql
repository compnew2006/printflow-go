-- Uploads (Stage 8, Task 35): link rows for files stored under
-- data/tenants/<slug>/uploads/ with random names (Task 34 Store).
--
-- The row is the only address a file has: downloads and deletes go by
-- public_id, never by stored_name, so files cannot be guessed or
-- enumerated. stored_name is the random on-disk name (unique);
-- original_name is the user's filename sanitised for DISPLAY only —
-- it is never used as a path. size_bytes is a display cache only:
-- the storage quota decision always measures real bytes on disk
-- (limits.CheckStorage), never this column, so a delete frees quota
-- immediately (the gowa-unified counter lesson).
--
-- kind 'die_cut' links to a work order (order_id, plus invoice_id
-- when the order has one — the plan's "stored file linked to the
-- invoice"); kind 'photo' links to a catalog paper (paper_id — the
-- catalog has no separate products table; papers are its items).
-- The CHECKs mirror the handler validation as a second line of
-- defence. MT7 branch rule: branch_id INTEGER NOT NULL DEFAULT 1
-- REFERENCES branches(id); serving is branch-scoped unless
-- branches.cross.
CREATE TABLE IF NOT EXISTS uploads (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id     TEXT NOT NULL UNIQUE,
    kind          TEXT NOT NULL CHECK (kind IN ('die_cut', 'photo')),
    stored_name   TEXT NOT NULL UNIQUE,
    original_name TEXT NOT NULL,
    ext           TEXT NOT NULL,
    size_bytes    INTEGER NOT NULL CHECK (size_bytes >= 0),
    order_id      INTEGER REFERENCES orders(id),
    invoice_id    INTEGER REFERENCES invoices(id),
    paper_id      INTEGER REFERENCES papers(id),
    branch_id     INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_by    INTEGER NOT NULL,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    CHECK ((kind = 'die_cut' AND order_id IS NOT NULL AND paper_id IS NULL)
        OR (kind = 'photo' AND paper_id IS NOT NULL AND order_id IS NULL))
);

CREATE INDEX IF NOT EXISTS idx_uploads_order ON uploads (order_id);
CREATE INDEX IF NOT EXISTS idx_uploads_paper ON uploads (paper_id);
CREATE INDEX IF NOT EXISTS idx_uploads_branch ON uploads (branch_id);
