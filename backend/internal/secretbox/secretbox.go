// Package secretbox seals short secrets using versioned AES-256-GCM envelopes.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"strings"
)

const prefix = "enc:v1:"

type Box struct {
	aead cipher.AEAD
}

func FromEnv(logger *slog.Logger) (*Box, error) {
	if encoded := os.Getenv("HOSTKIT_SECRET_KEY"); encoded != "" {
		return ParseKey(encoded)
	}
	if os.Getenv("HOSTKIT_DEV_MODE") != "1" {
		return nil, errors.New("HOSTKIT_SECRET_KEY is required")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	logger.Warn("DEVELOPMENT MODE: using an ephemeral job encryption key; pending secrets cannot be decrypted after restart")
	return newBox(key)
}

func ParseKey(encoded string) (*Box, error) {
	if key, err := hex.DecodeString(encoded); err == nil && len(key) == 32 {
		return newBox(key)
	}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if key, err := encoding.DecodeString(encoded); err == nil && len(key) == 32 {
			return newBox(key)
		}
	}
	return nil, errors.New("HOSTKIT_SECRET_KEY must encode exactly 32 bytes as hex or base64")
}

func newBox(key []byte) (*Box, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

func (b *Box) Seal(plaintext, aad []byte) (string, error) {
	if b == nil {
		return "", errors.New("job encryption key unavailable")
	}
	return prefix + base64.RawStdEncoding.EncodeToString(b.aead.Seal(nil, nil, plaintext, aad)), nil
}

func (b *Box) Open(envelope string, aad []byte) ([]byte, error) {
	if b == nil {
		return nil, errors.New("job encryption key unavailable")
	}
	encoded, ok := strings.CutPrefix(envelope, prefix)
	if !ok {
		return nil, errors.New("unsupported secret envelope")
	}
	ciphertext, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errors.New("invalid secret envelope")
	}
	return b.aead.Open(nil, nil, ciphertext, aad)
}
