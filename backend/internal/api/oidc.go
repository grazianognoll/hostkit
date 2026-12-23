package api

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/oidc"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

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
	http.Redirect(w, r, start.RedirectURL, http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	frontend := s.oidcFrontend()
	fail := func(reason string) {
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
	saved, err := s.store.OIDC().TakeLoginState(r.Context(), state, time.Now())
	if err != nil {
		fail("invalid_state")
		return
	}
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
	prefix, dest := s.oidcSessionPrefix(r, user)
	csrf, err := s.issueBrowserSession(w, r, user, prefix, `{"mfa":"oidc"}`)
	if err != nil {
		fail("session")
		return
	}
	if prefix == enrollmentSessionPrefix {
		http.Redirect(w, r, frontend+"/login?sso_enroll=1&csrf="+url.QueryEscape(csrf), http.StatusFound)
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
	http.Redirect(w, r, frontend+"/login?sso=1&csrf="+url.QueryEscape(csrf)+"&next="+url.QueryEscape(dest), http.StatusFound)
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
	for _, candidate := range oidcUsernames(identity) {
		user, err := s.store.Users().ByUsername(ctx, candidate)
		if err == nil && user.Status == "active" {
			return user, s.store.OIDC().SaveIdentity(ctx, repository.OIDCIdentity{Issuer: issuer, Subject: identity.Subject, UserID: user.ID, Email: identity.Email})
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
	username := identity.Username
	if username == "" {
		username = "oidc-" + identity.Subject
	}
	user, err := s.store.Users().Create(ctx, repository.User{Username: username, Role: repository.RoleAdmin, PasswordHash: hash, Status: "active"})
	if err != nil {
		return repository.User{}, err
	}
	return user, s.store.OIDC().SaveIdentity(ctx, repository.OIDCIdentity{Issuer: issuer, Subject: identity.Subject, UserID: user.ID, Email: identity.Email})
}

func (s *Server) oidcSessionPrefix(r *http.Request, user repository.User) (string, string) {
	factors, err := s.store.AuthFactors().ListByUserID(r.Context(), user.ID)
	if err != nil {
		return "", ""
	}
	totpEnabled, passkeyEnabled := enabledMethods(factors)
	if !totpEnabled && !passkeyEnabled && user.Role == repository.RoleAdmin && !s.cfg.DisableAdminMFA {
		return enrollmentSessionPrefix, "/mfa/totp"
	}
	if totpEnabled || passkeyEnabled || user.Role == repository.RoleAdmin {
		return mfaSessionPrefix, ""
	}
	return "", ""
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
	if tokenPrefix == enrollmentSessionPrefix {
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
		return s.cfg.OIDC.Config().FrontendURL
	}
	if s.cfg.WebAuthnOrigin != "" {
		return strings.TrimRight(s.cfg.WebAuthnOrigin, "/")
	}
	return ""
}

func oidcUsernames(identity oidc.Identity) []string {
	seen := map[string]bool{}
	var out []string
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || seen[strings.ToLower(value)] {
			return
		}
		seen[strings.ToLower(value)] = true
		out = append(out, value)
	}
	add(identity.Username)
	add(identity.Email)
	if local, _, ok := strings.Cut(identity.Email, "@"); ok {
		add(local)
	}
	add(identity.Subject)
	return out
}

func safeOIDCNext(value string) string {
	if value == "" || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.ContainsAny(value, "\\\r\n") {
		return ""
	}
	return value
}
