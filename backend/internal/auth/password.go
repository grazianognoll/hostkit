package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

type argon2Params struct {
	memory      uint32
	iterations  uint32
	parallelism uint8
}

var defaultArgon2Params = argon2Params{memory: 65536, iterations: 3, parallelism: 2}

const (
	saltLength = 16
	keyLength  = 32
)

func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	params := defaultArgon2Params
	key := argon2.IDKey([]byte(password), salt, params.iterations, params.memory, params.parallelism, keyLength)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, params.memory, params.iterations, params.parallelism,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func VerifyPassword(storedHash, password string) (ok, needsRehash bool) {
	if len(storedHash) > 256 {
		return false, false
	}
	switch {
	case strings.HasPrefix(storedHash, "$argon2id$"):
		return verifyArgon2id(storedHash, password)
	case strings.HasPrefix(storedHash, "sha256$"):
		ok = verifySHA256(storedHash, password)
	case strings.HasPrefix(storedHash, "dev-sha256:"):
		if os.Getenv("AUTH_ALLOW_LEGACY_DEV_SHA256") == "1" {
			sum := sha256.Sum256([]byte(password))
			ok = subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(storedHash, "dev-sha256:")), []byte(hex.EncodeToString(sum[:]))) == 1
			if ok {
				slog.Warn("verified legacy dev-sha256 hash with migration flag enabled")
			}
		}
	}
	return ok, ok
}

func verifyArgon2id(storedHash, password string) (bool, bool) {
	parts := strings.Split(storedHash, "$")
	if len(parts) != 6 || parts[2] != "v=19" {
		return false, false
	}
	fields := strings.Split(parts[3], ",")
	if len(fields) != 3 {
		return false, false
	}
	memory, validMemory := parseHashParam(fields[0], "m=", 128*1024)
	iterations, validIterations := parseHashParam(fields[1], "t=", 6)
	parallelism, validParallelism := parseHashParam(fields[2], "p=", 8)
	if !validMemory || !validIterations || !validParallelism || memory < 8*parallelism {
		return false, false
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return false, false
	}
	expected, err := base64.RawStdEncoding.Strict().DecodeString(parts[5])
	if err != nil || len(expected) < 16 || len(expected) > 64 {
		return false, false
	}
	params := argon2Params{memory: memory, iterations: iterations, parallelism: uint8(parallelism)}
	actual := argon2.IDKey([]byte(password), salt, params.iterations, params.memory, params.parallelism, uint32(len(expected)))
	ok := subtle.ConstantTimeCompare(actual, expected) == 1
	return ok, ok && (params != defaultArgon2Params || len(salt) != saltLength || len(expected) != keyLength)
}

func parseHashParam(field, prefix string, max uint32) (uint32, bool) {
	value, found := strings.CutPrefix(field, prefix)
	if !found {
		return 0, false
	}
	parsed, err := strconv.ParseUint(value, 10, 32)
	return uint32(parsed), err == nil && parsed > 0 && parsed <= uint64(max)
}

func verifySHA256(storedHash, password string) bool {
	parts := strings.Split(storedHash, "$")
	if len(parts) != 4 {
		return false
	}
	iterations, valid := parseHashParam(parts[1], "iter=", 1000000)
	if !valid {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) != saltLength {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(expected) != sha256.Size {
		return false
	}
	actual := deriveSHA256([]byte(password), salt, int(iterations))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func deriveSHA256(password, salt []byte, iterations int) []byte {
	digest := sha256.New()
	_, _ = digest.Write(salt)
	_, _ = digest.Write(password)
	out := make([]byte, 0, sha256.Size)
	out = digest.Sum(out)
	for i := 1; i < iterations; i++ {
		digest.Reset()
		_, _ = digest.Write(out)
		_, _ = digest.Write(password)
		out = digest.Sum(out[:0])
	}
	return out
}
