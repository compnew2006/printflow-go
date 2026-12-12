-- Users + server-enforced permissions (Stage 7, Task 32; the plan's
-- 013 renumbered). The audit's High finding was that the original's
-- permission switches were UI-only and never persisted; here every
-- switch is a row the server checks on every request
-- (auth.HasPermission), with role defaults in code
-- (internal/auth/permissions.go) overridden by these rows — an
-- explicit allowed = 0 (deny) wins over the role default, an
-- explicit allowed = 1 (grant) extends it.
--
-- permissions: one row per user/screen/operation override. The
-- catalogue itself (16 screen switches + 30 operation switches) is
-- seeded in code, not in rows, so a user with no rows simply holds
-- their role's defaults. screen/operation are the catalogue keys
-- (for example screen 'customers', operation 'delete'; the
-- management pricing key is screen 'management', operation
-- 'pricing.view').
CREATE TABLE IF NOT EXISTS permissions (
    user_id   INTEGER NOT NULL REFERENCES users(id),
    screen    TEXT NOT NULL,
    operation TEXT NOT NULL,
    allowed   INTEGER NOT NULL CHECK (allowed IN (0, 1)),
    PRIMARY KEY (user_id, screen, operation)
);

CREATE INDEX IF NOT EXISTS idx_permissions_user ON permissions (user_id);

-- users.branch_id: the branch a login user belongs to (MT7). NULL is
-- the legacy value for users created before this migration and means
-- the default branch (1, "الفرع الرئيسي") — sessionBranchID applies
-- that fallback; new users created through POST /users always get an
-- explicit branch. branches.cross (a permissions key) is what opens
-- every branch, never a NULL branch_id.
ALTER TABLE users ADD COLUMN branch_id INTEGER REFERENCES branches(id);

-- employees.user_id: the explicit link between an employee record and
-- a login user (FIX-EMP-COUNT). Assigned-order counts join through
-- this column only — never by id equality, which attributed one
-- person's orders to another whenever the ids happened to coincide.
-- NULL = unlinked (count shown as —). UNIQUE (partial, so many NULLs
-- are fine): one login user links to at most one employee record.
ALTER TABLE employees ADD COLUMN user_id INTEGER REFERENCES users(id);

CREATE UNIQUE INDEX IF NOT EXISTS idx_employees_user_id
    ON employees (user_id) WHERE user_id IS NOT NULL;
