package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"
)

func TestPasswordRoundTrip(t *testing.T) {
	const password = "correct horse battery staple"
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	other, err := HashPassword(password)
	if err != nil || other == hash || !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("expected distinct Argon2id hashes with default parameters, error %v", err)
	}
	if ok, rehash := VerifyPassword(hash, password); !ok || rehash {
		t.Fatalf("default Argon2id verification = %t, %t", ok, rehash)
	}
	if ok, rehash := VerifyPassword(hash, "wrong"); ok || rehash {
		t.Fatal("wrong password accepted")
	}

	salt := []byte("alternate salt")
	key := argon2.IDKey([]byte(password), salt, 1, 32, 1, 24)
	hash = "$argon2id$v=19$m=32,t=1,p=1$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key)
	if ok, rehash := VerifyPassword(hash, password); !ok || !rehash {
		t.Fatalf("alternate Argon2id verification = %t, %t", ok, rehash)
	}
}

func TestLegacySHA256Password(t *testing.T) {
	const hash = "sha256$iter=5$MDEyMzQ1Njc4OWFiY2RlZg$NDqtkr3PGIyhtjOUbNgh1avYFfTwzeFBpeq51Y2FO8A"
	if ok, rehash := VerifyPassword(hash, "legacy secret"); !ok || !rehash {
		t.Fatalf("legacy SHA-256 verification = %t, %t", ok, rehash)
	}
	if ok, rehash := VerifyPassword(hash, "wrong"); ok || rehash {
		t.Fatal("wrong legacy password accepted")
	}
}

func TestLegacyDevSHA256Password(t *testing.T) {
	const password = "legacy secret"
	digest := sha256.Sum256([]byte(password))
	hash := "dev-sha256:" + hex.EncodeToString(digest[:])
	for _, setting := range []string{"", "0", "true", "1"} {
		t.Setenv("AUTH_ALLOW_LEGACY_DEV_SHA256", setting)
		want := setting == "1"
		if ok, rehash := VerifyPassword(hash, password); ok != want || rehash != want {
			t.Fatalf("dev SHA-256 with flag %q = %t, %t", setting, ok, rehash)
		}
		if ok, rehash := VerifyPassword(hash, "wrong"); ok || rehash {
			t.Fatal("wrong dev password accepted")
		}
	}
}

func TestRejectMalformedPasswordHashes(t *testing.T) {
	const fields = "$MDEyMzQ1Njc4OWFiY2RlZg$NDqtkr3PGIyhtjOUbNgh1avYFfTwzeFBpeq51Y2FO8A"
	for _, hash := range []string{
		"", strings.Repeat("$", 300),
		"$argon2id$v=16$m=32,t=1,p=1" + fields,
		"$argon2id$v=19$m=4294967295,t=1,p=1" + fields,
		"$argon2id$v=19$m=32,t=99999,p=1" + fields,
		"$argon2id$v=19$m=32,t=1,p=257" + fields,
		"$argon2id$v=19$m=8,t=1,p=2" + fields,
		"$argon2id$v=19$m=32,t=0,p=1" + fields,
		"$argon2id$v=19$m=32,t=1,p=0" + fields,
		"$argon2id$v=19$m=32,t=1,p=1,extra=x" + fields,
		"$argon2id$v=19$m=32,t=1,p=1$!$!",
		"$argon2id$v=19$m=32,t=1,p=1$YQ$YQ",
		"sha256$iter=999999999" + fields, "sha256$5" + fields,
		"sha256$iter=5$!$!", "sha256$iter=5$YQ$YQ",
	} {
		if ok, rehash := VerifyPassword(hash, "legacy secret"); ok || rehash {
			t.Errorf("accepted invalid hash %q", hash)
		}
	}
}
