package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

const (
	defaultIter = 200000
)

func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	sum := deriveSHA256([]byte(password), salt, defaultIter)
	return fmt.Sprintf(
		"sha256$iter=%d$%s$%s",
		defaultIter,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(sum),
	), nil
}

func VerifyPassword(storedHash, password string) bool {
	switch {
	case strings.HasPrefix(storedHash, "sha256$"):
		return verifySHA256(storedHash, password)
	case strings.HasPrefix(storedHash, "dev-sha256:"):
		legacy := strings.TrimPrefix(storedHash, "dev-sha256:")
		sum := sha256.Sum256([]byte(password))
		encoded := hex.EncodeToString(sum[:])
		return subtle.ConstantTimeCompare([]byte(legacy), []byte(encoded)) == 1
	default:
		return false
	}
}

func verifySHA256(storedHash, password string) bool {
	parts := strings.Split(storedHash, "$")
	if len(parts) != 4 {
		return false
	}
	iterPart := strings.TrimPrefix(parts[1], "iter=")
	iterations, err := strconv.Atoi(iterPart)
	if err != nil || iterations < 1 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	actual := deriveSHA256([]byte(password), salt, iterations)
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func deriveSHA256(password, salt []byte, iterations int) []byte {
	block := append([]byte{}, salt...)
	block = append(block, password...)
	sum := sha256.Sum256(block)
	out := sum[:]
	for i := 1; i < iterations; i++ {
		next := append([]byte{}, out...)
		next = append(next, password...)
		sum = sha256.Sum256(next)
		out = sum[:]
	}
	return out
}
