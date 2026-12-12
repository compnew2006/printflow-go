-- Invoice discount percent (D5): the work-order/invoice totals form
-- exposes a discount the pricing pipeline always supported
-- (pricing.Total: cost -> profit -> discount -> VAT) but no column
-- stored, so the audit variant (1212.00 gross, 10% discount, VAT on
-- the discounted net, grand 1243.51) could not be entered at all.
--
-- The PERCENT is stored, not the amount: lines can still be added to
-- a draft after the discount is set, and a percent keeps meaning the
-- same thing as the gross grows. The amount is derived at read time
-- (RoundHalfUp(gross * discount_pct, 100), piasters) exactly like
-- VAT, so it can never drift from the stored lines. 0 (the default,
-- and every pre-D5 row) means no discount — totals are unchanged.
-- The CHECK mirrors the store validation (0-100) as a second line of
-- defence: no out-of-range percent can be stored even by a direct
-- insert. Only drafts may change it (store.SetInvoiceDiscount guard);
-- finalising locks it with the lines.
ALTER TABLE invoices ADD COLUMN discount_pct INTEGER NOT NULL DEFAULT 0
    CHECK (discount_pct BETWEEN 0 AND 100);
