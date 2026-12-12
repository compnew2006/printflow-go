# Task 29 Report — Quotations with computed status (Stage 7, audit B7)

Branch `feat/task29-quotations` stacked on L2 (`cf00aff`). TDD: store + handler tests written first, confirmed red (undefined symbols), then implemented.

## What was built

- **Migration `internal/db/migrations/tenant/025_quotations.sql`**: `quotations(id, public_id, number TEXT UNIQUE, customer_id REFERENCES customers(id) NULL, customer_name, total CHECK >= 0, valid_until, status CHECK IN ('saved','converted'), branch_id NOT NULL DEFAULT 1 REFERENCES branches(id), created_by, created_at)`. Expiry is never stored.
- **Store `internal/store/quotations.go`**:
  - Decision (brief left it open): `customer_id` nullable + required `customer_name` snapshot. Given customer must exist; snapshot filled from the customer when omitted; walk-in quotes need a typed name.
  - `AddQuotation`: total >= 0, valid_until must be a real YYYY-MM-DD date, Arabic refusals store nothing; number = next integer per tenant as text, assigned inside the insert (invoice scheme, race-safe).
  - One shared open predicate `status='saved' AND valid_until >= today` drives `OpenQuotationCount`, `OpenQuotationTotal`, the `open` filter and `DisplayStatus` — expired quotes are excluded from count AND total (B7 fix), and filter/display labels always agree (مفتوح/منتهي/اتحوّل). `IsExpired(today)` computed; converted wins over expiry. valid_until == today is still open.
  - `ListQuotations(ctx, scope, filter, today)` filters open|converted|expired|all (bogus filter refused), branch-scoped unless branches.cross.
  - `ConvertQuotation`: guarded UPDATE saved→converted + activity_log (`quotation.convert`) in one transaction; double convert refused Arabic (`ErrQuotationAlreadyConverted`); outside branch scope = not-found. **No invoice is created** — plan does not specify one; status flip + log only.
  - `DeleteQuotation`: branch-scoped delete + activity_log (`quotation.delete`); authorisation is the handler's job.
- **Handler `internal/handler/quotations.go` + RTL template `quotations.html`**:
  - `GET /quotations?status=` list with computed «عروض مفتوحة: N — إجمالي المفتوح» header, filter links, customer picker from customers (+ walk-in name field).
  - `POST /quotations` create: strict EGP parser (`parseMoneyEGP`), date, CSRF, 422 Arabic with form echo, PRG 303.
  - `POST /quotations/{publicID}/convert`: CSRF, PRG; double convert 422 Arabic; unknown/other-branch 404.
  - `POST /quotations/{publicID}/delete`: **deviation** — plan says manager password re-check, but no re-auth infrastructure exists; implemented management/admin role (`management.approve`, existing pattern) + `confirm=1` + CSRF, documented in code comment. No password check faked. Non-manager 403, manager without confirm 422, manager+confirm deletes + activity log. Delete form only rendered for managers.
  - Branch = session branch, never bound from the form. Anon 302 /login.
- **Routes** in `cmd/server/main.go` (4 routes).

## Tests

- Store: `TestOpenCountExcludesExpired` (valid 2026-12-20 + expired 2026-12-01, today 2026-12-10 → count 1, total excludes expired; boundary days), `TestQuotationFiltersAndDisplayStatus` (exact sets per filter, display matches, converted-over-expiry, bogus filter), `TestQuotationConvertTwiceAndValidation` (double convert, activity log once, validation matrix, customer snapshot, cross-branch delete = not-found, delete log).
- Handler: anon 302; expired seed does not inflate open header (0); invalid total/date/customer 422 nothing stored; valid create PRG + open header 1; open/expired filters; convert + double-convert 422; staff delete 403; manager no-confirm 422; manager+confirm delete + activity log.
- One test assertion was corrected during development (expired-filter page legitimately shows the open total in the header; assertion now checks the open quote's row is absent).

## Verification

- `gofmt -l .` clean, `go vet ./...` clean (CGO_ENABLED=0, Go 1.27.5).
- Full suite `go test ./...` green, all packages (handler 274.6s).
- Commit + push on `feat/task29-quotations`; no PR/merge per brief.
