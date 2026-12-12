-- Catalog (Stage 3, Task 14): papers, machines, finishing services,
-- and per-branch paper stock.
--
-- Money is int64 piasters everywhere (price_per_sheet, plate_price,
-- impression_price, rate).
--
-- papers carries UNIQUE(kind, gsm, width_mm, height_mm): audit B5 found
-- دوبلكس 350g in the demo catalog at two prices (8.75 and 12.50 EGP);
-- one paper identity may exist exactly once, so a duplicate insert is
-- rejected by the constraint instead of silently splitting the catalog.
-- papers.stock_sheets is a display total only (MT7 delta) — deduction
-- and transfers always go through branch_stock, never this column.
CREATE TABLE IF NOT EXISTS papers (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id       TEXT NOT NULL UNIQUE,
    kind            TEXT NOT NULL,
    gsm             INTEGER NOT NULL CHECK (gsm > 0),
    width_mm        INTEGER NOT NULL CHECK (width_mm > 0),
    height_mm       INTEGER NOT NULL CHECK (height_mm > 0),
    price_per_sheet INTEGER NOT NULL CHECK (price_per_sheet >= 0),
    stock_sheets    INTEGER NOT NULL DEFAULT 0 CHECK (stock_sheets >= 0),
    UNIQUE (kind, gsm, width_mm, height_mm)
);

CREATE TABLE IF NOT EXISTS machines (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id        TEXT NOT NULL UNIQUE,
    name             TEXT NOT NULL UNIQUE,
    plate_price      INTEGER NOT NULL DEFAULT 0 CHECK (plate_price >= 0),
    impression_price INTEGER NOT NULL DEFAULT 0 CHECK (impression_price >= 0)
);

-- basis values match pricing.FinishingService: per_piece, per_sheet,
-- per_face, flat.
CREATE TABLE IF NOT EXISTS finishing_services (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id TEXT NOT NULL UNIQUE,
    label     TEXT NOT NULL UNIQUE,
    basis     TEXT NOT NULL CHECK (basis IN ('per_piece', 'per_sheet', 'per_face', 'flat')),
    rate      INTEGER NOT NULL CHECK (rate >= 0)
);

-- Branch stock (MT7): the real per-branch paper balance. branch_id
-- carries the binding branch-scoped rule (NOT NULL DEFAULT 1 REFERENCES
-- branches(id)); one row per (paper, branch).
CREATE TABLE IF NOT EXISTS branch_stock (
    paper_id  INTEGER NOT NULL REFERENCES papers(id),
    branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    qty       INTEGER NOT NULL DEFAULT 0 CHECK (qty >= 0),
    UNIQUE (paper_id, branch_id)
);

-- Seed the 4 audit machines. Honesty rule: the audit verified the 4
-- machines exist with per-machine plate/impression prices, but only
-- SM102's prices were captured (plate 120 + impression 110 EGP for the
-- reference job = 12000/11000 piasters). The other three are seeded at
-- 0 — their prices are set by the tenant in settings; do not invent
-- prices here. INSERT OR IGNORE + fixed deterministic 24-char
-- public_ids (same convention as the seeded default branch) keep the
-- seed idempotent.
INSERT OR IGNORE INTO machines (public_id, name, plate_price, impression_price) VALUES
    ('000000000000000000000101', 'GTO 52', 0, 0),
    ('000000000000000000000102', 'Kord 64', 0, 0),
    ('000000000000000000000103', 'SM74', 0, 0),
    ('000000000000000000000104', 'SM102', 12000, 11000);

-- Seed the two audit-verified finishing services: قص at 5 piasters per
-- piece, سولفان at 300 piasters per face.
INSERT OR IGNORE INTO finishing_services (public_id, label, basis, rate) VALUES
    ('000000000000000000000201', 'قص', 'per_piece', 5),
    ('000000000000000000000202', 'سولفان', 'per_face', 300);
