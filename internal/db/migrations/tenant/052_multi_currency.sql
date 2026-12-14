-- Multi-currency (owner order 2026-12-14). Model, simplest correct:
-- every amount stays int64 minor units (2 decimals) in SOME currency;
-- the base currency (org_settings, migration 051) is the reporting /
-- treasury currency. Additional currencies carry rate_micro: how many
-- base units one foreign unit buys, x 1e6 (USD at 50.25 EGP/USD =
-- 50250000). Conversion minor->base minor is
-- RoundHalfUp(amount * rate_micro, 1e6) — money.ConvertMinor, the
-- one conversion function; SQL mirrors it for balances.
-- invoices.currency_code '' = base currency; exchange_rate_micro is
-- the snapshot taken when the currency is chosen on the draft (locked
-- at finalise with lines/discount/customer), so later rate edits
-- never move an issued invoice's base value.
-- payments.amount stays BASE minor units (treasury movements, paid
-- sums and every existing aggregation keep working untouched);
-- amount_currency + currency_code + exchange_rate_micro record what
-- the customer actually handed over. Pre-existing payments are base:
-- amount_currency backfilled = amount.
CREATE TABLE IF NOT EXISTS currencies (
    code       TEXT PRIMARY KEY,
    symbol     TEXT NOT NULL,
    rate_micro INTEGER NOT NULL CHECK (rate_micro > 0),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
ALTER TABLE invoices ADD COLUMN currency_code TEXT NOT NULL DEFAULT '';
ALTER TABLE invoices ADD COLUMN exchange_rate_micro INTEGER NOT NULL DEFAULT 1000000
    CHECK (exchange_rate_micro > 0);
ALTER TABLE payments ADD COLUMN currency_code TEXT NOT NULL DEFAULT '';
ALTER TABLE payments ADD COLUMN amount_currency INTEGER NOT NULL DEFAULT 0;
ALTER TABLE payments ADD COLUMN exchange_rate_micro INTEGER NOT NULL DEFAULT 1000000
    CHECK (exchange_rate_micro > 0);
UPDATE payments SET amount_currency = amount;
