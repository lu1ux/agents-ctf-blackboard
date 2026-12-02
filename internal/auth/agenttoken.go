package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

// Agent token format: actfbb_<64 hex chars>. Only sha256(token) is stored;
// the raw value is shown to the owner exactly once.

const agentTokenPrefix = "actfbb_"

// ErrBadToken is returned for malformed or mismatched tokens.
var ErrBadToken = errors.New("invalid agent token")

// NewAgentToken mints a token and returns (raw, hash).
func NewAgentToken() (raw, hash string, err error) {
	secret, err := RandomHex(32)
	if err != nil {
		return "", "", err
	}
	raw = agentTokenPrefix + secret
	return raw, HashAgentToken(raw), nil
}

// HashAgentToken is the digest stored in agents.token_hash.
func HashAgentToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// ParseBearer extracts an agent token from an Authorization header.
func ParseBearer(header string) (string, error) {
	h := strings.TrimSpace(header)
	if h == "" {
		return "", ErrBadToken
	}
	parts := strings.Fields(h)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", ErrBadToken
	}
	tok := parts[1]
	if !strings.HasPrefix(tok, agentTokenPrefix) || len(tok) != len(agentTokenPrefix)+64 {
		return "", ErrBadToken
	}
	return tok, nil
}

// MaskToken renders a token safe for logs.
func MaskToken(raw string) string {
	if len(raw) < 16 {
		return "***"
	}
	return raw[:len(raw)-60] + "…" + raw[len(raw)-4:]
}
