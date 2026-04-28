package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/go-webauthn/webauthn/protocol"
	webauthnlib "github.com/go-webauthn/webauthn/webauthn"
)

const (
	sessionCookieName = "hostkit_session"
	csrfHeaderName    = "X-CSRF-Token"
)

type Config struct {
	SessionTTL   time.Duration
	CookieSecure bool
	CookieDomain string
	TOTPIssuer   string
	MaxBodyBytes int64
	LockWindow   time.Duration
	MaxBadLogins int

	WebAuthnRPID        string
	WebAuthnOrigin      string
	WebAuthnDisplayName string
}

type Server struct {
	store    repository.Store
	cfg      Config
	dbPinger DBPinger

	limiter  *auth.LoginLimiter
	webauthn *webauthnlib.WebAuthn

	challengeMu            sync.Mutex
	registrationChallenges map[int64]*webauthnlib.SessionData
	loginChallenges        map[string]pendingPasskeyLogin
}

type pendingPasskeyLogin struct {
	UserID      int64
	SessionData *webauthnlib.SessionData
	ExpiresAt   time.Time
}

type Principal struct {
	User    repository.User
	Session repository.Session
}

type principalContextKey struct{}

var sshKeyPattern = regexp.MustCompile(`^(ssh-(rsa|ed25519)|ecdsa-sha2-nistp(256|384|521))\s+[A-Za-z0-9+/=]+(?:\s+.*)?$`)

type webAuthnUser struct {
	ID          []byte
	Name        string
	DisplayName string
	Creds       []webauthnlib.Credential
}

func (u webAuthnUser) WebAuthnID() []byte {
	return u.ID
}

func (u webAuthnUser) WebAuthnName() string {
	return u.Name
}

func (u webAuthnUser) WebAuthnDisplayName() string {
	return u.DisplayName
}

func (u webAuthnUser) WebAuthnCredentials() []webauthnlib.Credential {
	return u.Creds
}

func (u webAuthnUser) WebAuthnIcon() string {
	return ""
}

func NewServer(store repository.Store, cfg Config) *Server {
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 24 * time.Hour
	}
	if cfg.TOTPIssuer == "" {
		cfg.TOTPIssuer = "HostKit"
	}
	if cfg.MaxBodyBytes == 0 {
		cfg.MaxBodyBytes = 1 << 20
	}
	if cfg.LockWindow == 0 {
		cfg.LockWindow = 15 * time.Minute
	}
	if cfg.MaxBadLogins == 0 {
		cfg.MaxBadLogins = 5
	}
	if cfg.WebAuthnRPID == "" {
		cfg.WebAuthnRPID = "localhost"
	}
	if cfg.WebAuthnOrigin == "" {
		cfg.WebAuthnOrigin = "http://localhost:3000"
	}
	if cfg.WebAuthnDisplayName == "" {
		cfg.WebAuthnDisplayName = "HostKit"
	}

	wa, err := webauthnlib.New(&webauthnlib.Config{
		RPDisplayName: cfg.WebAuthnDisplayName,
		RPID:          cfg.WebAuthnRPID,
		RPOrigins:     []string{cfg.WebAuthnOrigin},
	})
	if err != nil {
		panic(fmt.Errorf("webauthn config: %w", err))
	}

	return &Server{
		store:                  store,
		cfg:                    cfg,
		limiter:                auth.NewLoginLimiter(cfg.MaxBadLogins, cfg.LockWindow),
		webauthn:               wa,
		registrationChallenges: map[int64]*webauthnlib.SessionData{},
		loginChallenges:        map[string]pendingPasskeyLogin{},
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/api/auth/login", s.handleLogin)
	mux.HandleFunc("/api/auth/login/passkey/finish", s.handlePasskeyLoginFinish)
	mux.Handle("/api/auth/logout", s.withAuth(s.withCSRF(http.HandlerFunc(s.handleLogout))))
	mux.Handle("/api/me", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMe), repository.RoleAdmin, repository.RoleClient)))
	mux.Handle("/api/me/sftp/password", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSFTPPassword), repository.RoleClient))))
	mux.Handle("/api/me/sftp/password-auth-toggle", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSFTPPasswordToggle), repository.RoleClient))))
	mux.Handle("/api/me/ssh-keys", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeSSHKeys), repository.RoleClient)))
	mux.Handle("/api/me/ssh-keys/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSSHKeyByID), repository.RoleClient))))
	mux.Handle("/api/me/sites", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeSites), repository.RoleClient)))
	mux.Handle("/api/me/sites/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSiteDomains), repository.RoleClient))))
	mux.Handle("/api/me/domains/", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeDomainDNSStatus), repository.RoleClient)))
	mux.Handle("/api/me/email-forwarding-rules", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeEmailForwardingRules), repository.RoleClient))))
	mux.Handle("/api/admin/ping", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminPing), repository.RoleAdmin)))
	mux.Handle("/api/admin/jobs", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminJobs), repository.RoleAdmin))))
	mux.Handle("/api/admin/jobs/", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminJobByID), repository.RoleAdmin)))
	mux.Handle("/api/admin/tenants", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminTenants), repository.RoleAdmin))))
	mux.Handle("/api/admin/tenants/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminTenantFeatures), repository.RoleAdmin))))
	mux.Handle("/api/admin/impersonation/start", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminImpersonationStart), repository.RoleAdmin))))
	mux.Handle("/api/admin/impersonation/stop", s.withAuth(s.withCSRF(http.HandlerFunc(s.handleAdminImpersonationStop))))
	mux.Handle("/api/admin/audit-logs", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminAuditLogs), repository.RoleAdmin)))
	mux.Handle("/api/admin/mailcow/status", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminMailcowStatus), repository.RoleAdmin)))
	mux.Handle("/api/me/mailcow/domains", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeMailcowDomains), repository.RoleClient))))
	mux.Handle("/api/me/mailcow/mailboxes", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeMailcowMailboxes), repository.RoleClient))))
	mux.Handle("/api/tenants/", s.withAuth(http.HandlerFunc(s.handleTenantProfile)))
	mux.Handle("/api/auth/mfa/totp/enroll", s.withAuth(s.withCSRF(http.HandlerFunc(s.handleTOTPEnroll))))
	mux.Handle("/api/auth/mfa/totp/verify", s.withAuth(s.withCSRF(http.HandlerFunc(s.handleTOTPVerify))))
	mux.Handle("/api/auth/mfa/passkey/register/begin", s.withAuth(s.withCSRF(http.HandlerFunc(s.handlePasskeyRegisterBegin))))
	mux.Handle("/api/auth/mfa/passkey/register/finish", s.withAuth(s.withCSRF(http.HandlerFunc(s.handlePasskeyRegisterFinish))))
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if s.dbPinger != nil {
		if err := s.dbPinger.PingContext(r.Context()); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unhealthy", "db": "unreachable"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "db": "ok"})
}

// DBPinger allows optional DB health check injection.
type DBPinger interface {
	PingContext(ctx context.Context) error
}

