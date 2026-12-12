# Task 30 Report — Reports, equal-period comparison (Stage 7, audit B6+B8)

Branch `feat/task30-reports` stacked on Task 29 (`6554248`). TDD: store + handler tests written first, confirmed red (undefined symbols), then implemented.

## Decisions (brief left them open)

- **Comparison period (B6)**: inclusive calendar dates; previous period has EXACTLY the same number of days and ends the day before `from`. Dec 1–31 (31d) → Oct 31–Nov 30. Never Nov 1–30, never Nov 1–10.
- **Period membership**: server-local calendar day, `date(created_at,'localtime') BETWEEN from AND to` — the same convention as the invoices/month limit. Expenses use `spent_at`.
- **Profit**: gross profit on cost-known lines only = (their subtotal) − Σ `pricing_json.cost_piasters` (the line's total cost as the calculators record it, not per unit). Lines with no usable cost (`{}`, missing, malformed, negative/fractional) are counted as unknown with their subtotal shown, excluded from profit, never invented. VAT never enters profit. Net = gross profit − period expenses.
- **Collections (B8)**: every wallet movement in the period lands in exactly one of three always-listed named components — وارد يدوي / صادر مصروفات / صادر يدوي — signed (out negative), summing exactly to the net total by construction. Expense source = the `مصروف: ` label prefix `AddExpense` writes; movements have no source column/FK, so the prefix is the only marker (a manual movement typed with that prefix would land in the expense component — documented in code).
- **Expenses branch rule**: an expense inherits its wallet's branch; wallet-less expenses belong to no branch, join the total only in cross-branch scope, and are always reported separately (`ExpensesNoWallet*`, page note in branch scope) — never silently dropped or double-counted.
- **Employee counts**: Task 27 `EmployeeOrderCounts` reused as-is (all assigned orders; orders have no completion date to period-filter honestly) and labelled as such on the page.
- **Bad dates**: 422 Arabic with the form echoed, never a silent default. A missing from/to defaults independently to the current month's first/last day.
- **Bars**: server-rendered SVG `rect` width attribute (0–200px, per-row scale, negatives draw no bar); all styling in `/static/style.css` (`body.reports-page`). No inline style/script — CSP `default-src 'self'` satisfied.

## What was built

- **Store `internal/store/reports.go`**:
  - `ComparisonPeriod(from, to)` — equal-days previous period, Arabic validation errors.
  - `MonthlySummary(ctx, scope, from, to)` from source rows only: finalised-invoice count, subtotal/VAT/grand recomputed per invoice from lines (`qty × unit_price`, VAT 14% half-up per invoice like `InvoiceTotals`, stored `line_total` never read), average order (grand/count half-up, 0 when none), cost/profit as above, expenses total/count (+ wallet-less subset), B8 collections components + in/out totals, per-wallet reconciliation (opening, start-of-period, period in/out, end-of-period, current via the treasury `walletBalanceExpr`), top 5 customers (NULL customer links excluded, honest empty), top 5 services by label, employee counts. Branch-scoped unless cross-branch.
- **Handler `internal/handler/reports.go` + RTL template `reports.html`**:
  - `GET /reports?from=&to=` default current month; summary/comparison table (current, equal-days previous, % change — `—` when previous ≤ 0, never divide-by-zero), collections components table, wallet reconciliation table, top customers/services, employees, honesty notes (unknown-cost lines, wallet-less expenses).
  - Gate: auth required (anon 302 /login); `workshop.CanSeePricing` — workshop/designer 403 with no numbers; system session 403 Arabic like the other tenant pages. GET only, CSRF n/a.
- **Route** in `cmd/server/main.go` (`GET /reports` — the dashboard tile target now resolves); template embed in `internal/templates/templates.go`; reports CSS appended to `static/style.css`.

## Tests

- Store `TestComparisonPeriodEqualDays`: exact dates incl. Dec 31d→Oct 31–Nov 30, year edge, leap Feb, single day; invalid/reversed/non-real dates refused.
- Store `TestMonthlySummarySeeded` (seeded Dec 2026, one tampered `line_total`, draft + out-of-period + branch-2 rows): sales 32000/4480/36480 exact, avg 18240, cost 16000 known / 1 unknown line (subtotal 10000) excluded, gross profit 6000, expenses 9000/2 + wallet-less 3000/1 separate, net −3000, components (35000 / −9000 / −2000) sum to net 24000, wallet reconciliation balances and current matches `WalletBalance`, top customers/services, employee counts; cross-branch joins branch-2 + wallet-less expense.
- Store `TestMonthlySummaryEmptyPeriod`: honest zeros, avg 0, components listed summing to 0, wallets reconcile at opening, bad/reversed dates refused.
- Handler: anon 302; workshop + designer 403 (no numbers leaked); management 200 with current/comparison grand, `+100.0%`, comparison dates, components, wallet, SVG, and no `<style`/`style=`/`<script`; bad/reversed/non-real dates 422; default = current month with `—` % change on empty comparison.
- One test assertion corrected during development: `html/template` escapes `+` as `&#43;` (browser renders `+100.0%`); assertion checks the escaped form.

## Verification

- `gofmt -l .` clean, `go vet ./...` clean (CGO_ENABLED=0, Go 1.27.5).
- Full suite `go test ./...` green, all packages.
- Commit + push on `feat/task30-reports`; no PR/merge per brief.
