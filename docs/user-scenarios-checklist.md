# User-scenario checklist

Real user flows against the real server binary, driven like a browser
(cookie jar per user, CSRF token from the rendered forms, redirects
asserted, not followed). Harness + scenarios:
`cmd/server/scenario_harness_test.go`. Each scenario gets a fresh
`DATA_DIR` and bootstraps through the real UI only —
`PRINTFLOW_ADMIN_PASSWORD` creates the first super-admin, the
super-admin changes the forced password and creates the tenant on
`/admin/tenants`, the tenant owner logs in and changes the forced
password. **No DB-seeding shortcut is used in batch 1.**

Run: `go test ./cmd/server/ -run TestScenario -count=1 -v`
(Serial on purpose — parallel runs flaked under build contention.
Batch 1: ~2 minutes; bcrypt cost 12 + a server build per scenario.)

Status values: ✅ pass · ❌ fail (defect, evidence below) ·
⬜ planned (not implemented — never read as pass).

## Batch 1 — auth / customers / money basics (implemented)

| Scenario | Test | Status | Evidence |
|---|---|---|---|
| Bootstrap super-admin, forced change: wrong current refused, short new refused, success, old password dead, new password logs in | `TestScenario_Auth_BootstrapForcedChange` | ✅ pass | 2026-12-12 run |
| Super-admin creates tenant in UI; owner forced change + login + dashboard | `TestScenario_Auth_SuperAdminCreatesTenantOwnerForcedChange` | ✅ pass | 2026-12-12 run |
| Unauthenticated redirect to `/login` (no data leaked); logout kills the session, replayed cookie refused | `TestScenario_Auth_UnauthenticatedRedirectAndLogout` | ✅ pass | 2026-12-12 run |
| Wrong-password lockout after 5 (6th = 429 Arabic, even with the correct password) | `TestScenario_Auth_WrongPasswordLockoutAfterFive` | ✅ pass | 2026-12-12 run |
| Super-admin forced change blocks `/admin/tenants` | `TestScenario_Auth_SuperAdminMustChangeBlocksAdminTenants` | ❌ **fail — product defect** | See defect D1 below |
| Customers create + Arabic substring search filter (كافيه) + phone search + no-match message + profile | `TestScenario_Customers_CreateSearchFilterProfile` | ✅ pass | 2026-12-12 run |
| Quotations create → convert (open count/total move, double-convert refused) | `TestScenario_Quotations_CreateConvert` | ✅ pass | 2026-12-12 run |
| Treasury wallet + movements in/out; manual overdraft recorded (documented design) | `TestScenario_Treasury_WalletAndMovements` | ✅ pass | 2026-12-12 run |
| Suppliers + expenses basic; over-balance expense refused, wallet untouched; non-numeric amount refused | `TestScenario_ExpensesSuppliers_BasicFlow` | ✅ pass | 2026-12-12 run |
| Reports page loads; equal-period comparison wording + exact previous dates | `TestScenario_Reports_EqualPeriodWording` | ✅ pass | 2026-12-12 run |
| CSRF: forged/missing token POST refused 403, nothing created; forged login refused | `TestScenario_Security_CSRFForgedPostRefused` | ✅ pass | 2026-12-12 run |
| Stored-XSS customer name rendered escaped (list + profile) | `TestScenario_Security_StoredXSSCustomerNameEscaped` | ✅ pass | 2026-12-12 run |
| SQL-injection-shaped search harmless (`' OR '1'='1`, DROP TABLE, `%`, `_`) | `TestScenario_Security_SQLInjectionSearchHarmless` | ✅ pass | 2026-12-12 run |

Note on over-balance: the brief expected a treasury-movement refusal,
but the product deliberately does **not** balance-check manual
movements (overdraft/correction by hand — `store.AddMovement`
comment); the sufficient-balance refusal is enforced on expenses.
The suite pins both behaviours as designed. If the owner wants manual
movements balance-checked too, that is a product decision, not a bug
fix.

### Defect D1 — super-admin `must_change` not enforced on `/admin/tenants`

