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
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/go-webauthn/webauthn/protocol"
	webauthnlib "github.com/go-webauthn/webauthn/webauthn"
)

const (
	sessionCookieName       = "hostkit_session"
	csrfHeaderName          = "X-CSRF-Token"
	enrollmentSessionPrefix = "enroll."
	mfaSessionPrefix        = "mfa."
	mfaEnrollmentRequired   = "mfa_enrollment_required"
)

type Config struct {
	AgentClient     *agentclient.Client
	JobSecrets      *secretbox.Box
	SessionTTL      time.Duration
	CookieSecure    bool
	CookieDomain    string
	TOTPIssuer      string
	MaxBodyBytes    int64
	LockWindow      time.Duration
	MaxBadLogins    int
	DisableAdminMFA bool

	WebAuthnRPID        string
	WebAuthnOrigin      string
	WebAuthnDisplayName string
}

type Server struct {
	store      repository.Store
	cfg        Config
	dbPinger   DBPinger
	apiLimiter *auth.APIRateLimiter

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

var mysqlResourceSuffix = regexp.MustCompile(`^[a-z0-9_]+$`)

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
	switch os.Getenv("AUTH_REQUIRE_ADMIN_MFA") {
	case "0", "false":
		cfg.DisableAdminMFA = true
	}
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
		apiLimiter:             auth.NewAPIRateLimiter(100, 5.0), // 100 burst, 5 req/s refill
		limiter:                auth.NewLoginLimiter(cfg.MaxBadLogins, cfg.LockWindow),
		webauthn:               wa,
		registrationChallenges: map[int64]*webauthnlib.SessionData{},
		loginChallenges:        map[string]pendingPasskeyLogin{},
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.Handle("/api/auth/login", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleLogin)))
	mux.Handle("/api/auth/login/passkey/finish", s.withAuthBrowserOrigin(http.HandlerFunc(s.handlePasskeyLoginFinish)))
	mux.Handle("/api/auth/logout", s.withAuthBrowserOrigin(s.withAuth(s.withCSRF(http.HandlerFunc(s.handleLogout)))))
	mux.Handle("/api/me", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMe), repository.RoleAdmin, repository.RoleClient)))
	mux.Handle("/api/me/password", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMePassword), repository.RoleAdmin, repository.RoleClient))))
	mux.Handle("/api/me/sftp/password", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSFTPPassword), repository.RoleClient))))
	mux.Handle("/api/me/sftp/password-auth-toggle", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSFTPPasswordToggle), repository.RoleClient))))
	mux.Handle("/api/me/ssh-keys", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSSHKeys), repository.RoleClient))))
	mux.Handle("/api/me/ssh-keys/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSSHKeyByID), repository.RoleClient))))
	mux.Handle("/api/me/sites", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSites), repository.RoleClient))))
	mux.Handle("/api/me/sites/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSiteSubpath), repository.RoleClient))))
	mux.Handle("/api/me/domains/", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeDomainDNSStatus), repository.RoleClient)))
	mux.Handle("/api/me/email-forwarding-rules", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeEmailForwardingRules), repository.RoleClient))))
	mux.Handle("/api/me/audit-logs", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeAuditLogs), repository.RoleClient)))
	mux.Handle("/api/me/profile", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeProfile), repository.RoleAdmin, repository.RoleClient)))
	mux.Handle("/api/auth/mfa/passkeys", s.withAuth(s.withCSRF(http.HandlerFunc(s.handlePasskeyList))))
	mux.Handle("/api/auth/mfa/passkeys/", s.withAuth(s.withCSRF(http.HandlerFunc(s.handlePasskeyDelete))))
	mux.Handle("/api/me/sites/deploy", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeDeploySites), repository.RoleClient))))
	mux.Handle("/api/admin/domains/verification", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminDomainVerification), repository.RoleAdmin))))
	mux.Handle("/api/admin/ping", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminPing), repository.RoleAdmin)))
	mux.Handle("/api/admin/jobs", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminJobs), repository.RoleAdmin))))
	mux.Handle("/api/admin/jobs/", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminJobByID), repository.RoleAdmin)))
	mux.Handle("/api/admin/tenants", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminTenants), repository.RoleAdmin))))
	mux.Handle("/api/admin/tenants/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminTenantFeatures), repository.RoleAdmin))))
	mux.Handle("/api/admin/impersonation/start", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminImpersonationStart), repository.RoleAdmin))))
	mux.Handle("/api/admin/impersonation/stop", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminImpersonationStop), repository.RoleAdmin, repository.RoleClient))))
	mux.Handle("/api/admin/audit-logs", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminAuditLogs), repository.RoleAdmin)))
	mux.Handle("/api/admin/password-reset", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminPasswordReset), repository.RoleAdmin))))
	mux.Handle("/api/admin/tenants/status", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminTenantStatus), repository.RoleAdmin))))
	mux.HandleFunc("/api/auth/reset-password", s.handleResetPassword)
	mux.Handle("/api/auth/mfa/recovery-codes", s.withAuth(s.withCSRF(http.HandlerFunc(s.handleRecoveryCodes))))
	mux.Handle("/api/admin/mailcow/status", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminMailcowStatus), repository.RoleAdmin)))
	mux.Handle("/api/me/webhooks", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeWebhooks), repository.RoleClient))))
	mux.Handle("/api/me/resource-usage", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeResourceUsage), repository.RoleClient)))
	mux.Handle("/api/admin/backups", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminBackups), repository.RoleAdmin)))
	mux.Handle("/api/me/security-score", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeSecurityScore), repository.RoleAdmin, repository.RoleClient)))
	mux.Handle("/api/admin/security-report", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminSecurityReport), repository.RoleAdmin)))
	mux.Handle("/api/admin/dashboard", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminDashboard), repository.RoleAdmin)))
	mux.Handle("/api/admin/agents", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminAgents), repository.RoleAdmin))))
	mux.Handle("/api/admin/agents/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminAgentByID), repository.RoleAdmin))))
	mux.Handle("/api/admin/tenants/assign-agent", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminTenantAssignAgent), repository.RoleAdmin))))
	mux.Handle("/api/me/container-limits", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeContainerLimits), repository.RoleClient))))
	mux.Handle("/api/me/access-stats", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeAccessStats), repository.RoleClient))))
	mux.Handle("/api/me/databases", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeDatabases), repository.RoleClient))))
	mux.Handle("/api/me/database-users", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeDatabaseUsers), repository.RoleClient))))
	mux.Handle("/api/me/database-grants", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeDatabaseGrants), repository.RoleClient))))
	mux.Handle("/api/me/mailcow/domains", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeMailcowDomains), repository.RoleClient))))
	mux.Handle("/api/me/mailcow/mailboxes", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeMailcowMailboxes), repository.RoleClient))))
	mux.Handle("/api/tenants/", s.withAuth(http.HandlerFunc(s.handleTenantProfile)))
	mux.Handle("/api/auth/mfa/totp/enroll", s.withAuthBrowserOrigin(s.withAuth(s.withCSRF(http.HandlerFunc(s.handleTOTPEnroll)))))
	mux.Handle("/api/auth/mfa/totp/verify", s.withAuthBrowserOrigin(s.withAuth(s.withCSRF(http.HandlerFunc(s.handleTOTPVerify)))))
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
		Username     string `json:"username"`
		Password     string `json:"password"`
		TOTPCode     string `json:"totp_code"`
		RecoveryCode string `json:"recovery_code"`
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
	ok, needsRehash := auth.VerifyPassword(user.PasswordHash, req.Password)
	if !ok {
		s.limiter.RecordFailure(key, time.Now())
		_ = s.audit(ctx, &user, "auth.login", "user:"+user.Username, "denied", `{"reason":"bad_password"}`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}

	if needsRehash {
		hash, err := auth.HashPassword(req.Password)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash password failed"})
			return
		}
		updated, err := s.store.Users().UpdatePasswordHash(ctx, user.ID, user.PasswordHash, hash)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update password hash failed"})
			return
		}
		if !updated {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "password changed, retry login"})
			return
		}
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
		if user.Role == repository.RoleAdmin && !s.cfg.DisableAdminMFA {
			s.createSessionAndRespond(w, r, user, enrollmentSessionPrefix, `{"mfa_enrollment_required":true}`)
		} else {
			s.createSessionAndRespond(w, r, user, "", `{"mfa":false}`)
		}
		s.limiter.RecordSuccess(key)
		return
	}

	if totpEnabled && strings.TrimSpace(req.TOTPCode) != "" && hasValidTOTP(factors, req.TOTPCode) {
		s.createSessionAndRespond(w, r, user, mfaSessionPrefix, `{"mfa":"totp"}`)
		s.limiter.RecordSuccess(key)
		return
	}

	// Recovery code fallback for MFA
	if (totpEnabled || passkeyEnabled) && strings.TrimSpace(req.RecoveryCode) != "" {
		codes, err := s.store.RecoveryCodes().ListUnusedByUserID(ctx, user.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load recovery codes failed"})
			return
		}
		for _, rc := range codes {
			if ok, _ := auth.VerifyPassword(rc.CodeHash, req.RecoveryCode); ok {
				if err := s.store.RecoveryCodes().MarkUsed(ctx, rc.ID); err != nil {
					if errors.Is(err, sql.ErrNoRows) {
						continue
					}
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "consume recovery code failed"})
					return
				}
				s.createSessionAndRespond(w, r, user, mfaSessionPrefix, `{"mfa":"recovery_code"}`)
				s.limiter.RecordSuccess(key)
				return
			}
		}
		s.limiter.RecordFailure(key, time.Now())
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid recovery code"})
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
		"methods":      []string{"totp", "recovery_code"},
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

	s.createSessionAndRespond(w, r, user, mfaSessionPrefix, `{"mfa":"passkey"}`)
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
	if len(strings.TrimSpace(req.NewPassword)) < 12 || strings.ContainsAny(req.NewPassword, "\r\n\x00") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "SFTP password must have at least 12 characters and contain no line breaks or NUL characters"})
		return
	}

	tenant, err := s.store.Tenants().ByID(r.Context(), *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant failed"})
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
		"password":          req.NewPassword,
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
		// Enforce site limit
		existingSites, err := s.store.Sites().ListByTenantID(r.Context(), *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load sites failed"})
			return
		}
		maxSites := min(256, s.getTenantLimit(r.Context(), *p.User.TenantID, "max_sites", 10))
		if len(existingSites) >= maxSites {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": fmt.Sprintf("site limit reached (%d)", maxSites)})
			return
		}
		var req struct {
			Name string `json:"name"`
			Path string `json:"path"`
			siteRuntimeInput
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		name := strings.TrimSpace(req.Name)
		if !validSiteName(name) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid site name"})
			return
		}
		if err := req.siteRuntimeInput.validate(); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if s.cfg.AgentClient != nil {
			usage, err := s.measureTenantUsage(r.Context(), *p.User.TenantID)
			if err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "tenant disk usage unavailable"})
				return
			}
			if usage.DiskBytes >= usage.DiskLimitBytes {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant disk limit reached"})
				return
			}
		}
		item, err := s.store.Sites().Create(r.Context(), repository.Site{
			TenantID:       *p.User.TenantID,
			Name:           name,
			Runtime:        req.Runtime,
			RuntimeVersion: req.Version,
			Path:           strings.TrimSpace(req.Path),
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
		// Enforce domain limit per tenant
		allDomains, collectErr := repository.ActiveTenantDomains(r.Context(), s.store, *p.User.TenantID)
		if collectErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "count domains failed"})
			return
		}
		maxDomains := s.getTenantLimit(r.Context(), *p.User.TenantID, "max_domains", 20)
		if len(allDomains) >= maxDomains {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": fmt.Sprintf("domain limit reached (%d)", maxDomains)})
			return
		}
		var req struct {
			Hostname string `json:"hostname"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		hostname, err := normalizeHostname(req.Hostname)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
			"items":        items,
			"dns_guidance": emailDNSGuidance(),
			"warning_only": true,
			"integration":  "mailcow",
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
			Source:      normalizeForwardSource(req.Source),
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
		if req.Source != "" {
			if err := validateForwardSource(req.Source); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			item.Source = normalizeForwardSource(req.Source)
		}
		if req.Destination != "" {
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
		for i := range items {
			items[i] = jobs.RedactJob(items[i])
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
		if req.TenantID == nil || *req.TenantID <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a positive tenant_id is required"})
			return
		}
		if req.Action == "set_tenant_suspension" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use the tenant status endpoint"})
			return
		}
		if len(req.Input) == 0 {
			req.Input = json.RawMessage(`{}`)
		}
		payloadAny := map[string]any{}
		decoder := json.NewDecoder(bytes.NewReader(req.Input))
		decoder.UseNumber()
		if err := decoder.Decode(&payloadAny); err != nil || payloadAny == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "input must be a JSON object"})
			return
		}
		if req.Action == "mailcow_delete_domain" {
			name, _ := payloadAny["domain"].(string)
			domain, err := s.store.MailcowDomains().ByDomainName(r.Context(), name)
			if err != nil || domain.TenantID != *req.TenantID {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "mailcow domain does not belong to job tenant"})
				return
			}
		}
		item, err := s.enqueueAgentActionJob(r.Context(), p.User, req.Action, req.TenantID, payloadAny, req.MaxAttempts)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create job failed"})
			return
		}
		metadata, _ := json.Marshal(map[string]string{"action": req.Action})
		_ = s.audit(r.Context(), &p.User, "jobs.create", fmt.Sprintf("job:%d", item.ID), "success", string(metadata))
		writeJSON(w, http.StatusAccepted, jobs.RedactJob(item))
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
	writeJSON(w, http.StatusOK, jobs.RedactJob(item))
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
			LinuxUser  string `json:"linux_user"` // Legacy input, ignored.
			Password   string `json:"password"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		clientName := strings.TrimSpace(req.ClientName)
		password := strings.TrimSpace(req.Password)
		if clientName == "" || password == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client_name and password are required"})
			return
		}
		if len(password) < 8 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 8 characters"})
			return
		}

		tenant, err := s.store.Tenants().Create(r.Context(), repository.Tenant{
			ClientName: clientName,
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
			"tenant_linux_user": tenant.SystemID,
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
		diskChanged, containerChanged := false, false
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
			switch name {
			case "max_disk_mb":
				diskChanged = true
			case "max_cpu_cores", "max_memory_mb", "max_pids":
				containerChanged = true
			}
		}
		_ = s.audit(r.Context(), &p.User, "admin.features.update", fmt.Sprintf("tenant:%d", tenantID), "success", fmt.Sprintf(`{"count":%d}`, len(req.Features)))
		response := map[string]any{"features": results}
		for _, change := range []struct {
			changed     bool
			key, action string
		}{
			{diskChanged, "quota_job_id", "set_disk_quota"},
			{containerChanged, "container_limits_job_id", "set_container_limits"},
		} {
			if !change.changed {
				continue
			}
			job, err := s.enqueueAgentActionJob(r.Context(), p.User, change.action, &tenantID, map[string]any{})
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "limits saved but reconciliation job could not be queued"})
				return
			}
			response[change.key] = job.ID
		}
		writeJSON(w, http.StatusOK, response)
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

