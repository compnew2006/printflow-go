-- POS payment-method fee amount: the exact surcharge the customer
-- paid on top of the VAT-inclusive sale total (method fee_bps of
-- that total, RoundHalfUp to whole piasters), stored on the invoice
-- itself at POS checkout.
--
-- It is NOT an invoice line: a line passes through the invoice
-- discount and 14% VAT, and integer lines make some surcharges
-- unreachable (a 115-piaster total at 2.5% owes exactly 3, but the
-- grossed-up line could only land on 2 or 4 — Instinct's PR #120
-- defect). Stored here, the fee is exact, stays out of the VAT base
-- (it is a surcharge on the already-taxed total, never taxed a
-- second time), and every grand-total reader adds it the same way
-- (store.Totals.Fee / invoiceGrandExpr). 0 (the default, and every
-- pre-existing row) means no fee — totals are unchanged. The CHECK
-- mirrors the store validation as a second line of defence.
ALTER TABLE invoices ADD COLUMN fee_amount INTEGER NOT NULL DEFAULT 0
    CHECK (fee_amount >= 0);
