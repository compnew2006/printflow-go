package auth_test

import (
	"encoding/hex"
	"strings"
	"testing"

	"printflow-go/internal/auth"
)

func TestHashAndCheck(t *testing.T) {
	h, err := auth.HashPassword("secret123")
	if err != nil {
		t.Fatal(err)
	}
	// Production default stays bcrypt cost 12 — the test-only cost
	// setter other packages use must never lower this package's
	// default (Instinct finding هـ, 2026-12-14).
	if !strings.HasPrefix(h, "$2a$12$") {
		t.Fatalf("hash %q does not carry bcrypt cost 12", h[:7])
	}
	if !auth.CheckPassword(h, "secret123") {
		t.Fatal("correct password rejected")
	}
	if auth.CheckPassword(h, "wrong") {
		t.Fatal("wrong password accepted")
	}
}

func TestHashSessionToken(t *testing.T) {
	// SHA-256 hex: deterministic, 64 chars, never the raw token.
	a := auth.HashSessionToken("some-token")
	if a == "some-token" {
		t.Fatal("hash equals the raw token")
	}
	if len(a) != 64 {
		t.Fatalf("hash length = %d, want 64", len(a))
	}
	if _, err := hex.DecodeString(a); err != nil {
		t.Fatalf("hash is not hex: %v", err)
	}
	if auth.HashSessionToken("some-token") != a {
		t.Fatal("hash is not deterministic")
	}
	if auth.HashSessionToken("other-token") == a {
		t.Fatal("different tokens hash the same")
	}
}

func TestNewSessionToken(t *testing.T) {
	a, err := auth.NewSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := auth.NewSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two session tokens are equal")
	}
	raw, err := hex.DecodeString(a)
	if err != nil {
		t.Fatalf("token is not hex: %v", err)
	}
	if len(raw) != 32 {
		t.Fatalf("token decodes to %d bytes, want 32", len(raw))
	}
}