// --- P0: Client password change ---

func (s *Server) handleMeProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	factors, _ := s.store.AuthFactors().ListByUserID(r.Context(), p.User.ID)
	totpEnabled, passkeyEnabled := enabledMethods(factors)
	recoveryCodes, _ := s.store.RecoveryCodes().ListUnusedByUserID(r.Context(), p.User.ID)

	secScore, _ := s.computeSecurityScore(r.Context(), p.User)
	profile := map[string]any{
		"id":                       p.User.ID,
		"username":                 p.User.Username,
		"role":                     p.User.Role,
		"tenant_id":                p.User.TenantID,
		"status":                   p.User.Status,
		"totp_enabled":             totpEnabled,
		"passkey_enabled":          passkeyEnabled,
		"recovery_codes_remaining": len(recoveryCodes),
		"impersonating":            p.Session.Impersonate,
		"security_score":           secScore,
		"security_grade":           securityGrade(secScore),
	}
	if p.User.TenantID != nil {
		tenant, err := s.store.Tenants().ByID(r.Context(), *p.User.TenantID)
		if err == nil {
			profile["tenant_name"] = tenant.ClientName
			profile["tenant_status"] = tenant.Status
		}
	}
	writeJSON(w, http.StatusOK, profile)
}

func (s *Server) handleMeAuditLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err == nil && parsed > 0 && parsed <= 200 {
			limit = parsed
		}
	}
	// Fetch recent logs and filter to this user's actions
	all, err := s.store.AuditLogs().ListRecent(r.Context(), 500)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load audit logs failed"})
		return
	}
	var filtered []repository.AuditLog
	for _, entry := range all {
		if entry.ActorID == p.User.ID {
			filtered = append(filtered, entry)
			if len(filtered) >= limit {
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit_logs": filtered})
}

func (s *Server) handlePasskeyList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	factors, err := s.store.AuthFactors().ListByUserID(r.Context(), p.User.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load auth factors failed"})
		return
	}
	var passkeys []map[string]any
	for _, f := range factors {
		if f.Type == "webauthn" {
			passkeys = append(passkeys, map[string]any{
				"id":         f.ID,
				"enabled":    f.Enabled,
				"created_at": f.CreatedAt,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"passkeys": passkeys})
}

func (s *Server) handlePasskeyDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	raw := strings.TrimPrefix(r.URL.Path, "/api/auth/mfa/passkeys/")
	factorID, err := strconv.ParseInt(strings.Trim(raw, "/"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid passkey id"})
		return
	}
	factor, err := s.store.AuthFactors().ByID(r.Context(), factorID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "passkey not found"})
		return
	}
	if factor.UserID != p.User.ID || factor.Type != "webauthn" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	if err := s.store.AuthFactors().SetEnabled(r.Context(), factorID, false); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "revoke passkey failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "auth.mfa.passkey.revoke", fmt.Sprintf("factor:%d", factorID), "success", "{}")
	writeJSON(w, http.StatusOK, map[string]string{"status": "passkey_revoked"})
}

func (s *Server) handleMePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(req.NewPassword) < 8 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "new password must be at least 8 characters"})
		return
	}
	if ok, _ := auth.VerifyPassword(p.User.PasswordHash, req.CurrentPassword); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "current password is incorrect"})
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash password failed"})
		return
	}
	updated, err := s.store.Users().UpdatePasswordHash(r.Context(), p.User.ID, p.User.PasswordHash, hash)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update password failed"})
		return
	}
	if !updated {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "password changed, retry"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "me.password.change", "user:"+p.User.Username, "success", "{}")
	writeJSON(w, http.StatusOK, map[string]string{"status": "password_changed"})
}

