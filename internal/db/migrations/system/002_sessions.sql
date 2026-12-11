-- Sessions for super-admins (MT3): the super-admin logs in with the
-- reserved slug 'system' against the system DB, so its sessions live
-- here, not in any tenant database. tenant_slug is always 'system' on
-- these rows; a 'system' session can never obtain a tenant DB handle.
CREATE TABLE IF NOT EXISTS sessions (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id     INTEGER NOT NULL REFERENCES super_admins (id),
    token_hash  TEXT NOT NULL UNIQUE,
    tenant_slug TEXT NOT NULL DEFAULT 'system',
    csrf_token  TEXT NOT NULL DEFAULT '',
    expires_at  TEXT NOT NULL,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions (user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions (expires_at);
