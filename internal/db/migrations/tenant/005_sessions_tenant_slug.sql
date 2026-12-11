-- Sessions gain the tenant slug they were created under (MT3): the
-- login slug is stored on the row so later handlers resolve the tenant
-- database from the session only. Pre-existing sessions (created before
-- this migration, at most 12h old) get '' and resolve to nothing.
ALTER TABLE sessions ADD COLUMN tenant_slug TEXT NOT NULL DEFAULT '';