// --- P0: Admin password reset (generates a one-time token) ---

func (s *Server) handleAdminPasswordReset(w http.ResponseWriter, r *http.Request) {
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
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
		return
	}
	token, err := auth.NewToken(32)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "generate token failed"})
		return
	}
	resetToken, err := s.store.PasswordResetTokens().Create(r.Context(), repository.PasswordResetToken{
		UserID:    target.ID,
		Token:     token,
		ExpiresAt: time.Now().UTC().Add(1 * time.Hour),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create reset token failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "admin.password_reset.create", fmt.Sprintf("user:%d", target.ID), "success", fmt.Sprintf(`{"token_id":%d}`, resetToken.ID))
	writeJSON(w, http.StatusOK, map[string]any{
		"reset_token": token,
		"expires_at":  resetToken.ExpiresAt,
		"target_user": target.Username,
	})
}

// --- P0: Public password reset endpoint (consumes token) ---

func (s *Server) handleResetPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	// Rate limit password reset attempts by IP
	resetKey := "reset|" + clientIP(r)
	if !s.apiLimiter.Allow(resetKey, time.Now()) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many attempts, try again later"})
		return
	}
	var req struct {
		Token       string `json:"token"`
		NewPassword string `json:"new_password"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(req.NewPassword) < 8 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 8 characters"})
		return
	}
	resetToken, err := s.store.PasswordResetTokens().ByToken(r.Context(), req.Token)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired reset token"})
		return
	}
	if resetToken.Used || resetToken.ExpiresAt.Before(time.Now().UTC()) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired reset token"})
		return
	}
	user, err := s.store.Users().ByID(r.Context(), resetToken.UserID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load user failed"})
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash password failed"})
		return
	}
	user.PasswordHash = hash
	if _, err := s.store.Users().Update(r.Context(), user); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update password failed"})
		return
	}
	_ = s.store.PasswordResetTokens().MarkUsed(r.Context(), resetToken.ID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "password_reset"})
}

// --- P0: Tenant suspension ---

func (s *Server) handleAdminTenantStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	var req struct {
		TenantID int64  `json:"tenant_id"`
		Status   string `json:"status"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	validStatuses := map[string]bool{"active": true, "suspended": true, "provisioning": true}
	if !validStatuses[req.Status] {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "status must be active, suspended, or provisioning"})
		return
	}
	tenant, err := s.store.Tenants().ByID(r.Context(), req.TenantID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
		return
	}
	job, err := s.enqueueAgentActionJob(r.Context(), p.User, "set_tenant_suspension", &tenant.ID, map[string]any{"status": req.Status})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue tenant status failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "admin.tenant.status", fmt.Sprintf("tenant:%d", tenant.ID), "queued", fmt.Sprintf(`{"status":"%s","job_id":%d}`, req.Status, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{"tenant": tenant, "job_id": job.ID})

}

