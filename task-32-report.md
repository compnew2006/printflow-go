# Task 32 Report — Users + server-enforced permissions (Stage 7)

Branch `feat/task32-users` stacked on Task 31 (`cc23952`). TDD: failing
tests first (auth catalogue/owner/deny, handler users flow, store
users), then implementation.

## What shipped

- **Migration `026_permissions.sql`** (plan 013 renumbered):
  `permissions(user_id, screen, operation, allowed, PK(user_id,screen,operation))`,
  `users.branch_id` (nullable; NULL = legacy = default branch 1,
  resolved at session resolution), `employees.user_id` (nullable,
  partial UNIQUE — one login ↔ one employee record).
- **Catalogue in code** (`internal/auth/permissions.go`): 16 screen
  switches + 30 operation switches. The audit never enumerated the
  exact switches, so the catalogue is defined from the design doc's
  15 pages + counters (= 16 screens) and from existing keys/endpoints.
  Every switch is either enforced server-side or labelled in the UI
  with why it is not wired yet (external_costs/inventory/assets
  screens, customers.edit, suppliers.delete, expenses.delete,
  reports.export, activity.export — endpoints that do not exist yet).
- **Roles**: owner (all keys end-to-end, incl. the MT8 pure functions
  now agreeing with HasPermission), admin (all by default), management
  (all screens + most operations; NOT workshop/designer transitions,
  NOT branches.cross, NOT user administration — existing MT8
  semantics preserved), employee (day-to-day subset: dashboard,
  work-order pricing, tracking, quotations, customers, suppliers,
  expenses, counters, invoices; no treasury/employees/reports/
  activity/users), workshop/designer (MT8 keys + dashboard/tracking;
  workshop also counters). Unknown legacy roles (staff/cashier) hold
  nothing (fail closed); existing tests that used `staff` as a generic
  authenticated user now use the defined `employee` role where access
  is expected.
- **Resolution order**: owner/super_admin all → explicit permissions
  row (deny wins over role default; grant extends it) → role default.
  Persisted changes are enforced on the very next request because
  every gate reads the row via `auth.HasPermission`.
- **Dual context keys resolved**: one canonical key in
  `auth.WithUser`/`auth.UserFromContext`; `handler.UserFromContext`
  and `middleware.UserFromContext` both delegate to it, and both
  RequireAuth implementations store through it (pinned by
  `TestDualContextKeysResolved`).
- **`sessionBranchID` real**: from `users.branch_id` (fallback 1);
  `branches.cross` honoured in the shared `sessionBranchScope` and
  the invoice branch check. Login/logout activity rows now carry the
  user's real branch.
- **Pages**: `GET /users` requires `users.view` (revoked → 403, the
  audit fix; list shows role + branch + linked employee; 16+30
  switches rendered per user). `POST /users` admin/owner +
  `users.create`, bcrypt 12, `must_change=1`, duplicate login 422
  (`store.ErrDuplicateLogin`), users limit 422 via sentinel
  (`limits.ErrUsersLimit`, guarded insert). `POST
  /users/{publicID}/permissions` admin/owner + `users.permissions` +
  CSRF, persists seen/perm/deny switches, unknown keys 422.
  `POST /users/{publicID}/branch` admin/owner + `users.assign`:
  branch + employee link, double-link 422.
- **Gates on existing surfaces**: dashboard, work-order pricing
  (`work_orders.view`, `invoices.create`), tracking (`tracking.view`
  + workshop/designer view by role; pricing totals additionally need
  `management.pricing.view`), quotations view/create/convert (delete
  stays `management.approve`), treasury view/wallet/movement,
  customers view/create and delete on its OWN `customers.delete`
  (view-without-delete cannot delete; delete-without-view can, and
  error re-renders never leak the profile to a view-less user),
  suppliers/expenses view/create, employees view/create/attendance,
  counters view/record, reports/activity (pricing role rule AND
  `reports.view`/`activity.view`; reports also `management.pricing.view`),
  invoices `invoices.view`/`invoices.finalise`, stage settings on
  `stages.settings`.
