-- Quotation convert creates the real draft invoice + work order
-- (owner simulation fix): quotations.invoice_id links the quote to
-- the draft its conversion created, so the converted row can point
-- at its invoice and a double convert can never grow a second one
-- (partial UNIQUE, same shape as orders.invoice_id / storefront
-- links). NULL = not converted (or converted before this migration,
-- when convert only flipped the status and created nothing).
ALTER TABLE quotations ADD COLUMN invoice_id INTEGER REFERENCES invoices(id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_quotations_invoice
    ON quotations (invoice_id) WHERE invoice_id IS NOT NULL;
