-- Branches (MT7): one row per physical print-shop branch inside the
-- tenant's own database file. Branches are linked, not isolated: they
-- share the tenant's customers and live in the same file.
--
-- The default branch is seeded here with a fixed id (1) and a fixed
-- deterministic 24-char public_id "000000000000000000000001" (11 zero
-- bytes + 0x01, hex-encoded — the system-wide 24-char public-id
-- convention; a randomly generated id can never collide with this
-- reserved value in practice). INSERT OR IGNORE makes the seed
-- idempotent: tenants provisioned by MT2 before this migration existed
-- get the default branch when 015 runs, and re-running it changes
-- nothing.
CREATE TABLE IF NOT EXISTS branches (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id  TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL,
    address    TEXT,
    phone      TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

INSERT OR IGNORE INTO branches (id, public_id, name)
VALUES (1, '000000000000000000000001', 'الفرع الرئيسي');
