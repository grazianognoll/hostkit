package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const maxPendingChallenges = 4096

func allowCredentialChange(w http.ResponseWriter, p Principal) bool {
	if p.Session.Impersonate {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "credential changes are forbidden while impersonating"})
		return false
	}
	return true
}

func allowFactorChange(w http.ResponseWriter, p Principal) bool {
	if !allowCredentialChange(w, p) {
		return false
	}
	if time.Since(p.Session.CreatedAt) >= 10*time.Minute {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "sign in again before changing authentication factors"})
		return false
	}
	return true
}

func loginAccountKey(username string) string {
	return repository.TokenDigest(strings.ToLower(strings.TrimSpace(username)))
}

func (s *Server) rejectLockedLogin(w http.ResponseWriter, account, ip string) bool {
	now := time.Now()
	accountLocked, accountUntil := s.limiter.IsLocked(account, now)
	ipLocked, ipUntil := s.ipLimiter.IsLocked(ip, now)
	if !accountLocked && !ipLocked {
		return false
	}
	until := accountUntil
	if ipLocked && (!accountLocked || ipUntil.After(until)) {
		until = ipUntil
	}
	writeJSON(w, http.StatusTooManyRequests, map[string]any{
		"error": "too many failed attempts", "retry_after": until.UTC().Format(time.RFC3339),
	})
	return true
}

func (s *Server) recordLoginFailure(account, ip string) {
	now := time.Now()
	s.limiter.RecordFailure(account, now)
	s.ipLimiter.RecordFailure(ip, now)
}

// pruneChallenges is called with challengeMu held.
func (s *Server) pruneChallenges(now time.Time) {
	for _, challenges := range []map[string]pendingPasskeyLogin{s.loginChallenges, s.registrationChallenges} {
		for key, challenge := range challenges {
			if !now.Before(challenge.ExpiresAt) {
				delete(challenges, key)
			}
		}
	}
}

func (s *Server) clearUserChallenges(userID int64) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	for _, challenges := range []map[string]pendingPasskeyLogin{s.loginChallenges, s.registrationChallenges} {
		for key, challenge := range challenges {
			if challenge.UserID == userID {
				delete(challenges, key)
			}
		}
	}
}

func (s *Server) withCredentialSession(r *http.Request, p Principal, fn func(context.Context) error) error {
	return s.store.WithCredentialSession(r.Context(), p.User.ID, p.User.PasswordHash, p.Session.TokenID, fn)
}

func (s *Server) allowAuthRequest(w http.ResponseWriter, ip string) bool {
	if s.authRequestLimiter.Allow(ip, time.Now()) {
		return true
	}
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many authentication requests"})
	return false
}
