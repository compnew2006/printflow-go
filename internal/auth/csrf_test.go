package auth_test

import (
	"encoding/hex"
	"testing"

	"printflow-go/internal/auth"
)

// TestCSRFRejectsWrongToken is Task 8's brief test: a forged token is
// rejected, the matching token is accepted.
func TestCSRFRejectsWrongToken(t *testing.T) {
	if auth.ValidateCSRF("session-token-abc", "attacker-token") {
		t.Fatal("forged token accepted")
	}
	if !auth.ValidateCSRF("session-token-abc", "session-token-abc") {
		t.Fatal("valid token rejected")
	}
}

// TestNewCSRFToken checks the generator: 32 random bytes, hex-encoded
// (64 characters), and distinct on every call.
func TestNewCSRFToken(t *testing.T) {
	a, err := auth.NewCSRFToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := auth.NewCSRFToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 64 || len(b) != 64 {
		t.Fatalf("CSRF token length = %d/%d, want 64/64", len(a), len(b))
	}
	raw, err := hex.DecodeString(a)
	if err != nil {
		t.Fatalf("CSRF token is not hex: %v", err)
	}
	if len(raw) != 32 {
		t.Fatalf("CSRF token decodes to %d bytes, want 32", len(raw))
	}
	if a == b {
		t.Fatal("two CSRF tokens are identical")
	}
}

// TestValidateCSRFEmptyTokens checks that an empty token on either side
// never validates — including the degenerate case where both are empty
// (constant-time equality alone would accept that).
func TestValidateCSRFEmptyTokens(t *testing.T) {
	for _, tc := range [][2]string{
		{"", "some-token"},
		{"some-token", ""},
		{"", ""},
	} {
		if auth.ValidateCSRF(tc[0], tc[1]) {
			t.Fatalf("ValidateCSRF(%q, %q) = true, want false", tc[0], tc[1])
		}
	}
}
