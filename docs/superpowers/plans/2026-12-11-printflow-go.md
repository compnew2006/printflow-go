# PrintFlow Go Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Re-implement the OneClick Print / PrintFlow demo as a Go + SQLite Arabic RTL web app that matches the original's behaviour where it was correct, and fixes its critical pricing bug, broken search, missing validation, unusable counters page, and all confirmed security gaps.

**Architecture:** Single static Go binary, stdlib `net/http` + `html/template`, one SQLite file per tenant plus one system DB (Stage 1A, ADR-7), server-side sessions + bcrypt + CSRF, all pricing/validation recomputed server-side, money in piasters (int64). Nine stages plus Stage 1A, plus Stage 10 (best-practice features, added 2026-12-11 from GitHub research — runs after Stage 9, with Stage 9's hardening checklist re-executed at its exit); each stage ends with a browser comparison checkpoint (done by the parent agent in a live browser — the implementer never claims a checkpoint passed without that evidence).

**Tech Stack:** Go 1.27.5 (pinned, SHA-256 linux-amd64 `174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91`), `modernc.org/sqlite` (pure Go, `CGO_ENABLED=0`), `golang.org/x/crypto/bcrypt`, stdlib only otherwise. No framework, no ORM.

**Spec:** `~/workspace/printflow-go/docs/superpowers/specs/2026-12-11-printflow-go-design.md` — the plan argues from the spec, so the spec travels with it; executors read both.

## Global Constraints

- Go 1.27.5 exactly; `go.mod` says `go 1.27.5`; `CGO_ENABLED=0` for every build.
- Money is always int64 piasters; never float64 for money; display formats 2 decimals.
- Every page and every state-changing action requires a server session; unauthenticated requests get 302 to `/login`.
- Every POST that changes state carries a CSRF token; missing/invalid token gets 403.
- All SQL uses prepared statements / bound parameters; no string-built SQL with user input.
- All user data rendered through `html/template` auto-escaping; never `template.HTML` with user data.
- Public IDs in URLs are random 24-hex-char strings (`crypto/rand`); sequential integer PKs never appear in URLs.
- Arabic UI copy in simple everyday Egyptian Arabic; RTL; currency ج.م; VAT 14% after discount.
- No code before the owner approves the design doc; no production deploy in this plan.
- Every store call takes the tenant DB handle selected from the session (Stage 1A, MT3); there is no global DB handle and no store reads a tenant slug from the request after login.
- Every branch-scoped table carries `branch_id` (Stage 1A, MT7); a query without a branch filter for a non-cross-branch user is a bug, not a shortcut.
- Each task: failing test first (RED), minimal code (GREEN), then commit. `gofmt -l` clean and `go vet ./...` clean before every commit.

## GitHub workflow — one branch + one PR per task (owner order 2026-12-11 23:12 EET)

- Repo: https://github.com/compnew2006/printflow-go (public). Base branch: `main`.
- ONE branch + ONE PR per task/feature: a fresh branch off `main` (e.g. `feat/mt1-system-db`, `feat/mt4-limits`), TDD on that branch, commit, push, open a PR against `main`.
- MERGE AUTHORITY (owner order 2026-12-11 23:37 EET — replaces "never merge without the owner's explicit approval" for this project only): the coordinator merges a PR once (a) its review is Approved and tests are green, and (b) Instinct has reviewed/tested it, or 30 minutes passed with no blocking finding from him on it. Record the merge basis in the PR ("merged after Instinct review" or "merged, no blocking Instinct finding in 30m"). Never merge with a failing test or an unaddressed Critical review finding. The owner is not to be bothered with decisions — the project runs between Muse and Instinct on WhatsApp; Instinct findings arriving via the parent or the 30-minute cron are specced and queued as their own PRs (one PR per fix, TDD, same workflow).
- `feat/printflow-go-build` is FROZEN (no new tasks on it). Its work went out as foundation PR #1, which is MERGED, so new branches base off `main`.
- Stacking: while a base PR is still open (currently only PR #5, Task 6 login/logout, pending Instinct review), new task branches stack on it and their PR descriptions record the dependency ("Depends on PR #N — review that first"). Once the base PR merges, its stacked PRs' diffs narrow automatically; rebase only on conflict.
- PR description must contain: what, why, tests run + results, the stage checkpoint, and exactly what the parent must verify in the browser for it.
- Hourly publish: every open branch is pushed at least once an hour (a separate hourly cron also pushes and reports — keep the working tree clean and pushed so the cron never has to guess).
- SDD flow change: the implementer works on the task branch, commits and pushes; the controller reviews the diff; the controller opens the PR only after the review is Approved, and merges it once the merge-authority conditions above are met. The implementer never opens or merges a PR.

## Review Focus

- Negative/zero quantities, negative profit %, discount larger than the subtotal, discount entered as text — the calculator must reject or clamp server-side with a clear message, never silently accept.
- The offset finishing-services bug: any new finishing service added later must flow into total cost before profit — a test pins this, not a code review.
- A permission switch turned off in the UI must actually block the route server-side — test the route, not the toggle.
- Uploads: an SVG containing `<script>` or `onload=` must be rejected or sanitised even when its extension and MIME look fine.
- Enter pressed inside a form field must not wipe the draft invoice — the draft lives in the database, not the browser.

## File Structure

```
printflow-go/
  go.mod, go.sum
  cmd/server/main.go                 # wiring only: config, DB, routes, ListenAndServe
  internal/config/config.go          # env config (PORT, DATA_DIR, SESSION_SECRET from env only)
  internal/db/db.go                  # Open, pragmas (WAL, foreign_keys, busy_timeout), migrate
  internal/db/migrations/*.sql       # embedded via go:embed, one file per version
  internal/money/money.go            # Piaster int64, RoundHalfUp, FormatEGP
  internal/auth/auth.go              # bcrypt hash/check, session create/lookup/revoke, CSRF token
  internal/auth/permissions.go       # 16 screens + 30 operations, Require(screen, op) middleware data
  internal/middleware/middleware.go  # headers, auth, permission, CSRF, logging
  internal/pricing/pricing.go        # shared pipeline: cost -> profit -> discount -> VAT -> total
  internal/pricing/offset.go         # pulls/sheets/paper/plates/impressions/finishing
  internal/pricing/digital.go        # imposition, tier pricing, lamination
  internal/pricing/tabs.go           # outdoor, silkscreen, laser, carton, external, direct, paper, ncr, books
  internal/store/*.go                # one store file per domain (customers, orders, treasury, ...)
  internal/handler/*.go              # one handler file per page group
  internal/templates/*.html          # embedded templates, layout + pages (RTL, no external fonts)
  internal/seed/seed.go              # demo seed data matching the audit figures
  static/style.css                   # embedded, no external assets
  data/                              # gitignored: system.db + tenants/<slug>/{app.db, uploads/}
    # data/system.db               # tenants, plans, tenant_limits, super_admins (MT1)
    # data/tenants/<slug>/app.db   # one tenant DB file per tenant (MT2)
    # data/tenants/<slug>/uploads/ # that tenant's uploads only (MT5)
```

---

## Stage 0 — Toolchain (Task 0)

### Task 1: Install Go 1.27.5 and verify

**Files:**
- Create: (none — environment only)
- Test: (shell verification, no Go test)

**Interfaces:**
- Produces: `go` 1.27.5 on PATH for all later tasks.

- [ ] **Step 1: Download and verify the official archive**

```bash
cd /tmp && curl -fsSL -o go1.27.5.linux-amd64.tar.gz https://go.dev/dl/go1.27.5.linux-amd64.tar.gz
echo "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91  go1.27.5.linux-amd64.tar.gz" | sha256sum -c -
```

- [ ] **Step 2: Extract to `~/go1.27.5` and put it first on PATH**

```bash
rm -rf ~/go1.27.5 && tar -C ~ -xzf go1.27.5.linux-amd64.tar.gz && mv ~/go ~/go1.27.5
export PATH="$HOME/go1.27.5/bin:$PATH"
```

- [ ] **Step 3: Verify**

Run: `GOTOOLCHAIN=local go version`
Expected: `go version go1.27.5 linux/amd64`

### Task 2: Initialise the module and skeleton

**Files:**
- Create: `go.mod`, `cmd/server/main.go`, `internal/config/config.go`
- Test: `cmd/server/main_test.go`

**Interfaces:**
- Consumes: Go 1.27.5 from Task 1.
- Produces: module `printflow-go`; `config.Load() (Config, error)` reading `PORT` (default `8080`), `DATA_DIR` (default `./data`), `SESSION_SECRET` (required, from env only).

- [ ] **Step 1: Write the failing test**

```go
func TestConfigDefaults(t *testing.T) {
    t.Setenv("PORT", "")
    t.Setenv("DATA_DIR", "")
    cfg, err := config.Load()
    if err != nil { t.Fatalf("Load: %v", err) }
    if cfg.Port != "8080" || cfg.DataDir != "./data" { t.Fatalf("defaults: %+v", cfg) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./cmd/server/ -run TestConfigDefaults -v`
Expected: FAIL — package/config not defined.

- [ ] **Step 3: Implement `config.Load()` in `internal/config/config.go` and a minimal `main.go` that prints the port and exits 0**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add go.mod cmd/server internal/config
git commit -m "feat: initialise module and config (Go 1.27.5)"
```

### Task 3: SQLite open + migrations runner

**Files:**
- Create: `internal/db/db.go`, `internal/db/migrations/001_init.sql`
- Test: `internal/db/db_test.go`

**Interfaces:**
- Consumes: `config.Config`.
- Produces: `db.Open(path string) (*sql.DB, error)` applying `journal_mode=WAL`, `synchronous=NORMAL`, `foreign_keys=ON`, `busy_timeout=5000`, then running embedded migrations in order; `001_init.sql` creates `schema_migrations` only.

- [ ] **Step 1: Write the failing test**

```go
func TestOpenAppliesPragmas(t *testing.T) {
    sqldb, err := db.Open(t.TempDir() + "/t.db")
    if err != nil { t.Fatal(err) }
    defer sqldb.Close()
    var mode string
    if err := sqldb.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil { t.Fatal(err) }
    if mode != "wal" { t.Fatalf("journal_mode=%q, want wal", mode) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/db/ -v`
Expected: FAIL — package not defined.

- [ ] **Step 3: Implement `db.Open` with `modernc.org/sqlite` driver import, pragmas, and `go:embed` migration runner (record applied versions in `schema_migrations`)**

Run: `go get modernc.org/sqlite` (record the resolved version in `go.mod`; do not pin a guessed version).

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/db/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db go.mod go.sum
git commit -m "feat: sqlite open with WAL pragmas and migration runner"
```

---

## Stage 1A — Multi-tenancy (Tasks MT1–MT8)

**Runs BEFORE Stage 1. No existing task is renumbered — the MT-numbers are the renumbering.** Stage 1 Tasks 4–9 run AFTER MT1–MT8, and every store they create takes a tenant DB handle (`*sql.DB`) selected from the session (MT3) instead of a single global DB. Task 9's seed admin is the **per-tenant** admin; the super-admin lives in the system DB and is seeded in MT2. Migration files are split by MT1 into `internal/db/migrations/system/` (system DB only) and `internal/db/migrations/tenant/` (every tenant DB); the tenant set keeps the numbers the later tasks reference (001_init, 002_auth, 003_catalog, …), and MT7 adds `tenant/015_branches.sql`.

**Files created in this stage:**
- `internal/db/migrations/system/001_system.sql` — tenants, plans, tenant_limits, super_admins
- `internal/tenant/tenant.go`, `internal/tenant/registry.go`, `internal/tenant/provision.go`
- `internal/limits/limits.go`, `internal/storage/storage.go`
- `internal/workshop/workshop.go`, `internal/handler/workshop.go`, `internal/templates/workshop.html`
- `internal/handler/admin_tenants.go`, `internal/templates/admin_tenants.html`

### Task MT1: System DB + migration runner reused per file

**Files:**
- Create: `internal/db/migrations/system/001_system.sql`
- Modify: `internal/db/db.go` (split embedded migrations into `system/` and `tenant/` dirs; one shared runner)
- Test: `internal/db/db_system_test.go`

**Interfaces:**
- Consumes: `db.Open(path)` from Task 3.
- Produces: `func OpenSystem(path string) (*sql.DB, error)` — same pragmas as `db.Open` (WAL, `foreign_keys=ON`, `busy_timeout=5000`), then runs only the `system/` migrations; `func Open(path string) (*sql.DB, error)` now runs only the `tenant/` migrations (same behaviour for tenant files). Shared unexported runner `func migrate(db *sql.DB, dir fs.FS) error` used by both. System tables: `tenants(id, slug UNIQUE, name, plan, status, created_at)`, `plans(name UNIQUE, max_users, max_customers, max_work_orders_month, max_invoices_month, max_branches, max_employees, max_storage_bytes, max_file_bytes)`, `tenant_limits(tenant_id, key, value, UNIQUE(tenant_id, key))`, `super_admins(id, public_id, login UNIQUE, password_hash, must_change, created_at)`; seed one plan row `default` with the spec defaults (5, 500, 500, 500, 3, 10, 1<<30, 20<<20). Slug `system` is reserved and can never be a tenant slug.

- [ ] **Step 1: Write the failing test**

```go
func TestOpenSystemCreatesTenantsTables(t *testing.T) {
    sqldb, err := db.OpenSystem(t.TempDir() + "/system.db")
    if err != nil { t.Fatal(err) }
    defer sqldb.Close()
    var n int
    if err := sqldb.QueryRow("SELECT COUNT(*) FROM plans WHERE name='default'").Scan(&n); err != nil { t.Fatal(err) }
    if n != 1 { t.Fatalf("default plan rows=%d, want 1", n) }
    if _, err := sqldb.Exec("INSERT INTO tenants(slug, name, plan, status) VALUES('system','x','default','active')"); err == nil {
        t.Fatal("reserved slug 'system' accepted as tenant")
    }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/db/ -run TestOpenSystemCreatesTenantsTables -v`
Expected: FAIL — `OpenSystem` not defined.

- [ ] **Step 3: Implement `OpenSystem` + the split migration runner; `001_system.sql` creates the four tables and seeds the `default` plan row**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/db/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/system internal/db/db.go
git commit -m "feat: system DB with tenants, plans and limits tables"
```

### Task MT2: Tenant provisioning — create tenant DB file, migrate, seed tenant admin

**Files:**
- Create: `internal/tenant/tenant.go`, `internal/tenant/provision.go`
- Test: `internal/tenant/provision_test.go`

**Interfaces:**
- Consumes: `db.OpenSystem`, `db.Open` (tenant migrations), `auth.HashPassword` (Task 5 — MT2's seed step is written after Task 5 lands; if Task 5 is not done yet, stub the hash call behind the same signature and note it).
- Produces: `type Tenant struct { ID int64; Slug, Name, Plan, Status string }`; `func Provision(systemDB *sql.DB, dataDir, name, slug, plan, adminLogin, adminPassword string) (Tenant, error)` — validates slug (`^[a-z0-9-]{2,32}$`, not `system`), creates `dataDir/tenants/<slug>/` + `uploads/`, opens the tenant DB with `db.Open` (full tenant migrations), seeds the tenant admin user (bcrypt cost 12, `must_change=1`, login/password from env at provision time), inserts the tenant row + the default branch "الفرع الرئيسي" (`id = 1`) into the tenant DB, all inside one system-DB transaction for the registry row (tenant file creation failure rolls back the row). Passwords never logged or written to any file.

- [ ] **Step 1: Write the failing test**

```go
func TestProvisionCreatesTenantDBAndAdmin(t *testing.T) {
    sysdb := openTestSystemDB(t)
    dir := t.TempDir()
    tn, err := tenant.Provision(sysdb, dir, "مطبعة الفجر", "fajr", "default", "admin", "S3cret-pass")
    if err != nil { t.Fatal(err) }
    if tn.Slug != "fajr" { t.Fatalf("slug=%q", tn.Slug) }
    tdb, err := db.Open(dir + "/tenants/fajr/app.db")
    if err != nil { t.Fatal(err) }
    defer tdb.Close()
    var mustChange int
    if err := tdb.QueryRow("SELECT must_change FROM users WHERE login='admin'").Scan(&mustChange); err != nil { t.Fatal(err) }
    if mustChange != 1 { t.Fatal("tenant admin must_change != 1") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/tenant/ -run TestProvisionCreatesTenantDBAndAdmin -v`
Expected: FAIL — package not defined.

- [ ] **Step 3: Implement `Provision` + `Tenant`; reject slug `system`, bad slug characters, and duplicate slugs with a clear error**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/tenant/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tenant/tenant.go internal/tenant/provision.go
git commit -m "feat: tenant provisioning with seeded admin"
```

### Task MT3: Tenant resolution on login (slug field) + per-tenant DB handle from the session

**Files:**
- Create: `internal/tenant/registry.go`
- Modify: `internal/handler/auth.go` (Task 6 — login form gains the slug field), `internal/auth/auth.go` (session row gains `tenant_slug`)
- Test: `internal/tenant/registry_test.go`, `internal/handler/auth_tenant_test.go`

**Interfaces:**
- Consumes: `db.Open`, `db.OpenSystem`, `tenant.Provision` (MT2), login/logout from Task 6.
- Produces: `type Registry struct { mu sync.Mutex; dbs map[string]*sql.DB; dataDir string; systemDB *sql.DB }`; `func NewRegistry(systemDB *sql.DB, dataDir string) *Registry`; `func (r *Registry) DB(slug string) (*sql.DB, error)` — looks the slug up in `system.db` tenants first (unknown slug → error, never opens a path from user input), then lazy-opens `dataDir/tenants/<slug>/app.db` via `db.Open` and caches it; `func (r *Registry) SystemDB() *sql.DB`; login flow: (1) slug matched against `tenants` (super-admin uses reserved slug `system` → system DB only, never a tenant file); (2) password checked in the resolved DB; (3) session stores `tenant_slug` + `user_id`; every later handler resolves its DB via `TenantDBFromRequest(r, reg) (*sql.DB, error)` reading the slug from the session only. A session whose slug is `system` can never obtain a tenant DB handle.

- [ ] **Step 1: Write the failing tests**

```go
func TestTenantACannotSeeTenantBCustomer(t *testing.T) {
    // provision tenants "a" and "b"; seed customer "عميل ب" in B only
    // log in as A's admin (slug "a"); GET /customers/<B-public-id> -> 404, body contains no "عميل ب"
    // log in as B's admin; same URL -> 200
}

func TestLoginRejectsUnknownSlug(t *testing.T) {
    // POST /login with slug "no-such-tenant" -> 401 with the same generic message as a wrong password
}

func TestRegistryRefusesUnregisteredSlug(t *testing.T) {
    reg := tenant.NewRegistry(sysdb, dir)
    if _, err := reg.DB("../../etc"); err == nil { t.Fatal("path-like slug opened a DB") }
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/tenant/ ./internal/handler/ -run 'TestTenantACannotSeeTenantBCustomer|TestLoginRejectsUnknownSlug|TestRegistryRefusesUnregisteredSlug' -v`
Expected: FAIL.

- [ ] **Step 3: Implement the registry, the slug field on the login form/template, and `TenantDBFromRequest`; every store constructor takes the resolved `*sql.DB`**

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/tenant/ ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tenant/registry.go internal/handler/auth.go internal/auth/auth.go
git commit -m "feat: tenant resolution on login with per-tenant DB handles"
```

### Task MT4: Limits enforcement module — check-and-enforce for every limit

**Files:**
- Create: `internal/limits/limits.go`
- Test: `internal/limits/limits_test.go`

**Interfaces:**
- Consumes: `tenant.Limits` (plan defaults + `tenant_limits` overrides from MT1), tenant DB handle (MT3).
- Produces: `type Limits struct { MaxUsers, MaxCustomers, MaxWorkOrdersMonth, MaxInvoicesMonth, MaxBranches, MaxEmployees int; MaxStorageBytes, MaxFileBytes int64 }`; `func For(systemDB *sql.DB, tenantID int64) (Limits, error)` (plan row + per-key overrides, override wins); `func CheckUsers(db *sql.DB, lim Limits) error`, `CheckCustomers`, `CheckEmployees`, `CheckBranches`, `CheckWorkOrdersMonth`, `CheckInvoicesMonth` (counts rows created in the current calendar month by server local time, from `created_at`), `CheckFileSize(size int64, lim Limits) error`, `CheckStorage(dir string, newBytes int64, lim Limits) error` (real bytes on disk, MT5). Every error message is Egyptian Arabic and names the limit value, e.g. `"وصلت للحد الأقصى لعدد المستخدمين (5) — تواصل مع الإدارة لزيادة الحد"`. Count checks run inside `BEGIN IMMEDIATE` at the call site (documented in each caller) so two concurrent requests cannot both pass. Work orders and invoices are counted **separately** — two independent counters, two independent errors.

- [ ] **Step 1: Write the failing tests (one per limit — all eight)**

```go
func TestSixthUserRejected(t *testing.T) {
    // tenant DB with 5 users; CheckUsers -> error containing "الحد الأقصى لعدد المستخدمين (5)"
}
func TestCustomer501Rejected(t *testing.T) { /* 500 customers seeded; CheckCustomers errors with "(500)" */ }
func TestWorkOrder501InMonthRejected(t *testing.T) { /* 500 work orders this month; CheckWorkOrdersMonth errors */ }
func TestInvoice501InMonthRejected(t *testing.T) { /* 500 invoices this month; CheckInvoicesMonth errors with "(500)" */ }
func TestBranch4Rejected(t *testing.T) { /* 3 branches; CheckBranches errors with "(3)" */ }
func TestEmployee11Rejected(t *testing.T) { /* 10 employees; CheckEmployees errors with "(10)" */ }
func TestOverQuotaUploadRejected(t *testing.T) { /* dir holds 1 GB; CheckStorage(dir, 1, lim) errors with "1 GB" */ }
func TestOver20MBFileRejected(t *testing.T) { /* CheckFileSize(21<<20, lim) errors with "(20 MB)" */ }
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/limits/ -v`
Expected: FAIL — package not defined.

- [ ] **Step 3: Implement `For` + all eight `Check*` functions with the exact Arabic messages from the spec's limits table**

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/limits/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/limits
git commit -m "feat: per-tenant limits enforcement with Arabic errors"
```

### Task MT5: Storage accounting — real bytes on disk, decrease on delete, reconciliation test

**Files:**
- Create: `internal/storage/storage.go`
- Test: `internal/storage/storage_test.go`

**Interfaces:**
- Consumes: `limits.CheckStorage` contract (MT4).
- Produces: `func DirSize(dir string) (int64, error)` (walks the dir with `filepath.WalkDir`, sums `FileInfo.Size()`, skips nothing, returns 0 for a missing dir); `func CheckQuota(dir string, newBytes, maxBytes int64) error` (accepts only when `DirSize(dir)+newBytes <= maxBytes`, error in Egyptian Arabic naming the limit). **Source of truth is real bytes on disk** — a `size_bytes` column in an `uploads` table may exist later as a cache only and must never decide an accept/reject. Rationale (recorded in the spec): in gowa-unified a `storage_quota_bytes` counter was never decremented on delete, so the quota stayed "full" forever; the disk cannot lie, and walking one tenant's upload dir (hundreds of files max on a local deploy) costs nothing measurable.

- [ ] **Step 1: Write the failing tests**

```go
func TestDirSizeSumsFiles(t *testing.T) {
    dir := t.TempDir()
    os.WriteFile(dir+"/a.bin", make([]byte, 100), 0o600)
    os.WriteFile(dir+"/b.bin", make([]byte, 250), 0o600)
    if got, _ := storage.DirSize(dir); got != 350 { t.Fatalf("got %d, want 350", got) }
}

func TestReconciliationUploadDeleteReupload(t *testing.T) {
    dir := t.TempDir()
    // write a 600-byte file; CheckQuota(dir, 500, 1000) must FAIL (600+500 > 1000)
    // delete the file; CheckQuota(dir, 500, 1000) must now PASS (0+500 <= 1000)
    // write the 500-byte file; DirSize == 500
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/storage/ -v`
Expected: FAIL — package not defined.

- [ ] **Step 3: Implement `DirSize` + `CheckQuota`**

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/storage/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/storage
git commit -m "feat: storage accounting from real bytes on disk"
```

### Task MT6: Super-admin tenant management page (create tenant, set/override limits per tenant)

**Files:**
- Create: `internal/handler/admin_tenants.go`, `internal/templates/admin_tenants.html`
- Test: `internal/handler/admin_tenants_test.go`

**Interfaces:**
- Consumes: `tenant.Provision` (MT2), `limits.For` (MT4), `Registry` (MT3).
- Produces: `GET /admin/tenants` (super-admin only — slug `system` session, permission `superadmin`; any tenant session → 403); lists tenants with plan + status; `POST /admin/tenants` creates a tenant via `Provision` (name, slug, plan, admin login/password from the form; password never echoed back); `POST /admin/tenants/{slug}/limits` sets per-key overrides in `tenant_limits` (keys: max_users, max_customers, max_work_orders_month, max_invoices_month, max_branches, max_employees, max_storage_bytes, max_file_bytes); `POST /admin/tenants/{slug}/suspend` sets status `suspended` (login for that tenant then fails with the generic login message). Tenant deletion is **out of scope** for MT6 (recorded in the spec as later work); suspension only.

- [ ] **Step 1: Write the failing tests**

```go
func TestSuperAdminCreatesTenant(t *testing.T) {
    // POST /admin/tenants as super-admin with name/slug/plan/admin -> 302; tenant row exists; tenant DB file exists
}
func TestTenantAdminCannotOpenSuperAdminPage(t *testing.T) {
    // GET /admin/tenants as a tenant admin -> 403
}
func TestLimitOverrideApplies(t *testing.T) {
    // super-admin sets max_users=2 for tenant "a"; creating the 3rd user in "a" fails with "(2)"
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/handler/ -run 'TestSuperAdminCreatesTenant|TestTenantAdminCannotOpenSuperAdminPage|TestLimitOverrideApplies' -v`
Expected: FAIL.

- [ ] **Step 3: Implement the three endpoints + template; wire `Provision` and the limits override write**

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/admin_tenants.go internal/templates/admin_tenants.html
git commit -m "feat: super-admin tenant management page"
```

### Task MT7: Branch model — branches table, branch-scoped queries, consolidated report

**Files:**
- Create: `internal/db/migrations/tenant/015_branches.sql`, `internal/store/branches.go`
- Test: `internal/store/branches_test.go`

**Interfaces:**
- Consumes: tenant DB handle (MT3), `limits.CheckBranches` (MT4).
- Produces: table `branches(id, public_id, name, address, phone, created_at)`; `func (s *Store) CreateBranch(ctx, name string) (Branch, error)` (enforces the branches limit first); `func (s *Store) ListBranches(ctx) ([]Branch, error)`; `type BranchScope struct { BranchID int64; CrossBranch bool }`; `func BranchScopeClause(sc BranchScope) (clause string, args []any)` — returns `"branch_id = ?"` + args when `!CrossBranch`, and `""` (no filter) when `CrossBranch` is true; `func (s *Store) BranchOrderCounts(ctx) (map[int64]int, int, error)` — order count per branch + tenant total (consolidated view for management). Rule for all later tasks: every branch-scoped table (`invoices`, `orders`, `wallets`, `movements`, branch stock) carries `branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id)`; SQLite accepts an FK reference to a table created by a later-numbered migration (015 runs after 003–014) and enforces it at insert time, once all migrations have run — tests always run the full migration set, so this is safe. Customers are shared across branches (one record per tenant); branch-scoped balances are computed per branch from that branch's invoices/payments. Stock lives in `branch_stock(paper_id, branch_id, qty, UNIQUE(paper_id, branch_id))` (Task 14).

- [ ] **Step 1: Write the failing tests**

```go
func TestBranchScopeClause(t *testing.T) {
    c, args := store.BranchScopeClause(store.BranchScope{BranchID: 2})
    if c != "branch_id = ?" || len(args) != 1 || args[0] != int64(2) { t.Fatalf("got %q %v", c, args) }
    c, _ = store.BranchScopeClause(store.BranchScope{CrossBranch: true})
    if c != "" { t.Fatalf("cross-branch clause=%q, want empty", c) }
}

func TestBranchUserCannotSeeOtherBranchOrders(t *testing.T) {
    // temp tenant DB with full migrations; test creates a minimal orders table
    // (id, public_id, branch_id, title) — the real orders table arrives in Task 26
    // and this test is re-pointed at it there. Insert one order per branch (1 and 2).
    // ListOrdersScoped(ctx, BranchScope{BranchID: 1}) returns exactly the branch-1 order.
    // ListOrdersScoped(ctx, BranchScope{CrossBranch: true}) returns both.
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/store/ -run 'TestBranchScopeClause|TestBranchUserCannotSeeOtherBranchOrders' -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 015 + `CreateBranch`/`ListBranches`/`BranchScopeClause` + the scoped list helper used by the test; `CreateBranch` rejects the 4th branch via `limits.CheckBranches`**

- [ ] **Step 4: Run tests to verify they pass; re-run the Task 26 integration version of the branch-visibility test once Task 26 lands**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/tenant/015_branches.sql internal/store/branches.go
git commit -m "feat: branch model with branch-scoped queries"
```

### Task MT8: Workshop ↔ management split — roles, view split, stage-transition endpoint

**Files:**
- Create: `internal/workshop/workshop.go`, `internal/handler/workshop.go`, `internal/templates/workshop.html`
- Modify: `internal/auth/permissions.go` (add roles `workshop` and `management` + operation keys `workshop.view`, `workshop.transition`, `management.pricing.view`, `management.approve`; **live-updates delta 2026-12-11 adds role `designer` + keys `designer.view`, `designer.transition`, `CanSeePricing("designer") = false` — see ADR-8 in the design doc; MT8 not yet implemented, so no rework**)
- Test: `internal/workshop/workshop_test.go`, `internal/handler/workshop_test.go`

**Interfaces:**
- Consumes: permission middleware (Task 7), sessions (Task 5).
- Produces: `var Stages = []string{"جديد", "تصميم", "طباعة", "تشطيب", "جاهز للتسليم", "تم التسليم"}` (the one shared state machine — no second copy); `func ValidTransition(from, to string, role string) bool` — forward to the next stage allowed for role `workshop`; backward allowed only for role `management`; anything else false; `type OrderStageStore interface { GetOrderStage(ctx context.Context, publicID string) (stage string, err error); SetStage(ctx context.Context, publicID, stage string, byUser int64) error }`; `func TransitionHandler(store OrderStageStore) http.HandlerFunc` — `POST /work-orders/{publicID}/stage` (auth + CSRF + role `workshop` or `management`, validates the transition, 403 otherwise); `func CanSeePricing(role string) bool` (false for `workshop`, true for `management`/`admin`/`owner`); workshop template renders stages + machine + assignee only, never prices/profit/payments — enforced in the handler (the template receives no pricing fields at all, so a template bug cannot leak them). Task 26 implements `OrderStageStore` against the real orders table and wires this endpoint to it; the workshop view itself is served from the tracking list built in Task 26.

- [ ] **Step 1: Write the failing tests**

```go
func TestValidTransitionForward(t *testing.T) {
    if !workshop.ValidTransition("تصميم", "طباعة", "workshop") { t.Fatal("forward transition rejected") }
    if workshop.ValidTransition("طباعة", "تصميم", "workshop") { t.Fatal("backward transition allowed for workshop") }
    if !workshop.ValidTransition("طباعة", "تصميم", "management") { t.Fatal("backward transition rejected for management") }
}
func TestWorkshopViewHidesPricing(t *testing.T) {
    // render workshop template with a fake order carrying price 174000; body must not contain "1740" or "الربح"
}
func TestManagementViewShowsPricing(t *testing.T) {
    // render management view with the same order; body contains the price
}
func TestStageTransitionRequiresWorkshopRole(t *testing.T) {
    // POST /work-orders/x/stage as a user without workshop.transition -> 403; with the role + fake store -> 200 and store recorded the new stage
}
func TestStageTransitionVisibleToManagement(t *testing.T) {
    // fake store: after SetStage("طباعة"), GetOrderStage returns "طباعة" — the same row management reads
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/workshop/ ./internal/handler/ -run 'TestValidTransition|TestWorkshopView|TestManagementView|TestStageTransition' -v`
Expected: FAIL.

- [ ] **Step 3: Implement `Stages`, `ValidTransition`, `CanSeePricing`, `TransitionHandler`, and the workshop template (no pricing fields in its data struct)**

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/workshop/ ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/workshop internal/handler/workshop.go internal/templates/workshop.html internal/auth/permissions.go
git commit -m "feat: workshop-management role split and stage transitions"
```

**Stage 1A checkpoint (parent, live browser):** create two tenants (أ and ب) from `/admin/tenants`; log in as a user of tenant أ and request a customer of tenant ب by direct URL — must get 403/404 with no data leaked; trip each limit once and confirm its Arabic message (6th user, 501st customer, 501st work order in the month, 501st invoice in the month, 4th branch, 11th employee, over-1 GB upload, over-20 MB file); delete an uploaded file and re-upload an identical one — must succeed; as a branch-A user, confirm branch-B orders are invisible; open the workshop view — no prices anywhere. Record the result in the design doc's checkpoint table before Stage 1 starts.

> **Dependency note for Stage 1 (Tasks 4–9):** Tasks 4–9 run AFTER MT1–MT8. Their stores take a tenant DB handle from `TenantDBFromRequest` (MT3); the `users`/`sessions` tables they create live in the tenant DB (migration `tenant/002_auth.sql`), the super-admin lives in the system DB (MT1/MT2), and Task 9's seed creates the **per-tenant** admin (login from env `PF_ADMIN_LOGIN`, password from env `PF_ADMIN_PASSWORD`, printed once, must-change flag) — the super-admin seed is MT2's, not Task 9's. Login (Task 6) includes the tenant slug field (MT3). Permissions (Task 32) include the `workshop`/`management` roles and `branches.cross` key (MT7/MT8).

---

## Stage 1 — Auth, permissions, headers, dashboard

### Task 4: Money helpers (piasters)

**Files:**
- Create: `internal/money/money.go`
- Test: `internal/money/money_test.go`

**Interfaces:**
- Produces: `type Piaster int64`; `func RoundHalfUp(n, d int64) int64` (n/d rounded half away from zero, d > 0); `func (p Piaster) String() string` formatting `124351` as `1243.51`.

- [ ] **Step 1: Write the failing test**

```go
func TestRoundHalfUp(t *testing.T) {
    if got := money.RoundHalfUp(152500, 1000); got != 153 { t.Fatalf("got %d, want 153", got) }
    if got := money.RoundHalfUp(152499, 1000); got != 152 { t.Fatalf("got %d, want 152", got) }
    if got := money.RoundHalfUp(152712, 1000); got != 153 { t.Fatalf("got %d, want 153", got) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/money/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement `RoundHalfUp` and `Piaster.String()`**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/money/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/money
git commit -m "feat: piaster money helpers with half-up rounding"
```

### Task 5: Password hashing + session store

**Files:**
- Create: `internal/auth/auth.go`, `internal/db/migrations/002_auth.sql` (tables `users`, `sessions`)
- Test: `internal/auth/auth_test.go`

**Interfaces:**
- Produces: `func HashPassword(pw string) (string, error)` (bcrypt cost 12); `func CheckPassword(hash, pw string) bool`; `func NewSessionToken() (string, error)` (32 random bytes, hex); session rows: `token_hash`, `user_id`, `expires_at`.

- [ ] **Step 1: Write the failing test**

```go
func TestHashAndCheck(t *testing.T) {
    h, err := auth.HashPassword("secret123")
    if err != nil { t.Fatal(err) }
    if !auth.CheckPassword(h, "secret123") { t.Fatal("correct password rejected") }
    if auth.CheckPassword(h, "wrong") { t.Fatal("wrong password accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/auth/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement with `golang.org/x/crypto/bcrypt`; add migration 002 with `users(id, public_id, login, password_hash, name, role, active)` and `sessions(id, user_id, token_hash, expires_at, created_at)`**

Run: `go get golang.org/x/crypto`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/auth/ ./internal/db/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/auth internal/db/migrations/002_auth.sql go.mod go.sum
git commit -m "feat: bcrypt passwords and session tables"
```

### Task 6: Login/logout handlers + session cookie

**Files:**
- Create: `internal/handler/auth.go`, `internal/templates/login.html`
- Test: `internal/handler/auth_test.go` (httptest, in-memory DB via `db.Open` on temp file)

**Interfaces:**
- Consumes: `auth.HashPassword/CheckPassword`, session store from Task 5.
- Produces: `POST /login` sets cookie `pf_session` (HttpOnly, SameSite=Lax, Path=/, 12h) on success, 401 with generic message on failure; `POST /logout` deletes the session row and clears the cookie; failed logins counted per login+IP, locked after 5 in 15 minutes (429).

- [ ] **Step 1: Write the failing test**

```go
func TestLoginSetsCookieAndLogoutRevokes(t *testing.T) {
    // seed user demo/admin with known password; POST /login; expect 302 + Set-Cookie
    // then GET / (protected) with cookie -> 200; POST /logout; GET / with old cookie -> 302 to /login
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestLoginSetsCookieAndLogoutRevokes -v`
Expected: FAIL — handler not defined.

- [ ] **Step 3: Implement login/logout handlers, session lookup helper `auth.UserFromRequest(r, db)`, and the login template (RTL, Egyptian Arabic, no external assets)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/auth.go internal/templates/login.html
git commit -m "feat: login/logout with server sessions and lockout"
```

### Task 7: Security-headers + auth + permission middleware

**Files:**
- Create: `internal/middleware/middleware.go`
- Test: `internal/middleware/middleware_test.go`

**Interfaces:**
- Produces: `func SecurityHeaders(next http.Handler) http.Handler` (CSP `default-src 'self'; frame-ancestors 'none'; object-src 'none'`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, HSTS only when `config.TLS` is true); `func RequireAuth(db)`, `func RequirePermission(db, screen, op)` returning 302 to `/login` when unauthenticated and 403 when lacking the permission.

- [ ] **Step 1: Write the failing test**

```go
func TestSecurityHeadersPresent(t *testing.T) {
    rec := httptest.NewRecorder()
    middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
    if rec.Header().Get("X-Frame-Options") != "DENY" { t.Fatal("missing X-Frame-Options") }
    if rec.Header().Get("Content-Security-Policy") == "" { t.Fatal("missing CSP") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/middleware/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement the three middlewares; permission check reads the user's stored permissions from the DB (never from the request)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/middleware/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/middleware
git commit -m "feat: security headers, auth and permission middleware"
```

### Task 8: CSRF tokens

**Files:**
- Create: `internal/auth/csrf.go`
- Test: `internal/auth/csrf_test.go`

**Interfaces:**
- Produces: `func NewCSRFToken() (string, error)`; `func ValidateCSRF(sessionToken, formToken string) bool` (constant-time compare against a per-session token stored in the `sessions` row); middleware `RequireCSRF` rejecting POST without a valid token with 403.

- [ ] **Step 1: Write the failing test**

```go
func TestCSRFRejectsWrongToken(t *testing.T) {
    if auth.ValidateCSRF("session-token-abc", "attacker-token") { t.Fatal("forged token accepted") }
    if !auth.ValidateCSRF("session-token-abc", "session-token-abc") { t.Fatal("valid token rejected") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/auth/ -run TestCSRF -v`
Expected: FAIL.

- [ ] **Step 3: Implement token generation (32 random bytes, hex) and constant-time validation; wire `RequireCSRF` into the router for all POST routes**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/auth/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/auth/csrf.go
git commit -m "feat: per-session CSRF tokens"
```

### Task 9: Dashboard shell + routing + seed admin

**Files:**
- Create: `internal/templates/layout.html`, `internal/templates/dashboard.html`, `internal/seed/seed.go`, `cmd/server/main.go` (routes)
- Test: `internal/handler/dashboard_test.go`

**Interfaces:**
- Consumes: middlewares from Tasks 7–8, `db.Open`.
- Produces: `GET /` (protected) rendering 4 KPI cards + 15 navigation tiles; `GET /login` public; seed command `go run ./cmd/server -seed` creating the first admin (login from env `PF_ADMIN_LOGIN`, password from env `PF_ADMIN_PASSWORD`, printed once, must-change flag); static CSS at `/static/style.css` (embedded, no external fonts).

- [ ] **Step 1: Write the failing test**

```go
func TestDashboardRequiresAuth(t *testing.T) {
    // GET / without cookie -> 302 Location: /login
    // GET / with valid session cookie -> 200 and body contains "لوحة التحكم"
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestDashboardRequiresAuth -v`
Expected: FAIL.

- [ ] **Step 3: Implement routes with `http.NewServeMux` method patterns, layout + dashboard templates, seed command**

- [ ] **Step 4: Run test to verify it passes; run the server manually and check `curl -s -o /dev/null -w "%{http_code}" http://localhost:8080/` returns 302**

Run: `go test ./... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/templates cmd/server internal/seed static
git commit -m "feat: dashboard shell, routing and admin seed"
```

> **دلتا 1A (MT1–MT8 تسري هنا):** بذرة Task 9 تنشئ **أدمن المستأجر** فقط (من `PF_ADMIN_LOGIN` / `PF_ADMIN_PASSWORD`، وتغيير إجباري)؛ السوبر-أدمن يعيش في `system.db` ويُزرع في MT2. الدخول (Task 6) يشمل حقل slug المستأجر (MT3)، وكل store في Tasks 4–9 يأخذ مقبض قاعدة المستأجر من الجلسة، لا قاعدة عامة.

**Stage 1 checkpoint (parent, live browser):** open the original demo without login (it enters immediately) vs ours (must redirect to `/login`); log in, log out, then paste a direct page URL — ours must refuse. Record the result in the design doc's checkpoint table before Stage 2 starts.

---

## Stage 2 — Pricing engine (offset + digital)

### Task 10: Shared pricing pipeline

**Files:**
- Create: `internal/pricing/pricing.go`
- Test: `internal/pricing/pricing_test.go`

**Interfaces:**
- Produces: `type Line struct { Label string; Cost money.Piaster }`; `func Total(cost money.Piaster, profitPct int, discount money.Piaster, vatPct int) (afterProfit, net, vat, grand money.Piaster)` applying cost → profit → discount → VAT; discount is clamped to `[0, afterProfit]`; profitPct must be `>= 0` (error otherwise).

- [ ] **Step 1: Write the failing test**

```go
func TestTotalPipeline(t *testing.T) {
    after, net, vat, grand := pricing.Total(101000, 20, 12120, 14)
    if after != 121200 || net != 109080 || vat != 15271 || grand != 124351 {
        t.Fatalf("got %d %d %d %d", after, net, vat, grand)
    }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pricing/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement `Total` using `money.RoundHalfUp` for profit and VAT**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/pricing.go
git commit -m "feat: shared pricing pipeline cost-profit-discount-VAT"
```

### Task 11: Offset calculator (the critical bug lives here)

**Files:**
- Create: `internal/pricing/offset.go`
- Test: `internal/pricing/offset_test.go`

**Interfaces:**
- Produces: `type OffsetInput struct { Qty, PiecesPerSheet, WasteSheets, Colours int; PaperPrice, PlatePrice, ImpressionPrice money.Piaster; Finishing []FinishingService }`; `type FinishingService struct { Label string; Basis string; Rate money.Piaster }` where Basis is `per_piece`, `per_sheet`, `per_face`, or `flat`; `func OffsetCost(in OffsetInput) (OffsetBreakdown, error)` returning pulls, sheets, paper cost, print cost, finishing cost, total cost; errors on qty <= 0, piecesPerSheet <= 0, waste < 0, colours <= 0, any negative rate.

- [ ] **Step 1: Write the failing test (the audit's reference numbers, WITH finishing)**

```go
func TestOffsetReferenceWithFinishing(t *testing.T) {
    b, err := pricing.OffsetCost(pricing.OffsetInput{Qty: 1000, PiecesPerSheet: 8, WasteSheets: 5, Colours: 1, PaperPrice: 600, PlatePrice: 12000, ImpressionPrice: 11000, Finishing: []pricing.FinishingService{{Label: "قص", Basis: "per_piece", Rate: 5}, {Label: "سولفان", Basis: "per_sheet", Rate: 300}}})
    if err != nil { t.Fatal(err) }
    if b.Pulls != 125 || b.Sheets != 130 || b.PaperCost != 78000 || b.PrintCost != 23000 || b.FinishingCost != 44000 || b.TotalCost != 145000 {
        t.Fatalf("got %+v", b)
    }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pricing/ -run TestOffsetReferenceWithFinishing -v`
Expected: FAIL.

- [ ] **Step 3: Implement `OffsetCost` with `ceil(qty/pieces)`, sheets = pulls + waste, finishing summed into total cost BEFORE profit (this is the fix for B1)**

- [ ] **Step 4: Run test to verify it passes, plus the no-finishing case (total 101000)**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/offset.go
git commit -m "feat: offset calculator with finishing in total cost"
```

### Task 12: Digital calculator

**Files:**
- Create: `internal/pricing/digital.go`
- Test: `internal/pricing/digital_test.go`

**Interfaces:**
- Produces: `type DigitalInput struct { Qty int; ItemW, ItemH, PaperW, PaperH float64; Tiers []PriceTier; Finishing []FinishingService }`; `type PriceTier struct { MinSheets, MaxSheets int; PricePerSheet money.Piaster }`; `func Imposition(itemW, itemH, paperW, paperH float64) int` (floor fit, both orientations, returns 0 when nothing fits); `func DigitalCost(in DigitalInput) (DigitalBreakdown, error)` with sheets, tier price, pre-finishing total, finishing total, grand total, per-piece price.

- [ ] **Step 1: Write the failing test (audit numbers)**

```go
func TestDigitalReference(t *testing.T) {
    b, err := pricing.DigitalCost(pricing.DigitalInput{Qty: 500, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33, Tiers: []pricing.PriceTier{{MinSheets: 101, MaxSheets: 500, PricePerSheet: 1100}}, Finishing: []pricing.FinishingService{{Label: "سولفان مطفي", Basis: "per_sheet", Rate: 600}}})
    if err != nil { t.Fatal(err) }
    if b.PiecesPerSheet != 2 || b.Sheets != 250 || b.PreFinishing != 275000 || b.Total != 425000 || b.PerPiece != 850 {
        t.Fatalf("got %+v", b)
    }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pricing/ -run TestDigitalReference -v`
Expected: FAIL.

- [ ] **Step 3: Implement `Imposition` (try both rotations, take the max fit) and `DigitalCost` (tier lookup by sheet count, finishing added per sheet)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/digital.go
git commit -m "feat: digital calculator with imposition and tiers"
```

### Task 13: Auto-suggest pieces-per-sheet + warnings

**Files:**
- Modify: `internal/pricing/offset.go`, `internal/pricing/digital.go`
- Test: `internal/pricing/suggest_test.go`

**Interfaces:**
- Produces: `func SuggestPieces(itemW, itemH, paperW, paperH float64) int` (same fit as `Imposition`, 0 when unknown sizes); `func (b OffsetBreakdown) Warnings() []string` returning a warning when `PiecesPerSheet == 1` and the item would fit 4+ per sheet (the silent 1005-sheet trap from the audit).

- [ ] **Step 1: Write the failing test**

```go
func TestSuggestPiecesA4On70x100(t *testing.T) {
    if got := pricing.SuggestPieces(21, 29.7, 70, 100); got != 8 { t.Fatalf("got %d, want 8", got) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pricing/ -run TestSuggestPieces -v`
Expected: FAIL.

- [ ] **Step 3: Implement suggestion + warning**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing
git commit -m "feat: auto-suggest pieces per sheet with warning"
```

**Stage 2 checkpoint (parent, live browser):** run the audit's offset and digital inputs in both systems. Without finishing the totals must match exactly (1010/1212/1243.51 and 2750/4250). With finishing, the original stays at 1010/1212 (bug) and ours must show 1450/1740 — record the difference as the intended fix.

---

## Stage 3 — Work order + invoice + server-side draft

### Task 14: Catalog tables (papers, machines, finishing services)

**Files:**
- Create: `internal/db/migrations/003_catalog.sql`, `internal/store/catalog.go`
- Test: `internal/store/catalog_test.go`

**Interfaces:**
- Produces: tables `papers(id, public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets, UNIQUE(kind, gsm, width_mm, height_mm))`, `machines(id, public_id, name, plate_price, impression_price)`, `finishing_services(id, public_id, label, basis, rate)`; `func (s *Store) ListPapers(ctx) ([]Paper, error)`; duplicate paper insert returns a unique-constraint error (fix for B5).

> **دلتا 1A (MT7):** المخزون فرعي — جدول `branch_stock(paper_id, branch_id, qty, UNIQUE(paper_id, branch_id))` يحمل الكمية لكل (صنف، فرع)؛ و`stock_sheets` في `papers` يبقى إجماليًا للعرض فقط ولا يُستخدم للخصم. النقل بين فرعين: `func (s *Store) TransferStock(ctx, paperID, fromBranchID, toBranchID int64, qty int) error` — خصم من المصدر + إضافة للهدف داخل معاملة واحدة، ويرفض عند نقص رصيد المصدر؛ اختبار `TestTransferStockRefusesInsufficient` يثبت الرفض. كل صف مخزون يحمل `branch_id` (MT7).

- [ ] **Step 1: Write the failing test**

```go
func TestDuplicatePaperRejected(t *testing.T) {
    s := newTestStore(t)
    if err := s.AddPaper(ctx, store.Paper{Kind: "دوبلكس", GSM: 350, WidthMM: 700, HeightMM: 1000, PricePerSheet: 875}); err != nil { t.Fatal(err) }
    if err := s.AddPaper(ctx, store.Paper{Kind: "دوبلكس", GSM: 350, WidthMM: 700, HeightMM: 1000, PricePerSheet: 1250}); err == nil { t.Fatal("duplicate paper accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestDuplicatePaperRejected -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 003 + store methods; seed the 4 machines (GTO 52, Kord 64, SM74, SM102) with plate/impression prices from the seed file**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/003_catalog.sql internal/store/catalog.go
git commit -m "feat: catalog tables with unique paper constraint"
```

### Task 15: Invoice draft in the database (the cart)

**Files:**
- Create: `internal/db/migrations/004_invoices.sql`, `internal/store/invoices.go`
- Test: `internal/store/invoices_test.go`

**Interfaces:**
- Produces: tables `invoices(id, public_id, number, customer_id, status, created_by, created_at)`, `invoice_lines(id, invoice_id, label, qty, unit_price, line_total, pricing_json)`; `func (s *Store) CreateDraft(ctx, userID int64) (Invoice, error)`; `func (s *Store) AddLine(ctx, invoiceID int64, line LineInput) error` rejecting empty label, qty <= 0, unit price < 0 (fix for B3/B13); `func (s *Store) InvoiceTotals(ctx, invoiceID int64) (subtotal, vat, grand money.Piaster, err error)` recomputed from stored lines only.

- [ ] **Step 1: Write the failing test**

```go
func TestAddLineRejectsZeroQty(t *testing.T) {
    s := newTestStore(t)
    inv, _ := s.CreateDraft(ctx, 1)
    err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "", Qty: 0, UnitPrice: 4500})
    if err == nil { t.Fatal("empty label with qty 0 accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestAddLineRejectsZeroQty -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 004 + draft/invoice store with server-side validation and recomputation**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/004_invoices.sql internal/store/invoices.go
git commit -m "feat: invoice drafts stored server-side with validation"
```

> **دلتا 1A (MT7):** جدولا `invoices` و`invoice_lines` يحملان `branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id)`؛ الفاتورة تُنشأ في فرع منشئها، وحد الفواتير/شهر (MT4) يُحسب على مستوى المستأجر كاملًا لا الفرع. إنشاء الفاتورة يفحص `limits.CheckInvoicesMonth` أولًا.

### Task 16: Work-order page (offset + digital tabs)

**Files:**
- Create: `internal/handler/workorder.go`, `internal/templates/workorder.html`
- Test: `internal/handler/workorder_test.go`

**Interfaces:**
- Consumes: `pricing.OffsetCost`, `pricing.DigitalCost`, `store.AddLine`, CSRF middleware.
- Produces: `GET /work-orders/new` rendering the 11-tab shell (offset + digital functional now; other tabs show "قريبًا — تُبنى في المرحلة 4" and are disabled, not fake); `POST /work-orders/new/lines` adds a priced line to the draft and recomputes totals server-side; validation errors render inline in Egyptian Arabic.

- [ ] **Step 1: Write the failing test**

```go
func TestWorkOrderRejectsNegativeQty(t *testing.T) {
    // authenticated POST with qty=-100 -> 422, body contains "الكمية", draft still has 0 lines
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestWorkOrderRejectsNegativeQty -v`
Expected: FAIL.

- [ ] **Step 3: Implement the handler + template; show the pieces-per-sheet suggestion and warning from Task 13**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/workorder.go internal/templates/workorder.html
git commit -m "feat: work-order page with offset and digital tabs"
```

### Task 17: Invoice save/print view

**Files:**
- Create: `internal/handler/invoices.go`, `internal/templates/invoice.html`
- Test: `internal/handler/invoices_test.go`

**Interfaces:**
- Produces: `GET /invoices/{publicID}` (owner or the customer record's creator only — 403 otherwise); totals recomputed from lines; print-friendly view (no navigation, no external assets); `POST /invoices/{publicID}/finalise` locks the draft (status `finalised`) and writes an activity-log entry.

- [ ] **Step 1: Write the failing test**

```go
func TestInvoiceViewRequiresOwnership(t *testing.T) {
    // user B requests user A's invoice public ID -> 403; user A -> 200 with totals
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestInvoiceViewRequiresOwnership -v`
Expected: FAIL.

- [ ] **Step 3: Implement handler + template + finalise**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/invoices.go internal/templates/invoice.html
git commit -m "feat: invoice view and finalise with ownership check"
```

> **دلتا 1A (MT7):** عرض الفاتورة يفحص فرعها أيضًا — مستخدم فرع أ يطلب فاتورة فرع ب → 403 (نفس قاعدة MT7)، وحامل `branches.cross` يراها. اختبار `TestInvoiceViewRespectsBranch` يثبت ذلك.

**Stage 3 checkpoint (parent, live browser):** try qty 0, empty name, qty −100, profit −50% in both systems — the original accepts them (bug), ours must reject each with a clear message; press Enter in the discount field — ours must keep the draft.

---

## Stage 4 — The remaining nine pricing tabs

### Task 18: Outdoor/indoor + DTF pricing

**Files:**
- Create: `internal/pricing/outdoor.go` (in `internal/pricing/tabs.go` if smaller)
- Test: `internal/pricing/outdoor_test.go`

**Interfaces:**
- Produces: `func OutdoorCost(widthM, heightM float64, pricePerSqM money.Piaster, qty int) (money.Piaster, error)` — area × price × qty; errors on non-positive dimensions/qty/price. **Formula source:** [يحتاج تحققًا] — the audit records "per metre/area" only; confirm the exact basis at the Stage 4 checkpoint and update this task's test before marking it done.

- [ ] **Step 1: Write the failing test with the checkpoint-confirmed numbers (fill in at checkpoint time; until then the test asserts area maths only: 2m × 1m × 5000 قرش = 10000 قرش)**

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pricing/ -run TestOutdoor -v`
Expected: FAIL.

- [ ] **Step 3: Implement `OutdoorCost` feeding the shared `pricing.Total` pipeline**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/outdoor.go
git commit -m "feat: outdoor/indoor and DTF pricing"
```

### Task 19: Silkscreen, laser, carton

**Files:**
- Create: `internal/pricing/silkscreen.go`, `internal/pricing/laser.go`, `internal/pricing/carton.go`
- Test: `internal/pricing/tabs2_test.go`

**Interfaces:**
- Produces: `func SilkscreenCost(colours, qty int, pricePerColour money.Piaster) (money.Piaster, error)`; `func LaserCost(minutes float64, pricePerMinute money.Piaster, material string) (money.Piaster, error)` (materials: أكريليك، MDF، خشب، جلد، زجاج، معدن — unknown material is an error); `func CartonCost(qty int, unitPrice money.Piaster) (money.Piaster, error)`. All formulas [يحتاج تحققًا] beyond the audit's basis notes; confirm at checkpoint.

- [ ] **Step 1: Write the failing tests (one per function, basis-only numbers until checkpoint confirmation)**

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/pricing/ -run 'TestSilkscreen|TestLaser|TestCarton' -v`
Expected: FAIL.

- [ ] **Step 3: Implement the three functions through the shared pipeline**

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/silkscreen.go internal/pricing/laser.go internal/pricing/carton.go
git commit -m "feat: silkscreen, laser and carton pricing"
```

### Task 20: External work, direct-sale products, paper prints, NCR, books

**Files:**
- Create: `internal/pricing/external.go`, `internal/pricing/direct.go`, `internal/pricing/ncr.go`, `internal/pricing/books.go`
- Test: `internal/pricing/tabs3_test.go`

**Interfaces:**
- Produces: `func ExternalCost(cost money.Piaster, marginPct int) (money.Piaster, error)`; `func DirectSaleCost(qty int, tiers []PriceTier) (money.Piaster, error)` (tier by quantity, reusing `pricing.PriceTier`); `func NCRCost(copies, colours, qty int, unitPrice money.Piaster) (money.Piaster, error)`; `func BooksCost(pages, qty int, bindingPrice money.Piaster) (money.Piaster, error)`. Formulas [يحتاج تحققًا] — confirm at checkpoint.

- [ ] **Step 1: Write the failing tests (basis-only numbers until checkpoint confirmation)**

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/pricing/ -run 'TestExternal|TestDirectSale|TestNCR|TestBooks' -v`
Expected: FAIL.

- [ ] **Step 3: Implement the four functions through the shared pipeline**

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/external.go internal/pricing/direct.go internal/pricing/ncr.go internal/pricing/books.go
git commit -m "feat: external, direct-sale, NCR and books pricing"
```

### Task 21: Wire all 11 tabs into the work-order page

**Files:**
- Modify: `internal/handler/workorder.go`, `internal/templates/workorder.html`
- Test: `internal/handler/workorder_tabs_test.go`

**Interfaces:**
- Produces: all 11 tabs functional; each tab POSTs to its own line-add endpoint and returns the same draft totals; a tab whose formula is still [يحتاج تحققًا] after the checkpoint is disabled with a note, never silently wrong.

- [ ] **Step 1: Write the failing test**

```go
func TestAllTabsRender(t *testing.T) {
    // GET /work-orders/new -> 200; body contains each of the 11 tab labels
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestAllTabsRender -v`
Expected: FAIL (tabs 3–11 missing).

- [ ] **Step 3: Implement the tab handlers + template sections**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/workorder.go internal/templates/workorder.html
git commit -m "feat: all 11 pricing tabs wired into work orders"
```

**Stage 4 checkpoint (parent, live browser):** for each of the 9 new tabs, run the same inputs in the original and ours. Where the audit gave no formula, the owner dictates the formula from what the original shows — record it in the design doc, update the task tests, and only then mark the tab done.

---

## Stage 5 — Customers, suppliers, treasury, expenses

### Task 22: Customers store + search that actually filters

**Files:**
- Create: `internal/db/migrations/005_customers.sql`, `internal/store/customers.go`
- Test: `internal/store/customers_test.go`

**Interfaces:**
- Produces: tables `customers(id, public_id, name, phone, balance, created_at)`; `func (s *Store) SearchCustomers(ctx, q string, limit, offset int) ([]Customer, int, error)` filtering by name OR phone with `LIKE` and escaped `%`/`_`; empty `q` returns all, paginated.

- [ ] **Step 1: Write the failing test**

```go
func TestSearchCustomersFilters(t *testing.T) {
    s := newTestStore(t)
    s.AddCustomer(ctx, store.Customer{Name: "كافيه روستري", Phone: "01276543210"})
    s.AddCustomer(ctx, store.Customer{Name: "مطبعة الفجر", Phone: "01000000000"})
    got, n, err := s.SearchCustomers(ctx, "كافيه", 20, 0)
    if err != nil || n != 1 || got[0].Name != "كافيه روستري" { t.Fatalf("got %d %v %v", n, got, err) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestSearchCustomersFilters -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 005 + search with parameter binding and wildcard escaping**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/005_customers.sql internal/store/customers.go
git commit -m "feat: customers with real server-side search"
```

### Task 23: Customers pages + profile (IDOR-safe)

**Files:**
- Create: `internal/handler/customers.go`, `internal/templates/customers.html`, `internal/templates/customer_profile.html`
- Test: `internal/handler/customers_test.go`

**Interfaces:**
- Produces: `GET /customers?q=` (search term preserved in the input and the URL — fix for B2); `GET /customers/{publicID}` loading by public ID only, 404 for unknown IDs, 403 when the requester lacks the `customers.view` permission; delete is POST + CSRF + confirmation, and refuses customers with invoices/payments (same rule the original shows).

- [ ] **Step 1: Write the failing test**

```go
func TestCustomerProfileUnknownID404(t *testing.T) {
    // GET /customers/does-not-exist -> 404, body does not contain any customer data
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestCustomerProfileUnknownID404 -v`
Expected: FAIL.

- [ ] **Step 3: Implement list + profile handlers and templates**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/customers.go internal/templates/customers.html internal/templates/customer_profile.html
git commit -m "feat: customers list, search and IDOR-safe profile"
```

### Task 24: Suppliers + expenses

**Files:**
- Create: `internal/db/migrations/006_suppliers_expenses.sql`, `internal/store/suppliers.go`, `internal/store/expenses.go`, `internal/handler/suppliers.go`, `internal/handler/expenses.go`
- Test: `internal/store/suppliers_expenses_test.go`

**Interfaces:**
- Produces: tables `suppliers(id, public_id, name, phone, balance)` and `expenses(id, public_id, label, amount, wallet_id, spent_at, created_by)`; list pages with totals; expense create is POST + CSRF, amount > 0, wallet must exist and have sufficient balance (checked server-side in a transaction).

> **دلتا 1A (MT7):** المصروف يرث فرعه من محفظته (`wallet_id` → محفظة تحمل `branch_id`)؛ لا عمود `branch_id` مستقل على المصروفات.

- [ ] **Step 1: Write the failing test**

```go
func TestExpenseRejectsNegativeAmount(t *testing.T) {
    s := newTestStore(t)
    if err := s.AddExpense(ctx, store.Expense{Label: "كهرباء", Amount: -500}); err == nil { t.Fatal("negative expense accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestExpenseRejectsNegativeAmount -v`
Expected: FAIL.

- [ ] **Step 3: Implement migrations, stores, handlers, templates**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/006_suppliers_expenses.sql internal/store/suppliers.go internal/store/expenses.go internal/handler/suppliers.go internal/handler/expenses.go
git commit -m "feat: suppliers and expenses"
```

### Task 25: Treasury (wallets + movements)

**Files:**
- Create: `internal/db/migrations/007_treasury.sql`, `internal/store/treasury.go`, `internal/handler/treasury.go`
- Test: `internal/store/treasury_test.go`

**Interfaces:**
- Produces: tables `wallets(id, public_id, name, kind, opening_balance)`, `movements(id, wallet_id, kind, amount, label, created_at, created_by)`; `func (s *Store) WalletBalance(ctx, walletID int64) (money.Piaster, error)` computed as opening + in − out (never a stored balance column); movements list paginated 100/page; every invoice payment and expense writes a movement in the same transaction.

> **دلتا 1A (MT7):** `wallets` و`movements` يحملان `branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id)` — لكل فرع محفظة/محافظ خاصة به، وحركات فرع لا تظهر في فرع آخر إلا لحامل `branches.cross`.

- [ ] **Step 1: Write the failing test**

```go
func TestWalletBalanceComputed(t *testing.T) {
    s := newTestStore(t)
    w, _ := s.AddWallet(ctx, store.Wallet{Name: "نقدي", OpeningBalance: 100000})
    s.AddMovement(ctx, w.ID, store.Movement{Kind: "in", Amount: 50000})
    s.AddMovement(ctx, w.ID, store.Movement{Kind: "out", Amount: 20000})
    bal, _ := s.WalletBalance(ctx, w.ID)
    if bal != 130000 { t.Fatalf("got %d, want 130000", bal) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestWalletBalanceComputed -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 007 + store + handler + template**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/007_treasury.sql internal/store/treasury.go internal/handler/treasury.go
git commit -m "feat: treasury wallets with computed balances"
```

**Stage 5 checkpoint (parent, live browser):** search "كافيه" in both systems (original: 15 rows; ours: matches only); seed totals must match the audit (customers 60270, suppliers 33500, treasury 203752.77, expenses 30230).

---

## Stage 6 — Tracking, stages, employees, counters

### Task 26: Job stages + tracking list

**Files:**
- Create: `internal/db/migrations/008_tracking.sql`, `internal/store/tracking.go`, `internal/handler/tracking.go`
- Test: `internal/store/tracking_test.go`

**Interfaces:**
- Produces: tables `stages(id, name, colour, position, UNIQUE(position))`, `orders(id, public_id, invoice_id, stage_id, assignee_id, due_date, created_at)`; seed stages: جديد، تصميم، طباعة، تشطيب، جاهز للتسليم، تم التسليم; `func (s *Store) OverdueOrders(ctx, today time.Time) ([]Order, error)` (due_date < today and stage != delivered); tracking list with `?late=1` filter.

> **دلتا 1A (MT7/MT8):** جدول `orders` يحمل `branch_id INTEGER NOT NULL DEFAULT 1 REFERENCES branches(id)`؛ قائمة التتبع تطبّق `BranchScopeClause` (MT7) — مستخدم فرع أ لا يرى أوامر فرع ب، واختبار `TestBranchUserCannotSeeOtherBranchOrders` من MT7 يُعاد تشغيله هنا على جدول الأوامر الحقيقي (بدل الجدول المصغّر في MT7). كما ينفّذ الـ store واجهة `workshop.OrderStageStore` (MT8: `GetOrderStage`/`SetStage`) على جدول `orders` الحقيقي، وتُربط نقطة نهاية `POST /work-orders/{publicID}/stage` به هنا؛ عرض الورشة يُقدَّم من قائمة التتبع هذه بلا أي حقول تسعير.

- [ ] **Step 1: Write the failing test**

```go
func TestOverdueFilter(t *testing.T) {
    // seed 2 orders due 2026-12-05 and 1 due 2026-12-15; OverdueOrders(2026-12-10) returns exactly the 2
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestOverdueFilter -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 008 + store + handler + template; stage rename/reorder/colour via POST + CSRF**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/008_tracking.sql internal/store/tracking.go internal/handler/tracking.go
git commit -m "feat: job stages and tracking with overdue filter"
```

### Task 27: Employees + payroll settings + attendance import stub

**Files:**
- Create: `internal/db/migrations/009_employees.sql`, `internal/store/employees.go`, `internal/handler/employees.go`
- Test: `internal/store/employees_test.go`

**Interfaces:**
- Produces: tables `employees(id, public_id, name, salary, work_start, work_end, friday_off, overtime_x1_5, grace_minutes)`; `func HourlyRate(salary money.Piaster) money.Piaster` = salary ÷ 30 ÷ 8 (audit: 700000 ÷ 30 ÷ 8 = 2917 قرش); employee performance computed from assigned orders (fix for B9) — `func (s *Store) EmployeeOrderCounts(ctx) (map[int64]int, error)`; attendance Excel upload is a POST endpoint that validates the file (see Stage 8 upload rules) and is otherwise a stub returning "قريبًا" until the format is confirmed at checkpoint.

- [ ] **Step 1: Write the failing test**

```go
func TestHourlyRate(t *testing.T) {
    if got := store.HourlyRate(700000); got != 2917 { t.Fatalf("got %d, want 2917", got) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestHourlyRate -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 009 + store + handler + template**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/009_employees.sql internal/store/employees.go internal/handler/employees.go
git commit -m "feat: employees, payroll settings and performance counts"
```

### Task 28: Machine counters (the page that was unusable)

**Files:**
- Create: `internal/db/migrations/010_counters.sql`, `internal/store/counters.go`, `internal/handler/counters.go`
- Test: `internal/store/counters_test.go`

**Interfaces:**
- Produces: tables `machine_counters(id, machine_id, recorded_at, counter_value, waste_sheets, recorded_by)`; `func (s *Store) Machines(ctx) ([]Machine, error)` reused from the catalog — the dropdown is populated from the same 4 machines, never empty when machines exist; `POST /counters` validates machine exists, counter is monotonic non-decreasing per machine, waste >= 0.

- [ ] **Step 1: Write the failing test**

```go
func TestCounterRejectsDecreasingValue(t *testing.T) {
    s := newTestStore(t)
    m := s.SeedMachine(ctx, "SM102")
    s.RecordCounter(ctx, m.ID, 1000, 5)
    if err := s.RecordCounter(ctx, m.ID, 999, 0); err == nil { t.Fatal("decreasing counter accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestCounterRejectsDecreasingValue -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 010 + store + handler + template (fix for B4)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/010_counters.sql internal/store/counters.go internal/handler/counters.go
git commit -m "feat: machine counters bound to catalog machines"
```

### Task L1: SSE hub + endpoint (live event stream)

**Added 2026-12-11 by owner order (live updates, ADR-8 in the design doc). Runs in Stage 6, after Task 26.**

**Files:**
- Create: `internal/live/live.go`, `internal/handler/events.go`
- Test: `internal/live/live_test.go`, `internal/handler/events_test.go`

**Interfaces:**
- Produces: `type Hub struct { mu sync.Mutex; subs map[string]map[chan Event]struct{} }` (key = `tenant_slug + "\x00" + order_public_id`; a second key form `tenant_slug + "\x00*"` for the tenant tracking feed); `func NewHub() *Hub`; `func (h *Hub) Subscribe(tenantSlug, orderPublicID string) (chan Event, func())`; `func (h *Hub) Publish(tenantSlug string, ev Event)` (non-blocking send — a slow subscriber never blocks a stage transition; its channel is dropped); `type Event struct { OrderPublicID, Stage, At string; ByUser int64 }`; `GET /events?order=<public_id>` (session auth; the tenant slug comes from the session only; unknown order or cross-tenant order → 404 generic; writes `Content-Type: text/event-stream`, `Cache-Control: no-cache`, heartbeat comment every 30s). No external dependency, no WebSocket.

- [ ] **Step 1: Write the failing test** — two subscribers on the same order both receive the published event; a subscriber on another tenant's order receives nothing; publishing to a channel with no subscribers does not block.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/live/ -v`, expected FAIL).
- [ ] **Step 3: Implement the hub + endpoint (auth + tenant scoping + heartbeat).**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/live/ ./internal/handler/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: SSE hub and events endpoint"`).

### Task L2: Publish on stage transition + live status fragments in all views

**Added 2026-12-11 by owner order (live updates, ADR-8). Runs in Stage 6, after Task L1 and Task 26.**

**Files:**
- Modify: `internal/handler/workshop.go` (TransitionHandler publishes), `internal/templates/tracking.html`, `internal/templates/workshop.html`, `internal/templates/designer.html`, `internal/templates/dashboard.html` (management view fragment)
- Test: `internal/handler/workshop_test.go` (transition publishes), `internal/handler/events_test.go` (end-to-end: transition → subscriber receives)

**Interfaces:**
- Produces: `TransitionHandler` (MT8/Task 26) calls `hub.Publish` after a successful `SetStage` — inside the same handler, so no transition can happen without its event; every order-status row in tracking / workshop / designer / management views carries `data-order-id="<public_id>"` and a tiny vanilla `EventSource` client (no library) that re-renders that row's stage cell in place on receiving its event; if `EventSource` is unavailable in the browser, the same fragment refreshes by polling every 15s (fallback only, same fragment endpoint `GET /orders/{publicID}/status-fragment`).

- [ ] **Step 1: Write the failing test** — POST stage transition (workshop role, fake store) → a subscriber on that order's channel receives an event with the new stage; a subscriber on a different order receives nothing.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/handler/ -run 'TestStageTransitionPublishes' -v`, expected FAIL).
- [ ] **Step 3: Implement publish-in-handler + `data-order-id` fragments + EventSource client + 15s polling fallback.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/handler/ ./internal/live/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: live stage updates in tracking, workshop, designer and management views"`).

**Stage 6 checkpoint (parent, live browser):** overdue filter 16→5 in both; counters page — original dropdown empty, ours lists the 4 machines and completes one matching; employee performance counts must be non-zero for assigned employees; **live check: open the tracking list in one tab and the workshop view in another, move an order one stage in the workshop tab — the tracking tab's row must update without any manual refresh; repeat with the designer view for a تصميم → طباعة move.**

---

## Stage 7 — Quotations, reports, activity log, users/permissions

### Task 29: Quotations with computed status

**Files:**
- Create: `internal/db/migrations/011_quotations.sql`, `internal/store/quotations.go`, `internal/handler/quotations.go`
- Test: `internal/store/quotations_test.go`

**Interfaces:**
- Produces: tables `quotations(id, public_id, number, customer_id, total, valid_until, status, created_at)` where status is stored as `saved`/`converted` only and `IsExpired(today)` / `OpenCount` are computed: open = status `saved` AND valid_until >= today (fix for B7); list filter `?status=open|converted|expired`; delete requires manager authorisation (POST + CSRF + manager password re-check server-side).

- [ ] **Step 1: Write the failing test**

```go
func TestOpenCountExcludesExpired(t *testing.T) {
    s := newTestStore(t)
    // 1 valid until 2026-12-20, 1 expired 2026-12-01, both status saved
    if n := s.OpenQuotationCount(ctx, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)); n != 1 { t.Fatalf("got %d, want 1", n) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestOpenCountExcludesExpired -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 011 + store + handler + template**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/011_quotations.sql internal/store/quotations.go internal/handler/quotations.go
git commit -m "feat: quotations with computed open/expired status"
```

### Task 30: Reports (equal-period comparison)

**Files:**
- Create: `internal/store/reports.go`, `internal/handler/reports.go`, `internal/templates/reports.html`
- Test: `internal/store/reports_test.go`

**Interfaces:**
- Produces: `func (s *Store) MonthlySummary(ctx, from, to time.Time) (Summary, error)` with sales, cost, profit, expenses, collections broken into named components (fix for B8 — every component listed); `func ComparisonPeriod(from, to time.Time) (time.Time, time.Time)` returning the previous period with the SAME number of days (fix for B6); average order, wallet reconciliation per wallet.

- [ ] **Step 1: Write the failing test**

```go
func TestComparisonPeriodEqualDays(t *testing.T) {
    from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
    pf, pt := store.ComparisonPeriod(from, to)
    if pt.Sub(pf) != to.Sub(from) { t.Fatalf("comparison length %v != %v", pt.Sub(pf), to.Sub(from)) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestComparisonPeriodEqualDays -v`
Expected: FAIL.

- [ ] **Step 3: Implement reports store + handler + template with charts as server-rendered tables/bars (no external JS)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store/reports.go internal/handler/reports.go internal/templates/reports.html
git commit -m "feat: reports with equal-period comparison"
```

### Task 31: Activity log

**Files:**
- Create: `internal/db/migrations/012_activity.sql`, `internal/store/activity.go`, `internal/handler/activity.go`
- Test: `internal/store/activity_test.go`

**Interfaces:**
- Produces: table `activity_log(id, user_id, action, table_name, record_public_id, created_at)`; `func (s *Store) Log(ctx, userID int64, action, table, recordID string) error` called by every state-changing handler; list with filters (from/to, user, action, table, q) that actually filter server-side; pagination 50/page.

- [ ] **Step 1: Write the failing test**

```go
func TestActivityFilterByAction(t *testing.T) {
    s := newTestStore(t)
    s.Log(ctx, 1, "create", "invoices", "x"); s.Log(ctx, 1, "delete", "customers", "y")
    rows, _, _ := s.ListActivity(ctx, store.ActivityFilter{Action: "delete"})
    if len(rows) != 1 || rows[0].Action != "delete" { t.Fatalf("got %+v", rows) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestActivityFilterByAction -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 012 + store + handler + template; wire `Log` into invoice/customer/treasury handlers**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/012_activity.sql internal/store/activity.go internal/handler/activity.go
git commit -m "feat: activity log with working filters"
```

### Task 32: Users + server-enforced permissions

**Files:**
- Create: `internal/db/migrations/013_permissions.sql`, `internal/store/users.go`, `internal/handler/users.go`
- Test: `internal/handler/users_test.go`

**Interfaces:**
- Produces: tables `permissions(user_id, screen, operation, allowed)`; seed: the 16 screens + 30 operations from the audit; `POST /users/{publicID}/permissions` (admin only, CSRF) persists changes; `GET /users` itself requires the `users.view` permission — turning it off then requesting the page returns 403 (fix for the audit's High finding); roles: owner (all), admin, employee (subset, seeded).

- [ ] **Step 1: Write the failing test**

```go
func TestRevokedPermissionBlocksPage(t *testing.T) {
    // employee with users.view revoked requests GET /users -> 403
    // same user requests GET /customers -> 200
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestRevokedPermissionBlocksPage -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 013 + store + handler + template with the 16 screen switches + 30 operation switches**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/013_permissions.sql internal/store/users.go internal/handler/users.go
git commit -m "feat: users and server-enforced permissions"
```

### Task 33: Fixed assets + external-work costs (empty states)

**Files:**
- Create: `internal/db/migrations/014_assets.sql`, `internal/handler/assets.go`, `internal/handler/costs.go`
- Test: `internal/handler/assets_test.go`

**Interfaces:**
- Produces: table `fixed_assets(id, public_id, name, value, acquired_at)`; list pages rendering the clean empty state (0.00 KPIs, "لا توجد أصول مسجلة") when empty — matching the original's correct empty states; external-work costs page listing manual invoice lines for the selected period, empty message when none.

- [ ] **Step 1: Write the failing test**

```go
func TestAssetsEmptyState(t *testing.T) {
    // GET /assets as authenticated user -> 200, body contains "لا توجد أصول" and "0.00"
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestAssetsEmptyState -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 014 + handlers + templates**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/014_assets.sql internal/handler/assets.go internal/handler/costs.go
git commit -m "feat: fixed assets and external-work costs pages"
```

**Stage 7 checkpoint (parent, live browser):** open quotations in both — original counts 6 open despite 5 expired, ours counts only the genuinely open; reports comparison periods must be equal-length in ours; revoke `users.view` in ours and confirm the page is blocked (in the original the switch does nothing).

---

## Stage 8 — Uploads + print/export

### Task 34: Upload handling (allowlist + SVG sanitising)

**Files:**
- Create: `internal/upload/upload.go`
- Test: `internal/upload/upload_test.go`

**Interfaces:**
- Produces: `func Validate(r io.Reader, filename string, maxBytes int64) (ext string, err error)` — allowlist: `.svg`, `.pdf`, `.ai`, `.jpg`, `.jpeg`, `.png`; magic-byte check (SVG must start with `<svg`, PDF with `%PDF`, JPEG with `FFD8`, PNG with `89 50 4E 47`); `func SanitizeSVG(data []byte) ([]byte, error)` rejecting any `<script`, `on*=`, `href="javascript:`, `<foreignObject`, `<iframe`; `func Store(dir string, data []byte, ext string) (string, error)` writing under `data/uploads/` with a random 16-byte hex name (never the user-supplied name, never under the web root).

- [ ] **Step 1: Write the failing test**

```go
func TestSVGWithScriptRejected(t *testing.T) {
    _, err := upload.SanitizeSVG([]byte(`<svg onload="alert(1)"><script>alert(2)</script></svg>`))
    if err == nil { t.Fatal("malicious SVG accepted") }
    if _, err := upload.Validate(strings.NewReader("MZ..."), "evil.php", 10<<20); err == nil { t.Fatal(".php accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/upload/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement validation + sanitiser + storage**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/upload/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/upload
git commit -m "feat: upload allowlist and SVG sanitiser"
```

### Task 35: Die-cut form + product photo upload endpoints

**Files:**
- Create: `internal/handler/uploads.go`
- Test: `internal/handler/uploads_test.go`

**Interfaces:**
- Consumes: `upload.Validate/SanitizeSVG/Store` from Task 34.
- Produces: `POST /work-orders/{publicID}/die-cut` (multipart, max 10MB, authenticated, CSRF, permission `workorders.edit`); stored file linked to the invoice; `GET /uploads/{name}` serves only to authenticated users with the right permission, with `Content-Disposition: attachment` and `X-Content-Type-Options: nosniff`, never executed.

- [ ] **Step 1: Write the failing test**

```go
func TestUploadPHPRejected(t *testing.T) {
    // authenticated multipart POST with a .php file -> 400, no file written under data/uploads/
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestUploadPHPRejected -v`
Expected: FAIL.

- [ ] **Step 3: Implement the endpoints + serving handler**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/uploads.go
git commit -m "feat: die-cut and photo upload endpoints"
```

### Task 36: Print + export (invoice PDF-ready view, CSV export)

**Files:**
- Create: `internal/handler/export.go`, `internal/templates/invoice_print.html`
- Test: `internal/handler/export_test.go`

**Interfaces:**
- Produces: `GET /invoices/{publicID}/print` (print CSS, no nav); `GET /reports/export.csv?from=&to=` (CSV of the monthly summary, authenticated, permission `reports.view`); CSV values quoted with `encoding/csv`, amounts in piasters formatted as `1234.51`.

- [ ] **Step 1: Write the failing test**

```go
func TestExportCSVRequiresAuth(t *testing.T) {
    // GET /reports/export.csv without cookie -> 302; with cookie -> 200, Content-Type text/csv, first line is the header
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestExportCSVRequiresAuth -v`
Expected: FAIL.

- [ ] **Step 3: Implement print view + CSV export**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/export.go internal/templates/invoice_print.html
git commit -m "feat: invoice print view and reports CSV export"
```

**Stage 8 checkpoint (parent, live browser):** upload an SVG with a script and a renamed `.php` file in both systems — ours must reject/sanitise; print an invoice from both and compare the numbers.

---

## Stage 9 — Hardening, seed parity, full comparison

### Task 37: Seed data matching the audit figures

**Files:**
- Create: `internal/seed/demo.go`
- Test: `internal/seed/demo_test.go`

**Interfaces:**
- Produces: `func SeedDemo(db *sql.DB) error` (idempotent, refuses to run on a non-empty DB) creating: 15 customers totalling 6027000 قرش debt, 4 suppliers totalling 3350000, 5 wallets totalling 20375277, 11 December expenses totalling 3023000, 6 quotations totalling 734700, 4 employees, 16 orders, 77 activity rows; `TestSeedTotals` asserts each total exactly.

- [ ] **Step 1: Write the failing test**

```go
func TestSeedTotals(t *testing.T) {
    db := openTemp(t)
    if err := seed.SeedDemo(db); err != nil { t.Fatal(err) }
    // assert: customer debt sum 6027000, supplier 3350000, wallets 20375277, expenses 3023000, quotations 734700
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/seed/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement `SeedDemo` with the audit's figures (names/phones from the reports where given, e.g. كافيه روستري 01276543210 balance 2986420 قرش; other rows use clearly fake data)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/seed/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/seed/demo.go
git commit -m "feat: demo seed matching audit figures"
```

### Task 38: Security hardening pass (headers, robots, error pages, rate limits)

**Files:**
- Modify: `internal/middleware/middleware.go`, `cmd/server/main.go`
- Create: `static/robots.txt`, `internal/templates/error.html`
- Test: `internal/middleware/hardening_test.go`

**Interfaces:**
- Produces: `GET /robots.txt` with `User-agent: *` + `Disallow: /` for the demo build (configurable via env for a public marketing site — default deny); generic 404/500 pages with no stack trace, no paths, no versions; login rate limit from Task 6 verified end-to-end; `go vet ./...` and `gofmt -l` clean.

- [ ] **Step 1: Write the failing test**

```go
func TestErrorPageLeaksNothing(t *testing.T) {
    // GET /no-such-page -> 404; body must not contain "panic", "stack", "/home/", "go1."
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/middleware/ -run TestErrorPageLeaksNothing -v`
Expected: FAIL.

- [ ] **Step 3: Implement robots, error pages, and the hardening checks**

- [ ] **Step 4: Run test to verify it passes; run `gofmt -l .` (expect no output) and `go vet ./...` (expect clean)**

Run: `go test ./... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/middleware static/robots.txt internal/templates/error.html cmd/server
git commit -m "feat: hardening pass - robots, generic errors, vet clean"
```

### Task 39: Full regression suite + comparison checklist

**Files:**
- Create: `docs/superpowers/plans/2026-12-11-printflow-go-checklist.md` (filled by the parent in the browser)
- Test: `go test ./...` (full suite) + `go test -race ./...`

**Interfaces:**
- Produces: a filled checkpoint record for all 9 stages (each with: date, browser used, inputs tried, match/differ verdict, notes); the full test suite green including `-race`; README with run instructions (`go run ./cmd/server`, seed command, default port, backup = copy `data/app.db`).

- [ ] **Step 1: Write the checklist file with one section per stage and its acceptance numbers from the spec**

- [ ] **Step 2: Run the full suite**

Run: `go test -race ./...`
Expected: PASS, no data races.

- [ ] **Step 3: Fix any failures found; re-run until green**

- [ ] **Step 4: Hand the checklist to the parent for the final browser pass; record the results**

- [ ] **Step 5: Commit**

```bash
git add docs README.md
git commit -m "docs: full regression checklist and README"
```

**Stage 9 checkpoint (parent, live browser):** a full walk of all 15 pages in both systems with the checklist; a light re-run of the security tests (reflected XSS, SQLi, IDOR, CSRF, upload) against ours; no P0 open before the owner signs off.

---

## Stage 10 — Best-practice features (Tasks F1–F10, P1 only)

**Added 2026-12-11 by owner standing instruction (GitHub-first feature research — see design doc section "مميزات لم يذكرها المالك"). Runs AFTER Stage 9. No Stage 10 code until the parent confirms after Stage 1A. Same discipline as every stage: TDD (failing test first), one implementer + one reviewer per task, `gofmt` + `go vet` clean before every commit, browser checkpoint at the end (parent, live browser). The Stage 9 hardening checklist (light XSS/SQLi/IDOR/CSRF/upload re-run, no P0 open) is re-executed as part of Stage 10's exit criteria — Stage 10 adds new surface (portal links, notifications, uploads), so the Stage 9 sign-off does not carry forward unexamined. Total tasks become 59 (47 + 9 Stage 10 tasks + L1/L2/F10 live-updates tasks); the Self-Review below predates Stages 10 and the live-updates delta.**

### Task F1: Customer portal (signed no-login link)

**Files:**
- Create: `internal/portal/portal.go`, `internal/handler/portal.go`, `internal/templates/portal.html`
- Test: `internal/portal/portal_test.go`, `internal/handler/portal_test.go`

**Interfaces:**
- Produces: per-customer signed token (32 random bytes, hex, stored hashed, `expires_at` 30 days, single-purpose `portal`); `GET /p/{token}` renders that customer's quotes (approve), proofs, invoices (pay status), and jobs in production — nothing else, no other customer; token verification is constant-time; a used/revoked/expired token gets a generic 404. Portal template receives no prices of other customers and no admin data.

- [ ] **Step 1: Write the failing test** — token for customer A renders A's invoice; token for A requesting B's invoice id returns 404; expired token returns 404.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/portal/ -v`, expected FAIL).
- [ ] **Step 3: Implement token issue/verify + handler + template.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/portal/ ./internal/handler/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git add internal/portal internal/handler/portal.go internal/templates/portal.html`, `git commit -m "feat: signed customer portal links"`).

### Task F2: Proof approval workflow

**Files:**
- Create: `internal/db/migrations/tenant/016_proofs.sql`, `internal/store/proofs.go`
- Test: `internal/store/proofs_test.go`

**Interfaces:**
- Produces: table `proofs(id, public_id, order_id, version, file_path, status, customer_note, created_at)`; `func (s *Store) SubmitProof(ctx, orderID, filePath) (Proof, error)` (version = max+1); `func (s *Store) DecideProof(ctx, proofID, approved bool, note string) error` — approval advances the order stage AND recomputes its due date from the approval date + the order's turnaround days; rejection keeps the stage and records the note; work-ticket render refuses to print when no proof is approved (`ErrNoApprovedProof`, hard block, not a warning).

- [ ] **Step 1: Write the failing test** — approve proof v2 → order stage advances and due date moves; render ticket with no approved proof → error.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/store/ -run 'TestProof' -v`, expected FAIL).
- [ ] **Step 3: Implement migration 016 + store methods + due-date recompute.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/store/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: versioned proof approval with due-date recompute"`).

### Task F3: Order-status notifications (WhatsApp via existing gateway + email) + follow-ups

**Files:**
- Create: `internal/notify/notify.go`, `internal/store/followups.go`
- Test: `internal/notify/notify_test.go`, `internal/store/followups_test.go`

**Interfaces:**
- Produces: `type Notifier interface { Send(ctx, to, template, params) error }` (WhatsApp implementation calls the owner's existing Gowa gateway — no new provider, no credentials in code; a `LogNotifier` records messages in tests); notification on stage change to "جاهز للتسليم" and on invoice issue; `func (s *Store) FollowUps(ctx) ([]FollowUp, error)` — quiet quotes (no activity 7 days) and unchased invoices (overdue, no reminder sent) ranked by value descending. No message is ever sent from a test (fake notifier only).

- [ ] **Step 1: Write the failing test** — stage change enqueues exactly one "جاهز للتسليم" message to the fake notifier; `FollowUps` returns the highest-value quiet quote first.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/notify/ ./internal/store/ -run 'TestNotify|TestFollowUps' -v`, expected FAIL).
- [ ] **Step 3: Implement the interface + WhatsApp sender (gateway URL from env) + follow-up query.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/notify/ ./internal/store/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: order notifications and value-ranked follow-ups"`).

### Task F4: Partial payments + aging buckets + customer statements

**Files:**
- Create: `internal/db/migrations/tenant/017_payments.sql`, `internal/store/payments.go`
- Test: `internal/store/payments_test.go`

**Interfaces:**
- Produces: table `payments(id, public_id, invoice_id, branch_id, amount, method, paid_at)`; `func (s *Store) RecordPayment(ctx, invoiceID, amount money.Piaster) (balance money.Piaster, err error)` — amount > 0 and ≤ remaining balance (overpayment rejected); invoice balance = total − SUM(payments); `func (s *Store) AgingBuckets(ctx) (current, d30, d60, d90plus money.Piaster, err error)` by invoice due date; `func (s *Store) Statement(ctx, customerID) ([]StatementLine, error)` — chronological invoice/payment lines with running balance.

- [ ] **Step 1: Write the failing test** — pay 500 of 124351 → balance 123851; overpay → error; aging buckets sum to total receivables.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/store/ -run 'TestPayment|TestAging' -v`, expected FAIL).
- [ ] **Step 3: Implement migration 017 + store methods.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/store/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: partial payments, aging buckets, statements"`).

### Task F5: Purchase orders with partial receiving

**Files:**
- Create: `internal/db/migrations/tenant/018_purchase_orders.sql`, `internal/store/purchase_orders.go`
- Test: `internal/store/purchase_orders_test.go`

**Interfaces:**
- Produces: tables `purchase_orders(id, public_id, supplier_id, branch_id, status, created_at)`, `purchase_order_lines(id, po_id, paper_id, qty_ordered, qty_received)`; `func (s *Store) ReceivePO(ctx, poID, lineID, qty int) error` — partial receiving allowed, cumulative received never exceeds ordered, PO status becomes `received` only when all lines are fully received; supplier confirmation reference recorded per PO.

- [ ] **Step 1: Write the failing test** — receive 30 of 100 → line 30/100, PO still `partial`; receive 80 more → error (exceeds ordered).
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/store/ -run 'TestPurchaseOrder' -v`, expected FAIL).
- [ ] **Step 3: Implement migration 018 + store methods.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/store/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: purchase orders with partial receiving"`).

### Task F6: Backup/restore + full export (CSV/JSON)

**Files:**
- Create: `internal/handler/backup.go`, `internal/export/export.go`
- Test: `internal/export/export_test.go`

**Interfaces:**
- Produces: `GET /admin/backup` (super-admin or tenant admin, own tenant only) downloads a ZIP of the tenant's `app.db` + `uploads/`; `POST /admin/restore` accepts a ZIP produced by backup (validates the SQLite header and the schema version before replacing anything; restore of another tenant's file is rejected by slug check); `GET /export/customers.csv`, `/export/invoices.csv`, `/export/all.json` — business records only, never credentials or session rows, with the omitted-fields list stated in the JSON export itself (same rule as printshopcrm's export).

- [ ] **Step 1: Write the failing test** — export JSON contains no `password_hash`; restore with a foreign tenant's backup → error, live data untouched.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/export/ -v`, expected FAIL).
- [ ] **Step 3: Implement export + backup/restore handlers.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/export/ ./internal/handler/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: backup/restore and business-record export"`).

### Task F7: VAT tax report per period

**Files:**
- Create: `internal/store/tax_report.go`
- Test: `internal/store/tax_report_test.go`

**Interfaces:**
- Produces: `func (s *Store) VATReport(ctx, from, to time.Time) (output, input, net money.Piaster, err error)` — output VAT = SUM(vat) on invoices in the period, input VAT = SUM(vat) on recorded supplier invoices/expenses flagged VAT-bearing in the period, net = output − input; periods are equal-length comparable (same rule as B6 fix in Task 30); report renders as a page + CSV.

- [ ] **Step 1: Write the failing test** — seeded invoices with known VAT → output matches the hand-computed sum; empty period → zeros, not an error.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/store/ -run TestVATReport -v`, expected FAIL).
- [ ] **Step 3: Implement the report.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/store/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: VAT tax report per period"`).

### Task F8: Shipment/delivery tracking

**Files:**
- Create: `internal/db/migrations/tenant/019_shipments.sql`, `internal/store/shipments.go`
- Test: `internal/store/shipments_test.go`

**Interfaces:**
- Produces: table `shipments(id, public_id, order_id, branch_id, method, tracking_no, status, handed_to, created_at)` where method is `pickup` or `delivery`; `func (s *Store) AddShipment(ctx, orderID, method, trackingNo, handedTo string) (Shipment, error)`; `func (s *Store) CorrectShipment(ctx, shipmentID, status string, byUser int64) error` — corrections are auditable (old status kept in `shipment_events`); a tracking-number change never silently moves the job stage and never sends a message on its own.

- [ ] **Step 1: Write the failing test** — add a delivery shipment with tracking no → listed on the order; correct its status → old status present in events, order stage unchanged.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/store/ -run 'TestShipment' -v`, expected FAIL).
- [ ] **Step 3: Implement migration 019 + store methods.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/store/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: shipment and delivery tracking"`).

### Task F9: Barcode/QR job tracking

**Files:**
- Create: `internal/barcode/barcode.go`, `internal/handler/barcode.go`
- Test: `internal/barcode/barcode_test.go`

**Interfaces:**
- Produces: `func ScanCode(publicID string) (kind string, id string, ok bool)` — parses `JOB-<24-hex>` (Code 128 content) and `PAY-<24-hex>` (scan-to-pay QR on invoices); `POST /scan` (workshop role) records a floor-scan event with server timestamp; measured labour minutes from scan events feed the costing input (a `LabourMinutes(orderID)` query, not an automatic price change — pricing stays server-computed, scans are measurements); invoice PDF/HTML carries a `PAY-` QR (rendered as text + QR image only when a QR library is vendored — if none is available, the code string is printed and the QR image is a documented follow-up, not a silent omission).

- [ ] **Step 1: Write the failing test** — `ScanCode("JOB-<valid>")` → kind `job`; garbage input → not ok; two scans 45 minutes apart → `LabourMinutes` = 45.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/barcode/ -v`, expected FAIL).
- [ ] **Step 3: Implement scan parsing + event recording + labour query + invoice code.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/barcode/ ./internal/handler/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: barcode/QR job tracking with measured labour"`).

### Task F10: Live portal status (SSE scoped to the customer token)

**Added 2026-12-11 by owner order (live updates, ADR-8). Runs in Stage 10, after Task F1.**

**Files:**
- Modify: `internal/handler/portal.go`, `internal/templates/portal.html`
- Test: `internal/handler/portal_test.go`

**Interfaces:**
- Produces: the portal page (`GET /p/{token}`, Task F1) subscribes to the same SSE stream (`GET /events?order=<public_id>&portal_token=<token>`) scoped to that customer's order token only — the subscriber receives events for that customer's orders and nothing else; the portal's order-status row re-renders in place on each event (same `data-order-id` fragment + vanilla `EventSource` client as L2, same 15s polling fallback); a tampered or foreign token gets no events and a generic 404.

- [ ] **Step 1: Write the failing test** — portal subscriber with customer A's token receives A's order event; the same subscriber receives nothing when B's order transitions; a tampered token receives nothing.
- [ ] **Step 2: Run test to verify it fails** (`go test ./internal/handler/ -run 'TestPortalLive' -v`, expected FAIL).
- [ ] **Step 3: Implement token-scoped portal subscription + live fragment.**
- [ ] **Step 4: Run test to verify it passes** (`go test ./internal/handler/ ./internal/live/ -v`, expected PASS).
- [ ] **Step 5: Commit** (`git commit -m "feat: live status in customer portal"`).

**Stage 10 checkpoint (parent, live browser):** open a portal link as the customer (approve a quote, view a job) and as a stranger with a tampered token (must get 404); approve a proof and confirm the due date moves; pay an invoice partially and confirm the balance and aging buckets; create a PO, receive it partially, and confirm the status; download a backup and the JSON export and confirm no credential fields; open the VAT report for a known period and confirm the sums; add a shipment and confirm the order stage did not move; scan a job code and confirm the labour minutes appear; **live portal check: with the portal open, move that order one stage from the workshop view — the portal's status must update without any manual refresh.** Then re-run the Stage 9 security checklist before sign-off.

---

## Self-Review (against the spec)

- **Spec coverage:** all 8 acceptance criteria have owning tasks — (1) Tasks 6–8, 32; (2) Tasks 10–11; (3) Tasks 12; (4) Tasks 22–23, 15–16; (5) Task 32; (6) Tasks 23, 34–35; (7) stage checkpoints after every stage; (8) MT1–MT8 (tenant isolation + all eight limits + branch scoping + workshop/management split). Every bug B1–B13 maps to a task (B1→11, B2→22–23, B3→15–16, B4→28, B5→14, B6→30, B7→29, B8→30, B9→27, B10→9/33, B11→ADR-6, B12→15, B13→10/15–16).
- **Step scan:** each step lets the implementer write exactly one thing — a named test with assertions, a named function with its signature, or a command with expected output. No "handle edge cases" lines remain.
- **Type consistency:** `money.Piaster` (int64) is used everywhere money appears; `public_id` (string) is the only identifier in URLs; `pricing.Total` is the single pipeline all tabs feed; store methods take `ctx` first.
- **Review Focus:** each of the five focus lines has a pinning test — negative inputs (Tasks 10, 15, 16, 24), finishing-in-total (Task 11), revoked permission (Task 32), malicious SVG (Tasks 34–35), Enter wiping the draft (Task 15, draft in DB).
- **Proportion:** the plan is longer than the spec's core because it carries 9 stages × test-first steps; bodies are signatures + assertions only, no implementation transcripts. The 9 pricing tabs with [يحتاج تحققًا] formulas are deliberately kept as basis-only tests until the Stage 4 checkpoint confirms them — inventing formulas would be worse than the gap.

## Execution Handoff

Plan complete and saved to `~/workspace/printflow-go/docs/superpowers/plans/2026-12-11-printflow-go.md`. Please review the plan. Which execution approach would you prefer?

- **Subagent-driven** - A fresh subagent implements each task and a fresh reviewer checks it before the next one starts, then a whole-branch review at the end. Most thorough; costs a fresh context per task and per review.
- **Native** - I implement every task myself in this session, the way this harness runs work, then one fresh reviewer on the most capable model checks the whole branch. Cheapest and fastest; no independent review until the end. Runs well with a mid-tier session model, since the plan carries the design.

**For this plan I recommend Subagent-driven, because the 47 tasks share interfaces (pricing pipeline, store, middleware, tenant registry) where a shipped mistake in Stage 1A–2 would silently corrupt every later stage, and the cost of a wrong total, a bypassed permission, or a cross-tenant leak is real money and real customer data. Does the plan capture what you want, and which approach should we use?**
