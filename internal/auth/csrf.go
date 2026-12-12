// Package auth — CSRF tokens (Task 8 primitives, pulled forward into
// Task 6's fix round so login/logout are protected without inventing a
// one-off scheme Task 8 would replace).
//
// A CSRF token is 32 random bytes, hex-encoded. For an authenticated
// session the token is generated at session creation and stored in the
// sessions row (see CreateSession); the logout form renders that
// per-session token. The pre-login form has no session yet, so it uses
// a double-submit cookie: GET /login sets a random token as the pf_csrf
// cookie and renders the same value into a hidden field, and POST /login
// validates the field against the cookie. In both cases validation is
// constant-time and an empty token on either side never validates.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
)

// CSRFCookieName is the name of the double-submit CSRF cookie used by
// the pre-login form.
const CSRFCookieName = "pf_csrf"

// CSRFFormField is the name of the hidden CSRF field in POST forms.
const CSRFFormField = "csrf_token"

// NewCSRFToken returns a fresh CSRF token: 32 random bytes,
// hex-encoded (64 characters).
func NewCSRFToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// ValidateCSRF reports whether formToken matches sessionToken, compared
// in constant time. Either token empty — including both empty — is
// always invalid.
func ValidateCSRF(sessionToken, formToken string) bool {
	if sessionToken == "" || formToken == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(sessionToken), []byte(formToken)) == 1
}
