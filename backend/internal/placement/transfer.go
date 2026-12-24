package placement

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const transferTokenVersion = "v1"

// TransferClaims binds a short-lived control-plane transfer grant.
type TransferClaims struct {
	MigrationID int64
	Tenant      string
	SourceNode  int64
	TargetNode  int64
	Direction   string
	Expires     time.Time
	Nonce       string
}

func TransferSecret() string {
	if secret := os.Getenv("AGENT_SIGNING_KEY"); secret != "" {
		return secret
	}
	return os.Getenv("AGENT_SHARED_TOKEN")
}

func TransferTTL() time.Duration {
	if raw := os.Getenv("HOSTKIT_MIGRATION_TOKEN_TTL"); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 && parsed <= time.Hour {
			return parsed
		}
	}
	return 15 * time.Minute
}

func IssueTransferToken(secret string, claims TransferClaims) (string, error) {
	if secret == "" {
		return "", fmt.Errorf("migration transfer secret is unavailable")
	}
	if claims.MigrationID <= 0 || claims.Tenant == "" || claims.TargetNode <= 0 {
		return "", fmt.Errorf("migration transfer claims are incomplete")
	}
	if claims.Direction != "export" && claims.Direction != "import" {
		return "", fmt.Errorf("migration transfer direction is invalid")
	}
	if claims.Expires.IsZero() {
		claims.Expires = time.Now().UTC().Add(TransferTTL())
	}
	if claims.Nonce == "" {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return "", err
		}
		claims.Nonce = hex.EncodeToString(nonce[:])
	}
	payload := canonicalTransferPayload(claims)
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + hex.EncodeToString(transferMAC(secret, payload)), nil
}

func VerifyTransferToken(secret, token, tenant, direction string, migrationID int64, now time.Time) (TransferClaims, error) {
	var zero TransferClaims
	encoded, sigHex, ok := strings.Cut(token, ".")
	if !ok {
		return zero, fmt.Errorf("migration transfer token is malformed")
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return zero, fmt.Errorf("migration transfer token is malformed")
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || subtle.ConstantTimeCompare(sig, transferMAC(secret, string(raw))) != 1 {
		return zero, fmt.Errorf("migration transfer token is forged")
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 8 || parts[0] != transferTokenVersion {
		return zero, fmt.Errorf("migration transfer token is malformed")
	}
	id, _ := strconv.ParseInt(parts[1], 10, 64)
	source, _ := strconv.ParseInt(parts[3], 10, 64)
	target, _ := strconv.ParseInt(parts[4], 10, 64)
	exp, err := strconv.ParseInt(parts[6], 10, 64)
	if err != nil {
		return zero, fmt.Errorf("migration transfer token is malformed")
	}
	claims := TransferClaims{MigrationID: id, Tenant: parts[2], SourceNode: source, TargetNode: target, Direction: parts[5], Expires: time.Unix(exp, 0).UTC(), Nonce: parts[7]}
	if claims.Tenant != tenant || claims.MigrationID != migrationID || claims.Direction != direction {
		return zero, fmt.Errorf("migration transfer token does not match this request")
	}
	if !now.Before(claims.Expires) {
		return zero, fmt.Errorf("migration transfer token expired")
	}
	return claims, nil
}

func canonicalTransferPayload(c TransferClaims) string {
	return strings.Join([]string{
		transferTokenVersion,
		strconv.FormatInt(c.MigrationID, 10),
		c.Tenant,
		strconv.FormatInt(c.SourceNode, 10),
		strconv.FormatInt(c.TargetNode, 10),
		c.Direction,
		strconv.FormatInt(c.Expires.UTC().Unix(), 10),
		c.Nonce,
	}, "|")
}

func transferMAC(secret, payload string) []byte {
	key := hmac.New(sha256.New, []byte(secret))
	key.Write([]byte("hostkit-migration-transfer-v1"))
	mac := hmac.New(sha256.New, key.Sum(nil))
	mac.Write([]byte(payload))
	return mac.Sum(nil)
}
