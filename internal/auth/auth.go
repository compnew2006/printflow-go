// Package auth provides password hashing and session-token generation
// for tenant users. Passwords are hashed with bcrypt (cost 12); session
// tokens are 32 random bytes, hex-encoded. Only token hashes are stored;
// the raw token is never persisted.
package auth

import (
	"crypto/rand"
	"encoding/hex"

	"golang.org/x/crypto/bcrypt"
)

// bcryptCost is the bcrypt work factor for password hashing.
const bcryptCost = 12

// HashPassword hashes pw with bcrypt at cost 12.
func HashPassword(pw string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcryptCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// CheckPassword reports whether pw matches the bcrypt hash.
func CheckPassword(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}

// NewSessionToken returns a fresh session token: 32 random bytes,
// hex-encoded (64 characters).
func NewSessionToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