Found by batch 1, 2026-12-12. The bootstrapped super-admin is forced
to change the password on Home (`RequireAuth` redirects to
`/change-password`), but `GET /admin/tenants` returns **200** before
the change: `requireSuperAdmin` (`internal/handler/admin_tenants.go`)
never checks `must_change`. Whoever holds the bootstrap password can
list/create/suspend tenants before the forced change happens.
`TestScenario_Auth_SuperAdminMustChangeBlocksAdminTenants` is kept
failing as the regression test. Product fix belongs in its own
branch/PR (enforce `must_change` in `requireSuperAdmin`, redirect to
`/change-password`), not in this test branch.

## Planned — not yet implemented

| Area | Planned scenarios | Status |
|---|---|---|
| Tenant limits | user/customer/work-order/invoice/branch/employee/storage/file-size caps refuse with Arabic message at the limit; super-admin limit override takes effect | ⬜ planned |
| Branch isolation | branch user sees only own-branch customers/wallets/orders; foreign-branch record = generic not-found; `branches.cross` sees all | ⬜ planned |
| Workshop role | workshop user: no prices anywhere, stage transitions allowed, reports/activity/pricing pages 403 | ⬜ planned |
| Designer role | designer user: proofs flow, no prices, management pages 403 | ⬜ planned |
| Management role | management user: pricing, quotations delete, reports; user-admin pages refused | ⬜ planned |
| Work-order 11 tabs | create work order, each pricing tab computes and saves a line, totals/profit floor shown correctly | ⬜ planned |
| Invoice lifecycle | draft → finalise (numbering) → print view → payment → paid; finalised invoice immutable | ⬜ planned |
| Machine counters | counter reading recorded, non-monotonic reading refused, catalog dropdown never empty | ⬜ planned |
| Employees | employee create/list branch-scoped; attendance import stub validation | ⬜ planned |
| Uploads | die-cut upload + download, paper photo, oversize/wrong-type refused, delete confirm step, quota refusal | ⬜ planned |
| Customer portal | issue/revoke portal token, customer sees own orders/invoices only, foreign/dead token = generic 404 | ⬜ planned |
| Proofs | designer uploads proof versions, customer approves/rejects via portal, work ticket blocked without approved proof | ⬜ planned |
| Live status / SSE | stage change reaches tracking page and portal via `/events` + status fragment; stream caps enforced | ⬜ planned |
| Notifications | order-ready / invoice-issued / follow-up WhatsApp via gateway (fake gateway), disabled gateway = silent no-op | ⬜ planned |
| Payments & aging | partial payments, remaining balance, overdue aging buckets, customer statement matches profile balance | ⬜ planned |
| Purchase orders | PO create, partial receive, remaining quantities, branch scoping | ⬜ planned |
| Backup / restore | owner downloads backup ZIP, restore round-trip preserves data, invalid archive refused, non-owner refused | ⬜ planned |
| Business export | customers/invoices CSV + all.json, no credentials in export, permission gates | ⬜ planned |
| VAT report | output VAT − recorded input VAT, equal-period comparison, CSV export gate | ⬜ planned |
| Shipments gate | shipment add/correct per work order, permission + branch gates, stage/message untouched by shipment change | ⬜ planned |
| Barcode scan dedupe | floor scan records measurement, duplicate scan deduped, foreign job code = generic 404, stage never moves | ⬜ planned |
| Permissions | per-user switch revoke blocks the screen/action, owner cannot be locked out, admin/owner-only user management | ⬜ planned |
| Activity log | create/login/logout actions recorded, filters + pagination, workshop/designer 403 | ⬜ planned |
| Security (more) | session expiry, suspended tenant login refused, tenant-slug confusion (tenant A credentials on tenant B), IDOR on invoice/order public IDs, security headers on every response | ⬜ planned |
| Follow-ups | quiet quotes + overdue invoices ranked, chase action sends reminder | ⬜ planned |
| Assets & costs | fixed-asset create/list, external-work costs list, permission gates | ⬜ planned |
