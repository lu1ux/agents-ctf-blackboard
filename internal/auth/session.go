package auth

import (
	"crypto/sha256"
	"encoding/hex"
)

// CookieName is the session cookie.
const CookieName = "actfbb_session"

// SessionTokenTTL is the sliding lifetime applied on every authenticated hit.
const SessionTokenTTL = "168h" // 7 days; parsed by callers via time.ParseDuration

// NewSessionToken returns a fresh 256-bit bearer token (hex).
func NewSessionToken() (string, error) { return RandomHex(32) }

// HashToken is the one-way digest stored in the sessions table.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
