# Task 33 Report — Fixed assets + external-work costs (Stage 7)

Branch `feat/task33-assets` stacked on Task 32 (`54b212d`). TDD:
failing store + handler tests first (undefined symbols), then
implementation.

## What shipped

- **Migration `028_assets.sql`** (plan 014 renumbered):
  `fixed_assets(id, public_id, name CHECK non-blank, value piasters
  CHECK >= 0, acquired_at, branch_id MT7, created_at)`.
- **Store** (`internal/store/assets.go`): `AddAsset` (blank name /
  negative value refused with Arabic errors, zero allowed, branch
  defaults to 1), `ListAssets(scope)` + scoped total value.
  `ListExternalCosts(scope, from, to)` + total.
- **`GET /assets`** list + count + total, exact empty state
  «لا توجد أصول مسجلة» + 0.00. **`POST /assets`** create: strict EGP
  parser (`parseMoneyEGP`), optional `acquired_at` date validated,
  CSRF, 422 Arabic with form echoed, PRG 303, `asset.create`
  activity row (Arabic labels added), asset lands in session branch.
- **`GET /costs?from=&to=`** (default current month): external-work
  lines + total, exact empty state «لا توجد تكاليف شغل خارجي» +
  0.00 with the original's own message «لا توجد فواتير بها بنود
  يدوية في الفترة المحددة» under it; bad dates 422 Arabic.
- **Permission gates (Task 32 keys, wired now)**: `assets.view` and
  `external_costs.view` flipped from labelled-unwired to enforced in
  the catalogue. The catalogue has no `assets.create` operation
  switch, so POST /assets is gated on `assets.view` too (documented
  in the handler header). Anonymous 302, employee 403, explicit deny
  row blocks management on both pages.
- **Branch scope** on both pages unless `branches.cross`.
- **Templates** RTL, `body.assets-page` / `body.costs-page` scoped
  in `static/style.css`, zero inline style/script (asserted in
  tests). Routes in `cmd/server/main.go` (dashboard tiles /assets
  and /costs now resolve).

## External-costs source definition (honest)

No separate external-costs table was invented: the design doc
records the original page as listing invoices with manual lines in
the period, and the plan says "listing manual invoice lines for the
selected period" — so the source is invoice lines whose
`pricing_json` tab is `external`, on **finalised** invoices, period
by server-local calendar day (reports convention). Amount per line:
recorded `cost_piasters` when present/valid, else `qty ×
unit_price` recomputed; stored `line_total` never read. The page
states this source in a note.

**Gap, not hidden:** no pricing tab produces `tab=external` lines
yet (work-order form prices offset/digital; the external tab's
formula is still [يحتاج تحققًا] in the design doc), so /costs reads
empty until that producer lands. It invents no rows meanwhile.

## Tests

- Store: scoped list + exact totals (branch vs cross-branch),
  blank/negative refusal, zero allowed; external costs: finalised +
  tab + period + branch filtering, external_cost_piasters
  100000 preferred over cost_piasters 125000, qty 500 from
  pricing_json over stored 1, costless line unknown + excluded,
  tampered line_total ignored, bad/reversed
  dates refused.
- Handler: assets empty state 200 exact + 0.00, create exact
  piasters/branch/activity + total, invalid (blank/negative/abc/
  comma/3-decimals/bad date) 422 storing nothing; anon 302 both
  pages; employee 403 both + POST; deny-row management 403 both;
  costs empty state exact, seeded lines exact total 400.00 (external cost, not the 500.00 margin cost; unknown line labelled + exclusion note), period
  filter excludes November/other-branch, bad dates 422 Arabic;
  no-inline assertions.

## Verification

`gofmt -l .` clean, `go vet ./...` clean, `go build ./...` clean,
full `go test ./...` green (Go 1.27.5, CGO_ENABLED=0).

## Review round 1 fix

The three items above (external-cost preference, pricing_json qty,
unknown-excluded instead of qty×unit_price, producer text
corrected). Targeted store+handler tests green, gofmt/vet clean.
