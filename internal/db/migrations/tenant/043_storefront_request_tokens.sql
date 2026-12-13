-- Storefront request-scoped tokens (PR #125 review, P0 fix).
-- Numbered 043: 041 is storefront requests, 042 was taken by the
-- POS invoice fee_amount migration (#127) before this landed.
--
-- A public storefront submit proves NOTHING about identity: the
-- submitter typed a name and a phone number, and matching an
-- existing customer by that phone alone must never hand out a
-- credential for that customer. The original design issued a fresh
-- all-branches portal token at submit, which (a) let anyone who knew
-- a customer's WhatsApp number take over their portal (quotes,
-- invoices, proofs, history) and (b) revoked the real customer's
-- portal link by supersede. This table is the fix: a purpose-scoped
-- token bound to exactly ONE storefront request. It can see/decide
-- only that request (its quotation price and its order's proofs),
-- never customer history, and issuing it touches no portal token.
--
-- Deliberately a separate table from portal_tokens, not a purpose
-- value there: portal_tokens.purpose is CHECK-pinned to 'portal',
-- and a separate table makes "scoped token opens the portal"
-- impossible by construction rather than by a purpose check alone
-- (the purpose column here is still stored and verified, defence in
-- depth). Same credential shape as portal tokens: 32 random bytes
-- hex, stored only as SHA-256 hash, 30-day expiry, revoked_at for
-- staff kill, last_used_at throttled bookkeeping.
--
-- branch_id is the request's branch (NOT NULL — there is no
-- all-branches scoped token); pricing that reassigns the request to
-- another branch moves the token's branch with it in the same
-- transaction, so token.branch_id = request.branch_id always and
-- every scoped query filters on both.
CREATE TABLE IF NOT EXISTS storefront_request_tokens (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id    TEXT NOT NULL UNIQUE,
    request_id   INTEGER NOT NULL REFERENCES storefront_requests(id) ON DELETE CASCADE,
    token_hash   TEXT NOT NULL UNIQUE,
    purpose      TEXT NOT NULL DEFAULT 'storefront_request'
                 CHECK (purpose = 'storefront_request'),
    branch_id    INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    expires_at   TEXT NOT NULL,
    revoked_at   TEXT,
    last_used_at TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_storefront_tokens_request
    ON storefront_request_tokens (request_id);

-- Quarantine for customers created by the public storefront: a
-- customer row minted from an unauthenticated submit is unvetted
-- until staff price (accept) one of their requests, which clears
-- the flag. The store caps how many such pending customers may
-- exist at once, so public spam cannot fill the tenant's customer
-- limit with junk rows. Staff-created and pre-existing customers
-- are 0 and never counted.
ALTER TABLE customers ADD COLUMN storefront_pending INTEGER NOT NULL DEFAULT 0;
