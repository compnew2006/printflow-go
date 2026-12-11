# PrintFlow Go Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Re-implement the OneClick Print / PrintFlow demo as a Go + SQLite Arabic RTL web app that matches the original's behaviour where it was correct, and fixes its critical pricing bug, broken search, missing validation, unusable counters page, and all confirmed security gaps.

**Architecture:** Single static Go binary, stdlib `net/http` + `html/template`, one SQLite file, server-side sessions + bcrypt + CSRF, all pricing/validation recomputed server-side, money in piasters (int64). Nine stages; each stage ends with a browser comparison checkpoint (done by the parent agent in a live browser — the implementer never claims a checkpoint passed without that evidence).

**Tech Stack:** Go 1.27.5 (pinned, SHA-256 linux-amd64 `174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91`), `modernc.org/sqlite` (pure Go, `CGO_ENABLED=0`), `golang.org/x/crypto/bcrypt`, stdlib only otherwise. No framework, no ORM.

**Spec:** `~/workspace/printflow-go/docs/superpowers/specs/2026-12-11-printflow-go-design.md` — the plan argues from the spec, so the spec travels with it; executors read both.

## Global Constraints

- Go 1.27.5 exactly; `go.mod` says `go 1.27.5`; `CGO_ENABLED=0` for every build.
- Money is always int64 piasters; never float64 for money; display formats 2 decimals.
- Every page and every state-changing action requires a server session; unauthenticated requests get 302 to `/login`.
- Every POST that changes state carries a CSRF token; missing/invalid token gets 403.
- All SQL uses prepared statements / bound parameters; no string-built SQL with user input.
- All user data rendered through `html/template` auto-escaping; never `template.HTML` with user data.
- Public IDs in URLs are random 24-hex-char strings (`crypto/rand`); sequential integer PKs never appear in URLs.
- Arabic UI copy in simple everyday Egyptian Arabic; RTL; currency ج.م; VAT 14% after discount.
- No code before the owner approves the design doc; no production deploy in this plan.
- Each task: failing test first (RED), minimal code (GREEN), then commit. `gofmt -l` clean and `go vet ./...` clean before every commit.

## Review Focus

- Negative/zero quantities, negative profit %, discount larger than the subtotal, discount entered as text — the calculator must reject or clamp server-side with a clear message, never silently accept.
- The offset finishing-services bug: any new finishing service added later must flow into total cost before profit — a test pins this, not a code review.
- A permission switch turned off in the UI must actually block the route server-side — test the route, not the toggle.
- Uploads: an SVG containing `<script>` or `onload=` must be rejected or sanitised even when its extension and MIME look fine.
- Enter pressed inside a form field must not wipe the draft invoice — the draft lives in the database, not the browser.

## File Structure

```
printflow-go/
  go.mod, go.sum
  cmd/server/main.go                 # wiring only: config, DB, routes, ListenAndServe
  internal/config/config.go          # env config (PORT, DATA_DIR, SESSION_SECRET from env only)
  internal/db/db.go                  # Open, pragmas (WAL, foreign_keys, busy_timeout), migrate
  internal/db/migrations/*.sql       # embedded via go:embed, one file per version
  internal/money/money.go            # Piaster int64, RoundHalfUp, FormatEGP
  internal/auth/auth.go              # bcrypt hash/check, session create/lookup/revoke, CSRF token
  internal/auth/permissions.go       # 16 screens + 30 operations, Require(screen, op) middleware data
  internal/middleware/middleware.go  # headers, auth, permission, CSRF, logging
  internal/pricing/pricing.go        # shared pipeline: cost -> profit -> discount -> VAT -> total
  internal/pricing/offset.go         # pulls/sheets/paper/plates/impressions/finishing
  internal/pricing/digital.go        # imposition, tier pricing, lamination
  internal/pricing/tabs.go           # outdoor, silkscreen, laser, carton, external, direct, paper, ncr, books
  internal/store/*.go                # one store file per domain (customers, orders, treasury, ...)
  internal/handler/*.go              # one handler file per page group
  internal/templates/*.html          # embedded templates, layout + pages (RTL, no external fonts)
  internal/seed/seed.go              # demo seed data matching the audit figures
  static/style.css                   # embedded, no external assets
  data/                              # gitignored: app.db + uploads/
```

---

## Stage 0 — Toolchain (Task 0)

### Task 1: Install Go 1.27.5 and verify

**Files:**
- Create: (none — environment only)
- Test: (shell verification, no Go test)

**Interfaces:**
- Produces: `go` 1.27.5 on PATH for all later tasks.

- [ ] **Step 1: Download and verify the official archive**

```bash
cd /tmp && curl -fsSL -o go1.27.5.linux-amd64.tar.gz https://go.dev/dl/go1.27.5.linux-amd64.tar.gz
echo "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91  go1.27.5.linux-amd64.tar.gz" | sha256sum -c -
```

- [ ] **Step 2: Extract to `~/go1.27.5` and put it first on PATH**

```bash
rm -rf ~/go1.27.5 && tar -C ~ -xzf go1.27.5.linux-amd64.tar.gz && mv ~/go ~/go1.27.5
export PATH="$HOME/go1.27.5/bin:$PATH"
```

- [ ] **Step 3: Verify**

Run: `GOTOOLCHAIN=local go version`
Expected: `go version go1.27.5 linux/amd64`

### Task 2: Initialise the module and skeleton

**Files:**
- Create: `go.mod`, `cmd/server/main.go`, `internal/config/config.go`
- Test: `cmd/server/main_test.go`

**Interfaces:**
- Consumes: Go 1.27.5 from Task 1.
- Produces: module `printflow-go`; `config.Load() (Config, error)` reading `PORT` (default `8080`), `DATA_DIR` (default `./data`), `SESSION_SECRET` (required, from env only).

- [ ] **Step 1: Write the failing test**

```go
func TestConfigDefaults(t *testing.T) {
    t.Setenv("PORT", "")
    t.Setenv("DATA_DIR", "")
    cfg, err := config.Load()
    if err != nil { t.Fatalf("Load: %v", err) }
    if cfg.Port != "8080" || cfg.DataDir != "./data" { t.Fatalf("defaults: %+v", cfg) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./cmd/server/ -run TestConfigDefaults -v`
Expected: FAIL — package/config not defined.