// --- P0: Recovery codes ---

func (s *Server) handleRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	switch r.Method {
	case http.MethodPost:
		// Generate new recovery codes
		var codes []string
		var hashes []string
		for i := 0; i < 8; i++ {
			code, err := auth.NewToken(6) // ~8 char base64url codes
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "generate code failed"})
				return
			}
			codes = append(codes, code)
			h, err := auth.HashPassword(code)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash recovery code failed"})
				return
			}
			hashes = append(hashes, h)
		}
		if err := s.store.RecoveryCodes().CreateBatch(r.Context(), p.User.ID, hashes); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save recovery codes failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "auth.mfa.recovery_codes.generate", "user:"+p.User.Username, "success", "{}")
		writeJSON(w, http.StatusOK, map[string]any{
			"codes":   codes,
			"warning": "Save these codes securely. They will not be shown again.",
		})
	case http.MethodGet:
		// Show count of remaining codes (not the codes themselves)
		remaining, err := s.store.RecoveryCodes().ListUnusedByUserID(r.Context(), p.User.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load recovery codes failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"remaining_count": len(remaining)})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// --- Agent Management ---

func (s *Server) handleAdminAgents(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		agents, err := s.store.Agents().List(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list agents failed"})
			return
		}
		// Mask tokens in response
		var safe []map[string]any
		for _, a := range agents {
			safe = append(safe, map[string]any{
				"id": a.ID, "name": a.Name, "url": a.URL, "status": a.Status,
				"last_seen_at": a.LastSeenAt, "created_at": a.CreatedAt,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"agents": safe})
	case http.MethodPost:
		p := principalFromContext(r.Context())
		var req struct {
			Name  string `json:"name"`
			URL   string `json:"url"`
			Token string `json:"token"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.URL) == "" || strings.TrimSpace(req.Token) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name, url, and token are required"})
			return
		}
		agent, err := s.store.Agents().Create(r.Context(), repository.Agent{
			Name: strings.TrimSpace(req.Name), URL: strings.TrimSpace(req.URL),
			Token: req.Token, Status: "active",
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create agent failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "admin.agent.create", fmt.Sprintf("agent:%d", agent.ID), "success", "{}")
		writeJSON(w, http.StatusCreated, map[string]any{"agent": map[string]any{
			"id": agent.ID, "name": agent.Name, "url": agent.URL, "status": agent.Status,
		}})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleAdminAgentByID(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimPrefix(r.URL.Path, "/api/admin/agents/")
	agentID, err := strconv.ParseInt(strings.Trim(raw, "/"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid agent id"})
		return
	}
	p := principalFromContext(r.Context())

	switch r.Method {
	case http.MethodGet:
		agent, err := s.store.Agents().ByID(r.Context(), agentID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id": agent.ID, "name": agent.Name, "url": agent.URL,
			"status": agent.Status, "last_seen_at": agent.LastSeenAt,
		})
	case http.MethodPatch:
		agent, err := s.store.Agents().ByID(r.Context(), agentID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent not found"})
			return
		}
		var req struct {
			Name   string `json:"name"`
			URL    string `json:"url"`
			Token  string `json:"token"`
			Status string `json:"status"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if req.Name != "" {
			agent.Name = req.Name
		}
		if req.URL != "" {
			agent.URL = req.URL
		}
		if req.Token != "" {
			agent.Token = req.Token
		}
		if req.Status != "" {
			agent.Status = req.Status
		}
		agent, err = s.store.Agents().Update(r.Context(), agent)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update agent failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "admin.agent.update", fmt.Sprintf("agent:%d", agent.ID), "success", "{}")
		writeJSON(w, http.StatusOK, map[string]any{
			"id": agent.ID, "name": agent.Name, "url": agent.URL, "status": agent.Status,
		})
	case http.MethodDelete:
		if err := s.store.Agents().DeleteByID(r.Context(), agentID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete agent failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "admin.agent.delete", fmt.Sprintf("agent:%d", agentID), "success", "{}")
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleAdminTenantAssignAgent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	var req struct {
		TenantID int64  `json:"tenant_id"`
		AgentID  *int64 `json:"agent_id"` // null = use default agent
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	tenant, err := s.store.Tenants().ByID(r.Context(), req.TenantID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
		return
	}
	if tenant.Status == "suspended" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "restore tenant services before changing the assigned agent"})
		return
	}
	// Validate agent exists if specified
	if req.AgentID != nil {
		agent, err := s.store.Agents().ByID(r.Context(), *req.AgentID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent not found"})
			return
		}
		if agent.Status != "active" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "agent is not active"})
			return
		}
	}
	tenant.AgentID = req.AgentID
	tenant, err = s.store.Tenants().Update(r.Context(), tenant)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update tenant failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "admin.tenant.assign_agent", fmt.Sprintf("tenant:%d", tenant.ID), "success",
		fmt.Sprintf(`{"agent_id":%v}`, req.AgentID))
	writeJSON(w, http.StatusOK, map[string]any{"tenant": tenant})
}

// --- Security Audit Report ---

type securityCheck struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
	Weight int    `json:"weight"`
}

