# Stage 4 parity harness + 15-page HTTP tour

Purpose: pin down, for the nine basis-only pricing tabs, (a) the exact
formula this rebuild currently implements, (b) exact test cases with
our expected cost, and (c) empty columns for the original demo's
result and the verdict, so the original-evidence pass is a fill-in
exercise, not a re-derivation. It also records the seeded 15-page
HTTP tour of this rebuild.

**Status of the nine tabs: basis-only, «تسعير مبدئي — لسه بيتراجع».**
No formula below is confirmed against the original yet. Every
verdict is **pending original evidence** until someone runs the same
inputs in the original demo (https://printflow.oneclick.work/demo)
and fills the columns in. Do not treat any expected cost here as
parity.

Conventions for every case: profit 0%, no discount, and the figure
compared is the **cost before VAT** (the basis cost; with profit 0%
that equals the after-profit line amount). Money is EGP. Where the
original only shows a VAT-inclusive grand total, divide out the 14%
VAT (or record both figures) before comparing.

## 1. The nine basis tabs — current formula, inputs, open questions

Source: `internal/pricing/*.go` (services has no pricing function —
it is computed inline in `internal/handler/workorder.go`,
`priceServicesLine`). Each basis cost then goes through the shared
pipeline in `internal/pricing/pricing.go`:
`afterProfit = cost + RoundHalfUp(cost × profitPct / 100)`, then
discount, then 14% VAT on the discounted net.

| Tab | Current formula (basis) | Inputs | Open questions for the original |
|---|---|---|---|
| outdoor (أوت دور / إن دور + DTF) — `OutdoorCost` | each dimension is first rounded to the nearest 0.1mm, then `cost = RoundHalfUp(widthM × heightM × pricePerSqM × qty)` rounds the cost half-up to whole piasters (e.g. 0.000149m × 1m @ 10000/m² stores 1.00, not 1.49) | width (m), height (m), price per m², qty | Minimum billable area? Area/dimension rounded up (whole/half metre)? Is DTF per m² like outdoor, or per linear metre of roll (and what roll width)? |
| silkscreen (سلك سكرين) — `SilkscreenCost` | `cost = colours × qty × pricePerColour` | colours, qty, price per colour per piece | Screen/setup fee per colour? Minimum quantity or minimum charge? Per-colour price tiered by qty? |
| laser (ليزر) — `LaserCost` | minutes are first rounded to the nearest 0.000001 minute, then `cost = RoundHalfUp(minutes × pricePerMinute)` rounds the cost half-up to whole piasters (e.g. 0.00000149 minute @ 1000000/minute stores 1.00, not 1.49) — qty is recorded but **not** in the cost; material is validated (أكريليك، MDF، خشب، جلد، زجاج، معدن) and recorded, with **no price effect** | total minutes for the job, price per minute, material, qty (record only) | Priced per minute, per cm of cut length, or both? Material price table (does material change price)? Setup fee / minimum charge / minimum minutes? Is minutes per piece or per job? |
| carton (كرتون) — `CartonCost` | `cost = qty × unitPrice` | qty (boxes), price per box | Die-cut/setup fee? Per-piece price tiered by qty? Minimum quantity/charge? |
| external (شغل خارجي) — `ExternalCost` | `cost = externalCost + RoundHalfUp(externalCost × marginPct / 100)`; a further profit % can still apply on top via the pipeline (form defaults it to 0) | total external cost, margin % | Margin % on cost (as here) or on price? Transport/handling fee on top? |
| direct (منتجات بيع مباشر) — `DirectSaleCost` | `cost = qty × tierPrice`, first tier whose inclusive qty range covers qty wins; top tier may be open-ended | qty, up to 3 tiers (min qty, max qty or open, unit price) | Tier selected by quantity (as here)? Stock deducted on sale? |
| services (مطبوعات ورقية وخدمات) — `priceServicesLine` (handler) | `cost = qty × unitPrice` (honest services line; no pricing function invented) | qty, unit price | What does this tab actually contain in the original — paper prints priced how, which preset services/prices? |
| ncr (دفاتر NCR) — `NCRCost` | `cost = copies × colours × qty × unitPrice` | copies (original + copies), colours, qty (books), unit price | Price per book or per copy? Perforation/numbering fees? Do colours change the price (as the basis assumes)? |
| books (كتب ونوتات) — `BooksCost` | `cost = pages × qty × bindingPrice` | pages, qty, binding price per page | Per-page print price separate from binding? Cover type changes price? |

## 2. Exact test cases (profit 0%, expected cost = ours)

Run each case in the original with the same inputs, record its cost
(before VAT) in «Original result», and set the verdict to match /
differs (with the difference explained) — until then every verdict
stays **pending original evidence**.

| # | Tab | Inputs | Our expected cost (EGP) | Original result (EGP) | Verdict |
|---|---|---|---:|---|---|
| 1 | outdoor | 2×1 m @ 100/m², qty 1 | 200.00 | | pending original evidence |
| 2 | outdoor (edge) | 0.5×0.4 m @ 100/m², qty 3 | 60.00 | | pending original evidence |
| 3 | outdoor/DTF (same inputs as #2, DTF mode if the original separates it) | 0.5×0.4 m @ 100/m², qty 3 | 60.00 | | pending original evidence |
| 4 | silkscreen | 2 colours, qty 100 @ 5/colour | 1000.00 | | pending original evidence |
| 5 | silkscreen (edge) | 1 colour, qty 10 @ 5/colour | 50.00 | | pending original evidence |
| 6 | laser | 30 min @ 2/min, acrylic (أكريليك), qty 1 | 60.00 | | pending original evidence |
| 7 | laser (edge — qty probe) | 10 min @ 3/min, acrylic, qty 5 | 30.00 (qty not in cost) | | pending original evidence |
| 8 | laser (material-change probe) | 30 min @ 2/min, qty 1, repeat per material: MDF، خشب، جلد، زجاج، معدن | 60.00 each (material has no price effect) | | pending original evidence |
| 9 | carton | qty 100 @ 10/box | 1000.00 | | pending original evidence |
| 10 | carton (edge) | qty 5 @ 10/box | 50.00 | | pending original evidence |
| 11 | external | cost 1000, margin 20% | 1200.00 | | pending original evidence |
| 12 | external (edge) | cost 333, margin 10% | 366.30 | | pending original evidence |
| 13 | direct | tiers 1–99 @ 10 / 100–499 @ 8 / 500+ @ 6, qty 100 | 800.00 | | pending original evidence |
| 14 | direct (edge) | same tiers, qty 99 | 990.00 | | pending original evidence |
| 15 | direct (edge) | same tiers, qty 500 | 3000.00 | | pending original evidence |
| 16 | services | qty 10 @ 25 | 250.00 | | pending original evidence |
| 17 | services (edge) | qty 3 @ 33.33 | 99.99 | | pending original evidence |
| 18 | ncr | copies 3, colours 2, qty 10 @ 5 | 300.00 | | pending original evidence |
| 19 | ncr (edge) | copies 2, colours 1, qty 1 @ 5 | 10.00 | | pending original evidence |
| 20 | books | pages 100, qty 10 @ 0.50/page | 500.00 | | pending original evidence |
| 21 | books (edge) | pages 1, qty 1 @ 0.50/page | 0.50 | | pending original evidence |

Notes on the probes: #2/#3 test minimum-area/rounding and whether
DTF is really per-m²; #5/#10/#19/#21 test minimum charges at small
quantities; #7 tests whether laser minutes are per job or per piece;
#8 tests a material price table; #12 tests margin rounding
(333 × 10% = 33.30 exactly); #14/#15 test tier boundaries.

## 3. Seeded 15-page HTTP tour of this rebuild

Run 2026-12-13 (EET) against `main` at `a57d673`, locally only:
binary built with Go 1.27.5 (`~/go1.27.5`), fresh `DATA_DIR` under
`/tmp`, throwaway `SESSION_SECRET` / `PRINTFLOW_ADMIN_PASSWORD` in
the environment only (never committed), super-admin bootstrapped and
forced password changed through the UI, tenant created on
`/admin/tenants`, demo data seeded with the product's own
`-seed-demo` CLI before the tenant owner's first login, then the
owner logged in (forced change completed) and every page fetched
over HTTP with a cookie jar + CSRF tokens taken from the rendered
forms, redirects not followed. This is an HTTP tour of the rebuild,
**not** a browser comparison against the original — that comparison
is the pending original-evidence pass above.

| Page | Status | Actual seeded figures seen |
|---|---:|---|
| `/` (dashboard) | 200 | today's sales 0.00; work orders this month 16; customer receivables 60270.00; low-stock alerts 0 |
| `/work-orders/new` | 200 | all 11 pricing tabs render; the 9 basis tabs carry the «تسعير مبدئي — لسه بيتراجع» label; customer picker lists the 15 seeded customers |
| `/work-orders` | 200 | 16 seeded orders with stages/totals (e.g. invoice 15 = 11400.00, invoice 7 = 13680.00, late flags shown) |
| `/quotations` | 200 | 6 quotes totalling 7347.00 (1850 + 1500 + 1250 + 980 + 876 + 891); on 2026-12-13 only 1 is still open (1850.00, valid to 2026-12-24) and 5 show expired — date-dependent, as designed |
| `/treasury` | 200 | wallet total 203752.77 (45252.77 + 125000.00 + 18500.00 + 12000.00 + 3000.00); 11 movements |
| `/customers` | 200 | count 15; total customer debt 60270.00 |
| `/suppliers` | 200 | count 4; total owed to suppliers 33500.00 |
| `/expenses` | 200 | count 11; total expenses 30230.00 |
| `/costs` | 200 | period 2026-12-01..2026-12-31; external-work cost total 0.00 (seeded invoices carry no external lines) |
| `/catalog/papers` | 200 | catalog empty («الكتالوج فاضي لسه») — the demo seed creates no paper catalog rows |
| `/assets` | 200 | 0 assets; total value 0.00 |
| `/employees` | 200 | 4 seeded employees (salaries 7000/6500/5500/4500) |
| `/activity` | 200 | 78 entries (77 seeded + the owner's login), paged 50/page |
| `/reports` | 200 | Dec 2026 vs equal-length previous period (2026-10-31..2026-11-30); 16 finalised invoices; sales before VAT 72650.00; VAT 10171.00; grand 82821.00; expenses 30230.00; 16 lines of unknown cost honestly excluded from profit |
| `/users` | 200 | owner listed; permission catalogue explained; owner permissions fixed |

Seed-number check against the audit figures: customers debt
60,270 ✓ · suppliers 33,500 ✓ · treasury 203,752.77 ✓ · quotes
7,347 (all six; open subset is date-dependent) ✓ · expenses
30,230 ✓.

### Internal-link sweep

Every internal `href` found on the 15 pages (107 distinct links,
including all 15 customer profiles and each order's die-cut/proofs/
shipments/ticket links) was fetched with the owner's session.
No 500s. Two findings:

1. **Defect (FIXED): dashboard tile «الخامات والمخزون» linked to
   `/products`, which returned 404.** The real catalog page is
   `/catalog/papers` (200, above) but nothing on the dashboard linked
   to it — a user-visible dead link on the home page. Fixed in its
   own PR (`fix/dashboard-products-tile`): the tile now points at
   `/catalog/papers`, with the dashboard test asserting the new href.
2. **By design, recorded for honesty: every seeded order's
   «تذكرة الشغل» (work ticket) link returns 422.** The ticket is
   hard-blocked without an approved proof
   (`internal/handler/proofs.go`), and seeded orders have no proofs,
   so all 16 ticket links 422 with the Arabic block message. The
   tracking page still renders the link for every order regardless
   of proof state — a UX papercut, not a broken route.

Everything else returned 200, including `/counters`, `/follow-ups`,
`/purchase-orders`, `/scan`, the reports CSV/VAT links, and
`/static/style.css`.

## 4. What remains

- Run §2's 21 cases in the original demo and fill in «Original
  result» + verdicts; update any basis formula (and its tests) that
  differs, per HANDOFF §7.2 — no invented formulas.
- ~~Fix the `/products` dashboard tile (defect 1 above) in its own PR.~~
  Done (`fix/dashboard-products-tile`): tile points at `/catalog/papers`.
- The full browser comparison of all 15 pages against the original
  and the security re-test (Stage 9 remainder) are still pending;
  this HTTP tour of the rebuild does not replace them.
