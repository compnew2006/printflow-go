# User-scenario checklist

Real user flows against the real server binary, driven like a browser
(cookie jar per user, CSRF token from the rendered forms, redirects
asserted, not followed). Harness + batch 1 scenarios:
`cmd/server/scenario_harness_test.go`; batch 2:
`cmd/server/scenario_batch2_test.go`. Each scenario gets a fresh
`DATA_DIR` and bootstraps through the real UI only —
`PRINTFLOW_ADMIN_PASSWORD` creates the first super-admin, the
super-admin changes the forced password and creates the tenant on
`/admin/tenants`, the tenant owner logs in and changes the forced
password. **No DB-seeding shortcut is used in batch 1.** Batch 2 uses three
documented seed shortcuts only where the UI cannot create the thing
at all (second branch, audit catalog paper/lamination, linking a
finalised invoice to branch 2 + customer) — see the header of
`scenario_batch2_test.go`; everything asserted is still HTTP-visible.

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

## Batch 2 — limits / branches / roles / pricing / invoice (implemented)

| Scenario | Test | Status | Evidence |
|---|---|---|---|
| Small limits set in super-admin UI refuse in Arabic at cap: users (2), customers (2), employees (1), invoices/month (1) | `TestScenario_Limits_SmallLimitsRefuseInArabic` | ✅ pass | 2026-12-12 run |
| Work-orders/month cap enforced (cap 0) | `TestScenario_Limits_WorkOrdersMonthEnforced` | ❌ **fail — product defect** | See defect D2 below |
| Branch isolation: branch A sees no branch-B order/total/wallet, balance scope 0.00 vs 114.00, direct order URL + stage move 404, invoice 403 | `TestScenario_Branches_IsolationOrderWalletBalance` | ✅ pass | 2026-12-12 run (branch 2 + invoice link via documented seed shortcut) |
| Branch-2 user's draft/order lands in branch 2 | `TestScenario_Branches_DraftLandsInCreatorBranch` | ❌ **fail — product defect** | See defect D3 below |
| Customer profile invoice list branch-scoped | `TestScenario_Branches_ProfileInvoiceListScoped` | ❌ **fail — product defect** | See defect D4 below |
| Workshop forward-only + no prices + pricing/reports/customers 403; designer تصميم→طباعة only; management prices + backward-only + no user admin | `TestScenario_Roles_WorkshopDesignerManagement` | ✅ pass | 2026-12-12 run |
| Audit pricing by management user: offset 1010→1212, +finishing 1450→1740, digital 2750→4250 with lamination; qty 0 / empty name / negative profit refused | `TestScenario_Pricing_AuditNumbers` | ✅ pass | 2026-12-12 run (paper + matte lamination via documented seed shortcut) |
| Discount variant grand 1243.51 reproducible in UI | `TestScenario_Pricing_DiscountVariant1243` | ❌ **fail — product defect** | See defect D5 below |
| All 11 pricing tabs produce a line; 9 «تسعير مبدئي» labels; Arabic finishing bases; subtotal/VAT/grand exact | `TestScenario_Pricing_AllElevenTabsProduceLines` | ✅ pass | 2026-12-12 run |
| Invoice draft → finalise (number 1) → print view → CSV totals; double finalise refused | `TestScenario_Invoice_DraftFinalisePrintCSV` | ✅ pass | 2026-12-12 run |
| Permission switches: screen revoke = page 403, operation revoke = action 403, explicit deny beats management role (reports + pricing) | `TestScenario_Permissions_SwitchRevokeAndExplicitDeny` | ✅ pass | 2026-12-12 run |

Batch 2 gaps found while writing (not asserted as failing tests):
no branch-create UI (so the branches cap cannot be hit by a user),
no catalog-create UI (papers/finishing), no customer picker on the
work-order page (drafts are customer-less), and no link from the
work-order page to its draft invoice (the suite finds the draft via
the invoices CSV export). Storage/file-size caps move to the
uploads batch.

### Defect D2 — `max_work_orders_month` never enforced

Found by batch 2, 2026-12-12. The super-admin UI edits and stores
the cap, but `limits.CheckWorkOrdersMonth` has no caller and
`store.Finalise` creates the work order unconditionally: with the
cap set to 0, finalising still creates the order.
`TestScenario_Limits_WorkOrdersMonthEnforced` is kept failing.

### Defect D3 — draft always created in branch 1

Found by batch 2, 2026-12-12. `workorder.currentDraft` calls
`CreateDraft(ctx, userID, 0)`, which defaults to branch 1, ignoring
the creator's branch (CreateDraft's own comment says "in its
creator's branch"). A branch-2 user's order lands in branch 1 and
never appears in branch 2's tracking; its draft is also invisible in
branch 2's invoices CSV. `TestScenario_Branches_DraftLandsInCreatorBranch`
is kept failing.

### Defect D4 — customer profile invoice list not branch-scoped

Found by batch 2, 2026-12-12. `store.ListCustomerInvoices` takes no
branch scope, so a branch-1 user sees branch 2's invoice number and
link on the shared customer's profile, although the balance above it
is correctly scoped and the invoice itself refuses with 403.
`TestScenario_Branches_ProfileInvoiceListScoped` is kept failing.

### Defect D5 — no discount field in the work-order UI

Found by batch 2, 2026-12-12. The audit acceptance variant
(1212 − 10% discount + 14% VAT = grand 1243.51) cannot be entered:
the work-order page has no discount input, although
`pricing.Total` supports a discount. Without it the same job totals
1381.68. `TestScenario_Pricing_DiscountVariant1243` is kept failing.


## Planned — not yet implemented

| Area | Planned scenarios | Status |
|---|---|---|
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
| Activity log | create/login/logout actions recorded, filters + pagination, workshop/designer 403 | ⬜ planned |
| Security (more) | session expiry, suspended tenant login refused, tenant-slug confusion (tenant A credentials on tenant B), IDOR on invoice/order public IDs, security headers on every response | ⬜ planned |
| Follow-ups | quiet quotes + overdue invoices ranked, chase action sends reminder | ⬜ planned |
| Assets & costs | fixed-asset create/list, external-work costs list, permission gates | ⬜ planned |