func (s *Server) SetDBPinger(p DBPinger) {
	s.dbPinger = p
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTPCode string `json:"totp_code"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	key := strings.ToLower(strings.TrimSpace(req.Username)) + "|" + clientIP(r)
	if locked, until := s.limiter.IsLocked(key, time.Now()); locked {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":       "too many failed attempts",
			"retry_after": until.UTC().Format(time.RFC3339),
		})
		return
	}

	ctx := r.Context()
	user, err := s.store.Users().ByUsername(ctx, req.Username)
	if err != nil {
		s.limiter.RecordFailure(key, time.Now())
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	if !auth.VerifyPassword(user.PasswordHash, req.Password) {
		s.limiter.RecordFailure(key, time.Now())
		_ = s.audit(ctx, &user, "auth.login", "user:"+user.Username, "denied", `{"reason":"bad_password"}`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}

	factors, err := s.store.AuthFactors().ListByUserID(ctx, user.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load auth factors"})
		return
	}
	totpEnabled, passkeyEnabled := enabledMethods(factors)
	passkeyCredentials := extractEnabledWebAuthnCredentials(factors)
	if len(passkeyCredentials) == 0 {
		passkeyEnabled = false
	}
	if !totpEnabled && !passkeyEnabled {
		s.createSessionAndRespond(w, r, user, `{"mfa":false}`)
		s.limiter.RecordSuccess(key)
		return
	}

	if totpEnabled && strings.TrimSpace(req.TOTPCode) != "" && hasValidTOTP(factors, req.TOTPCode) {
		s.createSessionAndRespond(w, r, user, `{"mfa":"totp"}`)
		s.limiter.RecordSuccess(key)
		return
	}

	if passkeyEnabled {
		mfaTicket, options, err := s.beginPasskeyLogin(user, passkeyCredentials)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "init passkey challenge"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"mfa_required":    true,
			"methods":         []string{"passkey"},
			"mfa_ticket":      mfaTicket,
			"passkey_options": options,
		})
		return
	}

	writeJSON(w, http.StatusUnauthorized, map[string]any{
		"error":        "mfa required",
		"mfa_required": true,
		"methods":      []string{"totp"},
	})
}

func (s *Server) handlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	var req struct {
		MFATicket  string          `json:"mfa_ticket"`
		Credential json.RawMessage `json:"credential"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if strings.TrimSpace(req.MFATicket) == "" || len(req.Credential) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mfa_ticket and credential are required"})
		return
	}

	pending, ok := s.takeLoginChallenge(req.MFATicket)
	if !ok || pending.ExpiresAt.Before(time.Now().UTC()) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired mfa ticket"})
		return
	}

	user, err := s.store.Users().ByID(r.Context(), pending.UserID)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "user not found"})
		return
	}
	factors, err := s.store.AuthFactors().ListByUserID(r.Context(), user.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load auth factors"})
		return
	}
	credentials := extractEnabledWebAuthnCredentials(factors)
	waUser := buildWebAuthnUser(user, credentials)
	if len(waUser.Creds) == 0 {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no passkeys registered"})
		return
	}

	finishRequest := cloneRequestWithBody(r, req.Credential)
	if _, err := s.webauthn.FinishLogin(waUser, *pending.SessionData, finishRequest); err != nil {
		_ = s.audit(r.Context(), &user, "auth.login.passkey.finish", "user:"+user.Username, "denied", `{"reason":"verification_failed"}`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid passkey assertion"})
		return
	}

	s.createSessionAndRespond(w, r, user, `{"mfa":"passkey"}`)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	if err := s.store.Sessions().DeleteByTokenID(r.Context(), p.Session.TokenID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "logout failed"})
		return
	}
	s.clearSessionCookie(w)
	_ = s.audit(r.Context(), &p.User, "auth.logout", "user:"+p.User.Username, "success", "{}")
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"id":        p.User.ID,
		"username":  p.User.Username,
		"role":      p.User.Role,
		"tenant_id": p.User.TenantID,
	})
}

func (s *Server) handleMeSFTPPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	var req struct {
		NewPassword string `json:"new_password"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(strings.TrimSpace(req.NewPassword)) < 12 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 12 chars"})
		return
	}

	tenant, err := s.store.Tenants().ByID(r.Context(), *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant failed"})
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "password hash failed"})
		return
	}
	now := time.Now().UTC()
	_, err = s.store.SFTPSettings().Upsert(r.Context(), repository.SFTPSetting{
		TenantID:               tenant.ID,
		PasswordAuthEnabled:    true,
		LastPasswordRotationAt: &now,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "persist sftp settings failed"})
		return
	}
	job, err := s.enqueueAgentActionJob(r.Context(), p.User, "rotate_sftp_password", p.User.TenantID, map[string]any{
		"tenant_linux_user": tenant.LinuxUser,
		"password_hash":     hash,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue job failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "me.sftp.password.rotate", fmt.Sprintf("tenant:%d", tenant.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID, "status": job.Status})
}

func (s *Server) handleMeSFTPPasswordToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	keys, err := s.store.SSHKeys().ListByTenantID(r.Context(), *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load ssh keys failed"})
		return
	}
	if !req.Enabled && len(keys) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "at least one ssh key is required for key-only mode"})
		return
	}
	tenant, err := s.store.Tenants().ByID(r.Context(), *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant failed"})
		return
	}
	item, err := s.store.SFTPSettings().Upsert(r.Context(), repository.SFTPSetting{
		TenantID:            tenant.ID,
		PasswordAuthEnabled: req.Enabled,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "persist sftp settings failed"})
		return
	}
	job, err := s.enqueueAgentActionJob(r.Context(), p.User, "set_sftp_password_auth", p.User.TenantID, map[string]any{
		"tenant_linux_user":     tenant.LinuxUser,
		"password_auth_enabled": req.Enabled,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue job failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "me.sftp.password_auth.toggle", fmt.Sprintf("tenant:%d", tenant.ID), "success", fmt.Sprintf(`{"enabled":%t,"job_id":%d}`, req.Enabled, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{
		"job_id":                job.ID,
		"status":                job.Status,
		"password_auth_enabled": item.PasswordAuthEnabled,
	})
}

func (s *Server) handleMeSSHKeys(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		items, err := s.store.SSHKeys().ListByTenantID(r.Context(), *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load ssh keys failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodPost:
		var req struct {
			Label   string `json:"label"`
			KeyBody string `json:"key_body"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		keyBody := strings.TrimSpace(req.KeyBody)
		if !sshKeyPattern.MatchString(keyBody) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid ssh public key format"})
			return
		}
		label := strings.TrimSpace(req.Label)
		if label == "" {
			label = "key-" + strconv.FormatInt(time.Now().Unix(), 10)
		}
		fingerprint := fingerprintSSHKey(keyBody)
		item, err := s.store.SSHKeys().Create(r.Context(), repository.SSHKey{
			TenantID:    *p.User.TenantID,
			Label:       label,
			KeyBody:     keyBody,
			Fingerprint: fingerprint,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create ssh key failed"})
			return
		}
		job, err := s.enqueueSyncAuthorizedKeysJob(r.Context(), p.User, *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue sync job failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.ssh_keys.create", fmt.Sprintf("ssh_key:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{
			"item":   item,
			"job_id": job.ID,
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleMeSSHKeyByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	raw := strings.TrimPrefix(r.URL.Path, "/api/me/ssh-keys/")
	id, err := strconv.ParseInt(strings.Trim(raw, "/"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid ssh key id"})
		return
	}
	item, err := s.store.SSHKeys().ByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "ssh key not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load ssh key failed"})
		return
	}
	if item.TenantID != *p.User.TenantID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	if err := s.store.SSHKeys().DeleteByID(r.Context(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete ssh key failed"})
		return
	}

	currentKeys, err := s.store.SSHKeys().ListByTenantID(r.Context(), *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "reload ssh keys failed"})
		return
	}
	sftpSetting, err := s.store.SFTPSettings().ByTenantID(r.Context(), *p.User.TenantID)
	if err == nil && !sftpSetting.PasswordAuthEnabled && len(currentKeys) == 0 {
		// Prevent lockout: auto-enable password auth if last key removed in key-only mode.
		_, _ = s.store.SFTPSettings().Upsert(r.Context(), repository.SFTPSetting{
			TenantID:            *p.User.TenantID,
			PasswordAuthEnabled: true,
		})
	}
	job, err := s.enqueueSyncAuthorizedKeysJob(r.Context(), p.User, *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue sync job failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "me.ssh_keys.delete", fmt.Sprintf("ssh_key:%d", id), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID})
}

