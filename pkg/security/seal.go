package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
)

// Sealer encrypts small secrets at rest (authenticator seeds, bank account numbers) with AES-256-GCM.
// The key is derived from a configured secret; every value gets its own random nonce.
type Sealer struct{ aead cipher.AEAD }

func NewSealer(secret string) *Sealer {
	key := sha256.Sum256([]byte(secret))
	block, _ := aes.NewCipher(key[:]) // a 32-byte key never fails
	aead, _ := cipher.NewGCM(block)
	return &Sealer{aead: aead}
}

// Seal returns base64(nonce ‖ ciphertext). ctx binds the value to where it belongs (e.g. a user id), so a
// sealed value copied to another row does not open.
func (s *Sealer) Seal(plain, ctx string) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, []byte(plain), []byte(ctx))), nil
}

var ErrCannotOpen = errors.New("security: sealed value can't be opened")

func (s *Sealer) Open(sealed, ctx string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(raw) < s.aead.NonceSize() {
		return "", ErrCannotOpen
	}
	n := s.aead.NonceSize()
	plain, err := s.aead.Open(nil, raw[:n], raw[n:], []byte(ctx))
	if err != nil {
		return "", ErrCannotOpen
	}
	return string(plain), nil
}