func (s *Server) computeSecurityScore(ctx context.Context, user repository.User) (int, []securityCheck) {
	var checks []securityCheck

	// 1. MFA enabled (TOTP or passkey) — 25 points
	factors, _ := s.store.AuthFactors().ListByUserID(ctx, user.ID)
	totpOn, passkeyOn := enabledMethods(factors)
	mfaEnabled := totpOn || passkeyOn
	detail := "no MFA configured"
	if totpOn && passkeyOn {
		detail = "TOTP + passkey enabled"
	} else if totpOn {
		detail = "TOTP enabled"
	} else if passkeyOn {
		detail = "passkey enabled"
	}
	checks = append(checks, securityCheck{Name: "mfa_enabled", Pass: mfaEnabled, Detail: detail, Weight: 25})

	// 2. Recovery codes generated — 15 points
	codes, _ := s.store.RecoveryCodes().ListUnusedByUserID(ctx, user.ID)
	hasRecovery := len(codes) > 0
	recoveryDetail := fmt.Sprintf("%d codes remaining", len(codes))
	if !hasRecovery {
		recoveryDetail = "no recovery codes generated"
	}
	checks = append(checks, securityCheck{Name: "recovery_codes", Pass: hasRecovery, Detail: recoveryDetail, Weight: 15})

	// 3. SFTP key-only mode — 20 points (clients only)
	keyOnly := false
	keyOnlyDetail := "not applicable (admin)"
	if user.TenantID != nil {
		sftp, err := s.store.SFTPSettings().ByTenantID(ctx, *user.TenantID)
		if err == nil {
			if !sftp.PasswordAuthEnabled {
				keyOnly = true
				keyOnlyDetail = "password auth disabled (key-only)"
			} else {
				keyOnlyDetail = "password auth still enabled"
			}
		} else {
			keyOnlyDetail = "no SFTP settings configured"
		}
	}
	checks = append(checks, securityCheck{Name: "sftp_key_only", Pass: keyOnly, Detail: keyOnlyDetail, Weight: 20})

	// 4. SSH keys configured — 15 points (clients only)
	hasKeys := false
	keysDetail := "not applicable (admin)"
	if user.TenantID != nil {
		keys, _ := s.store.SSHKeys().ListByTenantID(ctx, *user.TenantID)
		hasKeys = len(keys) > 0
		keysDetail = fmt.Sprintf("%d SSH keys configured", len(keys))
		if !hasKeys {
			keysDetail = "no SSH keys configured"
		}
	}
	checks = append(checks, securityCheck{Name: "ssh_keys_configured", Pass: hasKeys, Detail: keysDetail, Weight: 15})

	// 5. Multiple MFA methods — 10 points
	multiMFA := totpOn && passkeyOn
	multiDetail := "single or no MFA method"
	if multiMFA {
		multiDetail = "both TOTP and passkey enabled"
	}
	checks = append(checks, securityCheck{Name: "multiple_mfa_methods", Pass: multiMFA, Detail: multiDetail, Weight: 10})

	// 6. Active account status — 15 points
	activeAccount := user.Status == "active"
	checks = append(checks, securityCheck{Name: "account_active", Pass: activeAccount, Detail: "status: " + user.Status, Weight: 15})

	// Calculate score
	var score int
	for _, c := range checks {
		if c.Pass {
			score += c.Weight
		}
	}
	return score, checks
}

func securityGrade(score int) string {
	switch {
	case score >= 90:
		return "A"
	case score >= 75:
		return "B"
	case score >= 55:
		return "C"
	case score >= 35:
		return "D"
	default:
		return "F"
	}
}

func (s *Server) handleMeSecurityScore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	score, checks := s.computeSecurityScore(r.Context(), p.User)
	writeJSON(w, http.StatusOK, map[string]any{
		"score":  score,
		"grade":  securityGrade(score),
		"max":    100,
		"checks": checks,
	})
}

func (s *Server) handleAdminSecurityReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	ctx := r.Context()
	tenants, err := s.store.Tenants().List(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list tenants failed"})
		return
	}

	type tenantScore struct {
		TenantID   int64  `json:"tenant_id"`
		ClientName string `json:"client_name"`
		Score      int    `json:"score"`
		Grade      string `json:"grade"`
		Status     string `json:"status"`
	}
	var report []tenantScore
	var totalScore, gradeA, gradeB, gradeC, gradeDorF int

	for _, t := range tenants {
		users, err := s.store.Users().ListByTenantID(ctx, t.ID)
		if err != nil || len(users) == 0 {
			continue
		}
		user := users[0] // Score the primary user for the tenant
		score, _ := s.computeSecurityScore(ctx, user)
		grade := securityGrade(score)
		totalScore += score
		switch grade {
		case "A":
			gradeA++
		case "B":
			gradeB++
		case "C":
			gradeC++
		default:
			gradeDorF++
		}
		report = append(report, tenantScore{
			TenantID: t.ID, ClientName: t.ClientName, Score: score, Grade: grade, Status: t.Status,
		})
	}

	avgScore := 0
	if len(report) > 0 {
		avgScore = totalScore / len(report)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"tenants": report,
		"summary": map[string]any{
			"total":     len(report),
			"avg_score": avgScore,
			"avg_grade": securityGrade(avgScore),
			"grade_a":   gradeA,
			"grade_b":   gradeB,
			"grade_c":   gradeC,
			"grade_d_f": gradeDorF,
		},
	})
}

// --- Admin Dashboard ---

func (s *Server) handleAdminDashboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	ctx := r.Context()

	// Tenant counts
	tenants, _ := s.store.Tenants().List(ctx)
	var active, suspended, provisioning int
	for _, t := range tenants {
		switch t.Status {
		case "active":
			active++
		case "suspended":
			suspended++
		case "provisioning":
			provisioning++
		}
	}

	// Job counts
	recentJobs, _ := s.store.Jobs().ListRecent(ctx, 200)
	jobCounts := map[string]int{"pending": 0, "running": 0, "succeeded": 0, "failed": 0}
	for _, j := range recentJobs {
		jobCounts[string(j.Status)]++
	}

	// Recent failed jobs (last 5)
	var recentFailed []map[string]any
	for _, j := range recentJobs {
		if j.Status == repository.JobFailed && len(recentFailed) < 5 {
			j = jobs.RedactJob(j)
			errMsg := ""
			if j.Error != nil {
				errMsg = *j.Error
			}
			recentFailed = append(recentFailed, map[string]any{
				"id": j.ID, "type": j.Type, "error": errMsg, "created_at": j.CreatedAt,
			})
		}
	}

	// System health
	dbOk := true
	if s.dbPinger != nil {
		if err := s.dbPinger.PingContext(ctx); err != nil {
			dbOk = false
		}
	}

	// Backup info
	backups, _ := s.store.BackupLogs().ListRecent(ctx, 1)
	var lastBackup any
	if len(backups) > 0 {
		lastBackup = map[string]any{
			"path": backups[0].Path, "size_bytes": backups[0].SizeBytes,
			"status": backups[0].Status, "created_at": backups[0].CreatedAt,
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"tenants": map[string]any{
			"total": len(tenants), "active": active, "suspended": suspended, "provisioning": provisioning,
		},
		"jobs": map[string]any{
			"pending": jobCounts["pending"], "running": jobCounts["running"],
			"succeeded": jobCounts["succeeded"], "failed": jobCounts["failed"],
			"recent_failed": recentFailed,
		},
		"health": map[string]any{
			"database": dbOk,
		},
		"last_backup": lastBackup,
		"security":    s.computeDashboardSecurity(ctx, tenants),
	})
}

