-- EgyPrint item 6 review fix (PR #142): an expense may carry an
-- explicit branch attribution when its source knows the branch but
-- no wallet movement is recorded — paying a recurring obligation
-- is the case: the obligation is branch-owned, so its expense must
-- be visible in that branch's expense list/reports/export. Before
-- this, the payment expense was wallet-less, which the MT7 rule
-- treats as tenant-level (cross-branch only), so the branch that
-- paid could not see its own rent.
--
-- branch_id NULL keeps the old meaning exactly: a wallet expense
-- inherits its wallet's branch, a wallet-less NULL-branch expense
-- is tenant-level. Visibility is COALESCE(wallet branch, branch_id)
-- everywhere (store.ListExpenses, reports, tax report, export).
ALTER TABLE expenses ADD COLUMN branch_id INTEGER REFERENCES branches(id);
CREATE INDEX IF NOT EXISTS idx_expenses_branch ON expenses (branch_id);
