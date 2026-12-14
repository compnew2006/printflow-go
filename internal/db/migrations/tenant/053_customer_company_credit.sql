-- Customer company fields + credit limit (EgyPrint gap audit
-- 2026-12-14, Sales): a company customer carries its tax number,
-- commercial registration, address and email on the customer record
-- itself (previously only name/phone/price level), plus a credit
-- limit in int64 piasters (0 = no limit recorded). The limit is
-- shown on the profile with an over-limit warning; it does not
-- block finalising — blocking is an owner policy decision, not
-- invented here. All fields optional with '' / 0 defaults so every
-- existing customer row stays valid untouched.
ALTER TABLE customers ADD COLUMN credit_limit INTEGER NOT NULL DEFAULT 0
    CHECK (credit_limit >= 0);
ALTER TABLE customers ADD COLUMN tax_number TEXT NOT NULL DEFAULT '';
ALTER TABLE customers ADD COLUMN commercial_reg TEXT NOT NULL DEFAULT '';
ALTER TABLE customers ADD COLUMN address TEXT NOT NULL DEFAULT '';
ALTER TABLE customers ADD COLUMN email TEXT NOT NULL DEFAULT '';
ALTER TABLE customers ADD COLUMN whatsapp TEXT NOT NULL DEFAULT '';
ALTER TABLE customers ADD COLUMN notes TEXT NOT NULL DEFAULT '';
