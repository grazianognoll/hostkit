package actions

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
	"sync"
	"time"
)

const transferTokenVersion = "v1"
const defaultTransferTTL = 15 * time.Minute

// TransferClaims binds a short-lived migration transfer to one tenant, node pair,
// direction, and expiry. Tokens never appear in API responses or audit logs.
type TransferClaims struct {
	MigrationID int64
	Tenant      string
	SourceNode  int64
	TargetNode  int64
	Direction   string
	Expires     time.Time
	Nonce       string
}

type tokenReplayCache struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

var migrationReplay = &tokenReplayCache{seen: make(map[string]time.Time)}

func migrationSigningSecret() string {
	if secret := os.Getenv("AGENT_SIGNING_KEY"); secret != "" {
		return secret
	}
	return os.Getenv("AGENT_SHARED_TOKEN")
}

func transferTTL() time.Duration {
	if raw := os.Getenv("HOSTKIT_MIGRATION_TOKEN_TTL"); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 && parsed <= time.Hour {
			return parsed
		}
	}
	return defaultTransferTTL
}

func IssueTransferToken(secret string, claims TransferClaims) (string, error) {
	if secret == "" {
		return "", fmt.Errorf("migration transfer secret is unavailable")
	}
	if err := validateLinuxUser(claims.Tenant); err != nil {
		return "", err
	}
	if claims.MigrationID <= 0 || claims.TargetNode <= 0 {
		return "", fmt.Errorf("migration transfer claims are incomplete")
	}
	if claims.Direction != "export" && claims.Direction != "import" {
		return "", fmt.Errorf("migration transfer direction is invalid")
	}
	if claims.Expires.IsZero() {
		claims.Expires = time.Now().UTC().Add(transferTTL())
	}
	if claims.Nonce == "" {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return "", err
		}
		claims.Nonce = hex.EncodeToString(nonce[:])
	}
	payload := canonicalTransferPayload(claims)
	mac := transferMAC(secret, payload)
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + hex.EncodeToString(mac), nil
}

func VerifyTransferToken(secret, token, tenant, direction string, migrationID int64, now time.Time) (TransferClaims, error) {
	return verifyTransferToken(secret, token, tenant, direction, migrationID, now, true)
}

func PeekTransferToken(secret, token, tenant, direction string, migrationID int64, now time.Time) (TransferClaims, error) {
	return verifyTransferToken(secret, token, tenant, direction, migrationID, now, false)
}

func verifyTransferToken(secret, token, tenant, direction string, migrationID int64, now time.Time, remember bool) (TransferClaims, error) {
	var zero TransferClaims
	if secret == "" || token == "" {
		return zero, fmt.Errorf("migration transfer token is required")
	}
	encoded, sigHex, ok := strings.Cut(token, ".")
	if !ok {
		return zero, fmt.Errorf("migration transfer token is malformed")
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return zero, fmt.Errorf("migration transfer token is malformed")
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != sha256.Size {
		return zero, fmt.Errorf("migration transfer token is malformed")
	}
	want := transferMAC(secret, string(raw))
	if subtle.ConstantTimeCompare(sig, want) != 1 {
		return zero, fmt.Errorf("migration transfer token is forged")
	}
	claims, err := parseTransferPayload(string(raw))
	if err != nil {
		return zero, err
	}
	if claims.Tenant != tenant || claims.MigrationID != migrationID || claims.Direction != direction {
		return zero, fmt.Errorf("migration transfer token does not match this request")
	}
	if !now.Before(claims.Expires) {
		return zero, fmt.Errorf("migration transfer token expired")
	}
	if remember && !migrationReplay.remember(claims.Nonce, claims.Expires, now) {
		return zero, fmt.Errorf("migration transfer token was replayed")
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

func parseTransferPayload(payload string) (TransferClaims, error) {
	parts := strings.Split(payload, "|")
	if len(parts) != 8 || parts[0] != transferTokenVersion {
		return TransferClaims{}, fmt.Errorf("migration transfer token is malformed")
	}
	migrationID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return TransferClaims{}, fmt.Errorf("migration transfer token is malformed")
	}
	source, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return TransferClaims{}, fmt.Errorf("migration transfer token is malformed")
	}
	target, err := strconv.ParseInt(parts[4], 10, 64)
	if err != nil {
		return TransferClaims{}, fmt.Errorf("migration transfer token is malformed")
	}
	exp, err := strconv.ParseInt(parts[6], 10, 64)
	if err != nil {
		return TransferClaims{}, fmt.Errorf("migration transfer token is malformed")
	}
	if err := validateLinuxUser(parts[2]); err != nil {
		return TransferClaims{}, fmt.Errorf("migration transfer token is malformed")
	}
	if parts[5] != "export" && parts[5] != "import" {
		return TransferClaims{}, fmt.Errorf("migration transfer token is malformed")
	}
	if len(parts[7]) != 32 {
		return TransferClaims{}, fmt.Errorf("migration transfer token is malformed")
	}
	return TransferClaims{
		MigrationID: migrationID, Tenant: parts[2], SourceNode: source, TargetNode: target,
		Direction: parts[5], Expires: time.Unix(exp, 0).UTC(), Nonce: parts[7],
	}, nil
}

func transferMAC(secret, payload string) []byte {
	key := hmac.New(sha256.New, []byte(secret))
	key.Write([]byte("hostkit-migration-transfer-v1"))
	mac := hmac.New(sha256.New, key.Sum(nil))
	mac.Write([]byte(payload))
	return mac.Sum(nil)
}

func (c *tokenReplayCache) remember(nonce string, expires, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, deadline := range c.seen {
		if !now.Before(deadline) {
			delete(c.seen, id)
		}
	}
	if _, exists := c.seen[nonce]; exists {
		return false
	}
	if len(c.seen) >= 65536 {
		return false
	}
	c.seen[nonce] = expires
	return true
}
