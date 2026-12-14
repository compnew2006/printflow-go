# User-scenario checklist

Real user flows against the real server binary, driven like a browser
(cookie jar per user, CSRF token from the rendered forms, redirects
asserted, not followed). Harness + batch 1 scenarios:
`cmd/server/scenario_harness_test.go`; batch 2:
`cmd/server/scenario_batch2_test.go`; batch 3:
`cmd/server/scenario_batch3_test.go`; batch 4:
`cmd/server/scenario_batch4_test.go`. Each scenario gets a fresh
`DATA_DIR` and bootstraps through the real UI only —
`PRINTFLOW_ADMIN_PASSWORD` creates the first super-admin, the
super-admin changes the forced password and creates the tenant on
`/admin/tenants`, the tenant owner logs in and changes the forced
password. **No DB-seeding shortcut is used in batch 1.** Batch 2 uses three
documented seed shortcuts only where the UI cannot create the thing
at all (second branch, audit catalog paper/lamination, linking a
finalised invoice to branch 2 + customer) — see the header of
`scenario_batch2_test.go`; everything asserted is still HTTP-visible.
Batch 3 uses the same documented shortcuts (second branch, audit
paper, invoice→customer link) plus moving a portal token's
`expires_at` into the past (the UI only issues 30-day tokens); the
demo tour runs the product's own `-seed-demo` CLI. See the header
of `scenario_batch3_test.go`. Batch 4 wires the WhatsApp gateway
env (`PRINTFLOW_WHATSAPP_*`) to a local fake gateway (httptest on
127.0.0.1, dummy credentials — never a real gateway or number) or
passes it empty for the disabled scenarios; its seed shortcuts are
the invoice→customer link (before finalise) and backdating the
finalise/quotation activity 10 days (eligibility is 7+ days). See
the header of `scenario_batch4_test.go`.

Run (full suite, batches 1-4; `TestScenario` matches
`TestScenario_*` batch 1+2 and `TestScenarioBatch3/4_*`):

```
export PATH=$HOME/go1.27.5/bin:$PATH; mkdir -p ~/workspace/.gotmp; TMPDIR=~/workspace/.gotmp GOTMPDIR=~/workspace/.gotmp go test ./cmd/server/ -run 'TestScenario' -count=1 -timeout 30m -v
```

(Serial on purpose — parallel runs flaked under build contention;
binary built once per run, bcrypt MinCost in test binaries only — production cost 12; serial to avoid build contention on a cold cache.)

