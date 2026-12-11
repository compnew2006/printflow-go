package auth_test

import (
	"encoding/hex"
	"testing"

	"printflow-go/internal/auth"
)

func TestHashAndCheck(t *testing.T) {
	h, err := auth.HashPassword("secret123")
	if err != nil {
		t.Fatal(err)
	}
	if !auth.CheckPassword(h, "secret123") {
		t.Fatal("correct password rejected")
	}
	if auth.CheckPassword(h, "wrong") {
		t.Fatal("wrong password accepted")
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
