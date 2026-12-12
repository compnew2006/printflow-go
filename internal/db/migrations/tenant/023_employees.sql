-- Employees + payroll settings (Stage 6, Task 27; the plan's 009
-- renumbered). Audit defaults: 09:00-17:00, Friday off, overtime
-- x1.5, 15-minute grace; hourly rate is computed in the store as
-- salary / 30 / 8 half-up (7000 EGP -> 29.17 EGP), never stored.
--
-- salary is int64 piasters (monthly). branch_id follows the MT7 rule
-- (NOT NULL DEFAULT 1 REFERENCES branches(id)): an employee belongs to
-- one branch and lists are branch-scoped unless branches.cross.
-- friday_off / overtime_x1_5 are 0/1 flags. The CHECKs mirror the
-- store validation as a second line of defence.
CREATE TABLE IF NOT EXISTS employees (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id     TEXT NOT NULL UNIQUE,
    name          TEXT NOT NULL CHECK (length(trim(name)) > 0),
    salary        INTEGER NOT NULL DEFAULT 0 CHECK (salary >= 0),
    work_start    TEXT NOT NULL DEFAULT '09:00',
    work_end      TEXT NOT NULL DEFAULT '17:00',
    friday_off    INTEGER NOT NULL DEFAULT 1 CHECK (friday_off IN (0, 1)),
    overtime_x1_5 INTEGER NOT NULL DEFAULT 1 CHECK (overtime_x1_5 IN (0, 1)),
    grace_minutes INTEGER NOT NULL DEFAULT 15 CHECK (grace_minutes BETWEEN 0 AND 120),
    branch_id     INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_employees_branch ON employees (branch_id);
