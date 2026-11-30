package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

const signatureWindow = 60 * time.Second
const maxRememberedRequests = 65536

type requestVerifier struct {
	key         []byte
	mu          sync.Mutex
	seen        map[[16]byte]time.Time
	nextCleanup time.Time
}

func newRequestVerifier(token string) *requestVerifier {
	secret := os.Getenv("AGENT_SIGNING_KEY")
	if secret == "" {
		secret = token
	}
	key := hmac.New(sha256.New, []byte(secret))
	key.Write([]byte("hostkit-agent-execute-v1"))
	return &requestVerifier{key: key.Sum(nil), seen: make(map[[16]byte]time.Time)}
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

	mac := hmac.New(sha256.New, v.key)
	fmt.Fprintf(mac, "%s\n%s\n", timestamp, requestID)
	mac.Write(body)
	if !hmac.Equal(signature, mac.Sum(nil)) {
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
	return true
}
