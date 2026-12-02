package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
)

// SecretBox seals/opens small secrets with AES-256-GCM. It exists for one
// purpose: the admin may reveal member account passwords, so a reversible
// copy is kept next to the bcrypt hash. The key lives outside the database
// (data dir key file or ACTFBB_SECRET_KEY) so a database dump alone reveals
// nothing.
type SecretBox struct {
	aead cipher.AEAD
}

var ErrSecretKey = errors.New("secret key must be 32 bytes (base64)")

// NewSecretBox builds a box from a 32-byte key.
func NewSecretBox(key []byte) (*SecretBox, error) {
	if len(key) != 32 {
		return nil, ErrSecretKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &SecretBox{aead: aead}, nil
}

// GenerateKey returns a fresh 32-byte key.
func GenerateKey() ([]byte, error) {
	k := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, k); err != nil {
		return nil, err
	}
	return k, nil
}

// EncodeKey / DecodeKey convert the key to/from base64 for env and files.
func EncodeKey(key []byte) string { return base64.StdEncoding.EncodeToString(key) }

func DecodeKey(s string) ([]byte, error) {
	k, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, ErrSecretKey
	}
	return k, nil
}

// Seal returns base64(nonce ‖ ciphertext).
func (b *SecretBox) Seal(plain string) string {
	if plain == "" {
		return ""
	}
	nonce := make([]byte, b.aead.NonceSize())
	_, _ = io.ReadFull(rand.Reader, nonce)
	ct := b.aead.Seal(nonce, nonce, []byte(plain), nil)
	return base64.StdEncoding.EncodeToString(ct)
}

// Open reverses Seal; "" → "".
func (b *SecretBox) Open(sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", err
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("secret: short")
	}
	pt, err := b.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}
