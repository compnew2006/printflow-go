# PrintFlow Go

**[English](README.md) · [العربية](README.ar.md)**

### A multi-tenant print-shop management system — from pricing to delivery, in one static binary.

Arabic RTL first. Go + SQLite. Every shop sees only its own data, every branch only its own work, the workshop moves jobs without ever seeing prices, and the customer follows their order live from a private link.

⭐ *Found it useful? Star the repo — it helps other print shops and developers find it.*

[![Go 1.27.5](https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![SQLite per tenant](https://img.shields.io/badge/SQLite-per--tenant-003B57?logo=sqlite&logoColor=white)](https://www.sqlite.org)
![Arabic RTL](https://img.shields.io/badge/Arabic-RTL-2E7D32)
[![License: Proprietary](https://img.shields.io/badge/License-Proprietary-B71C1C)](LICENSE)
![Platforms: Windows | macOS | Linux](https://img.shields.io/badge/Platforms-Windows%20%7C%20macOS%20%7C%20Linux-455A64)
[![GitHub stars](https://img.shields.io/github/stars/compnew2006/printflow-go?style=flat&label=Stars)](https://github.com/compnew2006/printflow-go/stargazers)

![PrintFlow Go dashboard — demo seed data](docs/assets/dashboard.png)

> The UI is Arabic (RTL, Egyptian dialect), currency is Egyptian pounds, VAT is 14%. Current deployment is **local only (localhost)** — there is no production deployment yet — and the licence is **proprietary, evaluation only** (see [Licence](#licence)).

---

## What is it, and who is it for?

PrintFlow Go runs the whole print-shop workflow in one place: pricing for 11 kinds of work (offset, digital, laser, silkscreen, carton, DTF and more), work orders with live production stages, invoices and quotations, customers, suppliers, treasury and expenses, paper and materials stock, employees and machine counters, reports, and a customer portal where each customer follows their own order in real time.

It is a from-scratch reimplementation of **OneClick Print / PrintFlow** (original demo: https://printflow.oneclick.work/demo) after a full audit of it — an 11-page functional audit and an 8-page security audit — fixing every defect and vulnerability the audit found instead of carrying them over (see [Why rebuilt?](#why-rebuilt)).

| Role | What they get |
|---|---|
| Shop owner / management | Pricing, profit, payments and reports in one place; each branch isolated unless explicitly granted cross-branch access |
| Workshop | Job stages, machines, moving work forward — **with no prices anywhere** |
| Designer | The design stage alone, handing off to printing — also with no prices |
| Customer | A private link showing only their own quotes, invoices and live order status |
| System operator (super-admin) | Many shops (tenants) on one binary, each with its own separate SQLite database file and its own usage limits |

---

## Modules and features

### The 15 core modules

| # | Module | What it does | Real numbers |
|---|---|---|---|
| 1 | Dashboard | Live KPIs from the data: today's sales, this month's orders, customer receivables, low-stock alerts | — |
| 2 | Work orders & pricing | One work order, 11 pricing tabs, one server-side pricing pipeline: cost → profit → discount → 14% VAT | 11 tabs (2 verified to the piaster + 9 marked "preliminary pricing") |
| 3 | Tracking & stages | One state machine for all work, live updates over SSE on every screen | 6 stages: new, design, printing, finishing, ready for delivery, delivered |
| 4 | Quotations | Status computed from dates (expired quotes never count as open), convert to invoice behind a permission | — |
| 5 | Treasury | Wallets and movements; balance computed from movements, never stored; an over-balance movement is rejected atomically | — |
| 6 | Customers | Real server-side search, IDOR-safe customer profile, debts, statements, aging, partial payments | Random public IDs in URLs |
| 7 | Suppliers | Payables and purchase orders with partial receiving | — |
| 8 | Expenses | Branch-scoped, plus external-work costs | — |
| 9 | External-work costs | Cost of work produced outside the shop | — |
| 10 | Materials & stock | Paper/materials catalogue (coated, bristol, duplex, kraft… weights and sizes), sheet/waste calculator with auto-suggestion | Unique constraint: the same paper can never carry two prices |
| 11 | Fixed assets | Register of shop assets and their value | — |
| 12 | Employees & payroll | Employees, payroll, shift settings, machine counters with a no-go-back guard, branch-scoped | Excel attendance import is still a stub (see Known limits) |
| 13 | Activity log | Atomic log written with every creation, exportable | — |
| 14 | Reports | Equal-length period comparison, wallet reconciliation, top customers/services, VAT report, formula-injection-safe CSV export | 14% VAT by invoice finalise date |
| 15 | Users & permissions | Server-enforced permission catalogue; an explicit deny wins | 16 screens + 39 operations, 4 switches not yet enforced and honestly labelled |

### Stage 10 features

| Feature | What it does |
|---|---|
| Customer portal | Private link per customer (random token stored hashed, 30-day expiry, revocable and re-issuable): only their own quotes, invoices and orders |
| Proof approval | Customer approves or rejects with a note, versioned; approval moves the job from design to printing and recomputes the delivery date. PDF/AI proofs also get a warning-only print-readiness summary («جاهزية طباعة») at upload — page size in mm, TrimBox/BleedBox presence, font-embedding evidence, RGB-vs-CMYK and image dimensions — shown to staff and to the customer before the approve button; it never blocks upload or approval, and an unreadable file just says the check could not run. It is a partial scan (no effective ppi, ink coverage, ICC/output-intent, overprint or transparency checks; dictionaries hidden in compressed object streams are invisible to it), not a preflight pass |
| WhatsApp notifications | Through the owner's own GOWA gateway (no new provider, no secrets in code): on "ready for delivery" and on invoice issue, plus follow-ups for quiet quotes and unpaid invoices |
| Partial payments & aging | Payments against invoices, debt aging, statements reconciled with balances |
| Purchase orders | Supplier orders with partial receiving |
| Backup, restore & export | Full tenant backup (databases + files) and CSV/JSON export, permission-gated per section |
| VAT report | Value-added tax by invoice finalise-date period |
| Shipments & delivery | Shipments with an event log through to delivery |
| Barcode/QR scan & labour time | Floor-stage scanning and labour-time measurement, with 60-second scan de-duplication |
| Live portal status | The customer's order status updates live in their portal over SSE, scoped to their token only |

> **Honestly:** barcode/QR codes are currently printed as **text**; rendering the code image itself is documented follow-up work.

---

## Why rebuilt?

Auditing the original demo found problems that cannot ship in a production system. All of them are fixed here and covered by tests:

| Problem in the original | PrintFlow Go |
|---|---|
| **No login at all** — any direct URL opened customer and treasury data; logout was cosmetic | Server session on every page without exception; logout really revokes the session |
| **IDOR** — sequential IDs (`customer_profile.php?id=1…15`) exposed other customers | Random public IDs in URLs; isolation at the data layer, not the UI |
| **Offset finishing never added to the total** — 1,010 instead of 1,450 EGP [confirmed critical defect] | Mandatory fix in the pricing engine, proven by an acceptance test with exact numbers |
| Add-to-invoice with no validation (empty name + quantity 0 = phantom line); negative quantity and profit accepted | Server-side validation on every input; negative profit rejected (floor 0%) |
| Customer search did not filter; machine-counter dropdown was empty | Real server-side search; counters wired to the machine catalogue |
| Report comparison over unequal periods; expired quotes counted as "open" | Equal-length period comparison; quote status computed from its date |
| No CSP, HSTS or CSRF protection; permissions were UI-only and never saved | Full security headers, CSRF on every mutating POST, permissions enforced on the server |
| Duplicate stock paper with conflicting prices | Unique catalogue constraint: the same paper can never carry two prices |

---

## Run it in two steps

**Requirements:** Go 1.27.5 to build from source. Current deployment is local only (localhost) — there is no server deployment in this version.

### Step 1: build and run

```bash
git clone https://github.com/compnew2006/printflow-go.git
cd printflow-go

# SESSION_SECRET is required — from the environment only, never written to any file
export SESSION_SECRET='a-long-random-secret'
# First run only: creates the super-admin "admin" with a forced password change
export PRINTFLOW_ADMIN_PASSWORD='an-initial-password'
# Optional: PORT (default 8080), DATA_DIR (default ./data)

go run ./cmd/server
# PrintFlow Go listening on [::]:8080
```

Or one static binary (Windows, macOS and Linux — pure Go, no CGO):

```bash
CGO_ENABLED=0 go build -o printflow ./cmd/server
SESSION_SECRET='a-long-random-secret' PRINTFLOW_ADMIN_PASSWORD='an-initial-password' ./printflow
```

### Step 2: first admin, first tenant (and demo seed if you want it)

1. Sign in as `admin` with the initial password and change it when asked (forced on first login). `PRINTFLOW_ADMIN_PASSWORD` is ignored on every later run and never appears in logs.
2. From the tenant-admin page create the first shop (tenant) with a short slug — sign-in then uses that slug field on the login form. Sign in as the tenant admin and change its password.
3. **Optional demo seed** with the original audit totals (15 customers, 60,270 EGP debts, 5 wallets, 16 orders…): it seeds into a tenant that already exists under that slug (an unknown slug fails and creates nothing), **before that tenant's first login**; it refuses a database with operational data, and re-running it after success is a no-op:

```bash
PF_TENANT_SLUG=demo ./printflow -seed-demo
```

**WhatsApp notifications** (optional): set `PRINTFLOW_WHATSAPP_GATEWAY_URL` and the gateway credentials in the environment; without them notifications are quietly disabled.

| Environment variable | Required? | What it does |
|---|---|---|
| `SESSION_SECRET` | Yes | Session signing secret — environment only, never in a file |
| `PRINTFLOW_ADMIN_PASSWORD` | First run only | Initial password for super-admin `admin`, forced change |
| `PORT` | No (8080) | Listen port |
| `DATA_DIR` | No (`./data`) | Databases and uploaded-files directory |
| `PF_TENANT_SLUG` | With `-seed-demo` only | Slug of the tenant to seed with demo data |

---

## Worked example (acceptance tests)

These are not marketing numbers — they are acceptance tests in the code; change any number and a test fails:

- **Offset — 1,000 A4 flyers:** coated 150g 70×100 at 6 EGP, 8 pieces/sheet, SM102, one colour, waste 5 → pulls 125, sheets 130, paper 780, plates+printing 230, cost **1,010**, profit 20% → 1,212, discount 10% → 121.20, VAT 14% → 152.71, grand total **1,243.51**.
- **The critical fix:** offset finishing (cutting + lamination = 440) raises cost to **1,450** and, after profit, to **1,740** — that is how you know the original defect is fixed, because the original stopped at 1,010.
- **Digital — 500 flyers:** 250 sheets, **2,750** before finishing, **4,250** after (8.50/piece).

---

## How it works inside

- **One separate SQLite file per tenant + one `system.db`** for tenants, plans and the super-admin. Isolation is at the data layer (the tenant database handle is selected from the session), not mere UI hiding. The shared-database `tenant_id` model is rejected by design, and tenant deletion is out of scope (suspension only).
- **Branches:** every work order, invoice, treasury movement and stock row carries `branch_id`. A branch user sees only their branch unless they hold the `branches.cross` permission. Customers and suppliers are tenant-shared; balances are branch-scoped where it matters.
- **One work-order record, one 6-stage state machine.** Workshop and designer move work forward with no prices; management alone sees pricing, profit and payments, and only management can move a job back a stage. Reaching "ready for delivery" raises a flag for management.
- **Live updates over SSE** (not WebSocket: one-way, standard library, auto-reconnect): any stage transition appears instantly on tracking, workshop, designer, management and customer-portal screens, with no reload (15-second polling fallback).
- **Money is `int64` piasters** — floats are banned for money, rounding is half-up, and every total is recomputed and validated on the server; there is no pricing logic in the browser.
- **The cart is a draft invoice saved in the database**, not browser state. Finalising an invoice locks it against edits.
- **Tech:** Go 1.27.5 — `net/http` (1.22+ patterns) + `html/template` from the standard library. No web framework (no Gin/Echo), no ORM, hand-written SQL with prepared statements always. The only two external dependencies are `modernc.org/sqlite` and `golang.org/x/crypto` (bcrypt). SQLite with WAL + `foreign_keys=ON` + `busy_timeout=5000` + `_txlock=immediate`, pure Go with no CGO, so it builds to one static binary.
- **UI:** server-rendered pages (auto-escaping; `template.HTML` banned with user data), one hand-written embedded CSS, Arabic RTL, no external fonts or assets, no JS framework — except a tiny `EventSource` client for live updates. And no "preparing" screen: the server answers immediately or returns a clear error.
- **Security:** server session + bcrypt (cost 12) on every page, forced password change on first login, lockout after 5 failed attempts. CSRF on every mutating POST; cookies HttpOnly + Secure (on HTTPS) + SameSite=Lax. HSTS, CSP (`default-src 'self'; frame-ancestors 'none'; object-src 'none'`), `X-Frame-Options: DENY`, nosniff, and `robots.txt` denies crawling by default. Uploads are allowlisted with magic-byte checks, SVG sanitising and rejection of any external reference, stored outside the web root under random names, downloaded by public ID only. Arabic error pages (403/404/500) leak no existence: a stranger's record and a missing one return the same response. No secrets in code, ever — environment variables only.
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

Beyond unit tests there are **47 real user scenarios** (`cmd/server/scenario_*_test.go`, listed in [`docs/user-scenarios-checklist.md`](docs/user-scenarios-checklist.md)) that drive the actual binary like a browser: tenant creation and limits, branch isolation, workshop/designer/management, reference pricing numbers, customer portal and proofs, backup, and security (tenant isolation, IDOR, CSRF, stored XSS, SQL injection). Run them as the checklist header says (serially, generous timeout — bcrypt cost 12 and a server build per scenario).

Development is TDD (failing test first), `gofmt` + `go vet` clean before every commit, one branch + PR per feature, a fresh reviewer after every task.

---

## Project status — honestly

Stages **0–8 and 10 are complete** on `main` (skeleton and auth, multi-tenancy, pricing, work orders and invoices, customers and treasury, tracking and live updates, reports and permissions, uploads and export, then the Stage 10 features: customer portal, proofs, notifications, payments, purchase orders, backup, VAT, shipments, scanning, live portal status), and Stage 9 (demo seed, hardening, comparison/regression checklist) is merged, with the full 15-page browser comparison against the original and the security re-test still remaining from it. Every feature landed as its own branch and PR (PRs up to **#118**), with review and tests, and repeated external evaluations with no blockers in their scope.

**Known limits, honestly:**

- The nine pricing tabs other than offset and digital are labelled **"preliminary pricing"** in the UI itself — their basis is built and tested, but their exact formulas have not yet been matched line by line against the original demo, and no formula in them is invented. **Parity work is currently blocked because the original demo's free trial expired on 13 December**, so there is no original source to compare against until one is available again. Current formulas and ready-made comparison cases are in [`docs/stage4-parity.md`](docs/stage4-parity.md).
- Excel attendance import is still a **stub**, honestly labelled in the permission catalogue (it validates and stores nothing).
- Barcode/QR codes print as **text**; rendering the code image is documented follow-up work.
- **Local-only deployment** in this version; no production deployment yet.
- 4 permission switches are labelled in the catalogue as **not yet enforced**: edit customer, delete supplier, delete expense (no screens for them yet), and attendance import.
- The full 15-page browser comparison against the original demo and the security re-test are still pending (the rest of Stage 9).

---

## FAQ

**Can I run it in production today?**
No — honestly. Deployment is local only (localhost), the licence is evaluation-only, and Stage 9 still has the 15-page browser comparison and security re-test outstanding, with nine pricing tabs preliminary. Production or commercial use first needs a written commercial licence from the owner.

**What exactly is the licence?**
Proprietary and closed — not MIT or any open-source licence. You may view the source and download and run official releases **for evaluation only**. Production, commercial or hosted use, or redistribution, needs a written commercial licence. Full text in [`LICENSE`](LICENSE).

**Is each shop's data really isolated?**
Yes, at the data layer, not the UI: each tenant has a completely separate SQLite file, and the database handle is selected from the session. Inside a tenant, each branch is isolated from the others unless explicitly granted `branches.cross`, and URLs use random public IDs against IDOR. Dedicated test scenarios cover tenant and branch isolation.

**How do WhatsApp notifications work?**
Through the owner's own GOWA gateway, not a new provider, with no secrets in code: set `PRINTFLOW_WHATSAPP_GATEWAY_URL` and the gateway credentials in the environment. Notifications fire on "ready for delivery" and on invoice issue, with follow-ups for quiet quotes and unpaid invoices. Without the gateway configured, notifications are quietly disabled and the rest of the system runs normally.

**What is the state of the nine pricing tabs?**
They are labelled "preliminary pricing" in the UI itself. Offset and digital are verified against acceptance numbers from the original (see [Worked example](#worked-example-acceptance-tests)); the other nine have a built, tested basis but their exact formulas have not yet been matched line by line against the original demo — and parity is blocked because the original demo's free trial expired on 13 December. No formula is invented, and ready-made comparison cases are documented in [`docs/stage4-parity.md`](docs/stage4-parity.md).

**Where does it run — Windows or Linux?**
One static binary from pure Go with no CGO, so it builds and runs on Windows, macOS and Linux. But supported deployment today is local only (localhost) — there is no production server deployment in this version.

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

- Allowed: viewing the source, and downloading and running official releases **for evaluation only**.
- Not allowed without a written commercial licence from the owner: production or commercial use, hosting as a service for others, copying or modification, redistribution, sublicensing, sale or rental.
- Third-party components (such as `modernc.org/sqlite` and `golang.org/x/crypto`) are not owned by the project owner and remain under their own licences.
- For a commercial licence, contact the owner: [@compnew2006](https://github.com/compnew2006).
