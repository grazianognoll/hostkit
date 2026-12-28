package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/oidc"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const oidcStateCookie = "hostkit_oidc_state"
const pendingMFASessionPrefix = "pending-mfa."

func (s *Server) handleOIDCStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	enabled := s.cfg.OIDC != nil
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":   enabled,
		"start_url": "/api/auth/oidc/start",
		"provider":  "oidc",
	})
}

func (s *Server) handleOIDCStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if s.cfg.OIDC == nil {
		http.NotFound(w, r)
		return
	}
	start, err := s.cfg.OIDC.Begin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "OIDC provider is unavailable"})
		return
	}
	next := safeOIDCNext(r.URL.Query().Get("next"))
	if err := s.store.OIDC().SaveLoginState(r.Context(), repository.OIDCLoginState{
		State: start.State, Nonce: start.Nonce, Verifier: start.Verifier, Next: next, ExpiresAt: time.Now().Add(10 * time.Minute).Unix(),
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "store OIDC login state"})
		return
	}
	s.setOIDCStateCookie(w, start.State)
	http.Redirect(w, r, start.RedirectURL, http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	frontend := s.oidcFrontend()
	fail := func(reason string) {
		s.clearOIDCStateCookie(w)
		http.Redirect(w, r, frontend+"/login?sso_error="+url.QueryEscape(reason), http.StatusFound)
	}
	if s.cfg.OIDC == nil {
		http.NotFound(w, r)
		return
	}
	if errCode := r.URL.Query().Get("error"); errCode != "" {
		fail(errCode)
		return
	}
	state, code := r.URL.Query().Get("state"), r.URL.Query().Get("code")
	if !s.validOIDCStateCookie(r, state) {
		fail("invalid_state")
		return
	}
	saved, err := s.store.OIDC().TakeLoginState(r.Context(), state, time.Now())
	if err != nil {
		fail("invalid_state")
		return
	}
	s.clearOIDCStateCookie(w)
	identity, err := s.cfg.OIDC.Complete(r.Context(), oidc.Start{State: saved.State, Nonce: saved.Nonce, Verifier: saved.Verifier}, code, state)
	if err != nil {
		fail("invalid_token")
		return
	}
	user, err := s.resolveOIDCUser(r, identity)
	if err != nil {
		fail("unlinked_account")
		return
	}
	if user.TenantID != nil {
		tenant, tenantErr := s.store.Tenants().ByID(r.Context(), *user.TenantID)
		if tenantErr != nil || tenant.Status == "pending_payment" || tenant.Status == "suspended" || repository.TenantDeleting(tenant.Status) {
			fail("unlinked_account")
			return
		}
	}
	prefix, dest, err := s.oidcSessionPrefix(r, user)
	if err != nil {
		fail("session")
		return
	}
	if prefix == mfaSessionPrefix && !oidc.TrustedMFA(s.cfg.OIDC.Config(), identity.Claims) {
		prefix = pendingMFASessionPrefix
		dest = "/login?sso_mfa=1"
	}
	_, err = s.issueBrowserSession(w, r, user, prefix, `{"mfa":"oidc"}`)
	if err != nil {
		fail("session")
		return
	}
	if prefix == enrollmentSessionPrefix {
		http.Redirect(w, r, frontend+"/login?sso_enroll=1", http.StatusFound)
		return
	}
	if prefix == pendingMFASessionPrefix {
		next := saved.Next
		target := frontend + "/login?sso_mfa=1"
		if next != "" {
			target += "&next=" + url.QueryEscape(next)
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	if saved.Next != "" {
		dest = saved.Next
	} else if dest == "" {
		if user.Role == repository.RoleAdmin {
			dest = "/admin/dashboard"
		} else {
			dest = "/"
		}
	}
	http.Redirect(w, r, frontend+"/login?sso=1&next="+url.QueryEscape(dest), http.StatusFound)
}

func (s *Server) handleOIDCMFA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" || !strings.HasPrefix(cookie.Value, pendingMFASessionPrefix) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "MFA challenge required"})
		return
	}
	session, err := s.store.Sessions().ByTokenID(r.Context(), cookie.Value)
	if err != nil || session.ExpiresAt.Before(time.Now().UTC()) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "MFA challenge required"})
		return
	}
	token := r.Header.Get(csrfHeaderName)
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(session.CSRFToken)) != 1 {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "csrf token missing or invalid"})
		return
	}
	user, err := s.store.Users().ByID(r.Context(), session.UserID)
	if err != nil || user.Status != "active" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "account unavailable"})
		return
	}
	var req struct {
		TOTPCode     string `json:"totp_code"`
		Passkey      bool   `json:"passkey"`
		RecoveryCode string `json:"recovery_code"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	factors, err := s.store.AuthFactors().ListByUserID(r.Context(), user.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load auth factors"})
		return
	}
	totpEnabled, passkeyEnabled := enabledMethods(factors)
	if req.Passkey {
		if !passkeyEnabled {
			writeJSON(w, 400, map[string]string{"error": "No passkey registered"})
			return
		}
		s.sendPasskeyChallenge(w, user, extractEnabledWebAuthnCredentials(factors), s.clientIP(r), repository.TokenDigest(cookie.Value), totpEnabled)
		return
	}
	ok := false
	if req.TOTPCode != "" && totpEnabled && hasValidTOTP(factors, req.TOTPCode) {
		ok = true
	}
	if !ok && strings.TrimSpace(req.RecoveryCode) != "" && (totpEnabled || passkeyEnabled) {
		codes, err := s.store.RecoveryCodes().ListUnusedByUserID(r.Context(), user.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load recovery codes failed"})
			return
		}
		for _, rc := range codes {
			if match, _ := auth.VerifyPassword(rc.CodeHash, req.RecoveryCode); match {
				if err := s.store.RecoveryCodes().MarkUsed(r.Context(), rc.ID); err != nil {
					continue
				}
				ok = true
				break
			}
		}
	}
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid MFA code", "mfa_required": true})
		return
	}
	_ = s.store.Sessions().DeleteByTokenID(r.Context(), session.TokenID)
	s.createSessionAndRespond(w, r, user, mfaSessionPrefix, `{"mfa":"oidc"}`)
}

func (s *Server) resolveOIDCUser(r *http.Request, identity oidc.Identity) (repository.User, error) {
	ctx := r.Context()
	issuer := s.cfg.OIDC.Config().Issuer
	if linked, err := s.store.OIDC().Identity(ctx, issuer, identity.Subject); err == nil {
		user, err := s.store.Users().ByID(ctx, linked.UserID)
		if err != nil || user.Status != "active" {
			return repository.User{}, errors.New("linked user unavailable")
		}
		return user, s.store.OIDC().SaveIdentity(ctx, repository.OIDCIdentity{Issuer: issuer, Subject: identity.Subject, UserID: user.ID, Email: identity.Email})
	} else if !errors.Is(err, sql.ErrNoRows) {
		return repository.User{}, err
	}
	email := strings.ToLower(strings.TrimSpace(identity.Email))
	if identity.Claims.EmailVerified && email != "" {
		user, err := s.store.Users().ByUsername(ctx, email)
		if err == nil && user.Status == "active" && strings.EqualFold(user.Username, email) {
			if existing, linkErr := s.store.OIDC().IdentityByUser(ctx, user.ID); linkErr == nil {
				if existing.Issuer != issuer || existing.Subject != identity.Subject {
					return repository.User{}, errors.New("local account is already linked to a different OIDC identity")
				}
			} else if !errors.Is(linkErr, sql.ErrNoRows) {
				return repository.User{}, linkErr
			}
			return user, s.store.OIDC().SaveIdentity(ctx, repository.OIDCIdentity{Issuer: issuer, Subject: identity.Subject, UserID: user.ID, Email: email})
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return repository.User{}, err
		}
	}
	if !s.cfg.OIDC.Config().AutoProvision || oidc.MapRole(s.cfg.OIDC.Config(), identity.Claims) != "admin" {
		return repository.User{}, errors.New("no matching HostKit account")
	}
	secret, err := auth.NewToken(24)
	if err != nil {
		return repository.User{}, err
	}
	hash, err := auth.HashPassword(secret)
	if err != nil {
		return repository.User{}, err
	}
	username := email
	if username == "" {
		username = "oidc-" + identity.Subject
	}
	user, err := s.store.Users().Create(ctx, repository.User{Username: username, Role: repository.RoleAdmin, PasswordHash: hash, Status: "active"})
	if err != nil {
		return repository.User{}, err
	}
	return user, s.store.OIDC().SaveIdentity(ctx, repository.OIDCIdentity{Issuer: issuer, Subject: identity.Subject, UserID: user.ID, Email: identity.Email})
}

func (s *Server) oidcSessionPrefix(r *http.Request, user repository.User) (string, string, error) {
	factors, err := s.store.AuthFactors().ListByUserID(r.Context(), user.ID)
	if err != nil {
		return "", "", err
	}
	totpEnabled, passkeyEnabled := enabledMethods(factors)
	if !totpEnabled && !passkeyEnabled && (user.Role == repository.RoleAdmin || user.Role == repository.RoleReseller) && s.requireAdminMFA() {
		return enrollmentSessionPrefix, "/mfa/totp", nil
	}
	if totpEnabled || passkeyEnabled || ((user.Role == repository.RoleAdmin || user.Role == repository.RoleReseller) && s.requireAdminMFA()) {
		return mfaSessionPrefix, "", nil
	}
	return "", "", err
}

func (s *Server) issueBrowserSession(w http.ResponseWriter, r *http.Request, user repository.User, tokenPrefix, auditMetadata string) (string, error) {
	sessionToken, err := auth.NewToken(32)
	if err != nil {
		return "", err
	}
	csrfToken, err := auth.NewToken(24)
	if err != nil {
		return "", err
	}
	sessionToken = tokenPrefix + sessionToken
	ttl := s.cfg.SessionTTL
	if tokenPrefix == enrollmentSessionPrefix || tokenPrefix == pendingMFASessionPrefix {
		ttl = min(ttl, 10*time.Minute)
	}
	session := repository.Session{
		UserID: user.ID, TokenID: sessionToken, CSRFToken: csrfToken,
		ExpiresAt: time.Now().UTC().Add(ttl), LastSeenAt: time.Now().UTC(),
		RemoteAddr: s.clientIP(r), UserAgent: r.UserAgent(), ExpectedPasswordHash: user.PasswordHash,
	}
	if _, err := s.store.Sessions().Create(r.Context(), session); err != nil {
		return "", err
	}
	s.setSessionCookie(w, sessionToken, session.ExpiresAt)
	http.SetCookie(w, &http.Cookie{
		Name: "hostkit_csrf", Value: csrfToken, Path: "/", Secure: s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode, Domain: s.cfg.CookieDomain, Expires: session.ExpiresAt,
	})
	_ = s.audit(r.Context(), &user, "auth.login", "user:"+user.Username, "success", auditMetadata)
	return csrfToken, nil
}

func (s *Server) oidcFrontend() string {
	if s.cfg.OIDC != nil && s.cfg.OIDC.Config().FrontendURL != "" {
		frontend := s.cfg.OIDC.Config().FrontendURL
		if oidc.ValidFrontendURL(frontend) {
			return frontend
		}
	}
	if s.cfg.WebAuthnOrigin != "" {
		return strings.TrimRight(s.cfg.WebAuthnOrigin, "/")
	}
	return ""
}

func (s *Server) setOIDCStateCookie(w http.ResponseWriter, state string) {
	sum := sha256.Sum256([]byte(state))
	http.SetCookie(w, &http.Cookie{
		Name: oidcStateCookie, Value: hex.EncodeToString(sum[:]), Path: "/", HttpOnly: true,
		Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode, MaxAge: 600,
	})
}

func (s *Server) clearOIDCStateCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: oidcStateCookie, Value: "", Path: "/", HttpOnly: true,
		Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
}

func (s *Server) validOIDCStateCookie(r *http.Request, state string) bool {
	cookie, err := r.Cookie(oidcStateCookie)
	if err != nil || cookie.Value == "" || state == "" {
		return false
	}
	sum := sha256.Sum256([]byte(state))
	want := hex.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(want)) == 1
}

func safeOIDCNext(value string) string {
	if value == "" || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.ContainsAny(value, "\\\r\n") {
		return ""
	}
	return value
}