func (s *Server) handleMeSites(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		items, err := s.store.Sites().ListByTenantID(r.Context(), *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load sites failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodPost:
		var req struct {
			Name string `json:"name"`
			Path string `json:"path"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
			return
		}
		item, err := s.store.Sites().Create(r.Context(), repository.Site{
			TenantID: *p.User.TenantID,
			Name:     name,
			Path:     strings.TrimSpace(req.Path),
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create site failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.sites.create", fmt.Sprintf("site:%d", item.ID), "success", "{}")
		writeJSON(w, http.StatusCreated, item)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleMeSiteDomains(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	siteID, idErr := parseSiteDomainsPath(r.URL.Path)
	if idErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": idErr.Error()})
		return
	}
	site, err := s.store.Sites().ByID(r.Context(), siteID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "site not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load site failed"})
		return
	}
	if site.TenantID != *p.User.TenantID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		items, err := s.store.Domains().ListBySiteID(r.Context(), siteID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load domains failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodPost:
		var req struct {
			Hostname string `json:"hostname"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		hostname := strings.ToLower(strings.TrimSpace(req.Hostname))
		if hostname == "" || strings.Contains(hostname, " ") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid hostname"})
			return
		}
		item, err := s.store.Domains().Create(r.Context(), repository.Domain{
			SiteID:    siteID,
			Hostname:  hostname,
			DNSStatus: "unchecked",
			Active:    true,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create domain failed"})
			return
		}
		jobID, status, err := s.enqueueDomainRoutingRefresh(r.Context(), p.User, *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue routing update failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.domains.create", fmt.Sprintf("domain:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, jobID))
		writeJSON(w, http.StatusAccepted, map[string]any{
			"item":       item,
			"job_id":     jobID,
			"job_status": status,
		})
	case http.MethodDelete:
		raw := strings.TrimSpace(r.URL.Query().Get("domain_id"))
		domainID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "domain_id query parameter is required"})
			return
		}
		domain, err := s.store.Domains().ByID(r.Context(), domainID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "domain not found"})
				return
			}
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load domain failed"})
			return
		}
		if domain.SiteID != siteID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		if err := s.store.Domains().DeleteByID(r.Context(), domainID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete domain failed"})
			return
		}
		jobID, status, err := s.enqueueDomainRoutingRefresh(r.Context(), p.User, *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue routing update failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.domains.delete", fmt.Sprintf("domain:%d", domainID), "success", fmt.Sprintf(`{"job_id":%d}`, jobID))
		writeJSON(w, http.StatusAccepted, map[string]any{
			"deleted_domain_id": domainID,
			"job_id":            jobID,
			"job_status":        status,
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleMeDomainDNSStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	raw := strings.TrimPrefix(strings.TrimSuffix(r.URL.Path, "/dns-status"), "/api/me/domains/")
	domainID, err := strconv.ParseInt(strings.Trim(raw, "/"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid domain id"})
		return
	}
	domain, err := s.store.Domains().ByID(r.Context(), domainID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "domain not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load domain failed"})
		return
	}
	site, err := s.store.Sites().ByID(r.Context(), domain.SiteID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load site failed"})
		return
	}
	if site.TenantID != *p.User.TenantID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	status := checkDNSStatus(domain.Hostname)
	_ = s.store.Domains().UpdateDNSStatus(r.Context(), domain.ID, status)
	writeJSON(w, http.StatusOK, map[string]any{
		"domain_id":        domain.ID,
		"hostname":         domain.Hostname,
		"dns_status":       status,
		"warning_only":     true,
		"dns_instructions": dnsInstructions(domain.Hostname),
	})
}

func (s *Server) handleMeEmailForwardingRules(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		items, err := s.store.EmailForwardRules().ListByTenantID(r.Context(), *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load forwarding rules failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items":          items,
			"dns_guidance":   emailDNSGuidance(),
			"warning_only":   true,
			"integration":    "postfix_virtual_alias_maps",
			"reload_command": "postfix reload",
		})
	case http.MethodPost:
		var req struct {
			DomainID    *int64 `json:"domain_id"`
			Source      string `json:"source"`
			Destination string `json:"destination"`
			Enabled     *bool  `json:"enabled"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := s.validateForwardingOwnership(r.Context(), *p.User.TenantID, req.DomainID); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := validateForwardSource(req.Source); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := validateForwardDestination(req.Destination); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		item, err := s.store.EmailForwardRules().Create(r.Context(), repository.EmailForwardRule{
			TenantID:    *p.User.TenantID,
			DomainID:    req.DomainID,
			Source:      strings.TrimSpace(req.Source),
			Destination: normalizeDestinations(req.Destination),
			Enabled:     enabled,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create forwarding rule failed"})
			return
		}
		job, err := s.enqueueMailForwardingRefresh(r.Context(), p.User, *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue forwarding sync failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.email_forwarding.create", fmt.Sprintf("rule:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"item": item, "job_id": job.ID})
	case http.MethodPatch:
		var req struct {
			RuleID      int64  `json:"rule_id"`
			DomainID    *int64 `json:"domain_id"`
			Source      string `json:"source"`
			Destination string `json:"destination"`
			Enabled     *bool  `json:"enabled"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		item, err := s.store.EmailForwardRules().ByID(r.Context(), req.RuleID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "rule not found"})
				return
			}
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load rule failed"})
			return
		}
		if item.TenantID != *p.User.TenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		if req.DomainID != nil {
			if err := s.validateForwardingOwnership(r.Context(), *p.User.TenantID, req.DomainID); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			item.DomainID = req.DomainID
		}
		if strings.TrimSpace(req.Source) != "" {
			if err := validateForwardSource(req.Source); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			item.Source = strings.TrimSpace(req.Source)
		}
		if strings.TrimSpace(req.Destination) != "" {
			if err := validateForwardDestination(req.Destination); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			item.Destination = normalizeDestinations(req.Destination)
		}
		if req.Enabled != nil {
			item.Enabled = *req.Enabled
		}
		item, err = s.store.EmailForwardRules().Update(r.Context(), item)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update rule failed"})
			return
		}
		job, err := s.enqueueMailForwardingRefresh(r.Context(), p.User, *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue forwarding sync failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.email_forwarding.update", fmt.Sprintf("rule:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"item": item, "job_id": job.ID})
	case http.MethodDelete:
		rawID := strings.TrimSpace(r.URL.Query().Get("rule_id"))
		ruleID, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "rule_id query parameter is required"})
			return
		}
		item, err := s.store.EmailForwardRules().ByID(r.Context(), ruleID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "rule not found"})
				return
			}
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load rule failed"})
			return
		}
		if item.TenantID != *p.User.TenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		if err := s.store.EmailForwardRules().DeleteByID(r.Context(), ruleID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete rule failed"})
			return
		}
		job, err := s.enqueueMailForwardingRefresh(r.Context(), p.User, *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue forwarding sync failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.email_forwarding.delete", fmt.Sprintf("rule:%d", ruleID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"deleted_rule_id": ruleID, "job_id": job.ID})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleAdminPing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "admin-ok"})
}

