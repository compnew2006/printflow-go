-- Owner bootstrap (review-32 lockout fix). Before this, the tenant
-- creator was seeded as role 'admin' and only an owner could create
-- an owner, so no real tenant ever had an owner and the sole admin
-- denying their own users.permissions locked user administration
-- permanently. New tenants seed the creator as 'owner'
-- (tenant.Provision / seed.SeedTenantAdmin); this migration repairs
-- existing tenants: if a tenant has no owner, its earliest admin
-- (the bootstrap creator, lowest users.id) is promoted to owner.
-- Tenants that already have an owner, and fresh DBs with no users
-- yet (migrations run before seeding), are untouched.
UPDATE users
SET role = 'owner'
WHERE id = (SELECT MIN(id) FROM users WHERE role = 'admin')
  AND NOT EXISTS (SELECT 1 FROM users WHERE role = 'owner');