func (s *Server) computeDashboardSecurity(ctx context.Context, tenants []repository.Tenant) map[string]any {
	var total, sum, gradeA, gradeDorF int
	for _, t := range tenants {
		users, err := s.store.Users().ListByTenantID(ctx, t.ID)
		if err != nil || len(users) == 0 {
			continue
		}
		user := users[0]
		score, _ := s.computeSecurityScore(ctx, user)
		sum += score
		total++
		g := securityGrade(score)
		if g == "A" {
			gradeA++
		}
		if g == "D" || g == "F" {
			gradeDorF++
		}
	}
	avg := 0
	if total > 0 {
		avg = sum / total
	}
	return map[string]any{
		"avg_score": avg, "avg_grade": securityGrade(avg),
		"tenants_grade_a": gradeA, "tenants_at_risk": gradeDorF,
	}
}

// --- Container Limits ---

func (s *Server) handleMeContainerLimits(w http.ResponseWriter, r *http.Request) {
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
		CPUCores float64 `json:"cpu_cores"`
		MemoryMB int     `json:"memory_mb"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// Enforce limits from feature toggles
	limits, err := repository.TenantResourceLimits(r.Context(), s.store, *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant limits failed"})
		return
	}
	maxCPU, maxMem := float64(limits.CPU), limits.MemoryMB
	if req.CPUCores <= 0 || req.CPUCores > maxCPU {
		req.CPUCores = maxCPU
	}
	if req.MemoryMB <= 0 || req.MemoryMB > maxMem {
		req.MemoryMB = maxMem
	}

	req.CPUCores = max(.01, req.CPUCores)
	req.MemoryMB = max(16, req.MemoryMB)

	tenant, err := s.store.Tenants().ByID(r.Context(), *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant failed"})
		return
	}
	job, err := s.enqueueAgentActionJob(r.Context(), p.User, "set_container_limits", p.User.TenantID, map[string]any{
		"tenant_linux_user": tenant.LinuxUser,
		"cpu_cores":         req.CPUCores,
		"memory_mb":         req.MemoryMB,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue job failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "me.container_limits.set", fmt.Sprintf("tenant:%d", tenant.ID), "success", fmt.Sprintf(`{"cpu":%.2f,"mem":%d,"job_id":%d}`, req.CPUCores, req.MemoryMB, job.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{
		"cpu_cores": req.CPUCores, "memory_mb": req.MemoryMB,
		"max_cpu": maxCPU, "max_memory_mb": maxMem, "job_id": job.ID,
	})
}

// --- Access Stats ---

func (s *Server) handleMeAccessStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	tenant, err := s.store.Tenants().ByID(r.Context(), *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant failed"})
		return
	}
	job, err := s.enqueueAgentActionJob(r.Context(), p.User, "collect_access_stats", p.User.TenantID, map[string]any{
		"tenant_linux_user": tenant.LinuxUser,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue job failed"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": job.ID, "note": "check job result for stats"})
}

// --- MySQL Database Management ---

func (s *Server) handleMeDatabases(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	if !s.tenantHasFeature(r.Context(), *p.User.TenantID, "mysql") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "mysql not enabled for this tenant"})
		return
	}
	tenant, err := s.store.Tenants().ByID(r.Context(), *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant failed"})
		return
	}
	prefix := tenant.SystemID + "_"

	switch r.Method {
	case http.MethodGet:
		items, err := s.store.ManagedDatabases().ListByTenantID(r.Context(), *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list databases failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"databases": items, "prefix": prefix})
	case http.MethodPost:
		var req struct {
			Name        string `json:"name"`
			SizeLimitMB int    `json:"size_limit_mb"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		name := strings.ToLower(strings.TrimSpace(req.Name))
		if !mysqlResourceSuffix.MatchString(name) || len(prefix)+len(name) > 64 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid database name suffix"})
			return
		}
		dbName := prefix + name
		if req.SizeLimitMB <= 0 {
			req.SizeLimitMB = 256
		}
		// Check limit
		existing, _ := s.store.ManagedDatabases().ListByTenantID(r.Context(), *p.User.TenantID)
		maxDBs := s.getTenantLimit(r.Context(), *p.User.TenantID, "max_databases", 5)
		if len(existing) >= maxDBs {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": fmt.Sprintf("database limit reached (%d)", maxDBs)})
			return
		}
		item, err := s.store.ManagedDatabases().Create(r.Context(), repository.ManagedDatabase{
			TenantID: *p.User.TenantID, DBName: dbName, SizeLimitMB: req.SizeLimitMB, Status: "active",
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create database record failed"})
			return
		}
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "mysql_create_database", p.User.TenantID, map[string]any{
			"db_name": dbName, "size_limit_mb": req.SizeLimitMB,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue job failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.database.create", fmt.Sprintf("db:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"database": item, "job_id": job.ID})
	case http.MethodDelete:
		rawID := strings.TrimSpace(r.URL.Query().Get("database_id"))
		dbID, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "database_id is required"})
			return
		}
		item, err := s.store.ManagedDatabases().ByID(r.Context(), dbID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "database not found"})
			return
		}
		if item.TenantID != *p.User.TenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		_ = s.store.ManagedDatabases().DeleteByID(r.Context(), dbID)
		job, _ := s.enqueueAgentActionJob(r.Context(), p.User, "mysql_drop_database", p.User.TenantID, map[string]any{"db_name": item.DBName})
		_ = s.audit(r.Context(), &p.User, "me.database.delete", fmt.Sprintf("db:%d", dbID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"deleted": dbID, "job_id": job.ID})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleMeDatabaseUsers(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	if !s.tenantHasFeature(r.Context(), *p.User.TenantID, "mysql") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "mysql not enabled for this tenant"})
		return
	}
	tenant, err := s.store.Tenants().ByID(r.Context(), *p.User.TenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant failed"})
		return
	}
	prefix := tenant.SystemID + "_"

	switch r.Method {
	case http.MethodGet:
		items, err := s.store.ManagedDatabaseUsers().ListByTenantID(r.Context(), *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list users failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"users": items, "prefix": prefix})
	case http.MethodPost:
		var req struct {
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		name := strings.ToLower(strings.TrimSpace(req.Name))
		if !mysqlResourceSuffix.MatchString(name) || len(prefix)+len(name) > 32 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid database user name suffix"})
			return
		}
		if len(req.Password) < 8 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password must be at least 8 characters"})
			return
		}
		username := prefix + name
		item, err := s.store.ManagedDatabaseUsers().Create(r.Context(), repository.ManagedDatabaseUser{
			TenantID: *p.User.TenantID, Username: username, Status: "active",
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create user record failed"})
			return
		}
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "mysql_create_user", p.User.TenantID, map[string]any{
			"username": username, "password": req.Password,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue job failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.database_user.create", fmt.Sprintf("dbuser:%d", item.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"user": item, "job_id": job.ID})
	case http.MethodDelete:
		rawID := strings.TrimSpace(r.URL.Query().Get("user_id"))
		userID, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "user_id is required"})
			return
		}
		item, err := s.store.ManagedDatabaseUsers().ByID(r.Context(), userID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
			return
		}
		if item.TenantID != *p.User.TenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		_ = s.store.ManagedDatabaseUsers().DeleteByID(r.Context(), userID)
		job, _ := s.enqueueAgentActionJob(r.Context(), p.User, "mysql_drop_user", p.User.TenantID, map[string]any{"username": item.Username})
		_ = s.audit(r.Context(), &p.User, "me.database_user.delete", fmt.Sprintf("dbuser:%d", userID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"deleted": userID, "job_id": job.ID})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleMeDatabaseGrants(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	if !s.tenantHasFeature(r.Context(), *p.User.TenantID, "mysql") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "mysql not enabled for this tenant"})
		return
	}
	switch r.Method {
	case http.MethodPost:
		var req struct {
			DatabaseID int64  `json:"database_id"`
			UserID     int64  `json:"user_id"`
			Privilege  string `json:"privilege"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		// Verify ownership
		dbItem, err := s.store.ManagedDatabases().ByID(r.Context(), req.DatabaseID)
		if err != nil || dbItem.TenantID != *p.User.TenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "database not found or forbidden"})
			return
		}
		userItem, err := s.store.ManagedDatabaseUsers().ByID(r.Context(), req.UserID)
		if err != nil || userItem.TenantID != *p.User.TenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "user not found or forbidden"})
			return
		}
		priv := strings.ToUpper(strings.TrimSpace(req.Privilege))
		if priv == "" {
			priv = "ALL"
		}
		grant, err := s.store.ManagedDatabaseGrants().Create(r.Context(), repository.ManagedDatabaseGrant{
			DatabaseID: req.DatabaseID, UserID: req.UserID, Privilege: priv,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create grant failed"})
			return
		}
		job, _ := s.enqueueAgentActionJob(r.Context(), p.User, "mysql_grant", p.User.TenantID, map[string]any{
			"db_name": dbItem.DBName, "username": userItem.Username, "privilege": priv,
		})
		_ = s.audit(r.Context(), &p.User, "me.database_grant.create", fmt.Sprintf("grant:%d", grant.ID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"grant": grant, "job_id": job.ID})
	case http.MethodDelete:
		rawID := strings.TrimSpace(r.URL.Query().Get("grant_id"))
		grantID, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "grant_id is required"})
			return
		}
		// Look up grant and verify ownership via database
		var found *repository.ManagedDatabaseGrant
		var grants []repository.ManagedDatabaseGrant
		allDBs, _ := s.store.ManagedDatabases().ListByTenantID(r.Context(), *p.User.TenantID)
		for _, db := range allDBs {
			grants, _ = s.store.ManagedDatabaseGrants().ListByDatabaseID(r.Context(), db.ID)
			for _, g := range grants {
				if g.ID == grantID {
					found = &g
					break
				}
			}
			if found != nil {
				break
			}
		}
		if found == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "grant not found"})
			return
		}
		dbItem, dbErr := s.store.ManagedDatabases().ByID(r.Context(), found.DatabaseID)
		if dbErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load database failed"})
			return
		}
		userItem, userErr := s.store.ManagedDatabaseUsers().ByID(r.Context(), found.UserID)
		if userErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load user failed"})
			return
		}
		_ = s.store.ManagedDatabaseGrants().DeleteByID(r.Context(), grantID)
		job, _ := s.enqueueAgentActionJob(r.Context(), p.User, "mysql_revoke", p.User.TenantID, map[string]any{
			"db_name": dbItem.DBName, "username": userItem.Username, "privilege": found.Privilege,
		})
		_ = s.audit(r.Context(), &p.User, "me.database_grant.delete", fmt.Sprintf("grant:%d", grantID), "success", fmt.Sprintf(`{"job_id":%d}`, job.ID))
		writeJSON(w, http.StatusAccepted, map[string]any{"deleted": grantID, "job_id": job.ID})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// --- P2: Webhooks ---

func (s *Server) handleMeWebhooks(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		items, err := s.store.Webhooks().ListByTenantID(r.Context(), *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list webhooks failed"})
			return
		}
		// Mask secrets in response
		var safe []map[string]any
		for _, wh := range items {
			safe = append(safe, map[string]any{
				"id":         wh.ID,
				"url":        wh.URL,
				"events":     wh.Events,
				"active":     wh.Active,
				"created_at": wh.CreatedAt,
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"webhooks": safe})
	case http.MethodPost:
		var req struct {
			URL    string `json:"url"`
			Events string `json:"events"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if strings.TrimSpace(req.URL) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "url is required"})
			return
		}
		if strings.TrimSpace(req.Events) == "" {
			req.Events = "job.succeeded,job.failed"
		}
		secret, _ := auth.NewToken(24)
		item, err := s.store.Webhooks().Create(r.Context(), repository.Webhook{
			TenantID: *p.User.TenantID,
			URL:      strings.TrimSpace(req.URL),
			Events:   req.Events,
			Secret:   secret,
			Active:   true,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create webhook failed"})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.webhooks.create", fmt.Sprintf("webhook:%d", item.ID), "success", "{}")
		writeJSON(w, http.StatusCreated, map[string]any{
			"webhook": item,
			"note":    "Save the secret — it won't be shown again.",
		})
	case http.MethodDelete:
		rawID := strings.TrimSpace(r.URL.Query().Get("webhook_id"))
		whID, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "webhook_id is required"})
			return
		}
		wh, err := s.store.Webhooks().ByID(r.Context(), whID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "webhook not found"})
			return
		}
		if wh.TenantID != *p.User.TenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		_ = s.store.Webhooks().DeleteByID(r.Context(), whID)
		_ = s.audit(r.Context(), &p.User, "me.webhooks.delete", fmt.Sprintf("webhook:%d", whID), "success", "{}")
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// --- P2: Resource usage ---