func (s *Server) handleTenantProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/profile") {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	raw := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/tenants/"), "/profile")
	tenantID, err := strconv.ParseInt(strings.Trim(raw, "/"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tenant id"})
		return
	}
	p := principalFromContext(r.Context())
	if !canAccessTenant(p.User, tenantID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id": tenantID,
		"viewer":    p.User.Username,
	})
}

func (s *Server) handleAdminJobs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		limit := 50
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err == nil && parsed > 0 && parsed <= 200 {
				limit = parsed
			}
		}
		items, err := s.store.Jobs().ListRecent(r.Context(), limit)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list jobs failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": items})
	case http.MethodPost:
		p := principalFromContext(r.Context())
		var req struct {
			Action      string          `json:"action"`
			Input       json.RawMessage `json:"input"`
			TenantID    *int64          `json:"tenant_id"`
			MaxAttempts int             `json:"max_attempts"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if strings.TrimSpace(req.Action) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action is required"})
			return
		}
		if len(req.Input) == 0 {
			req.Input = json.RawMessage(`{}`)
		}
		payloadAny := map[string]any{}
		_ = json.Unmarshal(req.Input, &payloadAny)
		item, err := s.enqueueAgentActionJob(r.Context(), p.User, req.Action, req.TenantID, payloadAny, req.MaxAttempts)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create job failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "jobs.create", fmt.Sprintf("job:%d", item.ID), "success", fmt.Sprintf(`{"action":"%s"}`, req.Action))
		writeJSON(w, http.StatusAccepted, item)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleAdminJobByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	raw := strings.TrimPrefix(r.URL.Path, "/api/admin/jobs/")
	jobID, err := strconv.ParseInt(strings.Trim(raw, "/"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid job id"})
		return
	}
	item, err := s.store.Jobs().ByID(r.Context(), jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load job failed"})
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleAdminTenants(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		tenants, err := s.store.Tenants().List(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list tenants failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tenants": tenants})
	case http.MethodPost:
		p := principalFromContext(r.Context())
		var req struct {
			ClientName string `json:"client_name"`
			LinuxUser  string `json:"linux_user"`
			Password   string `json:"password"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		clientName := strings.TrimSpace(req.ClientName)
		linuxUser := strings.TrimSpace(req.LinuxUser)
		password := strings.TrimSpace(req.Password)
		if clientName == "" || linuxUser == "" || password == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client_name, linux_user, and password are required"})
			return
		}
		if strings.Contains(linuxUser, "/") || strings.Contains(linuxUser, "..") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "linux_user contains invalid characters"})
			return
		}
		if len(password) < 8 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 8 characters"})
			return
		}

		tenant, err := s.store.Tenants().Create(r.Context(), repository.Tenant{
			ClientName: clientName,
			LinuxUser:  linuxUser,
			BasePath:   "/srv/clients/" + linuxUser,
			Status:     "provisioning",
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create tenant failed"})
			return
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash password failed"})
			return
		}
		user, err := s.store.Users().Create(r.Context(), repository.User{
			TenantID:     &tenant.ID,
			Role:         repository.RoleClient,
			Username:     clientName,
			PasswordHash: hash,
			Status:       "active",
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create user failed"})
			return
		}
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "create_linux_user", &tenant.ID, map[string]any{
			"tenant_linux_user": linuxUser,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue job failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "admin.tenant.create", fmt.Sprintf("tenant:%d", tenant.ID), "success", fmt.Sprintf(`{"job_id":%d,"user_id":%d}`, job.ID, user.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{
			"tenant": tenant,
			"user":   map[string]any{"id": user.ID, "username": user.Username, "role": user.Role},
			"job_id": job.ID,
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleAdminTenantFeatures(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if !strings.HasSuffix(path, "/features") {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	raw := strings.TrimSuffix(strings.TrimPrefix(path, "/api/admin/tenants/"), "/features")
	tenantID, err := strconv.ParseInt(strings.Trim(raw, "/"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tenant id"})
		return
	}
	if _, err := s.store.Tenants().ByID(r.Context(), tenantID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
		return
	}

	switch r.Method {
	case http.MethodGet:
		items, err := s.store.FeatureToggles().ListByTenantID(r.Context(), tenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list features failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"features": items})
	case http.MethodPatch:
		p := principalFromContext(r.Context())
		var req struct {
			Features []struct {
				FeatureName string `json:"feature_name"`
				Enabled     bool   `json:"enabled"`
				LimitValue  *int64 `json:"limit_value"`
			} `json:"features"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		var results []repository.FeatureToggle
		for _, f := range req.Features {
			name := strings.TrimSpace(f.FeatureName)
			if name == "" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "feature_name is required"})
				return
			}
			item, err := s.store.FeatureToggles().Upsert(r.Context(), repository.FeatureToggle{
				TenantID:    tenantID,
				FeatureName: name,
				Enabled:     f.Enabled,
				LimitValue:  f.LimitValue,
			})
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "upsert feature failed"})
				return
			}
			results = append(results, item)
		}
		_ = s.audit(r.Context(), &p.User, "admin.features.update", fmt.Sprintf("tenant:%d", tenantID), "success", fmt.Sprintf(`{"count":%d}`, len(req.Features)))
		writeJSON(w, http.StatusOK, map[string]any{"features": results})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleAdminImpersonationStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	var req struct {
		TargetUserID int64 `json:"target_user_id"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	target, err := s.store.Users().ByID(r.Context(), req.TargetUserID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "target user not found"})
		return
	}
	if target.Role != repository.RoleClient {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "can only impersonate client users"})
		return
	}
	sessionToken, err := auth.NewToken(32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "session token"})
		return
	}
	csrfToken, err := auth.NewToken(24)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "csrf token"})
		return
	}
	session := repository.Session{
		UserID:      target.ID,
		TokenID:     sessionToken,
		CSRFToken:   csrfToken,
		ExpiresAt:   time.Now().UTC().Add(s.cfg.SessionTTL),
		LastSeenAt:  time.Now().UTC(),
		RemoteAddr:  clientIP(r),
		UserAgent:   r.UserAgent(),
		Impersonate: true,
	}
	if _, err := s.store.Sessions().Create(r.Context(), session); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create session"})
		return
	}
	s.setSessionCookie(w, sessionToken, session.ExpiresAt)
	_ = s.audit(r.Context(), &p.User, "admin.impersonation.start", fmt.Sprintf("user:%d", target.ID), "success", fmt.Sprintf(`{"impersonator_id":%d}`, p.User.ID))
	writeJSON(w, http.StatusOK, map[string]any{
		"csrf_token":    csrfToken,
		"impersonating": map[string]any{"id": target.ID, "username": target.Username, "tenant_id": target.TenantID},
	})
}

