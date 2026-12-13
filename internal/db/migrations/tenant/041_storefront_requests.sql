-- Storefront custom requests (EgyPrint item 2). Numbered 041:
-- 039 is POS, 040 is proof print-readiness (#122), 042 was taken
-- by the POS invoice fee_amount migration (#127) and 043 carries
-- this feature's request-scoped tokens.
--
-- One row per public custom-print request submitted at
-- /shop/{tenant-slug} with no account: work type, description,
-- dimensions, qty, material/finish notes, needed-by date and an
-- optional customer file (stored_name is the random on-disk name
-- from the Task 34/35 upload pipeline — allowlist + magic bytes +
-- quota in the handler — never a URL, exactly like proofs/uploads;
-- original_name/ext/size_bytes are display data).
--
-- Lifecycle: new (staff inbox) -> priced (staff priced it: a
-- quotation + a draft invoice + its work order in stage تصميم are
-- created and linked here, so the customer can approve the price
-- and the existing versioned proof on the request-scoped page
-- /r/{token} — migration 043 — before anything is finalised) ->
-- converted (price approved AND latest proof approved: the invoice
-- finalises — number + order, the existing Finalise transition —
-- and the quotation flips to converted), or new -> rejected (staff
-- refusal before pricing). price_approved_at stamps the customer's
-- approval of the quotation total on that scoped page. No payment
-- is taken online: the scoped page shows a pay-at-shop /
-- bank-transfer note and staff record payment on the invoice with
-- the existing payments flow.
--
-- The customer is a normal tenant customer (found by normalised
-- WhatsApp mobile or created at submit), so quotes, invoices and
-- proofs all reuse the existing customer surfaces — but the only
-- credential a submit yields is the request-scoped token (043),
-- never a portal token: typing someone's phone proves nothing.
-- MT7 branch rule: branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES
-- branches(id); the inbox is branch-scoped unless branches.cross,
-- and pricing may reassign the branch — the scoped token's branch
-- moves with the request in the same transaction (043), so
-- reassignment never hides the quote/proof from the customer.
CREATE TABLE IF NOT EXISTS storefront_requests (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id        TEXT NOT NULL UNIQUE,
    customer_id      INTEGER NOT NULL REFERENCES customers(id),
    branch_id        INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id),
    work_type        TEXT NOT NULL CHECK (length(trim(work_type)) > 0),
    description      TEXT NOT NULL CHECK (length(trim(description)) > 0),
    dimensions       TEXT NOT NULL DEFAULT '',
    qty              INTEGER NOT NULL CHECK (qty >= 1),
    material         TEXT NOT NULL DEFAULT '',
    finish           TEXT NOT NULL DEFAULT '',
    needed_by        TEXT NOT NULL,
    file_stored_name TEXT NOT NULL DEFAULT '',
    file_original_name TEXT NOT NULL DEFAULT '',
    file_ext         TEXT NOT NULL DEFAULT '',
    file_size_bytes  INTEGER NOT NULL DEFAULT 0 CHECK (file_size_bytes >= 0),
    status           TEXT NOT NULL DEFAULT 'new'
                     CHECK (status IN ('new', 'priced', 'converted', 'rejected')),
    quotation_id     INTEGER REFERENCES quotations(id),
    invoice_id       INTEGER REFERENCES invoices(id),
    order_id         INTEGER REFERENCES orders(id),
    price_approved_at TEXT,
    created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    CHECK (status = 'new' OR status = 'rejected'
           OR (quotation_id IS NOT NULL AND invoice_id IS NOT NULL AND order_id IS NOT NULL))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_storefront_quotation
    ON storefront_requests (quotation_id) WHERE quotation_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_storefront_invoice
    ON storefront_requests (invoice_id) WHERE invoice_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_storefront_order
    ON storefront_requests (order_id) WHERE order_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_storefront_branch_status
    ON storefront_requests (branch_id, status);
CREATE INDEX IF NOT EXISTS idx_storefront_customer
    ON storefront_requests (customer_id);
