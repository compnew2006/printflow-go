-- Recorded input VAT on expenses (Stage 10, Task F7).
--
-- Schema check before this migration: NO table carried a VAT amount
-- or a VAT-bearing flag — invoices derive output VAT at read time
-- (14% of each finalised invoice's subtotal, InvoiceTotals), and
-- expenses/suppliers/purchase orders recorded amounts only, with no
-- statement of whether an amount was VAT-inclusive or VAT-exclusive.
-- Deriving input VAT by applying a rate to past expense amounts
-- would invent a tax treatment the records never stated, so it is
-- NOT derived: vat_amount is the VAT portion INCLUDED in amount, as
-- recorded from the supplier invoice when the expense is entered.
-- 0 (the default, and every pre-F7 row) means "no input VAT
-- recorded" — never "VAT was zero" as a filed fact. The CHECKs are
-- the second line of defence behind the store validation: a VAT
-- portion cannot be negative and cannot exceed the amount paid.
ALTER TABLE expenses ADD COLUMN vat_amount INTEGER NOT NULL DEFAULT 0
    CHECK (vat_amount >= 0 AND vat_amount <= amount);
