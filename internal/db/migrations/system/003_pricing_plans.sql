-- Published subscription tiers (owner-approved trial prices
-- 2026-12-24: basic 499, pro 999, business 1,999 EGP/month; the
-- prices themselves live in handler.PricingPlans, the single source
-- for the landing page — this migration seeds only the limits as
-- real plans the super-admin can assign). 'pro' mirrors the seeded
-- 'default' plan exactly; 'default' stays for compatibility with
-- tenants already on it. INSERT OR IGNORE: re-running against a DB
-- where an admin already created/edited these names never clobbers.
INSERT OR IGNORE INTO plans (name, max_users, max_customers, max_work_orders_month, max_invoices_month, max_branches, max_employees, max_storage_bytes, max_file_bytes)
VALUES
    ('basic',    2,  200,  100,  100,  1,  5,  268435456,  10485760),
    ('pro',      5,  500,  500,  500,  3, 10, 1073741824,  20971520),
    ('business', 15, 2000, 2000, 2000, 10, 50, 5368709120,  52428800);
