// Package portal holds the customer-portal token primitives
// (Stage 10, Task F1): a per-customer, single-purpose, no-login link
// token. The raw token is 32 random bytes, hex-encoded (64 chars);
// only its SHA-256 hash is ever stored (portal_tokens.token_hash,
// migration 030), so a database leak does not yield usable links —
// the same pattern as session tokens (internal/auth).
//
// Single-purpose is not single-use: the link renders the customer's
// quotes/invoices/jobs repeatedly until it expires (TTL, 30 days) or
// management revokes it (issuing a replacement revokes the previous
// link of the same scope). Use is recorded (last_used_at) for
// visibility, never as an invalidation.
package portal

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"time"
)

// Purpose is the only purpose a portal token may carry. It is stored
// on the row and checked at verify time, so a token minted for any
// other purpose can never open the portal.
const Purpose = "portal"

// TTL is how long an issued portal link lives: 30 days.
const TTL = 30 * 24 * time.Hour

// NewToken returns a fresh portal token: 32 random bytes,
// hex-encoded (64 characters). The raw value is shown to management
// exactly once, in the issue response; it is never stored or logged.
func NewToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// HashToken returns the SHA-256 hex digest of a raw portal token —
// the only form stored at rest.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ValidFormat reports whether token has the exact shape NewToken
// produces: 64 lower-case hex characters. Anything else is refused
// before any database lookup, with the same generic 404 as every
// other dead token.
func ValidFormat(token string) bool {
	if len(token) != 64 {
		return false
	}
	for _, c := range token {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Verify reports whether the presented raw token may open the portal
// for the stored row: the hash matches (constant-time), the purpose
// is portal, the row is not revoked, and expiresAt (RFC3339Nano) is
// still in the future at now. Every failure is the same false — the
// handler renders one generic 404 for all of them, so expired,
// revoked, superseded, tampered and foreign tokens are
// indistinguishable. An unparseable expiry fails closed.
func Verify(presented, storedHash, purpose, expiresAt, revokedAt string, now time.Time) bool {
	return VerifyPurpose(presented, storedHash, purpose, Purpose, expiresAt, revokedAt, now)
}

// VerifyPurpose is Verify for a token minted for wantPurpose (the
// storefront request-scoped token, migration 042): the stored
// purpose must equal wantPurpose exactly, so a token of one purpose
// can never verify as another. Everything else — format,
// constant-time hash compare, revocation, expiry, fail-closed
// parsing — is identical to Verify.
func VerifyPurpose(presented, storedHash, purpose, wantPurpose, expiresAt, revokedAt string, now time.Time) bool {
	if !ValidFormat(presented) || purpose != wantPurpose || revokedAt != "" {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(HashToken(presented)), []byte(storedHash)) != 1 {
		return false
	}
	exp, err := time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		return false
	}
	return now.UTC().Before(exp)
}
