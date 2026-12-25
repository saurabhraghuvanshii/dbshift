// Package secret keeps credentials encrypted at rest and out of output.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
)

const redacted = "[redacted]"

// Value is a secret that hides itself when printed, logged or encoded. It can
// still be decoded from JSON. Call Reveal only where the secret is used.
type Value string

// Reveal returns the secret itself.
func (v Value) Reveal() string { return string(v) }

func (Value) String() string               { return redacted }
func (Value) GoString() string             { return redacted }
func (Value) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (Value) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// Box encrypts secrets with one AES-256-GCM key.
type Box struct {
	aead  cipher.AEAD
	keyID string
}

// ErrKey never includes the rejected value.
var ErrKey = errors.New("DBSHIFT_SECRET_KEY must be 32 random bytes in base64")

// NewBox takes a base64 key.
func NewBox(encoded string) (*Box, error) {
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(key) != 32 {
		return nil, ErrKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrKey
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, ErrKey
	}
	sum := sha256.Sum256(append([]byte("dbshift key id:"), key...))
	return &Box{aead, hex.EncodeToString(sum[:8])}, nil
}

// KeyID identifies the key without revealing it.
func (b *Box) KeyID() string { return b.keyID }

// Seal encrypts v. The id is authenticated, so a sealed value copied to
// another row cannot be opened there.
func (b *Box) Seal(id string, v Value) []byte {
	return b.aead.Seal(nil, nil, []byte(v), []byte(id))
}

// Open decrypts a value sealed under the same id and key.
func (b *Box) Open(id, keyID string, sealed []byte) (Value, error) {
	if keyID != b.keyID {
		return "", errors.New("secret was sealed with a different DBSHIFT_SECRET_KEY")
	}
	plain, err := b.aead.Open(nil, nil, sealed, []byte(id))
	if err != nil {
		return "", errors.New("secret is damaged or belongs to another record")
	}
	return Value(plain), nil
}

// NewID returns a random UUID.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}