**Final full-suite evidence, 2026-12-13** (branch merged with
`origin/main` `169e752`, PR #106 D6 fix; merge commit `28aa52e`):
**46/47 pass, 1 fail**, `go test` 655.993s (wall 11m1.934s, exit 1).
Batch 1: 13/13 · batch 2: 10/11 · batch 3: 17/17 · batch 4: 6/6.
The single failure was the D2 regression test's outdated
expectation — see D2 below. The coordinator confirmed blocking
finalise at the cap is the intended semantics, the test was updated
to assert the 422 Arabic refusal end-to-end (invoice stays a
numberless draft, no order; raising the cap lets the same draft
finalise and its order appear), and it now passes standalone
(2026-12-13, 8.24s). So all 47 scenarios have passing evidence —
46 from the full-suite run plus this one re-run on its own; the
full suite has not been re-run as a single 47/47 run. No app code
was changed in this branch. Instinct later reported a single
47/47 run (162.973s) on `7d256a7` (the PR #107 merge); the D5
scenario's assertion was strengthened after that run (see the D5
row below) and re-run standalone, so that 47/47 does not cover
the strengthened assertion.

Status values: ✅ pass · ❌ fail (defect, evidence below) ·
⏳ fix merged, re-run evidence pending · ⬜ planned (not
implemented — never read as pass).

## Batch 1 — auth / customers / money basics (implemented, 13/13 pass 2026-12-13)

| Scenario | Test | Status | Evidence |
|---|---|---|---|
| Bootstrap super-admin, forced change: wrong current refused, short new refused, success, old password dead, new password logs in | `TestScenario_Auth_BootstrapForcedChange` | ✅ pass | 2026-12-13 full re-run |
| Super-admin creates tenant in UI; owner forced change + login + dashboard | `TestScenario_Auth_SuperAdminCreatesTenantOwnerForcedChange` | ✅ pass | 2026-12-13 full re-run |
| Unauthenticated redirect to `/login` (no data leaked); logout kills the session, replayed cookie refused | `TestScenario_Auth_UnauthenticatedRedirectAndLogout` | ✅ pass | 2026-12-13 full re-run |
| Wrong-password lockout after 5 (6th = 429 Arabic, even with the correct password) | `TestScenario_Auth_WrongPasswordLockoutAfterFive` | ✅ pass | 2026-12-13 full re-run |
| Super-admin forced change blocks `/admin/tenants` | `TestScenario_Auth_SuperAdminMustChangeBlocksAdminTenants` | ✅ pass | D1 fixed by PR #101; 2026-12-13 full re-run (3.96s) |
| Customers create + Arabic substring search filter (كافيه) + phone search + no-match message + profile | `TestScenario_Customers_CreateSearchFilterProfile` | ✅ pass | 2026-12-13 full re-run |
| Quotations create → convert (open count/total move, double-convert refused) | `TestScenario_Quotations_CreateConvert` | ✅ pass | 2026-12-13 full re-run |
| Treasury wallet + movements in/out; manual overdraft recorded (documented design) | `TestScenario_Treasury_WalletAndMovements` | ✅ pass | 2026-12-13 full re-run |
| Suppliers + expenses basic; over-balance expense refused, wallet untouched; non-numeric amount refused | `TestScenario_ExpensesSuppliers_BasicFlow` | ✅ pass | 2026-12-13 full re-run |
| Reports page loads; equal-period comparison wording + exact previous dates | `TestScenario_Reports_EqualPeriodWording` | ✅ pass | 2026-12-13 full re-run |
| CSRF: forged/missing token POST refused 403, nothing created; forged login refused | `TestScenario_Security_CSRFForgedPostRefused` | ✅ pass | 2026-12-13 full re-run |
| Stored-XSS customer name rendered escaped (list + profile) | `TestScenario_Security_StoredXSSCustomerNameEscaped` | ✅ pass | 2026-12-13 full re-run |
| SQL-injection-shaped search harmless (`' OR '1'='1`, DROP TABLE, `%`, `_`) | `TestScenario_Security_SQLInjectionSearchHarmless` | ✅ pass | 2026-12-13 full re-run |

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
`TestScenario_Auth_SuperAdminMustChangeBlocksAdminTenants` was kept
failing as the regression test. **Resolved:** fixed by PR #101
(merged to main); 2026-12-13 full re-run passes (3.96s).

## Batch 2 — limits / branches / roles / pricing / invoice (implemented, 11/11 pass 2026-12-13 — 10 in full run + D2 standalone re-run)

| Scenario | Test | Status | Evidence |
|---|---|---|---|
| Small limits set in super-admin UI refuse in Arabic at cap: users (2), customers (2), employees (1), invoices/month (1) | `TestScenario_Limits_SmallLimitsRefuseInArabic` | ✅ pass | 2026-12-13 full re-run |
| Work-orders/month cap enforced (cap 0): finalise 422 Arabic, invoice stays numberless draft, no order; cap raised in super-admin UI → same draft finalises 303, order in tracking | `TestScenario_Limits_WorkOrdersMonthEnforced` | ✅ pass | PR #103 enforces cap; test updated to intended semantics (see D2) — 2026-12-13 standalone re-run pass (8.24s) after 46/47 full run |
| Branch isolation: branch A sees no branch-B order/total/wallet, balance scope 0.00 vs 114.00, direct order URL + stage move 404, invoice 403 | `TestScenario_Branches_IsolationOrderWalletBalance` | ✅ pass | 2026-12-13 full re-run (branch 2 + invoice link via documented seed shortcut) |
| Branch-2 user's draft/order lands in branch 2 | `TestScenario_Branches_DraftLandsInCreatorBranch` | ✅ pass | D3 fixed by PR #104; 2026-12-13 full re-run (10.33s) |
| Customer profile invoice list branch-scoped | `TestScenario_Branches_ProfileInvoiceListScoped` | ✅ pass | D4 fixed by PR #102; 2026-12-13 full re-run (15.29s) |
| Workshop forward-only + no prices + pricing/reports/customers 403; designer تصميم→طباعة only; management prices + backward-only + no user admin | `TestScenario_Roles_WorkshopDesignerManagement` | ✅ pass | 2026-12-13 full re-run |
| Audit pricing by management user: offset 1010→1212, +finishing 1450→1740, digital 2750→4250 with lamination; qty 0 / empty name / negative profit refused | `TestScenario_Pricing_AuditNumbers` | ✅ pass | 2026-12-13 full re-run (paper + matte lamination via documented seed shortcut) |
| Discount variant end to end in UI: services line cost 1010.00 + 20% profit = 1212.00 (grand 1381.68 before discount), 10% via the work-order discount form → discount 121.20, net 1090.80, VAT 152.71, grand 1243.51 — asserted on the work-order page (persisted on reload), the finalised invoice page, the print copy, and the invoices CSV row | `TestScenario_Pricing_DiscountVariant1243` | ✅ pass | D5 fixed by PR #105; assertion strengthened 2026-12-13 after Instinct's PR #107 evaluation flagged the old field-exists-only check — standalone re-run pass (8.92s); Instinct reported 47/47 in one run (162.973s) on `7d256a7` (PR #107 merge, before this strengthening) |
| All 11 pricing tabs produce a line; 9 «تسعير مبدئي» labels; Arabic finishing bases; subtotal/VAT/grand exact | `TestScenario_Pricing_AllElevenTabsProduceLines` | ✅ pass | 2026-12-13 full re-run |
| Invoice draft → finalise (number 1) → print view → CSV totals; double finalise refused | `TestScenario_Invoice_DraftFinalisePrintCSV` | ✅ pass | 2026-12-13 full re-run |
| Permission switches: screen revoke = page 403, operation revoke = action 403, explicit deny beats management role (reports + pricing) | `TestScenario_Permissions_SwitchRevokeAndExplicitDeny` | ✅ pass | 2026-12-13 full re-run |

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
`TestScenario_Limits_WorkOrdersMonthEnforced` was kept failing.
**Re-run 2026-12-13 (PR #103 merged): test still fails, but the
defect behaviour is gone.** Finalise is now refused with 422 and
«وصلت للحد الأقصى لعدد أوامر الشغل في الشهر (0) — تواصل مع الإدارة
لزيادة الحد», and the invoice stays a draft — the cap is enforced.
The failure is in the test: `scenarioFinalise` requires 303 success
(`scenario_batch2_test.go:300`: `POST finalise: status = 422, want
303`), so it aborts before the «مفيش أوامر شغل» assertion. The
regression test needed updating to assert the 422 Arabic refusal
(and no order) instead of a successful finalise. **Resolved
2026-12-13:** the coordinator confirmed blocking finalise at the
cap is the intended semantics (finalising without a work order
would break tracking/production; PR #103 review verified tx
rollback, numberless draft, no order). The test now asserts the
full flow: cap 0 → finalise 422 + Arabic cap message, invoice
remains the same numberless draft, no order in tracking; cap
raised via the super-admin limits UI → the same draft finalises
(303, invoice number 1) and its order appears in tracking.
Standalone re-run passes (8.24s). No app code changed in this
branch.

### Defect D3 — draft always created in branch 1

Found by batch 2, 2026-12-12. `workorder.currentDraft` calls
`CreateDraft(ctx, userID, 0)`, which defaults to branch 1, ignoring
the creator's branch (CreateDraft's own comment says "in its
creator's branch"). A branch-2 user's order lands in branch 1 and
never appears in branch 2's tracking; its draft is also invisible in
branch 2's invoices CSV. `TestScenario_Branches_DraftLandsInCreatorBranch`
was kept failing. **Resolved:** fixed by PR #104 (merged to main);
2026-12-13 full re-run passes (10.33s).

### Defect D4 — customer profile invoice list not branch-scoped

Found by batch 2, 2026-12-12. `store.ListCustomerInvoices` takes no
branch scope, so a branch-1 user sees branch 2's invoice number and
link on the shared customer's profile, although the balance above it
is correctly scoped and the invoice itself refuses with 403.
`TestScenario_Branches_ProfileInvoiceListScoped` was kept failing.
**Resolved:** fixed by PR #102 (merged to main); 2026-12-13 full
re-run passes (15.29s).

### Defect D5 — no discount field in the work-order UI

Found by batch 2, 2026-12-12. The audit acceptance variant
(1212 − 10% discount + 14% VAT = grand 1243.51) cannot be entered:
the work-order page has no discount input, although
`pricing.Total` supports a discount. Without it the same job totals
1381.68. `TestScenario_Pricing_DiscountVariant1243` was kept
failing. **Resolved:** fixed by PR #105 (merged to main);
2026-12-13 full re-run passes (7.56s) — but that version of the
scenario asserted only that a discount field exists, not the
1243.51 total. After Instinct's PR #107 evaluation flagged that
coverage gap, the scenario was strengthened to drive the full
variant through the UI (services line cost 1010.00 + 20% profit =
1212.00, 10% via the work-order discount form → discount 121.20,
net 1090.80, VAT 152.71, grand 1243.51 on the work-order page,
persisted on reload, then the same totals on the finalised
invoice page, its print copy, and the invoices CSV row) and
passes standalone (8.92s, 2026-12-13). Instinct reported 47/47
in one run (162.973s) on `7d256a7`, before this strengthening.


## Batch 3 — counters / uploads / portal / money / ops (implemented, 17/17 pass 2026-12-13)

| Scenario | Test | Status | Evidence |
|---|---|---|---|
| Machine counter entry + delta, lower reading refused in Arabic, branch-2 scope (sees none of branch 1, own lower first reading accepted) | `TestScenarioBatch3_Counters_MonotonicAndBranchScope` | ✅ pass | 2026-12-13 full re-run |
| Employee create (salary + hourly rate), attendance stub: no-file/wrong-type refused Arabic, .xlsx gets honest «قريبًا» notice, no fake attendance | `TestScenarioBatch3_Employees_AttendanceStubHonesty` | ✅ pass | 2026-12-13 full re-run |
| Die-cut clean SVG accepted + downloads; script SVG and external-reference SVG refused Arabic, nothing stored; paper photo PNG accepted, SVG-as-photo refused | `TestScenarioBatch3_Uploads_DieCutSVGAndPhoto` | ✅ pass | 2026-12-13 full re-run (audit paper via documented seed shortcut) |
| Tiny limits via super-admin UI: oversize file refused Arabic, storage quota fills then refuses, delete confirm enforced, delete frees quota, re-upload succeeds | `TestScenarioBatch3_Uploads_OversizeQuotaAndDeleteFrees` | ✅ pass | 2026-12-13 full re-run |
| Portal token issue: own stage + own invoice total, no cost/profit, foreign invoice/order 404, revoke kills link, expired token dead | `TestScenarioBatch3_Portal_TokenLifecycleIsolation` | ✅ pass | 2026-12-13 full re-run (invoice→customer link + expiry via documented seed shortcuts) |
| Proof gating: ticket blocked pre-approval, reject needs note, double-decide 409, approve v2 advances stage, double-approve 409, ticket opens | `TestScenarioBatch3_Portal_ProofApproveRejectGating` | ✅ pass | 2026-12-13 full re-run |
| Portal SSE stream delivers stage frame after stage move (bounded read) | `TestScenarioBatch3_Portal_SSELiveStageEvent` | ✅ pass | 2026-12-13 full re-run |
| Partial payment drops balance exactly (114→64), overpayment refused Arabic, aging bucket carries remainder, statement reconciles | `TestScenarioBatch3_Payments_PartialOverpayAgingStatement` | ✅ pass | 2026-12-13 full re-run |
| PO create, partial receive (40/100), over-receive refused Arabic, full receive, stock in export | `TestScenarioBatch3_PurchaseOrders_PartialReceiveOverReceive` | ✅ pass | 2026-12-13 full re-run (audit paper via documented seed shortcut) |
| all.json shipments.view gate (403 revoked / 200 restored), backup ZIP, foreign + non-ZIP restore refused 422, restore round-trip preserves marker, sessions cleared | `TestScenarioBatch3_BackupRestoreExport_GatesAndRoundTrip` | ✅ pass | 2026-12-13 full re-run |
| VAT by finalise date: draft contributes 0, finalised now in current period (14.00), absent from earlier period | `TestScenarioBatch3_VAT_FinaliseDatePeriod` | ✅ pass | 2026-12-13 full re-run |
| Shipment create → في الطريق → تم التسليم, order stage untouched, portal shows tracking + status | `TestScenarioBatch3_Shipments_CreateStatusPortal` | ✅ pass | 2026-12-13 full re-run |
| Same JOB scanned twice within 60s = duplicate note, one recorded scan, 0 labour minutes; PAY code refused Arabic | `TestScenarioBatch3_Scan_DedupeAndPayRefused` | ✅ pass | 2026-12-13 full re-run (needs PR #100; branch merged origin/main 0762fcf) |
| Activity log records auth.login / customer.create / invoice.finalise, filterable; no fake export claim; all.json carries log, no credential values | `TestScenarioBatch3_Activity_LogRecordedAndExportHonesty` | ✅ pass | 2026-12-13 full re-run |
| Cross-tenant invoice/customer public ID = generic refusal, no data; suspended tenant login refused in Arabic, no session | `TestScenarioBatch3_Security_CrossTenantIDORAndSuspension` | ✅ pass | 2026-12-13 full re-run |
| Fixed assets list + exact total; external-work cost on costs page at recorded cost (margin excluded) | `TestScenarioBatch3_Assets_ExternalCostsTotals` | ✅ pass | 2026-12-13 full re-run |
| Seeded demo tenant tour via `-seed-demo` CLI: 15 customers, debt total 60270.00 EGP | `TestScenarioBatch3_SeedDemo_Tour` | ✅ pass | 2026-12-13 full re-run |

Batch 3 notes: no new product defects found. The portal page shows
the customer's own invoice totals (grand/paid/balance) by design —
the scenario pins that no internal cost/profit appears and no other
customer's data leaks. Suspended-tenant login refusal is the
generic Arabic credentials message (no dedicated suspension
wording). Stock quantities have no dedicated page; the PO scenario
verifies received stock through the all.json export.


## Batch 4 — notifications / follow-ups chase (implemented, 6/6 pass 2026-12-13)

Run evidence 2026-12-13: all 6 pass in the full-suite re-run
against merged main `169e752` (PRs #101–#106; see top of file).
Earlier the same day they also passed 6/6 against pre-merge main
`36a5f39` in 103s, before the D6 fix landed.

| Scenario | Test | Status | Evidence |
|---|---|---|---|
| Eligibility + ranking: quiet quote 2000 > part-paid overdue (remaining 200) > overdue unpaid 114; paid/fresh/draft absent; aging 371; disabled banner + chase 422 Arabic, row stays; unknown target 404; employee 403 page+chase, management in | `TestScenarioBatch4_FollowUps_EligibilityRankingDisabledAndGate` | ✅ pass | 2026-12-13 full re-run (merged main) |
| Chase via fake gateway: invoice reminder + quote follow-up POSTed to local fake (normalised phone, name/number/total, auth+device headers), rows leave list, re-chase 404 no second send | `TestScenarioBatch4_FollowUps_ChaseViaFakeGatewaySendsAndLeavesList` | ✅ pass | 2026-12-13 full re-run (merged main) |
| Chase failure: dropped connection then gateway 500 both 502 Arabic, invoice stays eligible; recovery chase succeeds and row leaves | `TestScenarioBatch4_FollowUps_ChaseFailure502StaysEligible` | ✅ pass | 2026-12-13 full re-run (merged main) |
| Auto-notifications via fake gateway: invoice-issued on finalise + order-ready on جاهز للتسليم, right phone/name/number/total | `TestScenarioBatch4_Notifications_InvoiceIssuedAndOrderReadyViaFakeGateway` | ✅ pass | 2026-12-13 full re-run (merged main) |
| Slow/hanging gateway does not delay finalise or ready stage move (<2s vs hanging gateway, PR #96 async); both sends delivered after release | `TestScenarioBatch4_Notifications_SlowGatewayDoesNotDelayResponse` | ✅ pass | 2026-12-13 full re-run (merged main) |
| Gateway 500 never rolls back finalise/stage; both sends attempted; invoice still chase-eligible when overdue | `TestScenarioBatch4_Notifications_GatewayFailureDoesNotRollback` | ✅ pass | 2026-12-13 full re-run (merged main) |

No planned rows remain: notifications + follow-ups were the last
planned areas, now covered by batch 4 above.

### Defect D6 — main `ceaf286` does not compile (D3 × D5 integration)

Found by batch 4's merge, 2026-12-13. PR #104 (D3) changed
`currentDraft` to take `*auth.User`; PR #105 (D5), branched before
that, calls it with `user.ID` at `internal/handler/workorder.go:1228`
and `:1236`. The textual merge was clean, the result does not
build: `cannot use user.ID (variable of type int64) as *auth.User
value in argument to s.currentDraft`. Verified on `origin/main`
itself (`ceaf286`), not an artefact of this branch. This blocks
the batch 1+2 D1–D5 re-run and the batch 4 merged re-run: `go test
./cmd/server/ -run 'TestScenario(_|Batch4)'` fails at build in
~2s. The fix (pass `user`, not `user.ID`, at the two D5 call
sites) belonged on main in its own PR, not in this test branch.
**Resolved:** fixed by PR #106, merged to main as `169e752`;
this branch merged `origin/main` (`28aa52e`) and the 2026-12-13
full-suite re-run builds and runs all 47 scenarios (46 pass,
1 fail — the D2 test-expectation failure above, since fixed in
the test and passing standalone; see D2).