func (s *Server) handleAdminImpersonationStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	if !p.Session.Impersonate {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "not in impersonation session"})
		return
	}
	if err := s.store.Sessions().DeleteByTokenID(r.Context(), p.Session.TokenID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "end session failed"})
		return
	}
	s.clearSessionCookie(w)
	_ = s.audit(r.Context(), &p.User, "admin.impersonation.stop", fmt.Sprintf("user:%d", p.User.ID), "success", "{}")
	writeJSON(w, http.StatusOK, map[string]string{"status": "impersonation_ended"})
}

func (s *Server) handleAdminAuditLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err == nil && parsed > 0 && parsed <= 500 {
			limit = parsed
		}
	}
	logs, err := s.store.AuditLogs().ListRecent(r.Context(), limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list audit logs failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit_logs": logs})
}

func (s *Server) requireMailcowFeature(w http.ResponseWriter, r *http.Request) (*int64, bool) {
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return nil, false
	}
	if !s.tenantHasFeature(r.Context(), *p.User.TenantID, "mailcow") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "mailcow not enabled for this tenant"})
		return nil, false
	}
	return p.User.TenantID, true
}

func (s *Server) handleAdminMailcowStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "integration": "mailcow"})
}

func (s *Server) handleMeMailcowDomains(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.requireMailcowFeature(w, r)
	if !ok {
		return
	}
	p := principalFromContext(r.Context())

	switch r.Method {
	case http.MethodGet:
		items, err := s.store.MailcowDomains().ListByTenantID(r.Context(), *tenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list mailcow domains failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"domains": items})
	case http.MethodPost:
		var req struct {
			DomainName   string `json:"domain_name"`
			MaxMailboxes int    `json:"max_mailboxes"`
			MaxAliases   int    `json:"max_aliases"`
			QuotaMB      int    `json:"quota_mb"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		domainName := strings.ToLower(strings.TrimSpace(req.DomainName))
		if domainName == "" || strings.Contains(domainName, " ") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "valid domain_name is required"})
			return
		}
		if req.MaxMailboxes <= 0 {
			req.MaxMailboxes = s.getTenantLimit(r.Context(), *tenantID, "mailcow_mailboxes", 10)
		}
		if req.MaxAliases <= 0 {
			req.MaxAliases = s.getTenantLimit(r.Context(), *tenantID, "mailcow_aliases", 50)
		}
		if req.QuotaMB <= 0 {
			req.QuotaMB = s.getTenantLimit(r.Context(), *tenantID, "mailcow_quota_mb", 1024)
		}
		item, err := s.store.MailcowDomains().Create(r.Context(), repository.MailcowDomain{
			TenantID:      *tenantID,
			DomainName:    domainName,
			MailcowActive: true,
			MaxMailboxes:  req.MaxMailboxes,
			MaxAliases:    req.MaxAliases,
			QuotaMB:       req.QuotaMB,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create mailcow domain failed"})
			return
		}
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "mailcow_add_domain", tenantID, map[string]any{
			"domain":        domainName,
			"max_mailboxes": req.MaxMailboxes,
			"max_aliases":   req.MaxAliases,
			"quota_mb":      req.QuotaMB,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue mailcow job failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.mailcow.domain.create", fmt.Sprintf("mailcow_domain:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"domain": item, "job_id": job.ID})
	case http.MethodDelete:
		rawID := strings.TrimSpace(r.URL.Query().Get("domain_id"))
		domainID, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "domain_id query parameter is required"})
			return
		}
		item, err := s.store.MailcowDomains().ByID(r.Context(), domainID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "mailcow domain not found"})
			return
		}
		if item.TenantID != *tenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		if err := s.store.MailcowDomains().DeleteByID(r.Context(), domainID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete mailcow domain failed"})
			return
		}
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "mailcow_delete_domain", tenantID, map[string]any{
			"domain": item.DomainName,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue mailcow job failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.mailcow.domain.delete", fmt.Sprintf("mailcow_domain:%d", domainID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"deleted_domain_id": domainID, "job_id": job.ID})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleMeMailcowMailboxes(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.requireMailcowFeature(w, r)
	if !ok {
		return
	}
	p := principalFromContext(r.Context())

	switch r.Method {
	case http.MethodGet:
		items, err := s.store.MailcowMailboxes().ListByTenantID(r.Context(), *tenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list mailboxes failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"mailboxes": items})
	case http.MethodPost:
		var req struct {
			MailcowDomainID int64  `json:"mailcow_domain_id"`
			LocalPart       string `json:"local_part"`
			DisplayName     string `json:"display_name"`
			Password        string `json:"password"`
			QuotaMB         int    `json:"quota_mb"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		localPart := strings.ToLower(strings.TrimSpace(req.LocalPart))
		if localPart == "" || req.Password == "" || req.MailcowDomainID == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mailcow_domain_id, local_part, and password are required"})
			return
		}
		if len(req.Password) < 8 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 8 characters"})
			return
		}
		mcDomain, err := s.store.MailcowDomains().ByID(r.Context(), req.MailcowDomainID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "mailcow domain not found"})
			return
		}
		if mcDomain.TenantID != *tenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		// Check mailbox limit
		existing, err := s.store.MailcowMailboxes().ListByDomainID(r.Context(), mcDomain.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load mailboxes failed"})
			return
		}
		if len(existing) >= mcDomain.MaxMailboxes {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mailbox limit reached for this domain"})
			return
		}
		if req.QuotaMB <= 0 {
			req.QuotaMB = 256
		}
		item, err := s.store.MailcowMailboxes().Create(r.Context(), repository.MailcowMailbox{
			TenantID:        *tenantID,
			MailcowDomainID: mcDomain.ID,
			LocalPart:       localPart,
			DisplayName:     strings.TrimSpace(req.DisplayName),
			QuotaMB:         req.QuotaMB,
			Active:          true,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create mailbox failed"})
			return
		}
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "mailcow_add_mailbox", tenantID, map[string]any{
			"local_part": localPart,
			"domain":     mcDomain.DomainName,
			"name":       req.DisplayName,
			"password":   req.Password,
			"quota_mb":   req.QuotaMB,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue mailcow job failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.mailcow.mailbox.create", fmt.Sprintf("mailcow_mailbox:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"mailbox": item, "job_id": job.ID})
	case http.MethodPatch:
		var req struct {
			MailboxID   int64  `json:"mailbox_id"`
			DisplayName string `json:"display_name"`
			QuotaMB     *int   `json:"quota_mb"`
			Active      *bool  `json:"active"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		item, err := s.store.MailcowMailboxes().ByID(r.Context(), req.MailboxID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "mailbox not found"})
			return
		}
		if item.TenantID != *tenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		if strings.TrimSpace(req.DisplayName) != "" {
			item.DisplayName = strings.TrimSpace(req.DisplayName)
		}
		if req.QuotaMB != nil {
			item.QuotaMB = *req.QuotaMB
		}
		if req.Active != nil {
			item.Active = *req.Active
		}
		item, err = s.store.MailcowMailboxes().Update(r.Context(), item)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update mailbox failed"})
			return
		}
		mcDomain, err := s.store.MailcowDomains().ByID(r.Context(), item.MailcowDomainID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load domain failed"})
			return
		}
		mailboxAddr := item.LocalPart + "@" + mcDomain.DomainName
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "mailcow_edit_mailbox", tenantID, map[string]any{
			"mailbox":  mailboxAddr,
			"name":     item.DisplayName,
			"quota_mb": item.QuotaMB,
			"active":   item.Active,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue mailcow job failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.mailcow.mailbox.update", fmt.Sprintf("mailcow_mailbox:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"mailbox": item, "job_id": job.ID})
	case http.MethodDelete:
		rawID := strings.TrimSpace(r.URL.Query().Get("mailbox_id"))
		mailboxID, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mailbox_id query parameter is required"})
			return
		}
		item, err := s.store.MailcowMailboxes().ByID(r.Context(), mailboxID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "mailbox not found"})
			return
		}
		if item.TenantID != *tenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		mcDomain, err := s.store.MailcowDomains().ByID(r.Context(), item.MailcowDomainID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load domain failed"})
			return
		}
		if err := s.store.MailcowMailboxes().DeleteByID(r.Context(), mailboxID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete mailbox failed"})
			return
		}
		mailboxAddr := item.LocalPart + "@" + mcDomain.DomainName
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "mailcow_delete_mailbox", tenantID, map[string]any{
			"mailbox": mailboxAddr,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue mailcow job failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.mailcow.mailbox.delete", fmt.Sprintf("mailcow_mailbox:%d", mailboxID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"deleted_mailbox_id": mailboxID, "job_id": job.ID})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleTOTPEnroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())

	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "generate secret"})
		return
	}
	factor, err := s.store.AuthFactors().Create(r.Context(), repository.AuthFactor{
		UserID:  p.User.ID,
		Type:    "totp",
		Secret:  &secret,
		Enabled: false,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create factor"})
		return
	}
	uri := auth.BuildTOTPURI(secret, p.User.Username, s.cfg.TOTPIssuer)
	_ = s.audit(r.Context(), &p.User, "auth.mfa.totp.enroll", fmt.Sprintf("factor:%d", factor.ID), "success", "{}")
	writeJSON(w, http.StatusOK, map[string]any{
		"factor_id":   factor.ID,
		"secret":      secret,
		"otpauth_url": uri,
	})
}

func (s *Server) handleTOTPVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	var req struct {
		FactorID int64  `json:"factor_id"`
		Code     string `json:"code"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	factor, err := s.store.AuthFactors().ByID(r.Context(), req.FactorID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "factor not found"})
		return
	}
	if factor.UserID != p.User.ID || factor.Type != "totp" || factor.Secret == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	if !auth.VerifyTOTP(*factor.Secret, req.Code, time.Now()) {
		_ = s.audit(r.Context(), &p.User, "auth.mfa.totp.verify", fmt.Sprintf("factor:%d", factor.ID), "denied", `{"reason":"invalid_code"}`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid code"})
		return
	}
	if err := s.store.AuthFactors().SetEnabled(r.Context(), factor.ID, true); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update factor"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "auth.mfa.totp.verify", fmt.Sprintf("factor:%d", factor.ID), "success", "{}")
	writeJSON(w, http.StatusOK, map[string]string{"status": "enabled"})
}