func (s *Server) handleMeResourceUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	var usage repository.ResourceUsage
	var err error
	if s.cfg.AgentClient != nil {
		usage, err = s.measureTenantUsage(r.Context(), *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "tenant disk usage unavailable"})
			return
		}
	} else {
		usage, err = s.store.ResourceUsages().LatestByTenantID(r.Context(), *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"usage": nil, "message": "no usage data collected yet"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"usage": map[string]any{
			"disk_bytes":       usage.DiskBytes,
			"disk_mb":          usage.DiskBytes / (1024 * 1024),
			"disk_limit_bytes": usage.DiskLimitBytes,
			"over_quota":       usage.DiskLimitBytes > 0 && usage.DiskBytes >= usage.DiskLimitBytes,
			"container_count":  usage.ContainerCount,
			"measured_at":      usage.MeasuredAt,
		},
	})
}

// --- P2: Admin backups ---

func (s *Server) handleAdminBackups(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	logs, err := s.store.BackupLogs().ListRecent(r.Context(), 20)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list backups failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": logs})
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
		domainName, err := normalizeHostname(req.DomainName)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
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
		if localPart == "" || strings.ContainsAny(req.LocalPart, "@\r\n") || req.Password == "" || req.MailcowDomainID == 0 {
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
		mcDomain, err := s.store.MailcowDomains().ByID(r.Context(), item.MailcowDomainID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load domain failed"})
			return
		}
		if mcDomain.TenantID != *tenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		item, err = s.store.MailcowMailboxes().Update(r.Context(), item)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update mailbox failed"})
			return
		}
		mailboxAddr := item.LocalPart + "@" + mcDomain.DomainName
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "mailcow_edit_mailbox", tenantID, map[string]any{
			"mailbox":  mailboxAddr,
			"domain":   mcDomain.DomainName,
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
		if mcDomain.TenantID != *tenantID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		if err := s.store.MailcowMailboxes().DeleteByID(r.Context(), mailboxID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete mailbox failed"})
			return
		}
		mailboxAddr := item.LocalPart + "@" + mcDomain.DomainName
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "mailcow_delete_mailbox", tenantID, map[string]any{
			"mailbox": mailboxAddr,
			"domain":  mcDomain.DomainName,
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
	if strings.HasPrefix(p.Session.TokenID, enrollmentSessionPrefix) {
		enabled, err := s.store.AuthFactors().EnableFirstTOTP(r.Context(), p.User.ID, factor.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update factor"})
			return
		}
		if !enabled {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "MFA already enrolled, sign in again"})
			return
		}
		s.clearSessionCookie(w)
	} else if err := s.store.AuthFactors().SetEnabled(r.Context(), factor.ID, true); err != nil {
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

// The frontend can be served on a different origin from the auth API.
func (s *Server) withAuthBrowserOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		w.Header().Set("Cache-Control", "no-store")
		if r.Header.Get("Origin") == s.cfg.WebAuthnOrigin {
			w.Header().Set("Access-Control-Allow-Origin", s.cfg.WebAuthnOrigin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") == http.MethodPost {
				w.Header().Set("Access-Control-Allow-Methods", http.MethodPost)
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, "+csrfHeaderName)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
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
		if strings.HasPrefix(session.TokenID, enrollmentSessionPrefix) {
			switch r.URL.Path {
			case "/api/auth/mfa/totp/enroll", "/api/auth/mfa/totp/verify", "/api/auth/logout":
			default:
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "MFA enrollment required", "code": mfaEnrollmentRequired})
				return
			}
		} else if user.Role == repository.RoleAdmin && !s.cfg.DisableAdminMFA && !strings.HasPrefix(session.TokenID, mfaSessionPrefix) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in again to complete MFA"})
			return
		}
		// Block suspended tenants
		if user.TenantID != nil && user.Role == repository.RoleClient {
			tenant, tErr := s.store.Tenants().ByID(r.Context(), *user.TenantID)
			if tErr == nil && tenant.Status == "suspended" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "account suspended"})
				return
			}
		}
		// Per-tenant API rate limiting
		rateLimitKey := fmt.Sprintf("user:%d", user.ID)
		if user.TenantID != nil {
			rateLimitKey = fmt.Sprintf("tenant:%d", *user.TenantID)
		}
		if !s.apiLimiter.Allow(rateLimitKey, time.Now()) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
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
	if err != nil {
		slog.Error("audit log write failed", "action", action, "target", target, "error", err)
	}
	return err
}

