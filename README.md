# PrintFlow Go

**[English](README.md) · [العربية](README.ar.md)**

### A multi-tenant print-shop management system — from pricing to delivery, in one static binary.

Arabic RTL first. Go + SQLite. Every shop sees only its own data, branch-scoped work stays in its branch (customers and suppliers are shared across a tenant's branches), the workshop moves jobs without ever seeing prices, and the customer follows their order live from a private link.

⭐ *Found it useful? Star the repo — it helps other print shops and developers find it.*

[![Go 1.27.5](https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![SQLite per tenant](https://img.shields.io/badge/SQLite-per--tenant-003B57?logo=sqlite&logoColor=white)](https://www.sqlite.org)
![Arabic RTL](https://img.shields.io/badge/Arabic-RTL-2E7D32)
[![License: Proprietary](https://img.shields.io/badge/License-Proprietary-B71C1C)](LICENSE)
![Platforms: Windows | macOS | Linux](https://img.shields.io/badge/Platforms-Windows%20%7C%20macOS%20%7C%20Linux-455A64)
[![GitHub stars](https://img.shields.io/github/stars/compnew2006/printflow-go?style=flat&label=Stars)](https://github.com/compnew2006/printflow-go)

![PrintFlow Go dashboard — demo seed data, as of 14 December 2026](docs/assets/dashboard.png)

*Dashboard with demo seed data, as of 14 December 2026 — the UI may have changed since; refresh this screenshot when it does.*

> The UI is Arabic (RTL, Egyptian dialect), currency is Egyptian pounds, VAT is 14%. There is **no production deployment yet**; the first official release, [v0.1.0](https://github.com/compnew2006/printflow-go/releases/tag/v0.1.0), is published for local evaluation by authorised users. Note the server binds loopback (`127.0.0.1`) by default for safe local use; set `HOST=0.0.0.0` only when you deliberately serve a network. The licence is **proprietary, evaluation only** (see [Licence](#licence)).

---

## What is it, and who is it for?

PrintFlow Go runs the whole print-shop workflow in one place: pricing for 11 kinds of work (offset, digital, laser, silkscreen, carton, DTF and more), work orders with live production stages, invoices and quotations, customers, suppliers, treasury and expenses, paper and materials stock, employees and machine counters, reports, and a customer portal where each customer follows their own order in real time.

It is a from-scratch reimplementation of **OneClick Print / PrintFlow** (original demo: https://printflow.oneclick.work/demo) after a full audit of it — an 11-page functional audit and an 8-page security audit — fixing every defect and vulnerability the audit found instead of carrying them over (see [Why rebuilt?](#why-rebuilt)).

| Role | What they get |
|---|---|
| Shop owner / management | Pricing, profit, payments and reports in one place; branch-scoped records stay in their branch unless explicitly granted cross-branch access; customers and suppliers are tenant-shared |
| Workshop | Job stages, machines, moving work forward — **with no prices anywhere** |
| Designer | The design stage alone, handing off to printing — also with no prices |
| Customer | A private link showing only their own quotes, invoices and live order status |
| System operator (super-admin) | Many shops (tenants) on one binary, each with its own separate SQLite database file and its own usage limits |

---

## Modules and features

### The 15 core modules

| # | Module | What it does | Real numbers |
|---|---|---|---|
| 1 | Dashboard | Live KPIs from the data: today's sales, this month's orders, customer receivables, out-of-stock alerts (stock rows at quantity 0 only — there is no reorder threshold) | — |
| 2 | Work orders & pricing | One work order, 11 pricing tabs, one server-side pricing pipeline: cost → profit → discount → 14% VAT | 11 tabs (2 verified to the piaster + 9 marked "preliminary pricing") |
| 3 | Tracking & stages | One state machine for all work, live updates over SSE on the tracking page (and the customer portal) | 6 stages: new, design, printing, finishing, ready for delivery, delivered |
| 4 | Quotations | Status computed from dates (expired quotes never count as open), convert to invoice behind a permission | — |
| 5 | Treasury | Wallets and movements; balance computed from movements, never stored; a wallet-funded expense above the wallet's computed balance is rejected atomically; a manual "out" movement is **not** balance-checked (it may record an overdraft or correction) | — |
| 6 | Customers | Real server-side search, IDOR-safe customer profile, debts, statements, aging, partial payments | Random public IDs in URLs |
| 7 | Suppliers | Payables and purchase orders with partial receiving | — |
| 8 | Expenses | Branch comes from the paying wallet (a wallet-less expense is tenant-level, visible cross-branch only), plus external-work costs | — |
| 9 | External-work costs | Cost of work produced outside the shop | — |
| 10 | Materials & stock | Paper/materials catalogue (coated, bristol, duplex, kraft… weights and sizes), sheet/waste calculator with auto-suggestion | Unique constraint: the same paper can never carry two prices |
| 11 | Fixed assets | Register of shop assets and their value | — |
| 12 | Employees & payroll | Employees, payroll, shift settings, machine counters with a no-go-back guard, branch-scoped | Excel attendance import is still a stub — it checks only that an `.xlsx`/`.xls` file was uploaded within the size cap and does not read, parse or store its contents (see Known limits) |
| 13 | Activity log | For audited business mutations, the activity row is written atomically in the same transaction as the change; a few audit rows are separate best-effort writes instead (login/logout, backup download/restore and the `/export/*` downloads — customers/invoices CSV and all.json; the reports and VAT CSVs write no activity row — a log failure there is server-logged and does not block the action) — and many, but not every, creates are audited (e.g. purchase-order and supplier creation currently write no activity row); exportable | — |
| 14 | Reports | Equal-length period comparison, wallet reconciliation, top customers/services, VAT report, formula-injection-safe CSV export | 14% VAT by invoice finalise date |
| 15 | Users & permissions | Server-enforced permission catalogue; an explicit deny wins | 18 screens + 44 operations = 62 switches, 3 not yet enforced and honestly labelled |

### Stage 10 features

| Feature | What it does |
|---|---|
| Customer portal | Private link per customer (random token stored hashed, 30-day expiry, revocable and re-issuable): only their own quotes, invoices and orders |
| Proof approval | Customer approves or rejects with a note, versioned; approval moves the job from design to printing and recomputes the delivery date. PDF/AI proofs also get a warning-only print-readiness summary («جاهزية طباعة») at upload — page size in mm, TrimBox/BleedBox presence, font-embedding evidence, RGB-vs-CMYK and image dimensions — shown to staff and to the customer before the approve button; it never blocks upload or approval, and an unreadable file just says the check could not run. It is a partial scan (no effective ppi, ink coverage, ICC/output-intent, overprint or transparency checks; dictionaries hidden in compressed object streams are invisible to it), not a preflight pass |
| WhatsApp notifications | Through the owner's own GOWA gateway (no new provider, no secrets in code): automatically on "ready for delivery" and on invoice issue; follow-ups for quiet quotes and unpaid invoices are **manual** — staff send each one from the follow-ups chase list, nothing is chased automatically |
| Partial payments & aging | Payments against invoices, debt aging, statements reconciled with balances |
| Purchase orders | Supplier orders with partial receiving |
| Backup, restore & export | Full tenant backup (databases + files) and CSV/JSON export, permission-gated per section |
| VAT report | Value-added tax by invoice finalise-date period |
| Shipments & delivery | Shipments with an event log through to delivery |
| Barcode/QR scan & labour time | Floor-stage scanning and labour-time measurement, with 60-second scan de-duplication |
| Live portal status | The customer's order status updates in their portal, scoped to their token only: the first 4 job rows over SSE, any rows beyond those 4 by 15-second polling |
| Storefront custom requests | Public per-tenant shop page (`/shop/{slug}`, no account): custom-print request with optional design file lands in a staff inbox; staff price it (quotation + draft invoice + work order), the customer approves price and proof from a request-scoped link (`/r/{token}` — that request only, never the customer portal or history), then it converts to a finalised invoice — payment at the shop or by bank transfer, no online gateway. Public submits are rate-limited (per IP, per tenant, per phone) and capped (pending requests, quarantined new customers). Behind a reverse proxy all submitters share the proxy IP (X-Forwarded-For is not trusted), so the per-IP cap becomes a second tenant cap — enforce a real per-IP limit at the proxy |

### POS cashier

| Feature | What it does |
|---|---|
| POS cashier (EgyPrint item 1, PR #120) | Terminals, cashier shifts with open/close reconciliation (expected vs actual per payment kind, plus variance), a product grid over the existing catalogue (papers + finishing services) alongside POS-only products, and refunds from shift orders. Checkout reuses the normal invoice/payment/treasury path — no parallel sales system. Payment methods (cash/card/transfer) may carry an optional fee %: the surcharge is that percentage of the VAT-inclusive sale total, **rounded half-up to the nearest piaster**, stored exactly in `invoices.fee_amount` (not an invoice line, outside the VAT base) and added to the invoice grand total |

> **Honestly:** barcode/QR codes are currently printed as **text**; rendering the code image itself is documented follow-up work.

### EgyPrint items 2–6 (all merged)

| Item | What it does |
|---|---|
| 2 — Storefront + custom requests (#125) | See "Storefront custom requests" above |
| 3 — Area/linear pricing + price levels (#132) | Price by size (length × width cm × price/m², or per linear metre, optional minimum area) on invoice drafts and real quotation lines; retail/trade/wholesale price levels on the customer and the catalogue (empty level price falls back to retail), applied server-side when a line is added and in the POS grid |
| 4 — Product BOM + job profitability (#134, follow-ups #139/#141) | A product's bill of materials over the existing paper stock (fixed per invoice line / per unit / per m² / per linear metre, plus waste %); stock is deducted at invoice finalise and at ready/delivered, never below zero and never twice; the recipe is frozen at finalise (invoices already finalised before the freeze shipped were backfilled with the recipe as of upgrade time, not their historical recipe — that old-tenant upgrade path is untested), and job profitability in Reports nets revenue against consumed material and other costs (POS refunds deducted by their ex-VAT share) |
| 5 — Sheet-cut calculator (#138) | `/sheet-cut-calculator`, no storage: sheet/piece size, kerf between pieces, quantity, sheet price, optional 90° rotation → pieces per sheet, sheets needed, waste %, total and per-piece cost, with a server-drawn SVG layout |
| 6 — Simple mode + obligations (#142) | Per-user simple mode (hides advanced accounting/admin tiles and links — display only, permissions unchanged) and hide-amounts masking on the dashboard and obligations page; a setup checklist derived from existing data; an installation calendar on work orders; recurring obligations (weekly/monthly/quarterly/yearly with advance warning) whose payment records a normal branch-attributed expense and advances the due date one period, double-pay guarded |

Fixes merged along the way: POS refund UI (#126), exact payment-fee rounding (#127), work-order fee display (#131), POS customer linking + live price preview (#137), BOM fixed-per-line naming + refund-aware profitability (#139), BOM edit/disable + recipe freeze (#141), POS visitor-level redirect (#143), externally-finalised POS cart reads empty + customer repick (#144), sheet-cut columns/rows label (#146), POS visitor card level from the page preview only (#147), obligations controls hidden without `expenses.create` (#148).

---

## Why rebuilt?

Auditing the original demo found problems that cannot ship in a production system. All of them are fixed here and covered by tests:

| Problem in the original | PrintFlow Go |
|---|---|
| **No login at all** — any direct URL opened customer and treasury data; logout was cosmetic | Server session on staff pages; the customer portal is separate and uses its own private token link, not a staff session. Logout really revokes the session |
| **IDOR** — sequential IDs (`customer_profile.php?id=1…15`) exposed other customers | Random public IDs in URLs; isolation at the data layer, not the UI |
| **Offset finishing never added to the total** — 1,010 instead of 1,450 EGP [confirmed critical defect] | Mandatory fix in the pricing engine, proven by an acceptance test with exact numbers |
| Add-to-invoice with no validation (empty name + quantity 0 = phantom line); negative quantity and profit accepted | Server-side validation on every input; negative profit rejected (floor 0%) |
| Customer search did not filter; machine-counter dropdown was empty | Real server-side search; counters wired to the machine catalogue |
| Report comparison over unequal periods; expired quotes counted as "open" | Equal-length period comparison; quote status computed from its date |
| No CSP, HSTS or CSRF protection; permissions were UI-only and never saved | Security headers (HSTS only when the request arrives over TLS, never on plain HTTP), CSRF on every mutating POST, permissions enforced on the server |
| Duplicate stock paper with conflicting prices | Unique catalogue constraint: the same paper can never carry two prices |

---

## Run it in two steps

**Who this is for:** the owner and users the owner has authorised in writing (e.g. under a commercial licence). The [licence](#licence) itself allows viewing the source and running official release binaries for evaluation only — it does not grant a general right to copy, modify, build or run the source, and the official [v0.1.0 release binaries](https://github.com/compnew2006/printflow-go/releases/tag/v0.1.0) may be downloaded and run for evaluation only. Do not follow these steps unless you are authorised.

**Requirements:** Go 1.27.5 to build from source. There is no production/server deployment in this version, and the binary binds loopback (`127.0.0.1`) by default; set `HOST=0.0.0.0` only to serve a network deliberately.

### Step 1: build and run

```bash
git clone https://github.com/compnew2006/printflow-go.git
cd printflow-go

# No env vars needed: double-click the release binary (Windows/macOS/Linux)
# or run from source. First run generates the session secret into
# data/session-secret and a first-login password shown in the console
# and saved in data/first-login.txt, then opens your browser.
# Optional overrides: SESSION_SECRET, PRINTFLOW_ADMIN_PASSWORD (first
# run), HOST (default 127.0.0.1), PORT (default 8080; busy ports fall
# through to the next ones), DATA_DIR (default: existing ./data with system.db if present, else a data folder next to the binary),
# PRINTFLOW_NO_BROWSER=1 to not open the browser (opening is not
# terminal-gated, so headless servers/tests should set it).
go run ./cmd/server
# PrintFlow Go listening on 127.0.0.1:8080
# Open: http://localhost:8080
```

Or one static binary (Windows, macOS and Linux — pure Go, no CGO):

```bash
CGO_ENABLED=0 go build -o printflow ./cmd/server
./printflow
```

### Step 2: first admin, first tenant (and demo seed if you want it)

1. Sign in with tenant slug `system`, username `admin`, and the first-login password from the console window / `data/first-login.txt` (or your `PRINTFLOW_ADMIN_PASSWORD` if you set one), and change it when asked (forced on first login). `first-login.txt` is deleted automatically the moment you change the password. The generated password is shown only in an interactive console window, not in ordinary redirected output. `PRINTFLOW_ADMIN_PASSWORD` is ignored on every later run.
2. From the tenant-admin page create the first shop (tenant) with a short slug — sign-in then uses that slug field on the login form. Sign in as the tenant admin and change its password.
3. **Optional demo seed** with the original audit totals (15 customers, 60,270 EGP debts, 5 wallets, 16 orders…): it seeds into a tenant that already exists under that slug (an unknown slug fails and creates nothing), **before that tenant's first login**; it refuses a database with operational data, and re-running it after success is a no-op:

```bash
PF_TENANT_SLUG=demo ./printflow -seed-demo
```

**WhatsApp notifications** (optional): set `PRINTFLOW_WHATSAPP_GATEWAY_URL` and the gateway credentials in the environment; without them notifications are quietly disabled.

| Environment variable | Required? | What it does |
|---|---|---|
| `SESSION_SECRET` | No | Optional override. When unset, a random secret is generated once into `DATA_DIR/session-secret` (0600) and reused. Note: it does **not** currently sign sessions — sessions are random server-side tokens stored hashed in the database |
| `PRINTFLOW_ADMIN_PASSWORD` | No | Optional first-run password for super-admin `admin`; when unset one is generated into `DATA_DIR/first-login.txt`. Forced change either way; while first login is pending the login page shows that file's path to local (loopback) visitors only (never the password) |
| `HOST` | No (`127.0.0.1`) | Bind address; `0.0.0.0` serves a network |
| `PRINTFLOW_NO_BROWSER` | No | `1` stops auto-opening the browser on startup (the only opt-out — opening works with no terminal, e.g. file-manager double-click) |
| `PORT` | No (8080) | Listen port; if busy, the next ports up to +10 are tried and the real URL is printed |
| `DATA_DIR` | No | Databases and uploaded-files directory. Default: an existing `./data` containing `system.db` in the working directory if present (older data is never silently moved), otherwise a `data` folder next to the binary, so double-clicking from anywhere finds the same data. Keep the binary in a writable folder and move `data/` with it |
| `PF_TENANT_SLUG` | With `-seed-demo` only | Slug of the tenant to seed with demo data |

**Upgrading:** replace the binary only; your `data/` folder stays as it is. If your data lives somewhere other than next to the new binary (older versions kept it in the folder you launched from), either move the whole `data/` folder next to the new binary **with the program stopped**, or pin it explicitly: `DATA_DIR=/path/to/old/data ./printflow`. Back up first: stop the program, then copy the whole `data/` folder — never copy SQLite/WAL files one by one while it is running.

---

## Worked example (acceptance tests)

These are not marketing numbers — they are acceptance tests in the code; change any number and a test fails:

- **Offset — 1,000 A4 flyers:** coated 150g 70×100 at 6 EGP, 8 pieces/sheet, SM102, one colour, waste 5 → pulls 125, sheets 130, paper 780, plates+printing 230, cost **1,010**, profit 20% → 1,212, discount 10% → 121.20, VAT 14% → 152.71, grand total **1,243.51**.
- **The critical fix:** offset finishing (cutting + lamination = 440) raises cost to **1,450** and, after profit, to **1,740** — that is how you know the original defect is fixed, because the original stopped at 1,010.
- **Digital — 500 flyers:** 250 sheets, **2,750** before finishing, **4,250** after (8.50/piece).

---

## How it works inside

- **One separate SQLite file per tenant + one `system.db`** for tenants, plans and the super-admin. Isolation is at the data layer (the tenant database handle is selected from the session), not mere UI hiding. The shared-database `tenant_id` model is rejected by design, and tenant deletion is out of scope (suspension only).
- **Branches:** every work order, invoice, treasury movement and stock row carries `branch_id`. A branch user sees only their branch unless they hold the `branches.cross` permission. Customers and suppliers are tenant-shared (no `branch_id` of their own); branch-scoped records and balances computed from them stay in scope unless `branches.cross` is granted. One stated exception: the dashboard customer-receivables KPI is tenant-wide for users who can see pricing (masked for roles that cannot), even without `branches.cross`.
- **One work-order record, one 6-stage state machine.** Workshop and designer move work forward with no prices; management alone sees pricing, profit and payments, and only management can move a job back a stage. Reaching "ready for delivery" raises a flag for management.
- **Live updates over SSE** (not WebSocket: one-way, standard library, auto-reconnect): a stage transition appears instantly on the staff tracking page (one tenant-feed stream) and, in the customer portal, on the first 4 job rows, which each open their own SSE stream; portal rows beyond those 4 update by 15-second polling instead (also the fallback while a stream is down), with no reload. Other screens (workshop, designer, management, dashboard) do not subscribe and update on their next load.
- **Money is `int64` piasters** — floats are banned for money, rounding is half-up, and every total is recomputed and validated on the server; there is no pricing logic in the browser.
- **The cart is a draft invoice saved in the database**, not browser state. Finalising an invoice locks it against edits.
- **Tech:** Go 1.27.5 — `net/http` (1.22+ patterns) + `html/template` from the standard library. No web framework (no Gin/Echo), no ORM, hand-written SQL with prepared statements always. There are two direct external dependencies — `modernc.org/sqlite` and `golang.org/x/crypto` (bcrypt) — plus their transitive (indirect) dependencies. SQLite with WAL + `foreign_keys=ON` + `busy_timeout=5000` + `_txlock=immediate`, pure Go with no CGO, so it builds to one static binary.
- **UI:** server-rendered pages (auto-escaping; `template.HTML` banned with user data), one hand-written embedded CSS, Arabic RTL, no external fonts or assets, no JS framework — except a tiny `EventSource` client for live updates. And no "preparing" screen: the server answers immediately or returns a clear error.
- **Security:** staff passwords are hashed with bcrypt (cost 12), and staff pages check the server session (the customer portal instead uses its own separate, hashed, expiring token link), forced password change on first login, lockout after 5 failed attempts. CSRF on every mutating POST; cookies HttpOnly + Secure (on HTTPS) + SameSite=Lax. HSTS only over TLS (not sent on plain HTTP), CSP (`default-src 'self'; frame-ancestors 'none'; object-src 'none'`), `X-Frame-Options: DENY`, nosniff, and `robots.txt` denies crawling by default. Uploads are allowlisted with magic-byte checks, SVG sanitising and rejection of any external reference, stored outside the web root under random names, downloaded by public ID only. Arabic error pages (403/404/500) leak no existence: a stranger's record and a missing one return the same response. No secrets in code, ever — environment variables only.
- **Backup** means copying the whole `DATA_DIR` after stopping all writers, or a consistent snapshot including databases and files together — never copying SQLite/WAL files one by one while writing.
- **Best practice beats original behaviour** where they conflict, and the difference is recorded.

### Project layout

```
cmd/server/            entry point: config, system.db, routing, admin/demo seeding
internal/
  auth/                bcrypt, sessions, CSRF, permission catalogue
  barcode/             scan codes and labour time
  config/              environment config (PORT, DATA_DIR, SESSION_SECRET)
  db/                  SQLite open + WAL + migrations (system/ and tenant/)
  export/              backup, restore, CSV/JSON export
  handler/             HTTP handlers for every screen, portal, upload, export
  limits/              the eight per-tenant limits, enforced
  live/                SSE hub for live updates
  middleware/          security headers + authentication + authorization
  money/               piaster money + half-up rounding
  notify/              WhatsApp notifications and follow-ups
  portal/              customer portal, token links, proofs
  pdfready/            warning-only PDF print-readiness scan (stdlib, tolerant)
  pricing/             pricing pipeline and the eleven tab calculators
  seed/                first super-admin + demo seed
  storage/             storage accounting from real bytes on disk
  store/               branch- and tenant-scoped queries
  templates/           embedded HTML templates + one CSS
  tenant/              tenant provisioning, registry, session resolution
  upload/              allowlist + magic bytes + SVG sanitising + safe storage
  workshop/            the six-stage machine and transition rules
docs/
  superpowers/         approved design and plan
  stage4-parity.md     nine pricing formulas + 15-page tour
  user-scenarios-checklist.md   the 47 user scenarios
HANDOFF.md             full project memory: decisions, progress, every PR
```

---

## Per-tenant limits

**Eight limits per tenant**, adjustable by the super-admin, enforced on the server with clear Arabic messages, each covered by a test:

| Limit | Default |
|---|---|
| Users | 5 |
| Customers | 500 |
| Work orders / month | 500 |
| Invoices / month | 500 |
| Branches | 3 |
| Employees | 10 |
| Upload storage | 1 GiB (real bytes on disk, **decreases on delete**) |
| Single file size | 20 MiB |

---

## Tests

```bash
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go vet ./...
gofmt -l internal cmd
```

Beyond unit tests there are **47 real user scenarios** (`cmd/server/scenario_*_test.go`, listed in [`docs/user-scenarios-checklist.md`](docs/user-scenarios-checklist.md)) that drive the actual binary like a browser: tenant creation and limits, branch isolation, workshop/designer/management, reference pricing numbers, customer portal and proofs, backup, and security (tenant isolation, IDOR, CSRF, stored XSS, SQL injection). The scenario binary is built once per test run (bcrypt MinCost in test binaries only; production stays cost 12), so the package runs in seconds on a warm cache. On a fully cold Go build cache (fresh CI runner) the first `modernc.org/sqlite` compile can take minutes — the build is allowed 300s, and any future CI should cache `GOCACHE`/`GOMODCACHE` (e.g. `actions/setup-go` with `cache: true`).

Development is TDD (failing test first), `gofmt` + `go vet` clean before every commit, one branch + PR per feature, a fresh reviewer after every task.

---

## Project status — honestly

Stages **0–8 and 10 are complete** on `main` (skeleton and auth, multi-tenancy, pricing, work orders and invoices, customers and treasury, tracking and live updates, reports and permissions, uploads and export, then the Stage 10 features: customer portal, proofs, notifications, payments, purchase orders, backup, VAT, shipments, scanning, live portal status), and Stage 9 (demo seed, hardening, comparison/regression checklist) is merged, with the full 15-page browser comparison against the original and the security re-test still remaining from it. After Stage 10, the POS cashier (EgyPrint item 1) merged in PR **#120**, warning-only PDF print-readiness merged in PR **#122**, and the public storefront with custom requests (EgyPrint item 2) merged in PR **#125**. Every feature landed as its own branch and PR merged into `main`, with review and tests, and repeated external evaluations with no blockers in their scope. **The EgyPrint set is complete: all six items are merged** — item 1 POS cashier (#120), item 2 storefront + custom requests (#125), item 3 area/linear pricing + price levels (#132), item 4 product BOM + job profitability (#134), item 5 sheet-cut calculator (#138), item 6 simple mode, hide-amounts, setup checklist, installation calendar and recurring obligations (#142) — plus warning-only PDF print-readiness (#122) and the follow-up fixes #126/#127/#131/#137/#139/#141/#143/#144/#146/#147/#148.

**Known limits, honestly:**

- The nine pricing tabs other than offset and digital are labelled **"preliminary pricing"** in the UI itself — their basis is built and tested, but their exact formulas have not yet been extracted from, or verified line by line against, the original demo. They implement the recorded basis maths only, with no extra terms added beyond that basis — which does not prove the basis matches the original; terms may still be missing or different until extraction is done. Access to the original public demo was observed on 13 December 2026; **extraction/comparison for these nine tabs is still pending**. Current formulas and ready-made comparison cases are in [`docs/stage4-parity.md`](docs/stage4-parity.md).
- Excel attendance import is still a **stub**, honestly labelled in the permission catalogue: it checks only that an `.xlsx`/`.xls` file was uploaded within the size cap — it does not read, parse or store the file's contents.
- Barcode/QR codes print as **text**; rendering the code image is documented follow-up work.
- **No production deployment yet**; official release [v0.1.0](https://github.com/compnew2006/printflow-go/releases/tag/v0.1.0) is published for evaluation; intended use is local evaluation by authorised users, and the server binds loopback (`127.0.0.1`) by default; `HOST=0.0.0.0` serves a network.
- 3 permission switches are labelled in the catalogue as **not yet enforced**: delete supplier, delete expense (no screens for them yet), and attendance import. (Edit customer is enforced since item 3 — it gates price-level changes.)
- The full 15-page browser comparison against the original demo and the security re-test are still pending (the rest of Stage 9).
- **Full accounting is deferred:** there is no double-entry general ledger, chart of accounts, or journal entries. Money is tracked operationally — invoices, payments, treasury wallets/movements, expenses, obligations and reports — which is not a substitute for statutory accounting. A ledger module is a future, separately-decided project, not part of the EgyPrint set.

---

## FAQ

**Can I run it in production today?**
No — honestly. There is no production deployment yet — official release [v0.1.0](https://github.com/compnew2006/printflow-go/releases/tag/v0.1.0) is for evaluation only (and a local run binds loopback by default (`HOST=0.0.0.0` serves a network)), the licence is evaluation-only, and Stage 9 still has the 15-page browser comparison and security re-test outstanding, with nine pricing tabs preliminary. Production or commercial use first needs a written commercial licence from the owner.

**What exactly is the licence?**
Proprietary and closed — not MIT or any open-source licence. You may view the source **for evaluation only**, and download and run the official [v0.1.0 release binaries](https://github.com/compnew2006/printflow-go/releases/tag/v0.1.0) for evaluation only. Production, commercial or hosted use, or redistribution, needs a written commercial licence. Full text in [`LICENSE`](LICENSE).

**Is each shop's data really isolated?**
Yes, at the data layer, not the UI: each tenant has a completely separate SQLite file, and the database handle is selected from the session. Inside a tenant, branch-scoped records (orders, invoices, wallets, movements, stock…) stay in their branch unless explicitly granted `branches.cross`, while customers and suppliers are shared across the tenant's branches, and URLs use random public IDs against IDOR. Dedicated test scenarios cover tenant and branch isolation.

**How do WhatsApp notifications work?**
Through the owner's own GOWA gateway, not a new provider, with no secrets in code: set `PRINTFLOW_WHATSAPP_GATEWAY_URL` and the gateway credentials in the environment. Notifications fire automatically on "ready for delivery" and on invoice issue. Follow-ups for quiet quotes and unpaid invoices are **manual**: they appear on a chase list and a staff member sends each reminder explicitly — nothing is chased automatically. Without the gateway configured, notifications are quietly disabled and the rest of the system runs normally.

**What is the state of the nine pricing tabs?**
They are labelled "preliminary pricing" in the UI itself. Offset and digital are verified against acceptance numbers from the original (see [Worked example](#worked-example-acceptance-tests)); the other nine have a built, tested basis but their exact formulas have not yet been extracted from, or verified line by line against, the original demo. Access to the original public demo was observed on 13 December 2026; extraction is still pending. The tabs implement the recorded basis maths only, with no extra terms beyond that basis, which does not by itself prove the basis matches the original. Ready-made comparison cases are documented in [`docs/stage4-parity.md`](docs/stage4-parity.md).

**Where does it run — Windows or Linux?**
One static binary from pure Go with no CGO, so it builds and runs on Windows, macOS and Linux. Official release [v0.1.0](https://github.com/compnew2006/printflow-go/releases/tag/v0.1.0) is published for evaluation, but there is no production server deployment in this version, and a local run binds loopback by default (`HOST=0.0.0.0` serves a network).

**Which timezone are times shown in?**
The server's local timezone. Timestamps are stored in UTC, but every displayed time (invoices, payments, activity, purchase orders, shipments, counters…) is converted to the local time of the machine running PrintFlow — so run it on a machine set to the shop's timezone. There is no per-tenant timezone setting yet.

**Will the workshop see prices?**
No. Workshop and designer see stages and machines and move work forward with no prices anywhere; pricing, profit and payments are management-only, and only management can move a job back a stage.

---

## Documentation

- [`HANDOFF.md`](HANDOFF.md) — project memory: every decision, progress, PRs and evaluations (updated after each stage).
- [`docs/superpowers/specs/2026-12-11-printflow-go-design.md`](docs/superpowers/specs/2026-12-11-printflow-go-design.md) — approved design.
- [`docs/superpowers/plans/2026-12-11-printflow-go.md`](docs/superpowers/plans/2026-12-11-printflow-go.md) — implementation plan (59 tasks).
- [`docs/superpowers/plans/2026-12-11-printflow-go-checklist.md`](docs/superpowers/plans/2026-12-11-printflow-go-checklist.md) — plan execution checklist.
- [`docs/user-scenarios-checklist.md`](docs/user-scenarios-checklist.md) — the 47 user scenarios and how to run them.
- [`docs/stage4-parity.md`](docs/stage4-parity.md) — current nine pricing formulas, ready parity cases, and the 15-page tour.
- Original-demo audit reports (outside the repo): 11-page functional report + 8-page security report.

---

## Contributing

One branch + PR per feature or fix against `main`, with TDD (failing test first) and a fresh review before merge, and a PR description covering what, why, and tests with results. Never put a password or secret in any file or commit — secrets live in environment variables only. After every merge, `main` is verified to actually build.

Licence note: contributing does not change the project's closed licence — read the next section before sending code.

---

## Licence

**Proprietary commercial licence** — © 2026 Noiemany Mostafa Mohamed, all rights reserved. Full text in [`LICENSE`](LICENSE). In short:

- Allowed: viewing the source **for evaluation only**, and downloading and running official releases (currently [v0.1.0](https://github.com/compnew2006/printflow-go/releases/tag/v0.1.0)) for evaluation only.
- Not allowed without a written commercial licence from the owner: production or commercial use, hosting as a service for others, copying or modification, redistribution, sublicensing, sale or rental.
- Third-party components (such as `modernc.org/sqlite` and `golang.org/x/crypto`) are not owned by the project owner and remain under their own licences.
- For a commercial licence, contact the owner: [@compnew2006](https://github.com/compnew2006).