- [ ] **Step 3: Implement `config.Load()` in `internal/config/config.go` and a minimal `main.go` that prints the port and exits 0**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add go.mod cmd/server internal/config
git commit -m "feat: initialise module and config (Go 1.27.5)"
```

### Task 3: SQLite open + migrations runner

**Files:**
- Create: `internal/db/db.go`, `internal/db/migrations/001_init.sql`
- Test: `internal/db/db_test.go`

**Interfaces:**
- Consumes: `config.Config`.
- Produces: `db.Open(path string) (*sql.DB, error)` applying `journal_mode=WAL`, `synchronous=NORMAL`, `foreign_keys=ON`, `busy_timeout=5000`, then running embedded migrations in order; `001_init.sql` creates `schema_migrations` only.

- [ ] **Step 1: Write the failing test**

```go
func TestOpenAppliesPragmas(t *testing.T) {
    sqldb, err := db.Open(t.TempDir() + "/t.db")
    if err != nil { t.Fatal(err) }
    defer sqldb.Close()
    var mode string
    if err := sqldb.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil { t.Fatal(err) }
    if mode != "wal" { t.Fatalf("journal_mode=%q, want wal", mode) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/db/ -v`
Expected: FAIL — package not defined.

- [ ] **Step 3: Implement `db.Open` with `modernc.org/sqlite` driver import, pragmas, and `go:embed` migration runner (record applied versions in `schema_migrations`)**

Run: `go get modernc.org/sqlite` (record the resolved version in `go.mod`; do not pin a guessed version).

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/db/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db go.mod go.sum
git commit -m "feat: sqlite open with WAL pragmas and migration runner"
```

---

## Stage 1 — Auth, permissions, headers, dashboard

### Task 4: Money helpers (piasters)

**Files:**
- Create: `internal/money/money.go`
- Test: `internal/money/money_test.go`

**Interfaces:**
- Produces: `type Piaster int64`; `func RoundHalfUp(n, d int64) int64` (n/d rounded half away from zero, d > 0); `func (p Piaster) String() string` formatting `124351` as `1243.51`.

- [ ] **Step 1: Write the failing test**

```go
func TestRoundHalfUp(t *testing.T) {
    if got := money.RoundHalfUp(152500, 1000); got != 153 { t.Fatalf("got %d, want 153", got) }
    if got := money.RoundHalfUp(152499, 1000); got != 152 { t.Fatalf("got %d, want 152", got) }
    if got := money.RoundHalfUp(152712, 1000); got != 153 { t.Fatalf("got %d, want 153", got) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/money/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement `RoundHalfUp` and `Piaster.String()`**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/money/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/money
git commit -m "feat: piaster money helpers with half-up rounding"
```

### Task 5: Password hashing + session store

**Files:**
- Create: `internal/auth/auth.go`, `internal/db/migrations/002_auth.sql` (tables `users`, `sessions`)
- Test: `internal/auth/auth_test.go`

**Interfaces:**
- Produces: `func HashPassword(pw string) (string, error)` (bcrypt cost 12); `func CheckPassword(hash, pw string) bool`; `func NewSessionToken() (string, error)` (32 random bytes, hex); session rows: `token_hash`, `user_id`, `expires_at`.

- [ ] **Step 1: Write the failing test**

```go
func TestHashAndCheck(t *testing.T) {
    h, err := auth.HashPassword("secret123")
    if err != nil { t.Fatal(err) }
    if !auth.CheckPassword(h, "secret123") { t.Fatal("correct password rejected") }
    if auth.CheckPassword(h, "wrong") { t.Fatal("wrong password accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/auth/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement with `golang.org/x/crypto/bcrypt`; add migration 002 with `users(id, public_id, login, password_hash, name, role, active)` and `sessions(id, user_id, token_hash, expires_at, created_at)`**

Run: `go get golang.org/x/crypto`.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/auth/ ./internal/db/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/auth internal/db/migrations/002_auth.sql go.mod go.sum
git commit -m "feat: bcrypt passwords and session tables"
```

### Task 6: Login/logout handlers + session cookie

**Files:**
- Create: `internal/handler/auth.go`, `internal/templates/login.html`
- Test: `internal/handler/auth_test.go` (httptest, in-memory DB via `db.Open` on temp file)

**Interfaces:**
- Consumes: `auth.HashPassword/CheckPassword`, session store from Task 5.
- Produces: `POST /login` sets cookie `pf_session` (HttpOnly, SameSite=Lax, Path=/, 12h) on success, 401 with generic message on failure; `POST /logout` deletes the session row and clears the cookie; failed logins counted per login+IP, locked after 5 in 15 minutes (429).

- [ ] **Step 1: Write the failing test**

```go
func TestLoginSetsCookieAndLogoutRevokes(t *testing.T) {
    // seed user demo/admin with known password; POST /login; expect 302 + Set-Cookie
    // then GET / (protected) with cookie -> 200; POST /logout; GET / with old cookie -> 302 to /login
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestLoginSetsCookieAndLogoutRevokes -v`
Expected: FAIL — handler not defined.

- [ ] **Step 3: Implement login/logout handlers, session lookup helper `auth.UserFromRequest(r, db)`, and the login template (RTL, Egyptian Arabic, no external assets)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/auth.go internal/templates/login.html
git commit -m "feat: login/logout with server sessions and lockout"
```

### Task 7: Security-headers + auth + permission middleware

**Files:**
- Create: `internal/middleware/middleware.go`
- Test: `internal/middleware/middleware_test.go`

**Interfaces:**
- Produces: `func SecurityHeaders(next http.Handler) http.Handler` (CSP `default-src 'self'; frame-ancestors 'none'; object-src 'none'`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, HSTS only when `config.TLS` is true); `func RequireAuth(db)`, `func RequirePermission(db, screen, op)` returning 302 to `/login` when unauthenticated and 403 when lacking the permission.

- [ ] **Step 1: Write the failing test**

```go
func TestSecurityHeadersPresent(t *testing.T) {
    rec := httptest.NewRecorder()
    middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
    if rec.Header().Get("X-Frame-Options") != "DENY" { t.Fatal("missing X-Frame-Options") }
    if rec.Header().Get("Content-Security-Policy") == "" { t.Fatal("missing CSP") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/middleware/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement the three middlewares; permission check reads the user's stored permissions from the DB (never from the request)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/middleware/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/middleware
git commit -m "feat: security headers, auth and permission middleware"
```

### Task 8: CSRF tokens

**Files:**
- Create: `internal/auth/csrf.go`
- Test: `internal/auth/csrf_test.go`

**Interfaces:**
- Produces: `func NewCSRFToken() (string, error)`; `func ValidateCSRF(sessionToken, formToken string) bool` (constant-time compare against a per-session token stored in the `sessions` row); middleware `RequireCSRF` rejecting POST without a valid token with 403.

- [ ] **Step 1: Write the failing test**

```go
func TestCSRFRejectsWrongToken(t *testing.T) {
    if auth.ValidateCSRF("session-token-abc", "attacker-token") { t.Fatal("forged token accepted") }
    if !auth.ValidateCSRF("session-token-abc", "session-token-abc") { t.Fatal("valid token rejected") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/auth/ -run TestCSRF -v`
Expected: FAIL.

- [ ] **Step 3: Implement token generation (32 random bytes, hex) and constant-time validation; wire `RequireCSRF` into the router for all POST routes**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/auth/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/auth/csrf.go
git commit -m "feat: per-session CSRF tokens"
```

### Task 9: Dashboard shell + routing + seed admin

**Files:**
- Create: `internal/templates/layout.html`, `internal/templates/dashboard.html`, `internal/seed/seed.go`, `cmd/server/main.go` (routes)
- Test: `internal/handler/dashboard_test.go`

**Interfaces:**
- Consumes: middlewares from Tasks 7–8, `db.Open`.
- Produces: `GET /` (protected) rendering 4 KPI cards + 15 navigation tiles; `GET /login` public; seed command `go run ./cmd/server -seed` creating the first admin (login from env `PF_ADMIN_LOGIN`, password from env `PF_ADMIN_PASSWORD`, printed once, must-change flag); static CSS at `/static/style.css` (embedded, no external fonts).

- [ ] **Step 1: Write the failing test**

```go
func TestDashboardRequiresAuth(t *testing.T) {
    // GET / without cookie -> 302 Location: /login
    // GET / with valid session cookie -> 200 and body contains "لوحة التحكم"
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestDashboardRequiresAuth -v`
Expected: FAIL.

- [ ] **Step 3: Implement routes with `http.NewServeMux` method patterns, layout + dashboard templates, seed command**

- [ ] **Step 4: Run test to verify it passes; run the server manually and check `curl -s -o /dev/null -w "%{http_code}" http://localhost:8080/` returns 302**

Run: `go test ./... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/templates cmd/server internal/seed static
git commit -m "feat: dashboard shell, routing and admin seed"
```

**Stage 1 checkpoint (parent, live browser):** open the original demo without login (it enters immediately) vs ours (must redirect to `/login`); log in, log out, then paste a direct page URL — ours must refuse. Record the result in the design doc's checkpoint table before Stage 2 starts.

---

## Stage 2 — Pricing engine (offset + digital)

### Task 10: Shared pricing pipeline

**Files:**
- Create: `internal/pricing/pricing.go`
- Test: `internal/pricing/pricing_test.go`

**Interfaces:**
- Produces: `type Line struct { Label string; Cost money.Piaster }`; `func Total(cost money.Piaster, profitPct int, discount money.Piaster, vatPct int) (afterProfit, net, vat, grand money.Piaster)` applying cost → profit → discount → VAT; discount is clamped to `[0, afterProfit]`; profitPct must be `>= 0` (error otherwise).

- [ ] **Step 1: Write the failing test**

```go
func TestTotalPipeline(t *testing.T) {
    after, net, vat, grand := pricing.Total(101000, 20, 12120, 14)
    if after != 121200 || net != 109080 || vat != 15271 || grand != 124351 {
        t.Fatalf("got %d %d %d %d", after, net, vat, grand)
    }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pricing/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement `Total` using `money.RoundHalfUp` for profit and VAT**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/pricing.go
git commit -m "feat: shared pricing pipeline cost-profit-discount-VAT"
```

### Task 11: Offset calculator (the critical bug lives here)

**Files:**
- Create: `internal/pricing/offset.go`
- Test: `internal/pricing/offset_test.go`

**Interfaces:**
- Produces: `type OffsetInput struct { Qty, PiecesPerSheet, WasteSheets, Colours int; PaperPrice, PlatePrice, ImpressionPrice money.Piaster; Finishing []FinishingService }`; `type FinishingService struct { Label string; Basis string; Rate money.Piaster }` where Basis is `per_piece`, `per_sheet`, `per_face`, or `flat`; `func OffsetCost(in OffsetInput) (OffsetBreakdown, error)` returning pulls, sheets, paper cost, print cost, finishing cost, total cost; errors on qty <= 0, piecesPerSheet <= 0, waste < 0, colours <= 0, any negative rate.

- [ ] **Step 1: Write the failing test (the audit's reference numbers, WITH finishing)**

```go
func TestOffsetReferenceWithFinishing(t *testing.T) {
    b, err := pricing.OffsetCost(pricing.OffsetInput{Qty: 1000, PiecesPerSheet: 8, WasteSheets: 5, Colours: 1, PaperPrice: 600, PlatePrice: 12000, ImpressionPrice: 11000, Finishing: []pricing.FinishingService{{Label: "قص", Basis: "per_piece", Rate: 5}, {Label: "سولفان", Basis: "per_sheet", Rate: 300}}})
    if err != nil { t.Fatal(err) }
    if b.Pulls != 125 || b.Sheets != 130 || b.PaperCost != 78000 || b.PrintCost != 23000 || b.FinishingCost != 44000 || b.TotalCost != 145000 {
        t.Fatalf("got %+v", b)
    }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pricing/ -run TestOffsetReferenceWithFinishing -v`
Expected: FAIL.

- [ ] **Step 3: Implement `OffsetCost` with `ceil(qty/pieces)`, sheets = pulls + waste, finishing summed into total cost BEFORE profit (this is the fix for B1)**

- [ ] **Step 4: Run test to verify it passes, plus the no-finishing case (total 101000)**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/offset.go
git commit -m "feat: offset calculator with finishing in total cost"
```

### Task 12: Digital calculator

**Files:**
- Create: `internal/pricing/digital.go`
- Test: `internal/pricing/digital_test.go`

**Interfaces:**
- Produces: `type DigitalInput struct { Qty int; ItemW, ItemH, PaperW, PaperH float64; Tiers []PriceTier; Finishing []FinishingService }`; `type PriceTier struct { MinSheets, MaxSheets int; PricePerSheet money.Piaster }`; `func Imposition(itemW, itemH, paperW, paperH float64) int` (floor fit, both orientations, returns 0 when nothing fits); `func DigitalCost(in DigitalInput) (DigitalBreakdown, error)` with sheets, tier price, pre-finishing total, finishing total, grand total, per-piece price.

- [ ] **Step 1: Write the failing test (audit numbers)**

```go
func TestDigitalReference(t *testing.T) {
    b, err := pricing.DigitalCost(pricing.DigitalInput{Qty: 500, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33, Tiers: []pricing.PriceTier{{MinSheets: 101, MaxSheets: 500, PricePerSheet: 1100}}, Finishing: []pricing.FinishingService{{Label: "سولفان مطفي", Basis: "per_sheet", Rate: 600}}})
    if err != nil { t.Fatal(err) }
    if b.PiecesPerSheet != 2 || b.Sheets != 250 || b.PreFinishing != 275000 || b.Total != 425000 || b.PerPiece != 850 {
        t.Fatalf("got %+v", b)
    }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pricing/ -run TestDigitalReference -v`
Expected: FAIL.

- [ ] **Step 3: Implement `Imposition` (try both rotations, take the max fit) and `DigitalCost` (tier lookup by sheet count, finishing added per sheet)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/digital.go
git commit -m "feat: digital calculator with imposition and tiers"
```

### Task 13: Auto-suggest pieces-per-sheet + warnings

**Files:**
- Modify: `internal/pricing/offset.go`, `internal/pricing/digital.go`
- Test: `internal/pricing/suggest_test.go`

**Interfaces:**
- Produces: `func SuggestPieces(itemW, itemH, paperW, paperH float64) int` (same fit as `Imposition`, 0 when unknown sizes); `func (b OffsetBreakdown) Warnings() []string` returning a warning when `PiecesPerSheet == 1` and the item would fit 4+ per sheet (the silent 1005-sheet trap from the audit).

- [ ] **Step 1: Write the failing test**

```go
func TestSuggestPiecesA4On70x100(t *testing.T) {
    if got := pricing.SuggestPieces(21, 29.7, 70, 100); got != 8 { t.Fatalf("got %d, want 8", got) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pricing/ -run TestSuggestPieces -v`
Expected: FAIL.

- [ ] **Step 3: Implement suggestion + warning**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing
git commit -m "feat: auto-suggest pieces per sheet with warning"
```

**Stage 2 checkpoint (parent, live browser):** run the audit's offset and digital inputs in both systems. Without finishing the totals must match exactly (1010/1212/1243.51 and 2750/4250). With finishing, the original stays at 1010/1212 (bug) and ours must show 1450/1740 — record the difference as the intended fix.

---

## Stage 3 — Work order + invoice + server-side draft

### Task 14: Catalog tables (papers, machines, finishing services)

**Files:**
- Create: `internal/db/migrations/003_catalog.sql`, `internal/store/catalog.go`
- Test: `internal/store/catalog_test.go`

**Interfaces:**
- Produces: tables `papers(id, public_id, kind, gsm, width_mm, height_mm, price_per_sheet, stock_sheets, UNIQUE(kind, gsm, width_mm, height_mm))`, `machines(id, public_id, name, plate_price, impression_price)`, `finishing_services(id, public_id, label, basis, rate)`; `func (s *Store) ListPapers(ctx) ([]Paper, error)`; duplicate paper insert returns a unique-constraint error (fix for B5).

- [ ] **Step 1: Write the failing test**

```go
func TestDuplicatePaperRejected(t *testing.T) {
    s := newTestStore(t)
    if err := s.AddPaper(ctx, store.Paper{Kind: "دوبلكس", GSM: 350, WidthMM: 700, HeightMM: 1000, PricePerSheet: 875}); err != nil { t.Fatal(err) }
    if err := s.AddPaper(ctx, store.Paper{Kind: "دوبلكس", GSM: 350, WidthMM: 700, HeightMM: 1000, PricePerSheet: 1250}); err == nil { t.Fatal("duplicate paper accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestDuplicatePaperRejected -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 003 + store methods; seed the 4 machines (GTO 52, Kord 64, SM74, SM102) with plate/impression prices from the seed file**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/003_catalog.sql internal/store/catalog.go
git commit -m "feat: catalog tables with unique paper constraint"
```

### Task 15: Invoice draft in the database (the cart)

**Files:**
- Create: `internal/db/migrations/004_invoices.sql`, `internal/store/invoices.go`
- Test: `internal/store/invoices_test.go`

**Interfaces:**
- Produces: tables `invoices(id, public_id, number, customer_id, status, created_by, created_at)`, `invoice_lines(id, invoice_id, label, qty, unit_price, line_total, pricing_json)`; `func (s *Store) CreateDraft(ctx, userID int64) (Invoice, error)`; `func (s *Store) AddLine(ctx, invoiceID int64, line LineInput) error` rejecting empty label, qty <= 0, unit price < 0 (fix for B3/B13); `func (s *Store) InvoiceTotals(ctx, invoiceID int64) (subtotal, vat, grand money.Piaster, err error)` recomputed from stored lines only.

- [ ] **Step 1: Write the failing test**

```go
func TestAddLineRejectsZeroQty(t *testing.T) {
    s := newTestStore(t)
    inv, _ := s.CreateDraft(ctx, 1)
    err := s.AddLine(ctx, inv.ID, store.LineInput{Label: "", Qty: 0, UnitPrice: 4500})
    if err == nil { t.Fatal("empty label with qty 0 accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestAddLineRejectsZeroQty -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 004 + draft/invoice store with server-side validation and recomputation**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/004_invoices.sql internal/store/invoices.go
git commit -m "feat: invoice drafts stored server-side with validation"
```

### Task 16: Work-order page (offset + digital tabs)

**Files:**
- Create: `internal/handler/workorder.go`, `internal/templates/workorder.html`
- Test: `internal/handler/workorder_test.go`

**Interfaces:**
- Consumes: `pricing.OffsetCost`, `pricing.DigitalCost`, `store.AddLine`, CSRF middleware.
- Produces: `GET /work-orders/new` rendering the 11-tab shell (offset + digital functional now; other tabs show "قريبًا — تُبنى في المرحلة 4" and are disabled, not fake); `POST /work-orders/new/lines` adds a priced line to the draft and recomputes totals server-side; validation errors render inline in Egyptian Arabic.

- [ ] **Step 1: Write the failing test**

```go
func TestWorkOrderRejectsNegativeQty(t *testing.T) {
    // authenticated POST with qty=-100 -> 422, body contains "الكمية", draft still has 0 lines
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestWorkOrderRejectsNegativeQty -v`
Expected: FAIL.

- [ ] **Step 3: Implement the handler + template; show the pieces-per-sheet suggestion and warning from Task 13**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/workorder.go internal/templates/workorder.html
git commit -m "feat: work-order page with offset and digital tabs"
```

### Task 17: Invoice save/print view

**Files:**
- Create: `internal/handler/invoices.go`, `internal/templates/invoice.html`
- Test: `internal/handler/invoices_test.go`

**Interfaces:**
- Produces: `GET /invoices/{publicID}` (owner or the customer record's creator only — 403 otherwise); totals recomputed from lines; print-friendly view (no navigation, no external assets); `POST /invoices/{publicID}/finalise` locks the draft (status `finalised`) and writes an activity-log entry.

- [ ] **Step 1: Write the failing test**

```go
func TestInvoiceViewRequiresOwnership(t *testing.T) {
    // user B requests user A's invoice public ID -> 403; user A -> 200 with totals
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestInvoiceViewRequiresOwnership -v`
Expected: FAIL.

- [ ] **Step 3: Implement handler + template + finalise**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/invoices.go internal/templates/invoice.html
git commit -m "feat: invoice view and finalise with ownership check"
```

**Stage 3 checkpoint (parent, live browser):** try qty 0, empty name, qty −100, profit −50% in both systems — the original accepts them (bug), ours must reject each with a clear message; press Enter in the discount field — ours must keep the draft.

---

## Stage 4 — The remaining nine pricing tabs

### Task 18: Outdoor/indoor + DTF pricing

**Files:**
- Create: `internal/pricing/outdoor.go` (in `internal/pricing/tabs.go` if smaller)
- Test: `internal/pricing/outdoor_test.go`

**Interfaces:**
- Produces: `func OutdoorCost(widthM, heightM float64, pricePerSqM money.Piaster, qty int) (money.Piaster, error)` — area × price × qty; errors on non-positive dimensions/qty/price. **Formula source:** [يحتاج تحققًا] — the audit records "per metre/area" only; confirm the exact basis at the Stage 4 checkpoint and update this task's test before marking it done.

- [ ] **Step 1: Write the failing test with the checkpoint-confirmed numbers (fill in at checkpoint time; until then the test asserts area maths only: 2m × 1m × 5000 قرش = 10000 قرش)**

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/pricing/ -run TestOutdoor -v`
Expected: FAIL.

- [ ] **Step 3: Implement `OutdoorCost` feeding the shared `pricing.Total` pipeline**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/outdoor.go
git commit -m "feat: outdoor/indoor and DTF pricing"
```

### Task 19: Silkscreen, laser, carton

**Files:**
- Create: `internal/pricing/silkscreen.go`, `internal/pricing/laser.go`, `internal/pricing/carton.go`
- Test: `internal/pricing/tabs2_test.go`

**Interfaces:**
- Produces: `func SilkscreenCost(colours, qty int, pricePerColour money.Piaster) (money.Piaster, error)`; `func LaserCost(minutes float64, pricePerMinute money.Piaster, material string) (money.Piaster, error)` (materials: أكريليك، MDF، خشب، جلد، زجاج، معدن — unknown material is an error); `func CartonCost(qty int, unitPrice money.Piaster) (money.Piaster, error)`. All formulas [يحتاج تحققًا] beyond the audit's basis notes; confirm at checkpoint.

- [ ] **Step 1: Write the failing tests (one per function, basis-only numbers until checkpoint confirmation)**

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/pricing/ -run 'TestSilkscreen|TestLaser|TestCarton' -v`
Expected: FAIL.

- [ ] **Step 3: Implement the three functions through the shared pipeline**

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/silkscreen.go internal/pricing/laser.go internal/pricing/carton.go
git commit -m "feat: silkscreen, laser and carton pricing"
```

### Task 20: External work, direct-sale products, paper prints, NCR, books

**Files:**
- Create: `internal/pricing/external.go`, `internal/pricing/direct.go`, `internal/pricing/ncr.go`, `internal/pricing/books.go`
- Test: `internal/pricing/tabs3_test.go`

**Interfaces:**
- Produces: `func ExternalCost(cost money.Piaster, marginPct int) (money.Piaster, error)`; `func DirectSaleCost(qty int, tiers []PriceTier) (money.Piaster, error)` (tier by quantity, reusing `pricing.PriceTier`); `func NCRCost(copies, colours, qty int, unitPrice money.Piaster) (money.Piaster, error)`; `func BooksCost(pages, qty int, bindingPrice money.Piaster) (money.Piaster, error)`. Formulas [يحتاج تحققًا] — confirm at checkpoint.

- [ ] **Step 1: Write the failing tests (basis-only numbers until checkpoint confirmation)**

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/pricing/ -run 'TestExternal|TestDirectSale|TestNCR|TestBooks' -v`
Expected: FAIL.

- [ ] **Step 3: Implement the four functions through the shared pipeline**

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/pricing/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/pricing/external.go internal/pricing/direct.go internal/pricing/ncr.go internal/pricing/books.go
git commit -m "feat: external, direct-sale, NCR and books pricing"
```

### Task 21: Wire all 11 tabs into the work-order page

**Files:**
- Modify: `internal/handler/workorder.go`, `internal/templates/workorder.html`
- Test: `internal/handler/workorder_tabs_test.go`

**Interfaces:**
- Produces: all 11 tabs functional; each tab POSTs to its own line-add endpoint and returns the same draft totals; a tab whose formula is still [يحتاج تحققًا] after the checkpoint is disabled with a note, never silently wrong.

- [ ] **Step 1: Write the failing test**

```go
func TestAllTabsRender(t *testing.T) {
    // GET /work-orders/new -> 200; body contains each of the 11 tab labels
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestAllTabsRender -v`
Expected: FAIL (tabs 3–11 missing).

- [ ] **Step 3: Implement the tab handlers + template sections**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/workorder.go internal/templates/workorder.html
git commit -m "feat: all 11 pricing tabs wired into work orders"
```

**Stage 4 checkpoint (parent, live browser):** for each of the 9 new tabs, run the same inputs in the original and ours. Where the audit gave no formula, the owner dictates the formula from what the original shows — record it in the design doc, update the task tests, and only then mark the tab done.

---

## Stage 5 — Customers, suppliers, treasury, expenses

### Task 22: Customers store + search that actually filters

**Files:**
- Create: `internal/db/migrations/005_customers.sql`, `internal/store/customers.go`
- Test: `internal/store/customers_test.go`

**Interfaces:**
- Produces: tables `customers(id, public_id, name, phone, balance, created_at)`; `func (s *Store) SearchCustomers(ctx, q string, limit, offset int) ([]Customer, int, error)` filtering by name OR phone with `LIKE` and escaped `%`/`_`; empty `q` returns all, paginated.

- [ ] **Step 1: Write the failing test**

```go
func TestSearchCustomersFilters(t *testing.T) {
    s := newTestStore(t)
    s.AddCustomer(ctx, store.Customer{Name: "كافيه روستري", Phone: "01276543210"})
    s.AddCustomer(ctx, store.Customer{Name: "مطبعة الفجر", Phone: "01000000000"})
    got, n, err := s.SearchCustomers(ctx, "كافيه", 20, 0)
    if err != nil || n != 1 || got[0].Name != "كافيه روستري" { t.Fatalf("got %d %v %v", n, got, err) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestSearchCustomersFilters -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 005 + search with parameter binding and wildcard escaping**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/005_customers.sql internal/store/customers.go
git commit -m "feat: customers with real server-side search"
```

### Task 23: Customers pages + profile (IDOR-safe)

**Files:**
- Create: `internal/handler/customers.go`, `internal/templates/customers.html`, `internal/templates/customer_profile.html`
- Test: `internal/handler/customers_test.go`

**Interfaces:**
- Produces: `GET /customers?q=` (search term preserved in the input and the URL — fix for B2); `GET /customers/{publicID}` loading by public ID only, 404 for unknown IDs, 403 when the requester lacks the `customers.view` permission; delete is POST + CSRF + confirmation, and refuses customers with invoices/payments (same rule the original shows).

- [ ] **Step 1: Write the failing test**

```go
func TestCustomerProfileUnknownID404(t *testing.T) {
    // GET /customers/does-not-exist -> 404, body does not contain any customer data
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestCustomerProfileUnknownID404 -v`
Expected: FAIL.

- [ ] **Step 3: Implement list + profile handlers and templates**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/customers.go internal/templates/customers.html internal/templates/customer_profile.html
git commit -m "feat: customers list, search and IDOR-safe profile"
```

### Task 24: Suppliers + expenses

**Files:**
- Create: `internal/db/migrations/006_suppliers_expenses.sql`, `internal/store/suppliers.go`, `internal/store/expenses.go`, `internal/handler/suppliers.go`, `internal/handler/expenses.go`
- Test: `internal/store/suppliers_expenses_test.go`

**Interfaces:**
- Produces: tables `suppliers(id, public_id, name, phone, balance)` and `expenses(id, public_id, label, amount, wallet_id, spent_at, created_by)`; list pages with totals; expense create is POST + CSRF, amount > 0, wallet must exist and have sufficient balance (checked server-side in a transaction).

- [ ] **Step 1: Write the failing test**

```go
func TestExpenseRejectsNegativeAmount(t *testing.T) {
    s := newTestStore(t)
    if err := s.AddExpense(ctx, store.Expense{Label: "كهرباء", Amount: -500}); err == nil { t.Fatal("negative expense accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestExpenseRejectsNegativeAmount -v`
Expected: FAIL.

- [ ] **Step 3: Implement migrations, stores, handlers, templates**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/006_suppliers_expenses.sql internal/store/suppliers.go internal/store/expenses.go internal/handler/suppliers.go internal/handler/expenses.go
git commit -m "feat: suppliers and expenses"
```

### Task 25: Treasury (wallets + movements)

**Files:**
- Create: `internal/db/migrations/007_treasury.sql`, `internal/store/treasury.go`, `internal/handler/treasury.go`
- Test: `internal/store/treasury_test.go`

**Interfaces:**
- Produces: tables `wallets(id, public_id, name, kind, opening_balance)`, `movements(id, wallet_id, kind, amount, label, created_at, created_by)`; `func (s *Store) WalletBalance(ctx, walletID int64) (money.Piaster, error)` computed as opening + in − out (never a stored balance column); movements list paginated 100/page; every invoice payment and expense writes a movement in the same transaction.

- [ ] **Step 1: Write the failing test**

```go
func TestWalletBalanceComputed(t *testing.T) {
    s := newTestStore(t)
    w, _ := s.AddWallet(ctx, store.Wallet{Name: "نقدي", OpeningBalance: 100000})
    s.AddMovement(ctx, w.ID, store.Movement{Kind: "in", Amount: 50000})
    s.AddMovement(ctx, w.ID, store.Movement{Kind: "out", Amount: 20000})
    bal, _ := s.WalletBalance(ctx, w.ID)
    if bal != 130000 { t.Fatalf("got %d, want 130000", bal) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestWalletBalanceComputed -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 007 + store + handler + template**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/007_treasury.sql internal/store/treasury.go internal/handler/treasury.go
git commit -m "feat: treasury wallets with computed balances"
```

**Stage 5 checkpoint (parent, live browser):** search "كافيه" in both systems (original: 15 rows; ours: matches only); seed totals must match the audit (customers 60270, suppliers 33500, treasury 203752.77, expenses 30230).

---

## Stage 6 — Tracking, stages, employees, counters

### Task 26: Job stages + tracking list

**Files:**
- Create: `internal/db/migrations/008_tracking.sql`, `internal/store/tracking.go`, `internal/handler/tracking.go`
- Test: `internal/store/tracking_test.go`

**Interfaces:**
- Produces: tables `stages(id, name, colour, position, UNIQUE(position))`, `orders(id, public_id, invoice_id, stage_id, assignee_id, due_date, created_at)`; seed stages: جديد، تصميم، طباعة، تشطيب، جاهز للتسليم، تم التسليم; `func (s *Store) OverdueOrders(ctx, today time.Time) ([]Order, error)` (due_date < today and stage != delivered); tracking list with `?late=1` filter.

- [ ] **Step 1: Write the failing test**

```go
func TestOverdueFilter(t *testing.T) {
    // seed 2 orders due 2026-12-05 and 1 due 2026-12-15; OverdueOrders(2026-12-10) returns exactly the 2
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestOverdueFilter -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 008 + store + handler + template; stage rename/reorder/colour via POST + CSRF**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/008_tracking.sql internal/store/tracking.go internal/handler/tracking.go
git commit -m "feat: job stages and tracking with overdue filter"
```

### Task 27: Employees + payroll settings + attendance import stub

**Files:**
- Create: `internal/db/migrations/009_employees.sql`, `internal/store/employees.go`, `internal/handler/employees.go`
- Test: `internal/store/employees_test.go`

**Interfaces:**
- Produces: tables `employees(id, public_id, name, salary, work_start, work_end, friday_off, overtime_x1_5, grace_minutes)`; `func HourlyRate(salary money.Piaster) money.Piaster` = salary ÷ 30 ÷ 8 (audit: 700000 ÷ 30 ÷ 8 = 2917 قرش); employee performance computed from assigned orders (fix for B9) — `func (s *Store) EmployeeOrderCounts(ctx) (map[int64]int, error)`; attendance Excel upload is a POST endpoint that validates the file (see Stage 8 upload rules) and is otherwise a stub returning "قريبًا" until the format is confirmed at checkpoint.

- [ ] **Step 1: Write the failing test**

```go
func TestHourlyRate(t *testing.T) {
    if got := store.HourlyRate(700000); got != 2917 { t.Fatalf("got %d, want 2917", got) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestHourlyRate -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 009 + store + handler + template**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/009_employees.sql internal/store/employees.go internal/handler/employees.go
git commit -m "feat: employees, payroll settings and performance counts"
```

### Task 28: Machine counters (the page that was unusable)

**Files:**
- Create: `internal/db/migrations/010_counters.sql`, `internal/store/counters.go`, `internal/handler/counters.go`
- Test: `internal/store/counters_test.go`

**Interfaces:**
- Produces: tables `machine_counters(id, machine_id, recorded_at, counter_value, waste_sheets, recorded_by)`; `func (s *Store) Machines(ctx) ([]Machine, error)` reused from the catalog — the dropdown is populated from the same 4 machines, never empty when machines exist; `POST /counters` validates machine exists, counter is monotonic non-decreasing per machine, waste >= 0.

- [ ] **Step 1: Write the failing test**

```go
func TestCounterRejectsDecreasingValue(t *testing.T) {
    s := newTestStore(t)
    m := s.SeedMachine(ctx, "SM102")
    s.RecordCounter(ctx, m.ID, 1000, 5)
    if err := s.RecordCounter(ctx, m.ID, 999, 0); err == nil { t.Fatal("decreasing counter accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestCounterRejectsDecreasingValue -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 010 + store + handler + template (fix for B4)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/010_counters.sql internal/store/counters.go internal/handler/counters.go
git commit -m "feat: machine counters bound to catalog machines"
```

**Stage 6 checkpoint (parent, live browser):** overdue filter 16→5 in both; counters page — original dropdown empty, ours lists the 4 machines and completes one matching; employee performance counts must be non-zero for assigned employees.

---

## Stage 7 — Quotations, reports, activity log, users/permissions

### Task 29: Quotations with computed status

**Files:**
- Create: `internal/db/migrations/011_quotations.sql`, `internal/store/quotations.go`, `internal/handler/quotations.go`
- Test: `internal/store/quotations_test.go`

**Interfaces:**
- Produces: tables `quotations(id, public_id, number, customer_id, total, valid_until, status, created_at)` where status is stored as `saved`/`converted` only and `IsExpired(today)` / `OpenCount` are computed: open = status `saved` AND valid_until >= today (fix for B7); list filter `?status=open|converted|expired`; delete requires manager authorisation (POST + CSRF + manager password re-check server-side).

- [ ] **Step 1: Write the failing test**

```go
func TestOpenCountExcludesExpired(t *testing.T) {
    s := newTestStore(t)
    // 1 valid until 2026-12-20, 1 expired 2026-12-01, both status saved
    if n := s.OpenQuotationCount(ctx, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)); n != 1 { t.Fatalf("got %d, want 1", n) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestOpenCountExcludesExpired -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 011 + store + handler + template**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/011_quotations.sql internal/store/quotations.go internal/handler/quotations.go
git commit -m "feat: quotations with computed open/expired status"
```

### Task 30: Reports (equal-period comparison)

**Files:**
- Create: `internal/store/reports.go`, `internal/handler/reports.go`, `internal/templates/reports.html`
- Test: `internal/store/reports_test.go`

**Interfaces:**
- Produces: `func (s *Store) MonthlySummary(ctx, from, to time.Time) (Summary, error)` with sales, cost, profit, expenses, collections broken into named components (fix for B8 — every component listed); `func ComparisonPeriod(from, to time.Time) (time.Time, time.Time)` returning the previous period with the SAME number of days (fix for B6); average order, wallet reconciliation per wallet.

- [ ] **Step 1: Write the failing test**

```go
func TestComparisonPeriodEqualDays(t *testing.T) {
    from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
    pf, pt := store.ComparisonPeriod(from, to)
    if pt.Sub(pf) != to.Sub(from) { t.Fatalf("comparison length %v != %v", pt.Sub(pf), to.Sub(from)) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestComparisonPeriodEqualDays -v`
Expected: FAIL.

- [ ] **Step 3: Implement reports store + handler + template with charts as server-rendered tables/bars (no external JS)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store/reports.go internal/handler/reports.go internal/templates/reports.html
git commit -m "feat: reports with equal-period comparison"
```

### Task 31: Activity log

**Files:**
- Create: `internal/db/migrations/012_activity.sql`, `internal/store/activity.go`, `internal/handler/activity.go`
- Test: `internal/store/activity_test.go`

**Interfaces:**
- Produces: table `activity_log(id, user_id, action, table_name, record_public_id, created_at)`; `func (s *Store) Log(ctx, userID int64, action, table, recordID string) error` called by every state-changing handler; list with filters (from/to, user, action, table, q) that actually filter server-side; pagination 50/page.

- [ ] **Step 1: Write the failing test**

```go
func TestActivityFilterByAction(t *testing.T) {
    s := newTestStore(t)
    s.Log(ctx, 1, "create", "invoices", "x"); s.Log(ctx, 1, "delete", "customers", "y")
    rows, _, _ := s.ListActivity(ctx, store.ActivityFilter{Action: "delete"})
    if len(rows) != 1 || rows[0].Action != "delete" { t.Fatalf("got %+v", rows) }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/store/ -run TestActivityFilterByAction -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 012 + store + handler + template; wire `Log` into invoice/customer/treasury handlers**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/store/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/012_activity.sql internal/store/activity.go internal/handler/activity.go
git commit -m "feat: activity log with working filters"
```

### Task 32: Users + server-enforced permissions

**Files:**
- Create: `internal/db/migrations/013_permissions.sql`, `internal/store/users.go`, `internal/handler/users.go`
- Test: `internal/handler/users_test.go`

**Interfaces:**
- Produces: tables `permissions(user_id, screen, operation, allowed)`; seed: the 16 screens + 30 operations from the audit; `POST /users/{publicID}/permissions` (admin only, CSRF) persists changes; `GET /users` itself requires the `users.view` permission — turning it off then requesting the page returns 403 (fix for the audit's High finding); roles: owner (all), admin, employee (subset, seeded).

- [ ] **Step 1: Write the failing test**

```go
func TestRevokedPermissionBlocksPage(t *testing.T) {
    // employee with users.view revoked requests GET /users -> 403
    // same user requests GET /customers -> 200
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestRevokedPermissionBlocksPage -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 013 + store + handler + template with the 16 screen switches + 30 operation switches**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/013_permissions.sql internal/store/users.go internal/handler/users.go
git commit -m "feat: users and server-enforced permissions"
```

### Task 33: Fixed assets + external-work costs (empty states)

**Files:**
- Create: `internal/db/migrations/014_assets.sql`, `internal/handler/assets.go`, `internal/handler/costs.go`
- Test: `internal/handler/assets_test.go`

**Interfaces:**
- Produces: table `fixed_assets(id, public_id, name, value, acquired_at)`; list pages rendering the clean empty state (0.00 KPIs, "لا توجد أصول مسجلة") when empty — matching the original's correct empty states; external-work costs page listing manual invoice lines for the selected period, empty message when none.

- [ ] **Step 1: Write the failing test**

```go
func TestAssetsEmptyState(t *testing.T) {
    // GET /assets as authenticated user -> 200, body contains "لا توجد أصول" and "0.00"
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestAssetsEmptyState -v`
Expected: FAIL.

- [ ] **Step 3: Implement migration 014 + handlers + templates**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/db/migrations/014_assets.sql internal/handler/assets.go internal/handler/costs.go
git commit -m "feat: fixed assets and external-work costs pages"
```

**Stage 7 checkpoint (parent, live browser):** open quotations in both — original counts 6 open despite 5 expired, ours counts only the genuinely open; reports comparison periods must be equal-length in ours; revoke `users.view` in ours and confirm the page is blocked (in the original the switch does nothing).

---

## Stage 8 — Uploads + print/export

### Task 34: Upload handling (allowlist + SVG sanitising)

**Files:**
- Create: `internal/upload/upload.go`
- Test: `internal/upload/upload_test.go`

**Interfaces:**
- Produces: `func Validate(r io.Reader, filename string, maxBytes int64) (ext string, err error)` — allowlist: `.svg`, `.pdf`, `.ai`, `.jpg`, `.jpeg`, `.png`; magic-byte check (SVG must start with `<svg`, PDF with `%PDF`, JPEG with `FFD8`, PNG with `89 50 4E 47`); `func SanitizeSVG(data []byte) ([]byte, error)` rejecting any `<script`, `on*=`, `href="javascript:`, `<foreignObject`, `<iframe`; `func Store(dir string, data []byte, ext string) (string, error)` writing under `data/uploads/` with a random 16-byte hex name (never the user-supplied name, never under the web root).

- [ ] **Step 1: Write the failing test**

```go
func TestSVGWithScriptRejected(t *testing.T) {
    _, err := upload.SanitizeSVG([]byte(`<svg onload="alert(1)"><script>alert(2)</script></svg>`))
    if err == nil { t.Fatal("malicious SVG accepted") }
    if _, err := upload.Validate(strings.NewReader("MZ..."), "evil.php", 10<<20); err == nil { t.Fatal(".php accepted") }
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/upload/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement validation + sanitiser + storage**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/upload/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/upload
git commit -m "feat: upload allowlist and SVG sanitiser"
```

### Task 35: Die-cut form + product photo upload endpoints

**Files:**
- Create: `internal/handler/uploads.go`
- Test: `internal/handler/uploads_test.go`

**Interfaces:**
- Consumes: `upload.Validate/SanitizeSVG/Store` from Task 34.
- Produces: `POST /work-orders/{publicID}/die-cut` (multipart, max 10MB, authenticated, CSRF, permission `workorders.edit`); stored file linked to the invoice; `GET /uploads/{name}` serves only to authenticated users with the right permission, with `Content-Disposition: attachment` and `X-Content-Type-Options: nosniff`, never executed.

- [ ] **Step 1: Write the failing test**

```go
func TestUploadPHPRejected(t *testing.T) {
    // authenticated multipart POST with a .php file -> 400, no file written under data/uploads/
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestUploadPHPRejected -v`
Expected: FAIL.

- [ ] **Step 3: Implement the endpoints + serving handler**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/uploads.go
git commit -m "feat: die-cut and photo upload endpoints"
```

### Task 36: Print + export (invoice PDF-ready view, CSV export)

**Files:**
- Create: `internal/handler/export.go`, `internal/templates/invoice_print.html`
- Test: `internal/handler/export_test.go`

**Interfaces:**
- Produces: `GET /invoices/{publicID}/print` (print CSS, no nav); `GET /reports/export.csv?from=&to=` (CSV of the monthly summary, authenticated, permission `reports.view`); CSV values quoted with `encoding/csv`, amounts in piasters formatted as `1234.51`.

- [ ] **Step 1: Write the failing test**

```go
func TestExportCSVRequiresAuth(t *testing.T) {
    // GET /reports/export.csv without cookie -> 302; with cookie -> 200, Content-Type text/csv, first line is the header
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/handler/ -run TestExportCSVRequiresAuth -v`
Expected: FAIL.

- [ ] **Step 3: Implement print view + CSV export**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/handler/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/export.go internal/templates/invoice_print.html
git commit -m "feat: invoice print view and reports CSV export"
```

**Stage 8 checkpoint (parent, live browser):** upload an SVG with a script and a renamed `.php` file in both systems — ours must reject/sanitise; print an invoice from both and compare the numbers.

---

## Stage 9 — Hardening, seed parity, full comparison

### Task 37: Seed data matching the audit figures

**Files:**
- Create: `internal/seed/demo.go`
- Test: `internal/seed/demo_test.go`

**Interfaces:**
- Produces: `func SeedDemo(db *sql.DB) error` (idempotent, refuses to run on a non-empty DB) creating: 15 customers totalling 6027000 قرش debt, 4 suppliers totalling 3350000, 5 wallets totalling 20375277, 11 December expenses totalling 3023000, 6 quotations totalling 734700, 4 employees, 16 orders, 77 activity rows; `TestSeedTotals` asserts each total exactly.

- [ ] **Step 1: Write the failing test**

```go
func TestSeedTotals(t *testing.T) {
    db := openTemp(t)
    if err := seed.SeedDemo(db); err != nil { t.Fatal(err) }
    // assert: customer debt sum 6027000, supplier 3350000, wallets 20375277, expenses 3023000, quotations 734700
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/seed/ -v`
Expected: FAIL.

- [ ] **Step 3: Implement `SeedDemo` with the audit's figures (names/phones from the reports where given, e.g. كافيه روستري 01276543210 balance 2986420 قرش; other rows use clearly fake data)**

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/seed/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/seed/demo.go
git commit -m "feat: demo seed matching audit figures"
```

### Task 38: Security hardening pass (headers, robots, error pages, rate limits)

**Files:**
- Modify: `internal/middleware/middleware.go`, `cmd/server/main.go`
- Create: `static/robots.txt`, `internal/templates/error.html`
- Test: `internal/middleware/hardening_test.go`

**Interfaces:**
- Produces: `GET /robots.txt` with `User-agent: *` + `Disallow: /` for the demo build (configurable via env for a public marketing site — default deny); generic 404/500 pages with no stack trace, no paths, no versions; login rate limit from Task 6 verified end-to-end; `go vet ./...` and `gofmt -l` clean.

- [ ] **Step 1: Write the failing test**

```go
func TestErrorPageLeaksNothing(t *testing.T) {
    // GET /no-such-page -> 404; body must not contain "panic", "stack", "/home/", "go1."
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/middleware/ -run TestErrorPageLeaksNothing -v`
Expected: FAIL.

- [ ] **Step 3: Implement robots, error pages, and the hardening checks**

- [ ] **Step 4: Run test to verify it passes; run `gofmt -l .` (expect no output) and `go vet ./...` (expect clean)**

Run: `go test ./... -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/middleware static/robots.txt internal/templates/error.html cmd/server
git commit -m "feat: hardening pass - robots, generic errors, vet clean"
```

### Task 39: Full regression suite + comparison checklist

**Files:**
- Create: `docs/superpowers/plans/2026-12-11-printflow-go-checklist.md` (filled by the parent in the browser)
- Test: `go test ./...` (full suite) + `go test -race ./...`

**Interfaces:**
- Produces: a filled checkpoint record for all 9 stages (each with: date, browser used, inputs tried, match/differ verdict, notes); the full test suite green including `-race`; README with run instructions (`go run ./cmd/server`, seed command, default port, backup = copy `data/app.db`).

- [ ] **Step 1: Write the checklist file with one section per stage and its acceptance numbers from the spec**

- [ ] **Step 2: Run the full suite**

Run: `go test -race ./...`
Expected: PASS, no data races.

- [ ] **Step 3: Fix any failures found; re-run until green**

- [ ] **Step 4: Hand the checklist to the parent for the final browser pass; record the results**

- [ ] **Step 5: Commit**

```bash
git add docs README.md
git commit -m "docs: full regression checklist and README"
```

**Stage 9 checkpoint (parent, live browser):** a full walk of all 15 pages in both systems with the checklist; a light re-run of the security tests (reflected XSS, SQLi, IDOR, CSRF, upload) against ours; no P0 open before the owner signs off.

---

## Self-Review (against the spec)

- **Spec coverage:** all 7 acceptance criteria have owning tasks — (1) Tasks 6–8, 32; (2) Tasks 10–11; (3) Tasks 12; (4) Tasks 22–23, 15–16; (5) Task 32; (6) Tasks 23, 34–35; (7) stage checkpoints after every stage. Every bug B1–B13 maps to a task (B1→11, B2→22–23, B3→15–16, B4→28, B5→14, B6→30, B7→29, B8→30, B9→27, B10→9/33, B11→ADR-6, B12→15, B13→10/15–16).
- **Step scan:** each step lets the implementer write exactly one thing — a named test with assertions, a named function with its signature, or a command with expected output. No "handle edge cases" lines remain.
- **Type consistency:** `money.Piaster` (int64) is used everywhere money appears; `public_id` (string) is the only identifier in URLs; `pricing.Total` is the single pipeline all tabs feed; store methods take `ctx` first.
- **Review Focus:** each of the five focus lines has a pinning test — negative inputs (Tasks 10, 15, 16, 24), finishing-in-total (Task 11), revoked permission (Task 32), malicious SVG (Tasks 34–35), Enter wiping the draft (Task 15, draft in DB).
- **Proportion:** the plan is longer than the spec's core because it carries 9 stages × test-first steps; bodies are signatures + assertions only, no implementation transcripts. The 9 pricing tabs with [يحتاج تحققًا] formulas are deliberately kept as basis-only tests until the Stage 4 checkpoint confirms them — inventing formulas would be worse than the gap.

## Execution Handoff

Plan complete and saved to `~/workspace/printflow-go/docs/superpowers/plans/2026-12-11-printflow-go.md`. Please review the plan. Which execution approach would you prefer?

- **Subagent-driven** - A fresh subagent implements each task and a fresh reviewer checks it before the next one starts, then a whole-branch review at the end. Most thorough; costs a fresh context per task and per review.
- **Native** - I implement every task myself in this session, the way this harness runs work, then one fresh reviewer on the most capable model checks the whole branch. Cheapest and fastest; no independent review until the end. Runs well with a mid-tier session model, since the plan carries the design.

**For this plan I recommend Subagent-driven, because the 39 tasks share interfaces (pricing pipeline, store, middleware) where a shipped mistake in Stage 1–2 would silently corrupt every later stage, and the cost of a wrong total or a bypassed permission is real money and real customer data. Does the plan capture what you want, and which approach should we use?**
