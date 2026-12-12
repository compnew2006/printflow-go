-- Customer portal tokens (Stage 10, Task F1; the plan's Stage 10
-- numbering predates migrations 015-029, so this is 030 — the next
-- free tenant migration).
--
-- One row per issued no-login portal link: 32 random bytes hex,
-- stored ONLY as its SHA-256 hash (token_hash UNIQUE — the raw token
-- is shown to management once at issue and never persisted or
-- logged, the sessions pattern). purpose is pinned to 'portal' by
-- CHECK (single-purpose: no other token kind can open the portal,
-- and a portal token opens nothing else). expires_at is issue + 30
-- days (portal.TTL); revoked_at is set by management revoke and by
-- supersede-on-reissue. last_used_at records the latest successful
-- portal visit for visibility — the link is reusable until expiry
-- or revoke, use never invalidates it.
--
-- The customer FK cascades: a token is the customer's credential,
-- so deleting the customer (only possible with no invoices) kills
-- their links instead of failing on the FK.
--
-- Branch scope: customers are tenant-level (MT7, no branch_id on
-- customers), so the token carries the scope instead. branch_id is
-- the issuing user's branch and the portal then shows only that
-- branch's quotes/invoices/jobs; NULL means every branch and is
-- issued only to a branches.cross holder. MT7's usual
-- `branch_id INTEGER NOT NULL DEFAULT 1` deliberately does NOT apply
-- here: NULL is a real, distinct scope (all branches), not a missing
-- branch.
CREATE TABLE IF NOT EXISTS portal_tokens (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id    TEXT NOT NULL UNIQUE,
    customer_id  INTEGER NOT NULL REFERENCES customers(id) ON DELETE CASCADE,
    token_hash   TEXT NOT NULL UNIQUE,
    purpose      TEXT NOT NULL DEFAULT 'portal' CHECK (purpose = 'portal'),
    branch_id    INTEGER REFERENCES branches(id),
    expires_at   TEXT NOT NULL,
    revoked_at   TEXT,
    last_used_at TEXT,
    created_by   INTEGER NOT NULL DEFAULT 0,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_portal_tokens_customer ON portal_tokens (customer_id);
