# PrintFlow Go — Stage comparison checklist (Task 39)

> Filled 2026-12-12 from evidence already recorded in `HANDOFF.md` and
> `.superpowers/sdd/2026-12-11-printflow-go/progress.md`, merged as
> PR #81, then updated 2026-12-12 ~20:27 EET at head `origin/main`
> `b4b9506` (PR #83 merged 20:15 EET; #80 docs, #82 Stage 10 F1 portal,
> #83 Stage 10 F2 proofs), then updated again 2026-12-12 ~22:42 EET at
> head `origin/main` `9b1f842` (PR #98 merged 22:41 EET; Stage 10
> F1–F10 complete, Instinct #84–#90 fix batch #93–#96/#98 merged;
> heads go stale — verify current `origin/main`). Instinct evaluations through PRs #65–#79
> passed, and **the notes from those evaluations** were closed — that
> phrase covers only those evaluations' notes: not every note in the
> project, not the parent browser checkpoint, and not later notes
> (Instinct 2026-12-12 19:28 EET wording precision and 20:01 EET backup
> documentation, folded into README/HANDOFF/this checklist in the docs
> update that recorded them). The #65–#79 evaluations cover
> Task 36 print/CSV (#65), docs (#66), wallet-less expense branch scope
> (#67), external-SVG rejection (#68), `LogTx` atomicity (#69), Task 37
> seed (#70), docs (#71), Task 38 hardening (#72), typed validation
> errors (#73), docs (#74), Arabic 403 for bare `forbidden` refusals
> (#75), and docs/claim-precision updates (#76–#79). **A parent
> live-browser checkpoint is only marked done where
> that evidence exists.** Instinct's live execution of our build is recorded
> as exactly that — it is not the parent's side-by-side browser comparison
> against the original demo, and the two are never conflated below.
>
> Owner order 2026-12-12 02:52 EET («كمل باقي الخطة ومترجعليش») cancelled
> checkpoints as waiting gates; checkpoints are still reported to the parent
> after each stage and remain **pending** below until the parent runs them.
>
> Verdict key: **match** = same as original where the original was correct;
> **differ (intended)** = deliberately different because the original was
> wrong (bug fix / best practice, HANDOFF C8); **pending** = no evidence yet.

## Acceptance numbers (from the spec — the parent checks these in the browser)

| Item | Expected |
|---|---|
| Offset, no finishing (1000 flyers A4, couché 150g 70×100 @ 6, 8 pcs/sheet, SM102, 1 colour, waste 5) | pulls 125, sheets 130, paper 780, plates+print 230, cost **1010**, +20% profit → **1212**, −10% discount → 121.20, +14% VAT → 152.71, grand **1243.51** |
| Offset, with finishing (cut 0.05/pc + cellophane 3/sheet) | cost **1450**, after profit **1740** (original stays 1010/1212 — bug B1; ours must differ) |
| Digital (500 flyers) | 250 sheets, **2750** before finishing, **4250** after (8.50/pc) |
| Seed totals (Task 37 `-seed-demo`) | customers 15 / **60270**, suppliers 4 / **33500**, wallets 5 / **203752.77** (computed), December expenses 11 / **30230**, quotations 6 / **7347** (5 expired + 1 open as of 10 Dec 2026), employees 4, orders 16, activity rows 77 |
| Per-tenant limits (defaults) | users **5**, customers **500**, work orders **500/month**, invoices **500/month**, branches **3**, employees **10**, upload storage **1 GiB** real bytes (decremented on delete), file size **20 MiB** tenant default (effective cap on Task 35 endpoints = min(10 MiB endpoint cap, tenant limit)) |
| Tracking overdue filter | Audit target in the original demo: **16 → 5**. **Not a seed expectation:** the Task 37 seed's 16 orders are **4 overdue as of 10 Dec 2026** and **8 as of 12 Dec 2026** (due date passed, not delivered; the count moves with today's date) |
| Quotations | 6 total, only the genuinely open one counted open (original counts 6 open — bug B7) |

## Bug map B1–B13 (spec → owning task → evidence)

| Bug | Fix | Owning task(s) | Evidence recorded |
|---|---|---|---|
| B1 offset finishing not in total | finishing is a cost line before profit, all tabs | 11 | Instinct 05:31 EET: 1450/1740 stored, B1 absent |
| B2 customer search does not filter | real server search (name/phone, escaped LIKE) | 22–23 | Instinct 06:32 / 07:01 EET: search exact |
| B3 invoice add without validation | server validation (name required, qty > 0) | 15–16 | Instinct 05:31 EET: 422 Arabic rejections |
| B4 counters machine list empty | counters bound to the 4-machine catalog | 28 | Instinct 08:04 EET found a branch leak instead → fixed PR #55; caps documented |
| B5 duplicate paper at conflicting prices | UNIQUE (type, grams, size) | 14 | merged PR #32; Instinct 05:02 EET batch #30–#33 all passed |
| B6 unequal report comparison periods | equal-length comparison periods | 30 | Instinct 08:37 EET: B6/B8 passed |
| B7 expired quotations counted open | one computed status; counter = matching rows | 29 | Instinct 08:37 EET: B7 passed |
| B8 unexplained collections gap 5861.34 | line per collections component; sum test | 30 | Instinct 08:37 EET: B6/B8 passed |
| B9 employee performance zero | computed from actually assigned orders | 27 | defect found 07:33 EET (wrong identity join) → fixed PR #52, completed by `employees.user_id` in Task 32 (PR #56) |
| B10 nav/icons/tables on mobile | fixed nav from permissions table; embedded icons; responsive tables | 9 / 33 | dashboard merged PR #30; assets/costs PR #60 Instinct-verified 10:41 EET. No recorded side-by-side mobile comparison — parent checkpoint pending |
| B11 login screen hangs, no timeout/retry | no "preparing" screen; server answers or errors clearly | ADR-6 | real-server subprocess tests; Instinct 23:42 EET Chrome login 403 image → Arabic 403 page (FIX-2b) |
| B12 Enter in discount field wipes cart | cart = server-side draft invoice in DB | 15 | merged PR #33; Instinct 05:02 EET batch passed |
| B13 negative qty/profit/discount accepted | server validation (qty > 0, price ≥ 0, discount 0..subtotal, profit ≥ 0% floor) | 10 / 15–16 | Instinct 05:31 EET: negative inputs rejected 422; forged totals ignored |

---

## Stage 0 — Toolchain (Tasks 1–3)

- **Date:** 2026-12-11
- **Browser:** n/a (environment only)
- **Inputs tried:** `GOTOOLCHAIN=local go version` → `go1.27.5 linux/amd64`; module + config (Task 2); SQLite WAL + migrations (Task 3)
- **Verdict:** match (no original counterpart)
- **Notes:** Reviews clean; controller verification `go vet`, `go test ./...`, `gofmt -l` clean (progress.md). Pre-existing Go 1.26.0 at `~/go` left untouched; 1.27.5 at `~/go1.27.5`, first on PATH in login shells.

## Stage 1A — Multi-tenancy (MT1–MT8, MT5D, Tasks 5–7, FIX-1–4)

- **Date:** 2026-12-11 → 2026-12-12 (code complete; PRs #1–#20 merged)
- **Browser:** **parent checkpoint PENDING** — not run as a side-by-side comparison; gate overridden by owner 02:52 EET, checklist in HANDOFF §10 still stands for when the parent runs it
- **Inputs tried (recorded evidence):** Instinct evaluation 2026-12-11 23:42 EET (main + PR #5): P0 findings FIX-1 (server not serving), FIX-2 (favicon rotating login CSRF), FIX-3 (must-change not enforced), FIX-4 (logout honesty/Secure/lockout cap) — all fixed and merged. Instinct 03:09 EET: 4 blockers (tenant-admin routes 404 → FIX-WIRE #27; security headers → Task 9 #30; no super-admin bootstrap → FIX-BOOT #28; upload/workshop routes plan-covered). Instinct 05:02 EET: **full Stage 1A acceptance re-run from the normal run command passed**, blockers 1–3 explicitly closed.
- **Verdict:** differ (intended) — original has no login/tenancy at all; ours enforces sessions, tenant isolation, and the 8 limits above. Parent browser verdict: **pending**
- **Notes:** Tenant isolation + plan limits were explicitly **not** tested in Instinct's first evaluation (progress.md, finding 5) — do not cite that round for them; the 05:02 full acceptance re-run is the recorded evidence. Limits to trip once each at the parent checkpoint: 6th user, 501st customer, 501st work order/month, 501st invoice/month, 4th branch, 11th employee, over-1 GiB upload, over-cap file; delete-then-re-upload must succeed; branch-A user must not see branch-B orders; workshop view shows no prices.

## Stage 1 — Auth, permissions, headers, dashboard (Tasks 4, 8, 9)

- **Date:** 2026-12-12 (PRs #22, #23, #30 merged)
- **Browser:** **parent checkpoint PENDING** (original enters without login vs ours redirecting to `/login`; logout then direct URL must be refused)
- **Inputs tried (recorded evidence):** Instinct 05:02 EET (PRs #30–#33): all acceptance passed, blocker 2 (security headers) closed. Money helpers (Task 4) and router CSRF (Task 8) merged #22/#23.
- **Verdict:** differ (intended) — original has no authentication; ours refuses unauthenticated direct URLs. Parent browser verdict: **pending**
- **Notes:** `activity.export` was `Enforced=false` at this stage (export not built yet); it is `Enforced=true` since Stage 10 F6 (`GET /export/all.json` carries the activity log and requires the key, PR #88). Four switches remain `Enforced=false`: `customers.edit`, `suppliers.delete`, `expenses.delete`, `employees.attendance` (stub).

## Stage 2 — Pricing engine, offset + digital (Tasks 10–13)

- **Date:** 2026-12-12 (PRs #24–#26, #29 merged)
- **Browser:** **parent checkpoint PENDING** (same audit inputs in both systems)
- **Inputs tried (recorded evidence):** Instinct 04:02 EET (PRs #22–#25) and 04:30 EET (PRs #26–#29): all acceptance passed, no new defect. Acceptance numbers: offset 1010/1212/1243.51 without finishing, **1450/1740 with finishing**; digital 2750/4250. `SuggestPieces(21, 29.7, 70, 100) = 9` (plan's 8 corrected — max floor-fit, warning covers workshop practice).
- **Verdict:** match without finishing; **differ (intended, B1 fix)** with finishing. Parent browser verdict: **pending**
- **Notes:** Negative cost/VAT rejected (FIX-PRICE #31, sentinel errors).

## Stage 3 — Work order + invoice + server-side draft (Tasks 14–17)

- **Date:** 2026-12-12 (PRs #32, #33, #35, #36 merged)
- **Browser:** **parent checkpoint PENDING** (qty 0, empty name, qty −100, profit −50% in both; Enter in discount field keeps the draft)
- **Inputs tried (recorded evidence):** Instinct 05:31 EET (PR #35): all 8 acceptance criteria passed live — 1450/1740 stored, B1 absent, Arabic 422s, CSRF 403, forged totals ignored, overflow 422, `SuggestPieces=9`. Instinct 06:02 EET (PRs #36–#39): invoice IDOR/branch/print/finalise race exact.
- **Verdict:** differ (intended, B3/B12/B13 fixes). Parent browser verdict: **pending**
- **Notes:** Invoice line stored `qty=1 × after-profit`, real qty in `pricing_json` (recorded ruling).

## Stage 4 — Remaining nine pricing tabs (Tasks 18–21)

- **Date:** 2026-12-12 (PRs #37–#40 merged)
- **Browser:** **parent checkpoint PENDING — and load-bearing:** the nine tabs are basis-only with «تسعير مبدئي — لسه بيتراجع» labels until the parent/owner confirms exact formulas against the original (incl. `per_face = Rate × Sheets` before any faces-picker UI). Labels must not be lifted before that checkpoint.
- **Inputs tried (recorded evidence):** Instinct 06:02 EET: 54 pricing cases pass, **all [يحتاج تحققًا]** until the formula checkpoint. Instinct 06:32 EET (PRs #40–#41): 11 tabs, zero «قريبًا», 9 honesty labels present, offset still 1450/1740.
- **Verdict:** **pending** — basis maths verified, formula parity with the original explicitly not yet established. Do not claim match.
- **Notes:** No formulas were invented (owner ruling); tabs whose formula is unconfirmed stay labelled, never silently wrong.

## Stage 5 — Customers, suppliers, treasury, expenses (Tasks 22–25)

- **Date:** 2026-12-12 (PRs #41–#44 merged)
- **Browser:** **parent checkpoint PENDING** (search «كافيه» in both: original 15 rows, ours matches only; seed totals 60270 / 33500 / 203752.77 / 30230)
- **Inputs tried (recorded evidence):** Instinct 06:32 EET: customer search/limit/concurrency exact. Instinct 07:01 EET (PRs #42–#44): all passed live — customers/suppliers/expenses/treasury exact incl. payable 33500.00, wallet balance computed from movements, branch scoping no leak. Wallet-less expense later branch-scoped by PR #67 (merged; covered by the Instinct evaluations through #65–#79, which passed with those evaluations' notes closed — narrow scope, see header).
- **Verdict:** differ (intended, B2 fix); totals match the audit figures. Parent browser verdict: **pending**

## Stage 6 — Tracking, stages, employees, counters, live updates (Tasks 26–28, L1, L2)

- **Date:** 2026-12-12 (PRs #45–#49 merged; fixes #52, #54, #55, #57)
- **Browser:** **parent checkpoint PENDING** (overdue filter: audit target 16→5 in the original demo — the seed itself is 4/16 overdue as of 10 Dec 2026 and 8/16 as of 12 Dec 2026, so do not expect 5 from the seed; counters dropdown empty in original vs 4 machines in ours; live two-tab check). Note: Instinct's 08:37 EET evaluation did run **two Chrome tabs** updating live — that is Instinct's live check of our build, not the parent's side-by-side checkpoint.
- **Inputs tried (recorded evidence):** Instinct 07:33 EET: tracking (#45) all passed; employees (#46) two defects (11th employee 500 instead of 422 → fixed #54; wrong identity join → fixed #52). Instinct 08:04 EET: SSE (#48) all passed; counters (#47) branch leak → fixed #55; caps (reading ≤ 2,000,000,000, waste ≤ 10,000,000) documented. Instinct 08:37 EET (PRs #49–#51): live update in two Chrome tabs passed; tracking select not live-updated → fixed #57; badge colours blocked by CSP inline style → fixed #58/#59.
- **Verdict:** differ (intended, B4/B9 fixes); overdue 16→5 is the original demo's audit target for the parent to confirm side-by-side, **not** the seed's count (4/16 at 10 Dec 2026, 8/16 at 12 Dec 2026). Parent browser verdict: **pending**
- **Notes:** SSE frame contract `{order_public_id, stage, at, by_user}` — no prices. Machine-wide counter delta under `branches.cross` is a recorded coordinator decision (negative delta possible and legitimate).

## Stage 7 — Quotations, reports, activity log, users/permissions, assets/costs (Tasks 29–33)

- **Date:** 2026-12-12 (PRs #50, #51, #53, #56, #60 merged)
- **Browser:** **parent checkpoint PENDING** (quotations open-count in both; equal-length report periods; revoke `users.view` and confirm the page blocks — in the original the switch does nothing)
- **Inputs tried (recorded evidence):** Instinct 08:37 EET: B7, B6/B8 passed. Instinct 09:03 EET (PRs #52–#54): all passed. Instinct 10:41 EET (PR #60): all passed live, no defect — Stage 7 fully Instinct-verified (progress.md). Permissions: 16 screens + 30 operations enforced server-side, explicit deny wins, owner immune to deny, lockout guard (`ErrLastPermissionAdmin` → 422).
- **Verdict:** differ (intended, B6/B7/B8 fixes + permissions actually enforced). Parent browser verdict: **pending**
- **Notes:** `employees.attendance` honestly labelled incomplete (upload validates, stores nothing — PR #63). Reports show employee performance and user-assigned orders as two separate labelled sections, never merged.

## Stage 8 — Uploads + print/export (Tasks 34–36)

- **Date:** 2026-12-12 (PRs #62, #64, #65 merged; fixes #63, #66, #67, #68)
- **Browser:** **parent checkpoint PENDING** (upload script-bearing SVG + renamed `.php` in both — ours must reject/sanitise; print an invoice from both and compare numbers)
- **Inputs tried (recorded evidence):** Instinct 12:01 EET (PR #64): items 1–6 passed **101/101 live**; item 7 (external SVG `href`) was the known gap → fixed by PR #68 (external references rejected: href/CSS `url()`/`@import`/`image-set`/`image()`/SMIL/external DOCTYPE; only `#fragment` and embedded `data:image/png|jpeg|gif` allowed), merged. Task 36 print view + reports CSV (`reports.export` `Enforced=true`, formula-injection neutralisation on text cells only, numeric cells — including negatives — stay numeric) merged PR #65. Instinct evaluations through PRs #65–#79 (including #65 print/CSV, #67 expense branch scope, #68 external-SVG rejection, #69 `LogTx`) passed, with **those evaluations' notes** closed (narrow scope, see header).
- **Verdict:** differ (intended — original upload behaviour was inconclusive in the audit; ours allowlists + magic bytes + SVG sanitisation, stored outside web root under random names, served as attachment). Parent browser verdict: **pending**
- **Notes:** Effective file cap on the two endpoints = min(10 MiB endpoint cap, tenant `max_file_bytes` default 20 MiB); storage quota measured from real disk bytes, delete frees quota.

## Stage 9 — Hardening, seed parity, full comparison (Tasks 37–39)

- **Date:** 2026-12-12 (Task 37 merged PR #70; Task 38 merged PR #72; follow-ups #73 typed errors, #75 Arabic 403, docs #74/#76–#80 merged; **Task 39 = this checklist + regression run, merged PR #81** — merging the checklist is not completing the comparison below; head at this update `origin/main` `b4b9506`, PR #83 merged 20:15 EET, ~20:27 EET)
- **Browser:** **parent checkpoint PENDING** — full walk of all 15 pages in both systems with this checklist; light security re-run against ours (reflected XSS, SQLi, IDOR, CSRF, upload); no P0 open before owner sign-off. **Not done yet; nothing below claims it.**
- **Inputs tried (recorded evidence):** Task 37 seed totals asserted exactly in `internal/seed/demo_test.go` (15/6027000, 5 wallets/20375277 computed, 6/734700, …) and re-run idempotence; `-seed-demo` refuses a DB with real data. Task 38 hardening: robots deny-all default (`PRINTFLOW_ROBOTS_ALLOW` opt-in), generic error pages, typed validation errors (completed by #73; Arabic 403 for bare `forbidden` refusals by #75). Instinct evaluations through PRs #65–#79 passed with **those evaluations' notes** closed (narrow scope, see header) — that is Instinct's evidence, not the parent browser walk, which stays **PENDING** below, as does Stage 4 formula confirmation. Stage 10 has since completed (F1–F10 merged, #82–#92 with F10 landing via #97, plus fix batch #93–#96/#98) without closing this checkpoint. Task 39 regression (2026-12-12, run on the original Task 38 stack before the #73/#75 code follow-ups and not re-run on the rebased head; those follow-ups are covered by the Instinct evaluations just cited): `CGO_ENABLED=0 go test -p 1 -timeout 30m ./...` — **PASS, all 18 packages** (handler 708.383s). Race (`CGO_ENABLED=1`, gcc present): `go test -race -p 1 -timeout 60m ./...` passed every package except `internal/handler`, which hit the 60m test timeout under heavy shared-CPU contention (load average up to ~13.5 on 1.5 CPUs; stack in bcrypt `CheckPassword` during login, **zero `DATA RACE` reports**) and the run was then cut by a runtime restart before the last packages; those packages were re-run race-clean (`seed` 345.344s, `store` 87.603s, `tenant` 231.105s, `storage`/`templates`/`upload`/`workshop` ~1s each), and the handler package's 152 tests were re-run race-clean in five name shards (`-run '^Test[A-D]'` 741.958s, `E-I` 789.540s, `L-P` 1119.089s, `Q-S` 742.557s, `T-W` 1211.777s — together covering every handler test, zero `DATA RACE`). So: full suite green, race green package-by-package/shard-by-shard, but a single uninterrupted `go test -race ./...` invocation did **not** complete on this VM — recorded exactly, not claimed. `gofmt -l` clean, `go vet ./...` clean.
- **Verdict:** **pending** parent walk + security re-run
- **Notes:** Seed figures are the audit's; names/phones from the reports where given, clearly fake data elsewhere. Race summary, stated plainly: per-package/shard race runs green with zero `DATA RACE`; a single uninterrupted `go test -race ./...` did **not** complete on this VM (limits above) and is not claimed. Full non-race suite: `go test -p 1 ./...` PASS, 18 packages.

## Stage 10 — Best-practice features (Tasks F1–F10)

- **Date:** 2026-12-12 — **complete**: F1 portal #82 (19:56 EET), F2 proofs #83 (20:15), F3 notifications/follow-ups #84, F4 payments/aging/statements #85, F5 purchase orders #86, F6 backup/restore/export #88 (docs #87), F7 VAT #89, F8 shipments #90, F9 barcode/labour #91, F10 live portal #92 landing via merge #97 (per-token SSE cap 16); Instinct #84–#90 evaluation (21:31 EET) fix batch #93–#96/#98 merged. Snapshot head `9b1f842` ~22:42 EET — heads go stale. Stage 9's parent comparison above is still pending and is not closed by Stage 10 completing
- **Browser:** **parent checkpoint PENDING (future)** — portal link as customer vs tampered token (404), proof approval moving due date, partial payment + aging, PO partial receipt, backup/JSON export with no credential fields, VAT report sums, shipment not moving stage, job-code scan labour minutes, live portal status update without refresh; then re-run the Stage 9 security checklist (Stage 9 sign-off does not carry forward).
- **Inputs tried:** F1–F10 code merged (#82–#92/#97, migrations 030–037) plus fix batch #93–#96/#98; no parent browser evidence recorded here for them yet, and Instinct's final evaluation of the #91–#98 batch is still pending
- **Verdict:** **pending**
- **Notes:** Best-practice features from GitHub research (portal signed links, WhatsApp notifications via the existing Gowa gateway, backup/export). Built: F1–F10 all merged, including automated per-shop backup/export (F6); the manual full-`DATA_DIR` backup/restore procedure (stop all writers or one consistent snapshot of DBs+files, WAL travels with its DB, `-shm` guarantees nothing, restore stopped into a clean writable `DATA_DIR`, runtime config incl. required `SESSION_SECRET` kept separately, trial-restore verifies DBs/files not just an HTTP round) is documented in README per Instinct 2026-12-12 20:01 EET.

---

## Parent final browser pass (Stage 9 checkpoint — to fill in)

- **Date:** _pending_
- **Browser:** _pending_
- **Inputs:** all 15 pages side-by-side with the acceptance numbers above; security re-run: reflected XSS, SQLi, IDOR (customer/invoice/upload public IDs), CSRF (missing/invalid token on state-changing POSTs), upload (script SVG, external-ref SVG, renamed executable)
- **Verdict:** _pending — do not sign off with any P0 open_
- **Notes:** Stage 4 formula confirmation and the Stage 1A limit-trip list are the two oldest pending items; both are itemised in their sections above.
