package store_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"printflow-go/internal/store"
)

// seedPortalToken issues one live portal token (branch scope 1) for a
// fresh customer and returns its row id.
func seedPortalToken(t *testing.T, tenantDB *sql.DB, s *store.Store) int64 {
	t.Helper()
	cust := mustAddCustomer(t, s, store.Customer{Name: "عميل بوابة"})
	_, tok, err := s.IssuePortalToken(context.Background(), cust.ID, 1, 0, 1)
	if err != nil {
		t.Fatalf("IssuePortalToken: %v", err)
	}
	return tok.ID
}

// TestTouchPortalTokenConcurrentBurstOneWrite pins the throttle
// against a concurrent burst (fix round 2): N simultaneous touches of
// a token whose stamp is stale must produce exactly ONE write of
// last_used_at, not one per request. A trigger counts every UPDATE
// of the column, so the count is the write count itself, not an
// inference from the final value (identical timestamps would hide
// rewrites). The conditional UPDATE is atomic under SQLite's write
// lock: the winner refreshes the stamp, every loser re-evaluates the
// predicate against the fresh stamp and matches no row.
func TestTouchPortalTokenConcurrentBurstOneWrite(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := customerStore(t, tenantDB, 500)
	tokenID := seedPortalToken(t, tenantDB, s)

	stale := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	if _, err := tenantDB.Exec(
		"UPDATE portal_tokens SET last_used_at = ? WHERE id = ?", stale, tokenID,
	); err != nil {
		t.Fatalf("seed stale stamp: %v", err)
	}
	// Count writes from here on (the seed above predates the trigger).
	if _, err := tenantDB.Exec(`
		CREATE TABLE portal_touch_writes (n INTEGER NOT NULL);
		INSERT INTO portal_touch_writes VALUES (0);
		CREATE TRIGGER portal_touch_count
		AFTER UPDATE OF last_used_at ON portal_tokens
		BEGIN
			UPDATE portal_touch_writes SET n = n + 1;
		END;`); err != nil {
		t.Fatalf("install write counter: %v", err)
	}

	const burst = 64
	start := make(chan struct{})
	errs := make(chan error, burst)
	var wg sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- s.TouchPortalToken(ctx, tokenID)
		}()
	}
	before := time.Now().UTC().Add(-time.Minute)
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent TouchPortalToken: %v", err)
		}
	}

	var writes int
	if err := tenantDB.QueryRow("SELECT n FROM portal_touch_writes").Scan(&writes); err != nil {
		t.Fatal(err)
	}
	if writes != 1 {
		t.Fatalf("concurrent burst of %d touches wrote last_used_at %d times, want exactly 1", burst, writes)
	}
	var lastUsed string
	if err := tenantDB.QueryRow(
		"SELECT last_used_at FROM portal_tokens WHERE id = ?", tokenID,
	).Scan(&lastUsed); err != nil {
		t.Fatal(err)
	}
	parsed, err := time.Parse(time.RFC3339Nano, lastUsed)
	if err != nil || parsed.Before(before) {
		t.Fatalf("last_used_at = %q (err %v), want refreshed to ~now", lastUsed, err)
	}
}

// TestTouchPortalTokenSemantics pins which stamps a touch refreshes:
// NULL, unparseable and stale (>1h) stamps are replaced with ~now;
// a stamp inside the hour and a future stamp (clock skew) are left
// byte-identical. A missing token is a silent no-op.
func TestTouchPortalTokenSemantics(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := customerStore(t, tenantDB, 500)
	tokenID := seedPortalToken(t, tenantDB, s)

	cases := []struct {
		name    string
		stamp   any // nil = NULL
		refresh bool
	}{
		{"null", nil, true},
		{"unparseable", "not-a-timestamp", true},
		{"empty", "", true},
		{"stale", time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano), true},
		{"just over an hour", time.Now().UTC().Add(-time.Hour - time.Minute).Format(time.RFC3339Nano), true},
		{"inside the hour", time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339Nano), false},
		{"just under an hour", time.Now().UTC().Add(-time.Hour + time.Minute).Format(time.RFC3339Nano), false},
		{"future", time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339Nano), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tenantDB.Exec(
				"UPDATE portal_tokens SET last_used_at = ? WHERE id = ?", tc.stamp, tokenID,
			); err != nil {
				t.Fatalf("seed stamp: %v", err)
			}
			before := time.Now().UTC().Add(-time.Minute)
			if err := s.TouchPortalToken(ctx, tokenID); err != nil {
				t.Fatalf("TouchPortalToken: %v", err)
			}
			var got sql.NullString
			if err := tenantDB.QueryRow(
				"SELECT last_used_at FROM portal_tokens WHERE id = ?", tokenID,
			).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if !tc.refresh {
				if !got.Valid || got.String != tc.stamp {
					t.Fatalf("stamp = %q (valid %v), want untouched %q", got.String, got.Valid, tc.stamp)
				}
				return
			}
			parsed, err := time.Parse(time.RFC3339Nano, got.String)
			if err != nil || parsed.Before(before) {
				t.Fatalf("stamp = %q (err %v), want refreshed to ~now", got.String, err)
			}
		})
	}

	if err := s.TouchPortalToken(ctx, tokenID+999999); err != nil {
		t.Fatalf("TouchPortalToken(missing) = %v, want nil no-op", err)
	}
}
