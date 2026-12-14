-- Configurable VAT + base currency (owner order 2026-12-14).
-- org_settings gains the tenant finance identity: vat_bps (basis
-- points, 1400 = 14% Egypt default, 1500 = 15% Saudi, fractional
-- rates like 14.5% = 1450 work), base_currency (ISO-ish code) and
-- currency_symbol (display, e.g. جنيه / ريال / $).
-- invoices.vat_bps is a SNAPSHOT taken at draft creation from the
-- tenant setting: changing the rate later never rewrites an issued
-- invoice's totals, balances, tax report or payment guard — every
-- totals derivation reads the invoice's own rate. Pre-existing rows
-- default to 1400, exactly the rate they were issued under.
ALTER TABLE org_settings ADD COLUMN vat_bps INTEGER NOT NULL DEFAULT 1400
    CHECK (vat_bps BETWEEN 0 AND 10000);
ALTER TABLE org_settings ADD COLUMN base_currency TEXT NOT NULL DEFAULT 'EGP';
ALTER TABLE org_settings ADD COLUMN currency_symbol TEXT NOT NULL DEFAULT 'جنيه';
ALTER TABLE invoices ADD COLUMN vat_bps INTEGER NOT NULL DEFAULT 1400
    CHECK (vat_bps BETWEEN 0 AND 10000);
