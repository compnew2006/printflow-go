CREATE TABLE IF NOT EXISTS schema_migrations (
    version    TEXT PRIMARY KEY,
    applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS tenants (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    slug       TEXT NOT NULL UNIQUE CHECK (slug <> 'system'),
    name       TEXT NOT NULL,
    plan       TEXT NOT NULL DEFAULT 'default',
    status     TEXT NOT NULL DEFAULT 'active',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE IF NOT EXISTS plans (
    name                  TEXT PRIMARY KEY,
    max_users             INTEGER NOT NULL,
    max_customers         INTEGER NOT NULL,
    max_work_orders_month INTEGER NOT NULL,
    max_invoices_month    INTEGER NOT NULL,
    max_branches          INTEGER NOT NULL,
    max_employees         INTEGER NOT NULL,
    max_storage_bytes     INTEGER NOT NULL,
    max_file_bytes        INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS tenant_limits (
    tenant_id INTEGER NOT NULL,
    key       TEXT NOT NULL,
    value     INTEGER NOT NULL,
    UNIQUE (tenant_id, key)
);

CREATE TABLE IF NOT EXISTS super_admins (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    public_id     TEXT NOT NULL UNIQUE,
    login         TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    must_change   INTEGER NOT NULL DEFAULT 1,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

INSERT INTO plans (name, max_users, max_customers, max_work_orders_month, max_invoices_month, max_branches, max_employees, max_storage_bytes, max_file_bytes)
VALUES ('default', 5, 500, 500, 500, 3, 10, 1073741824, 20971520);