- **Management invoice visibility (decision)**: creator-only relaxed
  for management viewers (`management.approve` OR
  `management.pricing.view`; admin/owner hold both, explicit deny
  removes them), still inside branch scope unless `branches.cross`.
  Workshop gets 403 with no prices.
- **Employee counts via link only**: `ListEmployees` counts
  `orders.assignee_id = employees.user_id`; unlinked shows `—` on the
  employees page and in reports (Linked flag), never a coinciding
  user id's count (wael/Sara trap pinned in handler + store tests).
  `EmployeeOrderCounts` stays keyed by assignee USER id, documented
  as joinable only through the link.
- **Activity log**: `user.create`, `user.permissions`, `user.assign`
  written in the same transaction as the change (public ids only, no
  passwords/hashes), with Arabic labels on the activity page.
- Routes wired in `cmd/server/main.go`.

## Decisions

- **Owner immunity**: explicit deny rows can never lock the owner out
  (owner short-circuits HasPermission; the UI refuses to edit an
  owner's switches; only an owner may create an owner or reassign an
  owner's branch/link). Admin deny rows DO apply — an admin who
  revokes their own `users.view` is blocked from GET /users and
  restores it via the admin-only permissions POST (not gated on
  `users.view`).
- **No seeded permission rows**: role defaults are the seed (in code);
  rows exist only as explicit overrides, so a default change later
  applies to everyone who was never explicitly overridden. The full
  switch form submits every switch (seen + perm), so saving it makes
  the whole state explicit.
- **Management `branches.cross`**: design doc said grant by default,
  but existing semantics/tests pin management as branch-scoped;
  kept existing semantics, explicit grant opens all branches.
- **User administration is admin/owner-only** (create included), each
  additionally gated by its own switch (`users.create` /
  `users.permissions` / `users.assign`), so a deny can remove one
  admin capability without removing the role.
- **Stage settings** moved from `management.approve` to its own
  `stages.settings` key (management holds it by default).

## Tests

New: `internal/auth/permissions_task32_test.go` (catalogue shape
16+30, enforced-or-labelled, owner all + deny immunity, deny/grant
overrides), `internal/handler/users_test.go`
(`TestRevokedPermissionBlocksPage` incl. admin self-revoke/restore,
permission POST persist+enforce+non-admin/CSRF/unknown-key,
create limit/duplicate/must-change/bcrypt, branch scope + cross,
management invoice visibility + workshop no-prices, customer delete
own permission, linked/unlinked employee counts, dual context keys),
`internal/store/users_test.go` (limit sentinel, duplicate sentinel,
permissions persist, branch/link conflicts).
Updated: auth MT8 expectations (owner all, management customers.view),
staff→employee in invoice/quotation/workshop tests, employee/report
count seeds link explicitly.

Verification: `gofmt -l .` clean, `go vet ./...` clean, full
`go test ./...` green (all packages; handler 204s).

## Fix round 1 (review-32 blocking lockout)

Both coordinator rulings implemented:
1. Tenant creator seeded as role `owner` (`tenant.Provision` +
   `seed.SeedTenantAdmin`; super-admin system unchanged), so an owner
   always exists and only an owner creating owners is reachable.
   Existing tenants: migration `027_owner_bootstrap.sql` promotes the
   earliest admin to owner iff the tenant has no owner (fresh DBs /
   owner-present tenants untouched; tested).
2. Permissions POST lockout guard: `store.SetUserPermissions` counts,
   inside the transaction after the upserts, users capable of
   `users.permissions` (active owner, or active admin without an
   explicit deny — an explicit grant to a non-admin does not count,
   since the POST also requires owner/admin role); zero capable →
   `ErrLastPermissionAdmin`, rolled back, handler renders 422 Arabic.
   Tested: sole-admin self-deny refused + still capable, two-admin
   one-deny allowed, last-capable deny refused, owner-present deny
   allowed.

Management finalising others' invoices documented as intended
(`management.approve` + `invoices.finalise` by default) in
`handler.InvoiceFinalise` — no behaviour change.

Tests: gofmt/vet clean; targeted seed/tenant/db/store/handler green;
full suite green except the two stale `admin`-seed expectations,
updated to `owner` and re-run green individually.
