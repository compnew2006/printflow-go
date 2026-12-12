-- Machine counters (Stage 6, Task 28; the plan's 010 renumbered).
-- Audit B4: the original counters page machine dropdown had zero
-- options and was unusable — the dropdown here is populated from the
-- catalog machines seeded in migration 016 (GTO 52, Kord 64, SM74,
-- SM102), so it is never empty while machines exist.
--
-- One row per reading. counter_value is monotonic non-decreasing per
-- machine, enforced in the store with a guarded insert (a decreasing
-- reading is refused in Arabic and nothing is stored); the CHECKs are
-- the second line of defence. branch_id follows the MT7 rule
-- (NOT NULL DEFAULT 1 REFERENCES branches(id)): readings are
-- branch-scoped in lists unless branches.cross, while monotonicity is
-- per machine across branches (one physical counter).
-- recorded_by is the session user id (0 = unknown/system).
CREATE TABLE IF NOT EXISTS machine_counters (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id     TEXT NOT NULL UNIQUE,
    machine_id    INTEGER NOT NULL REFERENCES machines(id),
    recorded_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    counter_value INTEGER NOT NULL CHECK (counter_value >= 0),
    waste_sheets  INTEGER NOT NULL DEFAULT 0 CHECK (waste_sheets >= 0),
    recorded_by   INTEGER NOT NULL DEFAULT 0,
    branch_id     INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id)
);

CREATE INDEX IF NOT EXISTS idx_machine_counters_machine ON machine_counters (machine_id, id);
CREATE INDEX IF NOT EXISTS idx_machine_counters_branch ON machine_counters (branch_id);