func (s *Server) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	factors, err := s.store.AuthFactors().ListByUserID(r.Context(), p.User.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load auth factors"})
		return
	}
	waUser := buildWebAuthnUser(p.User, extractEnabledWebAuthnCredentials(factors))

	options, sessionData, err := s.webauthn.BeginRegistration(waUser)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "begin passkey registration"})
		return
	}
	s.challengeMu.Lock()
	s.registrationChallenges[p.User.ID] = sessionData
	s.challengeMu.Unlock()

	_ = s.audit(r.Context(), &p.User, "auth.mfa.passkey.register.begin", "user:"+p.User.Username, "success", "{}")
	writeJSON(w, http.StatusOK, map[string]any{
		"public_key": options.Response,
	})
}

func (s *Server) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	var req struct {
		Credential json.RawMessage `json:"credential"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(req.Credential) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "credential is required"})
		return
	}

	sessionData, ok := s.takeRegistrationChallenge(p.User.ID)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "registration challenge not found"})
		return
	}

	factors, err := s.store.AuthFactors().ListByUserID(r.Context(), p.User.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load auth factors"})
		return
	}
	waUser := buildWebAuthnUser(p.User, extractEnabledWebAuthnCredentials(factors))

	finishRequest := cloneRequestWithBody(r, req.Credential)
	credential, err := s.webauthn.FinishRegistration(waUser, *sessionData, finishRequest)
	if err != nil {
		_ = s.audit(r.Context(), &p.User, "auth.mfa.passkey.register.finish", "user:"+p.User.Username, "denied", `{"reason":"verification_failed"}`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid passkey attestation"})
		return
	}

	serialized, err := json.Marshal(credential)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "serialize credential"})
		return
	}
	if _, err := s.store.AuthFactors().Create(r.Context(), repository.AuthFactor{
		UserID:    p.User.ID,
		Type:      "webauthn",
		PublicKey: ptr(string(serialized)),
		Enabled:   true,
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "persist credential"})
		return
	}

	_ = s.audit(r.Context(), &p.User, "auth.mfa.passkey.register.finish", "user:"+p.User.Username, "success", "{}")
	writeJSON(w, http.StatusOK, map[string]string{"status": "enabled"})
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil || cookie.Value == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing session"})
			return
		}
		session, err := s.store.Sessions().ByTokenID(r.Context(), cookie.Value)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid session"})
			return
		}
		if session.ExpiresAt.Before(time.Now().UTC()) {
			_ = s.store.Sessions().DeleteByTokenID(r.Context(), session.TokenID)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "session expired"})
			return
		}
		user, err := s.store.Users().ByID(r.Context(), session.UserID)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "session user not found"})
			return
		}
		_ = s.store.Sessions().TouchByTokenID(r.Context(), session.TokenID)
		ctx := context.WithValue(r.Context(), principalContextKey{}, Principal{
			User:    user,
			Session: session,
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) withCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		p := principalFromContext(r.Context())
		token := r.Header.Get(csrfHeaderName)
		if token == "" || token != p.Session.CSRFToken {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "csrf token missing or invalid"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireRoles(next http.Handler, allowed ...repository.Role) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := principalFromContext(r.Context())
		for _, role := range allowed {
			if p.User.Role == role {
				next.ServeHTTP(w, r)
				return
			}
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
	})
}

func (s *Server) setSessionCookie(w http.ResponseWriter, value string, expiresAt time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		Domain:   s.cfg.CookieDomain,
		Expires:  expiresAt,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		Domain:   s.cfg.CookieDomain,
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
	})
}

func (s *Server) audit(ctx context.Context, user *repository.User, action, target, result, metadata string) error {
	if user == nil {
		return nil
	}
	_, err := s.store.AuditLogs().Create(ctx, repository.AuditLog{
		ActorID:   user.ID,
		ActorRole: user.Role,
		TenantID:  user.TenantID,
		Action:    action,
		Target:    target,
		Result:    result,
		Metadata:  metadata,
	})
	return err
}

func (s *Server) createSessionAndRespond(w http.ResponseWriter, r *http.Request, user repository.User, auditMetadata string) {
	sessionToken, err := auth.NewToken(32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "session token"})
		return
	}
	csrfToken, err := auth.NewToken(24)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "csrf token"})
		return
	}

	session := repository.Session{
		UserID:      user.ID,
		TokenID:     sessionToken,
		CSRFToken:   csrfToken,
		ExpiresAt:   time.Now().UTC().Add(s.cfg.SessionTTL),
		LastSeenAt:  time.Now().UTC(),
		RemoteAddr:  clientIP(r),
		UserAgent:   r.UserAgent(),
		Impersonate: false,
	}
	if _, err := s.store.Sessions().Create(r.Context(), session); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create session"})
		return
	}

	s.setSessionCookie(w, sessionToken, session.ExpiresAt)
	_ = s.audit(r.Context(), &user, "auth.login", "user:"+user.Username, "success", auditMetadata)
	writeJSON(w, http.StatusOK, map[string]any{
		"user": map[string]any{
			"id":        user.ID,
			"role":      user.Role,
			"tenant_id": user.TenantID,
			"username":  user.Username,
		},
		"csrf_token": csrfToken,
	})
}

func (s *Server) enqueueAgentActionJob(ctx context.Context, user repository.User, action string, tenantID *int64, input map[string]any, maxAttempts ...int) (repository.Job, error) {
	inputRaw, err := json.Marshal(input)
	if err != nil {
		return repository.Job{}, err
	}
	payloadRaw, err := json.Marshal(jobs.JobPayload{
		Action: action,
		Input:  inputRaw,
	})
	if err != nil {
		return repository.Job{}, err
	}
	retries := 3
	if len(maxAttempts) > 0 && maxAttempts[0] > 0 {
		retries = maxAttempts[0]
	}
	now := time.Now().UTC()
	return s.store.Jobs().Create(ctx, repository.Job{
		Type:        "agent_action",
		Attempts:    0,
		MaxAttempts: retries,
		ActorID:     user.ID,
		TenantID:    tenantID,
		Payload:     string(payloadRaw),
		Status:      repository.JobPending,
		NextRunAt:   &now,
	})
}

func (s *Server) enqueueSyncAuthorizedKeysJob(ctx context.Context, user repository.User, tenantID int64) (repository.Job, error) {
	tenant, err := s.store.Tenants().ByID(ctx, tenantID)
	if err != nil {
		return repository.Job{}, err
	}
	keys, err := s.store.SSHKeys().ListByTenantID(ctx, tenantID)
	if err != nil {
		return repository.Job{}, err
	}
	var keyBodies []string
	for _, key := range keys {
		keyBodies = append(keyBodies, key.KeyBody)
	}
	return s.enqueueAgentActionJob(ctx, user, "sync_authorized_keys", &tenantID, map[string]any{
		"tenant_linux_user": tenant.LinuxUser,
		"keys":              keyBodies,
	})
}

func (s *Server) enqueueDomainRoutingRefresh(ctx context.Context, user repository.User, tenantID int64) (int64, repository.JobStatus, error) {
	tenant, err := s.store.Tenants().ByID(ctx, tenantID)
	if err != nil {
		return 0, "", err
	}
	domains, err := s.collectTenantDomains(ctx, tenantID)
	if err != nil {
		return 0, "", err
	}
	job, err := s.enqueueAgentActionJob(ctx, user, "update_domain_routing", &tenantID, map[string]any{
		"tenant_linux_user": tenant.LinuxUser,
		"domains":           domains,
	})
	if err != nil {
		return 0, "", err
	}
	return job.ID, job.Status, nil
}

func (s *Server) collectTenantDomains(ctx context.Context, tenantID int64) ([]string, error) {
	sites, err := s.store.Sites().ListByTenantID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, site := range sites {
		domains, err := s.store.Domains().ListBySiteID(ctx, site.ID)
		if err != nil {
			return nil, err
		}
		for _, domain := range domains {
			if domain.Active {
				out = append(out, domain.Hostname)
			}
		}
	}
	return out, nil
}

func parseSiteDomainsPath(path string) (int64, error) {
	if !strings.HasPrefix(path, "/api/me/sites/") || !strings.HasSuffix(path, "/domains") {
		return 0, errors.New("invalid site domains path")
	}
	raw := strings.TrimSuffix(strings.TrimPrefix(path, "/api/me/sites/"), "/domains")
	siteID, err := strconv.ParseInt(strings.Trim(raw, "/"), 10, 64)
	if err != nil {
		return 0, errors.New("invalid site id")
	}
	return siteID, nil
}

func checkDNSStatus(hostname string) string {
	if strings.TrimSpace(hostname) == "" {
		return "unchecked"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resolver := net.Resolver{}
	ips, err := resolver.LookupHost(ctx, hostname)
	if err == nil && len(ips) > 0 {
		return "configured"
	}
	cname, cnameErr := resolver.LookupCNAME(ctx, hostname)
	if cnameErr == nil && strings.TrimSpace(cname) != "" {
		return "configured"
	}
	return "unresolved"
}

func dnsInstructions(hostname string) map[string]any {
	return map[string]any{
		"hostname": hostname,
		"steps": []string{
			"Create an A or CNAME record for this hostname in your DNS provider.",
			"Point it to this server public IP or proxy endpoint.",
			"Wait for propagation and re-run DNS status check in panel.",
		},
	}
}

func (s *Server) enqueueMailForwardingRefresh(ctx context.Context, user repository.User, tenantID int64) (repository.Job, error) {
	// If tenant has mailcow enabled, sync aliases via mailcow API instead of Postfix maps
	if s.tenantHasFeature(ctx, tenantID, "mailcow") {
		return s.enqueueMailcowAliasSync(ctx, user, tenantID)
	}

	tenant, err := s.store.Tenants().ByID(ctx, tenantID)
	if err != nil {
		return repository.Job{}, err
	}
	rules, err := s.store.EmailForwardRules().ListByTenantID(ctx, tenantID)
	if err != nil {
		return repository.Job{}, err
	}
	var payloadRules []map[string]any
	for _, rule := range rules {
		payloadRules = append(payloadRules, map[string]any{
			"source":      rule.Source,
			"destination": rule.Destination,
			"enabled":     rule.Enabled,
		})
	}
	return s.enqueueAgentActionJob(ctx, user, "update_mail_forwarding", &tenantID, map[string]any{
		"tenant_linux_user": tenant.LinuxUser,
		"rules":             payloadRules,
	})
}

func (s *Server) enqueueMailcowAliasSync(ctx context.Context, user repository.User, tenantID int64) (repository.Job, error) {
	rules, err := s.store.EmailForwardRules().ListByTenantID(ctx, tenantID)
	if err != nil {
		return repository.Job{}, err
	}
	mcDomains, err := s.store.MailcowDomains().ListByTenantID(ctx, tenantID)
	if err != nil {
		return repository.Job{}, err
	}

	// Group rules by domain (extract domain from source address)
	type aliasEntry struct {
		Source      string `json:"source"`
		Destination string `json:"destination"`
		Active      bool   `json:"active"`
	}
	domainAliases := map[string][]aliasEntry{}
	for _, rule := range rules {
		domain := ""
		if idx := strings.Index(rule.Source, "@"); idx >= 0 {
			domain = rule.Source[idx+1:]
		}
		if domain == "" {
			continue
		}
		domainAliases[domain] = append(domainAliases[domain], aliasEntry{
			Source:      rule.Source,
			Destination: rule.Destination,
			Active:      rule.Enabled,
		})
	}

	// Enqueue a sync job for each mailcow domain that has rules
	var lastJob repository.Job
	for _, mcDomain := range mcDomains {
		aliases := domainAliases[mcDomain.DomainName]
		job, err := s.enqueueAgentActionJob(ctx, user, "mailcow_sync_aliases", &tenantID, map[string]any{
			"domain":  mcDomain.DomainName,
			"aliases": aliases,
		})
		if err != nil {
			return repository.Job{}, err
		}
		lastJob = job
	}
	if lastJob.ID == 0 {
		// No mailcow domains — enqueue a no-op that succeeds
		return s.enqueueAgentActionJob(ctx, user, "mailcow_sync_aliases", &tenantID, map[string]any{
			"domain":  "none",
			"aliases": []aliasEntry{},
		})
	}
	return lastJob, nil
}

func (s *Server) validateForwardingOwnership(ctx context.Context, tenantID int64, domainID *int64) error {
	if domainID == nil {
		return nil
	}
	domain, err := s.store.Domains().ByID(ctx, *domainID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("domain not found")
		}
		return err
	}
	site, err := s.store.Sites().ByID(ctx, domain.SiteID)
	if err != nil {
		return err
	}
	if site.TenantID != tenantID {
		return errors.New("domain does not belong to tenant")
	}
	return nil
}

func validateForwardSource(value string) error {
	source := strings.TrimSpace(strings.ToLower(value))
	if source == "" {
		return errors.New("source is required")
	}
	if strings.HasPrefix(source, "@") {
		host := strings.TrimPrefix(source, "@")
		if host == "" || strings.Contains(host, " ") || !strings.Contains(host, ".") {
			return errors.New("invalid catch-all source")
		}
		return nil
	}
	_, err := mail.ParseAddress(source)
	if err != nil {
		return errors.New("invalid source email")
	}
	return nil
}

func validateForwardDestination(value string) error {
	destinations := splitDestinations(value)
	if len(destinations) == 0 {
		return errors.New("at least one destination is required")
	}
	for _, dst := range destinations {
		if strings.Contains(dst, "\n") || strings.Contains(dst, "\r") {
			return errors.New("destination contains invalid line breaks")
		}
		if _, err := mail.ParseAddress(dst); err != nil {
			return fmt.Errorf("invalid destination %q", dst)
		}
	}
	return nil
}

func splitDestinations(value string) []string {
	parts := strings.Split(value, ",")
	var out []string
	for _, part := range parts {
		item := strings.TrimSpace(strings.ToLower(part))
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func normalizeDestinations(value string) string {
	return strings.Join(splitDestinations(value), ",")
}

func emailDNSGuidance() map[string]any {
	return map[string]any{
		"mx":    "Point MX to your mail server host (e.g. mail.example.com).",
		"spf":   "Publish SPF TXT with authorized senders only (e.g. v=spf1 mx -all).",
		"dkim":  "Publish DKIM public key TXT from your mail signer.",
		"dmarc": "Publish DMARC TXT (e.g. v=DMARC1; p=none; rua=mailto:postmaster@example.com).",
	}
}

func fingerprintSSHKey(key string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func (s *Server) beginPasskeyLogin(user repository.User, credentials []webauthnlib.Credential) (string, protocol.CredentialAssertion, error) {
	var empty protocol.CredentialAssertion
	waUser := buildWebAuthnUser(user, credentials)
	if len(waUser.Creds) == 0 {
		return "", empty, errors.New("no passkeys")
	}

	options, sessionData, err := s.webauthn.BeginLogin(waUser)
	if err != nil {
		return "", empty, err
	}
	mfaTicket, err := auth.NewToken(24)
	if err != nil {
		return "", empty, err
	}
	s.challengeMu.Lock()
	s.loginChallenges[mfaTicket] = pendingPasskeyLogin{
		UserID:      user.ID,
		SessionData: sessionData,
		ExpiresAt:   time.Now().UTC().Add(5 * time.Minute),
	}
	s.challengeMu.Unlock()
	return mfaTicket, *options, nil
}

func (s *Server) takeRegistrationChallenge(userID int64) (*webauthnlib.SessionData, bool) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	data, ok := s.registrationChallenges[userID]
	if !ok {
		return nil, false
	}
	delete(s.registrationChallenges, userID)
	return data, true
}

func (s *Server) takeLoginChallenge(ticket string) (pendingPasskeyLogin, bool) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	data, ok := s.loginChallenges[ticket]
	if !ok {
		return pendingPasskeyLogin{}, false
	}
	delete(s.loginChallenges, ticket)
	return data, true
}

func enabledMethods(factors []repository.AuthFactor) (bool, bool) {
	var totpEnabled bool
	var passkeyEnabled bool
	for _, factor := range factors {
		if !factor.Enabled {
			continue
		}
		switch factor.Type {
		case "totp":
			totpEnabled = true
		case "webauthn":
			passkeyEnabled = true
		}
	}
	return totpEnabled, passkeyEnabled
}

func hasValidTOTP(factors []repository.AuthFactor, code string) bool {
	for _, factor := range factors {
		if factor.Type == "totp" && factor.Enabled && factor.Secret != nil && auth.VerifyTOTP(*factor.Secret, code, time.Now()) {
			return true
		}
	}
	return false
}

func buildWebAuthnUser(user repository.User, credentials []webauthnlib.Credential) webAuthnUser {
	return webAuthnUser{
		ID:          []byte(strconv.FormatInt(user.ID, 10)),
		Name:        user.Username,
		DisplayName: user.Username,
		Creds:       credentials,
	}
}

func extractEnabledWebAuthnCredentials(factors []repository.AuthFactor) []webauthnlib.Credential {
	var out []webauthnlib.Credential
	for _, factor := range factors {
		if factor.Type != "webauthn" || !factor.Enabled || factor.PublicKey == nil {
			continue
		}
		var cred webauthnlib.Credential
		if err := json.Unmarshal([]byte(*factor.PublicKey), &cred); err != nil {
			continue
		}
		out = append(out, cred)
	}
	return out
}

func cloneRequestWithBody(src *http.Request, body json.RawMessage) *http.Request {
	dst := src.Clone(src.Context())
	dst.Body = io.NopCloser(bytes.NewReader(body))
	dst.ContentLength = int64(len(body))
	dst.Header = src.Header.Clone()
	dst.Header.Set("Content-Type", "application/json")
	return dst
}

func decodeJSON(r *http.Request, maxBytes int64, out any) error {
	limited := io.LimitReader(r.Body, maxBytes)
	defer r.Body.Close()
	decoder := json.NewDecoder(limited)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if decoder.More() {
		return errors.New("unexpected trailing json")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func principalFromContext(ctx context.Context) Principal {
	if value := ctx.Value(principalContextKey{}); value != nil {
		if principal, ok := value.(Principal); ok {
			return principal
		}
	}
	return Principal{}
}

func (s *Server) tenantHasFeature(ctx context.Context, tenantID int64, feature string) bool {
	toggles, err := s.store.FeatureToggles().ListByTenantID(ctx, tenantID)
	if err != nil {
		return false
	}
	for _, t := range toggles {
		if t.FeatureName == feature && t.Enabled {
			return true
		}
	}
	return false
}

func (s *Server) getTenantLimit(ctx context.Context, tenantID int64, feature string, defaultVal int) int {
	toggles, err := s.store.FeatureToggles().ListByTenantID(ctx, tenantID)
	if err != nil {
		return defaultVal
	}
	for _, t := range toggles {
		if t.FeatureName == feature && t.Enabled && t.LimitValue != nil {
			return int(*t.LimitValue)
		}
	}
	return defaultVal
}

func canAccessTenant(user repository.User, tenantID int64) bool {
	if user.Role == repository.RoleAdmin {
		return true
	}
	return user.TenantID != nil && *user.TenantID == tenantID
}

func clientIP(r *http.Request) string {
	if xff := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]); xff != "" {
		return xff
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func ptr[T any](v T) *T {
	return &v
}

func IsNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
