package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

const signatureWindow = 60 * time.Second
const maxRememberedRequests = 65536

type signingKey struct {
	id  string
	key []byte
}

type requestVerifier struct {
	keys        []signingKey
	nodeID      string
	mu          sync.Mutex
	seen        map[[16]byte]time.Time
	nextCleanup time.Time
	lastKey     []byte
}

func deriveSigningKey(secret string) []byte {
	key := hmac.New(sha256.New, []byte(secret))
	key.Write([]byte("hostkit-agent-execute-v1"))
	return key.Sum(nil)
}

func newRequestVerifier(token string) *requestVerifier {
	secret := os.Getenv("AGENT_SIGNING_KEY")
	if secret == "" {
		secret = token
	}
	keys := []signingKey{{id: os.Getenv("AGENT_KEY_ID"), key: deriveSigningKey(secret)}}
	if secondary := os.Getenv("AGENT_SECONDARY_SHARED_TOKEN"); secondary != "" {
		secondarySecret := os.Getenv("AGENT_SECONDARY_SIGNING_KEY")
		if secondarySecret == "" {
			secondarySecret = secondary
		}
		keys = append(keys, signingKey{id: os.Getenv("AGENT_SECONDARY_KEY_ID"), key: deriveSigningKey(secondarySecret)})
	}
	return &requestVerifier{keys: keys, nodeID: os.Getenv("AGENT_NODE_ID"), seen: make(map[[16]byte]time.Time), lastKey: keys[0].key}
}

func canonicalPayload(headers http.Header, timestamp, requestID string, body []byte) []byte {
	keyID := headers.Get("X-HostKit-Key-ID")
	nodeID := headers.Get("X-HostKit-Node-ID")
	generation := headers.Get("X-HostKit-Placement-Generation")
	if keyID == "" && nodeID == "" && generation == "" {
		return []byte(timestamp + "\n" + requestID + "\n" + string(body))
	}
	return []byte(timestamp + "\n" + requestID + "\n" + keyID + "\n" + nodeID + "\n" + generation + "\n" + string(body))
}

func (v *requestVerifier) verify(headers http.Header, body []byte) bool {
	timestamp := headers.Get("X-Agent-Timestamp")
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	issued := time.Unix(seconds, 0)
	requestID := headers.Get("X-Agent-Request-ID")
	var nonce [16]byte
	if len(requestID) != hex.EncodedLen(len(nonce)) {
		return false
	}
	if _, err := hex.Decode(nonce[:], []byte(requestID)); err != nil {
		return false
	}
	signature, err := hex.DecodeString(headers.Get("X-Agent-Signature"))
	if err != nil {
		return false
	}
	if v.nodeID != "" && headers.Get("X-HostKit-Node-ID") != v.nodeID {
		return false
	}

	payload := canonicalPayload(headers, timestamp, requestID, body)
	matched := v.match(headers.Get("X-HostKit-Key-ID"), payload, signature)
	if matched == nil {
		return false
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	expires := issued.Add(signatureWindow)
	if !now.Before(expires) || issued.After(now.Add(signatureWindow)) {
		return false
	}
	if !now.Before(v.nextCleanup) {
		for id, deadline := range v.seen {
			if !now.Before(deadline) {
				delete(v.seen, id)
			}
		}
		v.nextCleanup = now.Add(time.Second)
	}
	if now.Before(v.seen[nonce]) || len(v.seen) >= maxRememberedRequests {
		return false
	}
	v.seen[nonce] = expires
	v.lastKey = matched
	return true
}

func (v *requestVerifier) match(keyID string, payload, signature []byte) []byte {
	for _, candidate := range v.keys {
		if keyID != "" && candidate.id != "" && candidate.id != keyID {
			continue
		}
		mac := hmac.New(sha256.New, candidate.key)
		mac.Write(payload)
		if hmac.Equal(signature, mac.Sum(nil)) {
			return candidate.key
		}
	}
	return nil
}

func (v *requestVerifier) responseKey() []byte {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.lastKey) == 0 {
		return v.keys[0].key
	}
	return v.lastKey
}
