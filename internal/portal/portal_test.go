package portal_test

import (
	"strings"
	"testing"
	"time"

	"printflow-go/internal/portal"
)

// TestNewTokenShape: 32 random bytes, hex (64 lower-hex chars), unique
// per call, and the stored hash is never the raw token.
func TestNewTokenShape(t *testing.T) {
	a, err := portal.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := portal.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 64 || !portal.ValidFormat(a) {
		t.Fatalf("token %q: want 64 lower-hex chars (32 bytes hex)", a)
	}
	if a == b {
		t.Fatal("two tokens are identical")
	}
	if portal.HashToken(a) == a || len(portal.HashToken(a)) != 64 {
		t.Fatalf("hash must be a 64-char digest, never the raw token")
	}
	if portal.HashToken(a) != portal.HashToken(a) {
		t.Fatal("hash is not deterministic")
	}
	for _, bad := range []string{"", "xyz", strings.Repeat("g", 64),
		strings.Repeat("A", 64), strings.Repeat("a", 63), strings.Repeat("a", 65)} {
		if portal.ValidFormat(bad) {
			t.Fatalf("ValidFormat(%q) = true, want false", bad)
		}
	}
}

// TestVerify: only a live, unrevoked, portal-purpose token whose hash
// matches verifies; expired / revoked / foreign-purpose / tampered /
// unparseable-expiry all fail closed.
func TestVerify(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	raw, err := portal.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	hash := portal.HashToken(raw)
	live := now.Add(portal.TTL).Format(time.RFC3339Nano)
	if portal.TTL != 30*24*time.Hour {
		t.Fatalf("TTL = %v, want 30 days", portal.TTL)
	}
	if !portal.Verify(raw, hash, portal.Purpose, live, "", now) {
		t.Fatal("live portal token did not verify")
	}
	other, _ := portal.NewToken()
	cases := []struct {
		name      string
		presented string
		hash      string
		purpose   string
		expiresAt string
		revokedAt string
	}{
		{"tampered token", other, hash, portal.Purpose, live, ""},
		{"expired", raw, hash, portal.Purpose, now.Add(-time.Second).Format(time.RFC3339Nano), ""},
		{"expires exactly now", raw, hash, portal.Purpose, now.Format(time.RFC3339Nano), ""},
		{"revoked", raw, hash, portal.Purpose, live, now.Format(time.RFC3339Nano)},
		{"foreign purpose", raw, hash, "password-reset", live, ""},
		{"unparseable expiry", raw, hash, portal.Purpose, "not-a-date", ""},
		{"empty stored hash", raw, "", portal.Purpose, live, ""},
		{"malformed presented", "xyz", hash, portal.Purpose, live, ""},
	}
	for _, tc := range cases {
		if portal.Verify(tc.presented, tc.hash, tc.purpose, tc.expiresAt, tc.revokedAt, now) {
			t.Fatalf("%s: Verify = true, want false", tc.name)
		}
	}
}