func (s *Server) createSessionAndRespond(w http.ResponseWriter, r *http.Request, user repository.User, tokenPrefix, auditMetadata string) {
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

	// Persist the authentication state as part of the opaque token ID.
	sessionToken = tokenPrefix + sessionToken
	ttl := s.cfg.SessionTTL
	if tokenPrefix == enrollmentSessionPrefix {
		ttl = min(ttl, 10*time.Minute)
	}

	session := repository.Session{
		UserID:      user.ID,
		TokenID:     sessionToken,
		CSRFToken:   csrfToken,
		ExpiresAt:   time.Now().UTC().Add(ttl),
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
	if tokenPrefix == enrollmentSessionPrefix {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "MFA enrollment required", "code": mfaEnrollmentRequired, "csrf_token": csrfToken,
		})
		return
	}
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
	payload := jobs.JobPayload{Action: action, Input: inputRaw}
	if err := payload.SealSecrets(s.cfg.JobSecrets, tenantID); err != nil {
		return repository.Job{}, err
	}
	// Both callers verify ownership before queueing a domain deletion. The row
	// can be gone by the time the job runs, so keep the assertion with the job.
	if action == "mailcow_delete_domain" {
		payload.MailDomainToDelete, _ = input["domain"].(string)
	}
	payloadRaw, err := json.Marshal(payload)
	if err != nil {
		return repository.Job{}, err
	}
	retries := 3
	if len(maxAttempts) > 0 && maxAttempts[0] > 0 {
		retries = maxAttempts[0]
	}
	return s.store.Jobs().Create(ctx, repository.Job{
		Type:        "agent_action",
		Attempts:    0,
		MaxAttempts: retries,
		ActorID:     user.ID,
		TenantID:    tenantID,
		Payload:     string(payloadRaw),
		Status:      repository.JobPending,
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
	job, err := s.enqueueAgentActionJob(ctx, user, "update_domain_routing", &tenantID, map[string]any{})
	if err != nil {
		return 0, "", err
	}
	return job.ID, job.Status, nil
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
	return s.enqueueMailcowAliasSync(ctx, user, tenantID)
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
		if idx := strings.LastIndex(rule.Source, "@"); idx >= 0 {
			domain = strings.ToLower(rule.Source[idx+1:])
		}
		if domain == "" {
			continue
		}
		domainAliases[domain] = append(domainAliases[domain], aliasEntry{
			Source:      normalizeForwardSource(rule.Source),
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

func normalizeForwardSource(value string) string {
	at := strings.LastIndexByte(value, '@')
	return value[:at+1] + strings.ToLower(value[at+1:])
}

func validateForwardSource(value string) error {
	return validateForwardAddress(value, true)
}

func validateForwardAddress(value string, allowCatchAll bool) error {
	at := strings.LastIndexByte(value, '@')
	if at < 0 || strings.ContainsFunc(value, unicode.IsControl) {
		return errors.New("invalid forwarding email address")
	}
	if _, err := normalizeHostname(value[at+1:]); err != nil {
		return err
	}
	if allowCatchAll && at == 0 {
		return nil
	}
	if _, err := mail.ParseAddress(value); err != nil {
		return errors.New("invalid forwarding email address")
	}
	return nil
}

func validateForwardDestination(value string) error {
	if strings.ContainsFunc(value, unicode.IsControl) {
		return errors.New("destination contains invalid control characters")
	}
	// Spaces after the comma are list separators, not part of a hostname.
	for _, part := range strings.Split(value, ",") {
		if err := validateForwardAddress(strings.TrimLeft(part, " "), false); err != nil {
			return err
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
