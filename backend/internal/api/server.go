package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/mailconfig"
	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/oidc"
	"github.com/emanuele/hostkit/backend/internal/placement"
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
	Notifications           *notify.Service
	APIKeys                 apikeys.Config
	PostgresCleanupMaxOpens int
	PostgresCleanupPeriod   time.Duration
	Stripe                  *billing.Stripe
	PaymentGateway          *billing.Gateway
	OIDC                    *oidc.Client
	TrustedProxyCIDRs       string
	BackupsEnabled          bool
	BillingDeliveryEnabled  bool
	AgentClient             *agentclient.Client
	JobSecrets              *secretbox.Box
	SessionTTL              time.Duration
	DomainProofGrace        time.Duration
	CookieSecure            bool
	CookieDomain            string
	TOTPIssuer              string
	MaxBodyBytes            int64
	LockWindow              time.Duration
	MaxBadLogins            int
	DisableAdminMFA         bool

	WebAuthnRPID        string
	WebAuthnOrigin      string
	WebAuthnDisplayName string
}

type Server struct {
	forgotIP         *auth.APIRateLimiter
	forgotRequests   chan string
	keyLimiter       *auth.APIRateLimiter
	keyRejectedAudit *auth.APIRateLimiter
	keyStepUp        *auth.APIRateLimiter
	keyStepUpIP      *auth.APIRateLimiter
	cleanupWorker    *jobs.Worker
	trustedProxies   []netip.Prefix
	store            repository.Store
	cfg              Config
	dbPinger         DBPinger
	domainDNS        domainDNS
	apiLimiter       *auth.APIRateLimiter
	siteLogLimiter   *auth.APIRateLimiter
	mailHealth       atomic.Pointer[mailHealth]
	readiness        readinessConfig
	operations       *operationsMonitor
	monitorDiskPath  string

	limiter            *auth.LoginLimiter
	ipLimiter          *auth.LoginLimiter
	authRequestLimiter *auth.APIRateLimiter
	webauthn           *webauthnlib.WebAuthn

	v1WaitMu    sync.Mutex
	v1WaitCount int
	v1Waiters   map[int64]int

	challengeMu            sync.Mutex
	registrationChallenges map[string]pendingPasskeyLogin
	loginChallenges        map[string]pendingPasskeyLogin

	runtimeMu       sync.RWMutex
	runtimeSettings map[string]string
	envLocked       map[string]bool
	setupLimiter    *auth.APIRateLimiter
	signupLimiter   *auth.APIRateLimiter
}

type pendingPasskeyLogin struct {
	OIDCSession     string
	AccountKey      string
	PasswordVersion string
	IP              string
	UserID          int64
	SessionData     *webauthnlib.SessionData
	ExpiresAt       time.Time
}

type Principal struct {
	APIKey         *repository.APIKey
	User           repository.User
	Session        repository.Session
	ResellerID     string
	ResellerStatus string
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
	if cfg.APIKeys.MaxRate == 0 {
		cfg.APIKeys.MaxRate = apikeys.DefaultRate
	}
	if cfg.APIKeys.MaxActive == 0 {
		cfg.APIKeys.MaxActive = 20
	}
	switch os.Getenv("AUTH_REQUIRE_ADMIN_MFA") {
	case "0", "false":
		cfg.DisableAdminMFA = true
	}
	if cfg.DomainProofGrace <= 0 {
		cfg.DomainProofGrace = 7 * 24 * time.Hour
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
		// Password or OIDC is the first factor. Prefer local verification while
		// allowing presence-only hardware keys as the possession factor.
		AuthenticatorSelection: protocol.AuthenticatorSelection{UserVerification: protocol.VerificationPreferred},
		RPDisplayName:          cfg.WebAuthnDisplayName,
		RPID:                   cfg.WebAuthnRPID,
		RPOrigins:              []string{cfg.WebAuthnOrigin},
	})
	if err != nil {
		panic(fmt.Errorf("webauthn config: %w", err))
	}

	if cfg.PostgresCleanupMaxOpens == 0 {
		cfg.PostgresCleanupMaxOpens = 3
	}
	if cfg.PostgresCleanupPeriod == 0 {
		cfg.PostgresCleanupPeriod = 24 * time.Hour
	}
	return &Server{
		keyLimiter:             auth.NewAPIRateLimiter(60, 1),
		keyRejectedAudit:       auth.NewAPIRateLimiter(1, 1.0/60),
		keyStepUp:              auth.NewAPIRateLimiter(5, 1.0/60),
		keyStepUpIP:            auth.NewAPIRateLimiter(20, 1.0/60),
		cleanupWorker:          jobs.NewWorker(store, cfg.AgentClient, slog.Default(), cfg.JobSecrets),
		store:                  store,
		trustedProxies:         parseTrustedProxies(cfg.TrustedProxyCIDRs),
		cfg:                    cfg,
		siteLogLimiter:         auth.NewAPIRateLimiter(4, 0.2),
		forgotIP:               auth.NewAPIRateLimiter(5, 1.0/60),
		forgotRequests:         make(chan string, 128),
		apiLimiter:             auth.NewAPIRateLimiter(100, 5.0), // 100 burst, 5 req/s refill
		limiter:                auth.NewLoginLimiter(cfg.MaxBadLogins, cfg.LockWindow),
		ipLimiter:              auth.NewLoginLimiter(4*cfg.MaxBadLogins, cfg.LockWindow),
		authRequestLimiter:     auth.NewAPIRateLimiter(20, 1),
		webauthn:               wa,
		registrationChallenges: map[string]pendingPasskeyLogin{},
		loginChallenges:        map[string]pendingPasskeyLogin{},
		runtimeSettings:        map[string]string{},
		envLocked:              map[string]bool{},
		setupLimiter:           auth.NewAPIRateLimiter(8, 1.0/30),
		signupLimiter:          auth.NewAPIRateLimiter(4, 1.0/30),
	}
}

func (s *Server) routes() *routeMux {
	mux := &routeMux{ServeMux: http.NewServeMux(), patterns: make(map[string]struct{}), policies: make(map[string]keyPolicy)}
	register := mux.Handle
	registerFunc := mux.HandleFunc
	registerFunc("GET /healthz", s.handleHealth, sessionOnly)
	registerFunc("GET /readyz", s.handleReadiness, sessionOnly)
	register("/api/admin/health", s.withBrowserOrigin(s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminHealth), repository.RoleAdmin)), http.MethodGet), keyMethods(GET, apikeys.AdminRead))
	s.registerSetup(mux)
	s.registerSignup(mux)
	register("/api/auth/login", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleLogin)), sessionOnly)
	registerFunc("GET /api/auth/oidc/status", s.handleOIDCStatus, sessionOnly)
	registerFunc("GET /api/auth/oidc/start", s.handleOIDCStart, sessionOnly)
	registerFunc("GET /api/auth/oidc/callback", s.handleOIDCCallback, sessionOnly)
	register("/api/auth/oidc/mfa", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleOIDCMFA)), sessionOnly)
	register("/api/auth/login/passkey/finish", s.withAuthBrowserOrigin(http.HandlerFunc(s.handlePasskeyLoginFinish)), sessionOnly)
	register("/api/auth/logout", s.withAuthBrowserOrigin(s.withAuth(s.withCSRF(http.HandlerFunc(s.handleLogout)))), sessionOnly)
	register("/api/me", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMe), repository.RoleAdmin, repository.RoleClient, repository.RoleReseller)), sessionOnly)
	register("/api/me/password", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMePassword), repository.RoleAdmin, repository.RoleClient, repository.RoleReseller))), sessionOnly)
	register("/api/me/sftp/password", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSFTPPassword), repository.RoleClient))), sessionOnly)
	register("/api/me/sftp/password-auth-toggle", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSFTPPasswordToggle), repository.RoleClient))), sessionOnly)
	register("/api/me/ssh-keys", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSSHKeys), repository.RoleClient))), sessionOnly)
	register("/api/me/ssh-keys/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSSHKeyByID), repository.RoleClient))), sessionOnly)
	register("/api/me/jobs/", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeSiteJob), repository.RoleClient)), jobKeyPolicy)
	registerFunc("POST /hooks/deploy/{token}", s.handleDeployHook, sessionOnly)
	s.registerPanelDeployments(mux)
	cronClient := func(handler http.HandlerFunc) http.Handler {
		return s.withAuth(s.withCSRF(s.requireRoles(handler, repository.RoleClient)))
	}
	register("GET /api/me/cron", cronClient(s.handleCron), sessionOnly)
	register("POST /api/me/cron", cronClient(s.handleCron), sessionOnly)
	register("GET /api/me/cron/{id}", cronClient(s.handleCron), sessionOnly)
	register("PATCH /api/me/cron/{id}", cronClient(s.handleCron), sessionOnly)
	register("DELETE /api/me/cron/{id}", cronClient(s.handleCron), sessionOnly)
	register("POST /api/me/cron/{id}/run", cronClient(s.handleCronRun), sessionOnly)
	register("/api/me/sites", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSites), repository.RoleClient))), keyMethods(GET, apikeys.Read, POST, apikeys.SitesWrite))
	register("/api/me/sites/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeSiteSubpath), repository.RoleClient))), siteKeyPolicy)
	register("/api/me/domains/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeDomain), repository.RoleClient))), domainKeyPolicy)
	register("/api/me/email-forwarding-rules", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeEmailForwardingRules), repository.RoleClient))), keyMethods(GET, apikeys.Read, POST, apikeys.MailWrite, PATCH, apikeys.MailWrite, DELETE, apikeys.MailWrite))
	register("/api/me/audit-logs", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeAuditLogs), repository.RoleClient)), keyMethods(GET, apikeys.Read))
	register("/api/me/profile", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeProfile), repository.RoleAdmin, repository.RoleClient, repository.RoleReseller)), sessionOnly)
	register("/api/auth/mfa/passkeys", s.withBrowserOrigin(s.withAuth(s.withCSRF(http.HandlerFunc(s.handlePasskeyList))), http.MethodGet), sessionOnly)
	register("/api/auth/mfa/passkeys/", s.withBrowserOrigin(s.withAuth(s.withCSRF(http.HandlerFunc(s.handlePasskeyDelete))), http.MethodDelete), sessionOnly)
	register("/api/me/sites/deploy", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeDeploySites), repository.RoleClient))), keyMethods(POST, apikeys.Deploy))
	register("/api/admin/domains/verification", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminDomainVerification), repository.RoleAdmin))), sessionOnly)
	register("/api/admin/ping", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminPing), repository.RoleAdmin)), sessionOnly)
	register("/api/admin/jobs", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminJobs), repository.RoleAdmin))), keyMethods(GET, apikeys.AdminRead))
	register("/api/admin/jobs/", s.withBrowserOrigin(s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminJobByID), repository.RoleAdmin))), http.MethodGet, http.MethodPost), sessionOnly)
	admin := func(handler http.HandlerFunc) http.Handler {
		return s.withAuth(s.withCSRF(s.requireRoles(handler, repository.RoleAdmin)))
	}
	register("/api/admin/plans", admin(s.handlePlans), keyMethods(GET, apikeys.AdminRead))
	register("/api/admin/plans/{plan}", admin(s.handlePlans), sessionOnly)
	register("/api/admin/plans/{plan}/stripe-sync", s.withBrowserOrigin(admin(s.handleStripePlanSync), http.MethodPost), sessionOnly)
	register("GET /api/admin/billing/subscriptions", s.withBrowserOrigin(admin(s.handleAdminStripeBilling), http.MethodGet), sessionOnly)
	clientBilling := s.withBrowserOrigin(s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleClientBilling), repository.RoleClient))), http.MethodGet, http.MethodPost)
	register("/api/me/billing", clientBilling, keyMethods(GET, apikeys.BillingRead))
	register("/api/me/billing/checkout", clientBilling, sessionOnly)
	register("/api/me/billing/portal", clientBilling, sessionOnly)
	clientInvoice := s.withBrowserOrigin(s.withAuth(s.requireRoles(http.HandlerFunc(s.handleStripeInvoices), repository.RoleClient)), GET)
	register("GET /api/me/billing/invoices", clientInvoice, keyMethods(GET, apikeys.BillingRead))
	register("GET /api/me/billing/details", s.withBrowserOrigin(s.withAuth(s.requireRoles(http.HandlerFunc(s.handleStripeDetails), repository.RoleClient)), GET), sessionOnly)
	register("GET /api/admin/billing/invoices", s.withBrowserOrigin(admin(s.handleStripeInvoices), GET), sessionOnly)
	register("GET /api/admin/tenants/{tenant}/billing/invoices", s.withBrowserOrigin(admin(s.handleStripeInvoices), GET), sessionOnly)
	resync := s.withBrowserOrigin(admin(s.handleStripeInvoices), POST)
	register("POST /api/admin/tenants/{tenant}/billing/invoices/resync", resync, sessionOnly)
	register("OPTIONS /api/admin/tenants/{tenant}/billing/invoices/resync", resync, sessionOnly)
	for _, resource := range []string{"coupons", "promotion-codes"} {
		path := "/api/admin/billing/" + resource
		offers := s.withBrowserOrigin(admin(s.handleStripeOffers), http.MethodGet, http.MethodPost)
		register("GET "+path, offers, sessionOnly)
		register("POST "+path, offers, sessionOnly)
		register("OPTIONS "+path, offers, sessionOnly)
		register("POST "+path+"/archive", offers, sessionOnly)
		register("OPTIONS "+path+"/archive", offers, sessionOnly)
	}
	applyCoupon := s.withBrowserOrigin(admin(s.handleStripeOffers), POST)
	register("POST /api/admin/tenants/{tenant}/billing/apply-coupon", applyCoupon, sessionOnly)
	register("OPTIONS /api/admin/tenants/{tenant}/billing/apply-coupon", applyCoupon, sessionOnly)

	registerFunc("POST /api/billing/stripe/webhook", s.handleStripeWebhook, sessionOnly)
	registerFunc("POST /api/billing/payment-gateway/webhook", s.handleGatewayWebhook, sessionOnly)
	register("/api/admin/tenants/{tenant}", s.withBrowserOrigin(admin(s.handleTenantDetail), http.MethodGet), sessionOnly)
	register("/api/admin/billing/outbox", s.withBrowserOrigin(admin(s.handleBillingOutbox), http.MethodGet), sessionOnly)
	register("/api/admin/tenants/{tenant}/billing/outbox", s.withBrowserOrigin(admin(s.handleBillingOutbox), http.MethodGet, http.MethodPost), sessionOnly)
	register("/api/admin/tenants/{tenant}/deletion", s.withBrowserOrigin(admin(s.handleTenantDeletion), GET, POST), sessionOnly)
	register("/api/admin/tenants/{tenant}/migrations", s.withBrowserOrigin(admin(s.handleAdminTenantMigrations), POST), sessionOnly)
	register("GET /api/admin/tenants/{tenant}/dns-targets", admin(s.handleAdminTenantDNSTargets), sessionOnly)
	register("/api/admin/migrations", s.withBrowserOrigin(admin(s.handleAdminMigrations), GET), sessionOnly)
	register("/api/admin/migrations/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminMigrationByID), repository.RoleAdmin))), sessionOnly)
	register("GET /api/admin/tenants/{tenant}/cron", admin(s.handleAdminCron), sessionOnly)
	register("/api/admin/tenants/{tenant}/plan", admin(s.handleTenantPlan), sessionOnly)
	register("/api/admin/tenants/{tenant}/billing/usage", admin(s.handleBillingUsage), sessionOnly)
	cpanelAdmin := func(handler http.HandlerFunc) http.Handler {
		return s.withBrowserOrigin(admin(handler), http.MethodGet, http.MethodPost)
	}
	register("/api/admin/cpanel-sources", cpanelAdmin(s.handleCPanelSources), sessionOnly)
	register("/api/admin/cpanel-sources/{source}/test", cpanelAdmin(s.handleCPanelSourceTest), sessionOnly)
	register("/api/admin/cpanel-sources/{source}/pulls", cpanelAdmin(s.handleCPanelSourcePulls), sessionOnly)
	register("/api/admin/cpanel-sources/{source}/pulls/{job}/resume", cpanelAdmin(s.handleCPanelSourceResume), sessionOnly)
	register("/api/admin/cpanel-imports/{import}/dns/{zone}", cpanelAdmin(s.handleCPanelDNS), sessionOnly)

	register("/api/admin/cpanel-imports", cpanelAdmin(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			s.handleCPanelImports(w, r)
		case http.MethodPost:
			s.handleCPanelUpload(w, r)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}), sessionOnly)
	register("/api/admin/cpanel-imports/pull", cpanelAdmin(s.handleCPanelPull), sessionOnly)
	register("/api/admin/cpanel-imports/{import}", cpanelAdmin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		s.handleCPanelImport(w, r)
	}), sessionOnly)
	register("/api/admin/cpanel-imports/{import}/cancel", cpanelAdmin(s.handleCPanelCancel), sessionOnly)
	register("/api/admin/cpanel-imports/{import}/confirm", cpanelAdmin(s.handleCPanelConfirm), sessionOnly)
	register("/api/admin/cpanel-imports/{import}/resume", cpanelAdmin(s.handleCPanelResume), sessionOnly)
	register("/api/admin/tenants", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminTenants), repository.RoleAdmin))), keyMethods(GET, apikeys.AdminRead))
	register("/api/admin/tenants/{tenant}/reconcile", s.withBrowserOrigin(s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminReconcile), repository.RoleAdmin))), http.MethodGet, http.MethodPost), sessionOnly)
	register("/api/admin/tenants/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminTenantFeatures), repository.RoleAdmin))), sessionOnly)
	register("/api/admin/impersonation/start", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminImpersonationStart), repository.RoleAdmin))), sessionOnly)
	register("/api/admin/impersonation/stop", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminImpersonationStop), repository.RoleAdmin, repository.RoleClient))), sessionOnly)
	register("/api/admin/audit-logs", s.withBrowserOrigin(s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminAuditLogs), repository.RoleAdmin)), http.MethodGet), sessionOnly)
	register("/api/admin/password-reset", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminPasswordReset), repository.RoleAdmin))), sessionOnly)
	register("/api/admin/tenants/status", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminTenantStatus), repository.RoleAdmin))), sessionOnly)
	register("/api/auth/reset-password", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleResetPassword)), sessionOnly)
	s.registerNotifications(mux)
	register("/api/auth/mfa/recovery-codes", s.withAuth(s.withCSRF(http.HandlerFunc(s.handleRecoveryCodes))), sessionOnly)
	register("/api/admin/mailcow/status", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminMailcowStatus), repository.RoleAdmin)), sessionOnly)
	register("/api/me/webhooks", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeWebhooks), repository.RoleClient))), sessionOnly)
	register("/api/me/resource-usage", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeResourceUsage), repository.RoleClient)), keyMethods(GET, apikeys.Read))
	register("/api/admin/backups", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleBackups), repository.RoleAdmin))), sessionOnly)
	register("/api/me/backups", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleBackups), repository.RoleClient))), keyMethods(GET, apikeys.Read, POST, apikeys.BackupsWrite))
	register("/api/me/security-score", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMeSecurityScore), repository.RoleAdmin, repository.RoleClient, repository.RoleReseller)), sessionOnly)
	s.registerResellers(mux)
	register("/api/admin/security-report", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminSecurityReport), repository.RoleAdmin)), sessionOnly)
	register("/api/admin/dashboard", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleAdminDashboard), repository.RoleAdmin)), sessionOnly)
	register("/api/admin/agents", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminAgents), repository.RoleAdmin))), sessionOnly)
	register("/api/admin/agents/", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminAgentByID), repository.RoleAdmin))), sessionOnly)
	register("/api/admin/tenants/assign-agent", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminTenantAssignAgent), repository.RoleAdmin))), sessionOnly)
	register("/api/me/container-limits", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeContainerLimits), repository.RoleClient))), sessionOnly)
	register("/api/me/access-stats", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeAccessStats), repository.RoleClient))), sessionOnly)
	register("/api/me/databases", s.withBrowserOrigin(s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeDatabases), repository.RoleClient))), http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodPatch), keyMethods(GET, apikeys.Read, POST, apikeys.DatabasesWrite, DELETE, apikeys.DatabasesWrite, PATCH, apikeys.DatabasesWrite))

	for path, role := range map[string]repository.Role{"/api/me/databases/cleanup": repository.RoleClient, "/api/admin/databases/cleanup": repository.RoleAdmin} {
		register(path, s.withBrowserOrigin(s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handlePostgresCleanup), role))), http.MethodGet, http.MethodPost, http.MethodDelete), sessionOnly)
		register(path+"/operations", s.withBrowserOrigin(s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handlePostgresCleanupOperation), role))), http.MethodPost), sessionOnly)
	}
	register("/api/me/database-users", s.withBrowserOrigin(s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeDatabaseUsers), repository.RoleClient))), http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodPatch, http.MethodPut), keyMethods(GET, apikeys.Read, POST, apikeys.DatabasesWrite, DELETE, apikeys.DatabasesWrite, PATCH, apikeys.DatabasesWrite, PUT, apikeys.DatabasesWrite))
	register("/api/me/database-grants", s.withBrowserOrigin(s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeDatabaseGrants), repository.RoleClient))), http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodPatch), keyMethods(GET, apikeys.Read, POST, apikeys.DatabasesWrite, DELETE, apikeys.DatabasesWrite, PATCH, apikeys.DatabasesWrite))
	register("/api/admin/mailcow/domains/override", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminMailDomainOverride), repository.RoleAdmin))), sessionOnly)
	register("/api/admin/mailcow/domains", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminMailDomainForceDelete), repository.RoleAdmin))), sessionOnly)
	register("/api/me/mailcow/dns", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMailDNS), repository.RoleClient))), keyMethods(POST, apikeys.DNSWrite))
	register("/api/me/mailcow/usage", s.withAuth(s.requireRoles(http.HandlerFunc(s.handleMailUsage), repository.RoleClient)), keyMethods(GET, apikeys.Read))
	registerFunc("/healthz/mail", s.handleMailHealth, sessionOnly)
	register("/api/me/mailcow/domains", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeMailcowDomains), repository.RoleClient))), keyMethods(GET, apikeys.Read, POST, apikeys.MailWrite, PATCH, apikeys.MailWrite, DELETE, apikeys.MailWrite))
	register("/api/me/mailcow/mailboxes", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeMailcowMailboxes), repository.RoleClient))), keyMethods(GET, apikeys.Read, POST, apikeys.MailWrite, PATCH, apikeys.MailWrite, DELETE, apikeys.MailWrite))
	register("/api/me/mailcow/webmail", s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleMeWebmailLaunch), repository.RoleClient))), keyMethods(POST, apikeys.MailWrite))
	registerFunc("POST /api/internal/webmail/sso/redeem", s.handleWebmailSSORedeem, sessionOnly)
	register("/api/tenants/", s.withAuth(http.HandlerFunc(s.handleTenantProfile)), sessionOnly)
	register("/api/auth/mfa/totp/enroll", s.withAuthBrowserOrigin(s.withAuth(s.withCSRF(http.HandlerFunc(s.handleTOTPEnroll)))), sessionOnly)
	register("/api/auth/mfa/totp/verify", s.withAuthBrowserOrigin(s.withAuth(s.withCSRF(http.HandlerFunc(s.handleTOTPVerify)))), sessionOnly)
	register("/api/auth/mfa/passkey/register/begin", s.withAuthBrowserOrigin(s.withAuth(s.withCSRF(http.HandlerFunc(s.handlePasskeyRegisterBegin)))), sessionOnly)
	register("/api/auth/mfa/passkey/register/finish", s.withAuthBrowserOrigin(s.withAuth(s.withCSRF(http.HandlerFunc(s.handlePasskeyRegisterFinish)))), sessionOnly)
	keyManagement := func(handler http.HandlerFunc) http.Handler {
		return s.withBrowserOrigin(s.withAuth(s.withCSRF(s.requireRoles(handler, repository.RoleAdmin, repository.RoleClient))), GET, POST, DELETE)
	}
	register("/api/me/api-keys", keyManagement(s.handleAPIKeys), sessionOnly)
	register("/api/me/api-keys/{key}", keyManagement(s.handleRevokeAPIKey), sessionOnly)
	register("/api/me/api-keys/revoke-all", keyManagement(s.handleRevokeAllAPIKeys), sessionOnly)
	register("/api/admin/api-keys", s.withBrowserOrigin(admin(s.handleAPIKeys), GET), sessionOnly)
	register("/api/admin/api-keys/{key}", s.withBrowserOrigin(admin(s.handleRevokeAPIKey), DELETE), sessionOnly)
	register("/api/admin/tenants/{tenant}/api-keys/revoke-all", s.withBrowserOrigin(admin(s.handleRevokeAllAPIKeys), POST), sessionOnly)
	s.registerV1(mux)
	return mux
}

func (s *Server) Handler() http.Handler {
	mux := s.routes()
	handler := s.auditMutations(s.withAPIKey(mux))
	handler = s.withMCP(s.v1HTTP(mux, handler))
	if s.operations != nil {
		handler = s.operations.instrument(mux, handler)
	}
	return s.withSecurityHeaders(handler)
}

func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if s.cfg.CookieSecure {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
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

	ip := s.clientIP(r)
	key := loginAccountKey(req.Username)
	if s.rejectLockedLogin(w, key, ip) || !s.allowAuthRequest(w, ip) {
		return
	}

	ctx := r.Context()
	user, err := s.store.Users().ByUsername(ctx, req.Username)
	if err != nil || user.Status != "active" {
		s.recordLoginFailure(key, ip)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	ok, needsRehash := auth.VerifyPassword(user.PasswordHash, req.Password)
	if !ok {
		s.recordLoginFailure(key, ip)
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
		user.PasswordHash = hash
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
		if (user.Role == repository.RoleAdmin || user.Role == repository.RoleReseller) && s.requireAdminMFA() {
			s.createSessionAndRespond(w, r, user, enrollmentSessionPrefix, `{"mfa_enrollment_required":true}`)
		} else {
			s.createSessionAndRespond(w, r, user, "", `{"mfa":false}`)
		}
		s.limiter.RecordSuccess(key)
		return
	}

	if req.TOTPCode != "" {
		if !totpEnabled || !hasValidTOTP(factors, req.TOTPCode) {
			s.recordLoginFailure(key, ip)
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid TOTP code", "mfa_required": true})
			return
		}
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
		s.recordLoginFailure(key, ip)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid recovery code"})
		return
	}

	if passkeyEnabled {
		s.sendPasskeyChallenge(w, user, passkeyCredentials, ip, "", totpEnabled)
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
	ip := s.clientIP(r)
	if !s.allowAuthRequest(w, ip) || s.rejectLockedLogin(w, "", ip) {
		return
	}
	pending, ok := s.takeLoginChallenge(req.MFATicket)
	if !ok || pending.ExpiresAt.Before(time.Now()) || pending.IP != ip {
		s.ipLimiter.RecordFailure(ip, time.Now())
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired mfa ticket"})
		return
	}
	var oidcToken string
	if pending.OIDCSession != "" {
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil || repository.TokenDigest(cookie.Value) != pending.OIDCSession {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "MFA challenge required"})
			return
		}
		session, err := s.store.Sessions().ByTokenID(r.Context(), cookie.Value)
		if err != nil || session.UserID != pending.UserID || !session.ExpiresAt.After(time.Now()) || session.CSRFToken != r.Header.Get(csrfHeaderName) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "MFA challenge expired"})
			return
		}
		oidcToken = cookie.Value
	}
	key := pending.AccountKey
	if s.rejectLockedLogin(w, key, ip) {
		return
	}
	if len(req.Credential) == 0 {
		s.recordLoginFailure(key, ip)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "credential is required"})
		return
	}
	user, err := s.store.Users().ByID(r.Context(), pending.UserID)
	if err != nil || user.Status != "active" || repository.TokenDigest(user.PasswordHash) != pending.PasswordVersion {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired mfa ticket"})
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
		s.recordLoginFailure(key, ip)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no passkeys registered"})
		return
	}

	finishRequest := cloneRequestWithBody(r, req.Credential)
	if _, err := s.webauthn.FinishLogin(waUser, *pending.SessionData, finishRequest); err != nil {
		s.recordLoginFailure(key, pending.IP)
		_ = s.audit(r.Context(), &user, "auth.login.passkey.finish", "user:"+user.Username, "denied", `{"reason":"verification_failed"}`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid passkey assertion"})
		return
	}

	if oidcToken != "" {
		if err := s.store.Sessions().DeleteByTokenID(r.Context(), oidcToken); err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "MFA challenge expired"})
			return
		}
	}
	s.createSessionAndRespond(w, r, user, mfaSessionPrefix, `{"mfa":"passkey"}`)
	s.limiter.RecordSuccess(key)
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
	if !allowCredentialChange(w, p) {
		return
	}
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

	if agentclient.HostMode() == "container" && len(req.NewPassword) > 1024 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "SFTP password must be at most 1024 bytes"})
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
	if !allowCredentialChange(w, p) {
		return
	}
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
		tenantID := *p.User.TenantID
		var item repository.Site
		err := s.store.WithDatabaseTransaction(r.Context(), tenantID, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, tenantID); err != nil {
				return err
			}
			existing, err := s.store.Sites().ListByTenantID(ctx, tenantID)
			if err != nil {
				return err
			}
			limits, err := s.loadPlanLimits(ctx, tenantID)
			if err != nil {
				return err
			}
			if limit := min(256, limits.Get("max_sites")); len(existing) >= limit {
				return withQuota(http.StatusForbidden, fmt.Sprintf("site limit reached (%d)", limit), int64(limit), int64(len(existing)))
			}
			if !limits.FitsSiteServices(repository.SiteServiceCount(existing) + repository.RuntimeServices(req.Runtime)) {
				return withQuota(http.StatusForbidden, "tenant runtime budget cannot accommodate another site service", int64(limits.SiteServiceCapacity()), int64(repository.SiteServiceCount(existing)))
			}
			tenant, err := s.store.Tenants().ByID(ctx, tenantID)
			if err != nil {
				return err
			}
			if s.cfg.AgentClient != nil || tenant.AgentID != nil {
				usage, err := s.measureTenantUsage(ctx, tenantID)
				if err != nil {
					return mailRequestError{http.StatusServiceUnavailable, "tenant disk usage unavailable"}
				}
				if usage.DiskBytes >= usage.DiskLimitBytes {
					return withQuota(http.StatusForbidden, "tenant disk limit reached", usage.DiskLimitBytes, usage.DiskBytes)
				}
			}
			item = repository.Site{
				TenantID: tenantID, Name: name, Runtime: req.Runtime, RuntimeVersion: req.Version, Path: strings.TrimSpace(req.Path),
			}
			if isV1DryRun(ctx) {
				return nil
			}
			item, err = s.store.Sites().Create(ctx, item)
			return err
		})
		if writeQuotaError(w, err, "create site failed") {
			return
		}
		if isV1DryRun(r.Context()) {
			writeJSON(w, http.StatusOK, item)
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
		visible := make([]repository.Domain, 0, len(items))
		for _, item := range items {
			if item.Active {
				visible = append(visible, item)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": visible})
	case http.MethodPost:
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
		if mailconfig.Backend() == "docker-mailserver" && hostname == os.Getenv("HOSTKIT_WEBMAIL_HOST") {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "hostname is reserved for webmail"})
			return
		}
		if len(domainChallengePrefix)+len(hostname) > 253 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "hostname is too long for the verification record"})
			return
		}
		tenantID := *p.User.TenantID
		var item repository.Domain
		err = s.store.WithDatabaseTransaction(r.Context(), tenantID, func(ctx context.Context) error {
			site, err := s.store.Sites().ByID(ctx, siteID)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && site.TenantID != tenantID) {
				return mailRequestError{http.StatusNotFound, "site not found"}
			}
			if err != nil {
				return err
			}
			domains, err := repository.ActiveTenantDomains(ctx, s.store, tenantID)
			if err != nil {
				return err
			}
			limits, err := s.loadPlanLimits(ctx, tenantID)
			if err != nil {
				return err
			}
			if limit := limits.Get("max_domains"); len(domains) >= limit {
				return withQuota(http.StatusForbidden, fmt.Sprintf("domain limit reached (%d)", limit), int64(limit), int64(len(domains)))
			}
			item = repository.Domain{SiteID: siteID, Hostname: hostname, DNSStatus: "unchecked", Active: true}
			if isV1DryRun(ctx) {
				siteDomains, err := s.store.Domains().ListBySiteID(ctx, siteID)
				if err != nil {
					return err
				}
				for _, domain := range siteDomains {
					if strings.EqualFold(domain.Hostname, hostname) {
						return repository.ErrDomainClaimConflict
					}
				}
				return nil
			}
			item.VerificationToken = newDomainToken()
			item.ClaimExpiresAt = time.Now().Add(domainClaimTTL).Unix()
			item, err = s.store.Domains().Create(ctx, item)
			return err
		})
		if errors.Is(err, repository.ErrDomainClaimConflict) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "site already has a claim for this hostname"})
			return
		}
		if writeQuotaError(w, err, "create domain failed") {
			return
		}
		if isV1DryRun(r.Context()) {
			writeJSON(w, http.StatusOK, map[string]any{"item": item})
			return
		}
		_ = s.audit(r.Context(), &p.User, "me.domains.create", fmt.Sprintf("domain:%d", item.ID), "success", "{}")
		writeJSON(w, http.StatusAccepted, map[string]any{"item": item})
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
		needsRefresh, err := s.store.Domains().Retire(r.Context(), domainID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete domain failed"})
			return
		}
		if !needsRefresh {
			_ = s.audit(r.Context(), &p.User, "me.domains.delete", fmt.Sprintf("domain:%d", domainID), "success", "{}")
			writeJSON(w, http.StatusAccepted, map[string]any{"deleted_domain_id": domainID})
			return
		}
		jobID, status, err := s.enqueueDomainRoutingRefresh(r.Context(), p.User, site.TenantID, site.ID)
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

func (s *Server) handleMeEmailForwardingRules(w http.ResponseWriter, r *http.Request) {
	managed := strings.HasPrefix(r.URL.Path, "/api/v1/mail/aliases")
	checkManaged := func(ctx context.Context, rule repository.EmailForwardRule) error {
		if !managed {
			return nil
		}
		_, err := s.managedAliasDomain(ctx, rule)
		return err
	}
	p := principalFromContext(r.Context())
	if p.User.TenantID == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant required"})
		return
	}
	queue := func(ctx context.Context, rule repository.EmailForwardRule) (repository.Job, error) {
		if !managed {
			return s.enqueueMailForwardingRefresh(ctx, p.User, *p.User.TenantID)
		}
		domain, err := s.managedAliasDomain(ctx, rule)
		if err != nil {
			return repository.Job{}, err
		}
		return s.enqueueAgentActionJob(ctx, p.User, "mailcow_sync_aliases", &domain.TenantID, map[string]any{"domain": domain.DomainName, "domain_id": domain.ID})
	}
	switch r.Method {
	case http.MethodGet:
		items, err := s.store.EmailForwardRules().ListByTenantID(r.Context(), *p.User.TenantID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load forwarding rules failed"})
			return
		}
		if managed {
			visible := items[:0]
			for _, item := range items {
				err := checkManaged(r.Context(), item)
				var missing mailRequestError
				if errors.As(err, &missing) && missing.code == http.StatusNotFound {
					continue
				}
				if err != nil {
					w.WriteHeader(500)
					return
				}
				visible = append(visible, item)
			}
			items = visible
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items":        items,
			"dns_guidance": emailDNSGuidance(),
			"warning_only": true,
			"integration":  mailconfig.Backend(),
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
		var item repository.EmailForwardRule
		var job repository.Job
		err := s.store.WithDatabaseTransaction(r.Context(), *p.User.TenantID, func(ctx context.Context) error {
			if err := s.validateForwardingOwnership(ctx, *p.User.TenantID, req.DomainID); err != nil {
				return mailRequestError{http.StatusBadRequest, err.Error()}
			}
			candidate := repository.EmailForwardRule{
				TenantID: *p.User.TenantID, DomainID: req.DomainID, Source: normalizeForwardSource(req.Source),
				Destination: normalizeDestinations(req.Destination), Enabled: enabled,
			}
			if err := checkManaged(ctx, candidate); err != nil {
				return err
			}
			if err := s.checkAliasLimit(ctx, candidate); err != nil {
				return err
			}
			var err error
			item, err = s.store.EmailForwardRules().Create(ctx, candidate)
			if err != nil {
				return err
			}
			job, err = queue(ctx, item)
			return err
		})
		if writeQuotaError(w, err, "create forwarding rule failed") {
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
		var item repository.EmailForwardRule
		var job repository.Job
		err := s.store.WithDatabaseTransaction(r.Context(), *p.User.TenantID, func(ctx context.Context) error {
			var err error
			item, err = s.forwardingRuleForTenant(ctx, *p.User.TenantID, req.RuleID)
			if err != nil {
				return err
			}
			if err := checkManaged(ctx, item); err != nil {
				return err
			}
			if req.DomainID != nil {
				if err := s.validateForwardingOwnership(ctx, *p.User.TenantID, req.DomainID); err != nil {
					return mailRequestError{http.StatusBadRequest, err.Error()}
				}
				item.DomainID = req.DomainID
			}
			if err := s.checkForwardingSourceOwnership(ctx, item.TenantID, item.Source); err != nil {
				return err
			}
			if req.Source != "" {
				if err := validateForwardSource(req.Source); err != nil {
					return mailRequestError{http.StatusBadRequest, err.Error()}
				}
				updated := normalizeForwardSource(req.Source)
				_, oldHost, _ := strings.Cut(item.Source, "@")
				_, newHost, _ := strings.Cut(updated, "@")
				if managed && oldHost != newHost {
					return mailRequestError{400, "create a new alias to change its source domain"}
				}
				item.Source = updated
			}
			if req.Destination != "" {
				if err := validateForwardDestination(req.Destination); err != nil {
					return mailRequestError{http.StatusBadRequest, err.Error()}
				}
				item.Destination = normalizeDestinations(req.Destination)
			}
			if req.Enabled != nil {
				item.Enabled = *req.Enabled
			}
			if err := checkManaged(ctx, item); err != nil {
				return err
			}
			if err := s.checkAliasLimit(ctx, item); err != nil {
				return err
			}
			item, err = s.store.EmailForwardRules().Update(ctx, item)
			if err != nil {
				return err
			}
			job, err = queue(ctx, item)
			return err
		})
		if writeQuotaError(w, err, "update forwarding rule failed") {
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
		var job repository.Job
		err = s.store.WithDatabaseTransaction(r.Context(), *p.User.TenantID, func(ctx context.Context) error {
			item, err := s.forwardingRuleForTenant(ctx, *p.User.TenantID, ruleID)
			if err != nil {
				return err
			}
			if err := s.checkForwardingSourceOwnership(ctx, item.TenantID, item.Source); err != nil {
				return err
			}

			if err := checkManaged(ctx, item); err != nil {
				return err
			}
			if err := s.store.EmailForwardRules().DeleteByID(ctx, ruleID); err != nil {
				return err
			}
			job, err = queue(ctx, item)
			return err
		})
		if writeQuotaError(w, err, "delete forwarding rule failed") {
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
		if req.Action == jobs.TenantInventoryAction || req.Action == jobs.DatabaseQuotaRepairAction || req.Action == jobs.RecreateMissingAction {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use the tenant reconcile endpoint"})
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
		if strings.HasPrefix(req.Action, "cpanel_") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use the dedicated cPanel importer"})
			return
		}
		if strings.HasPrefix(req.Action, "backup_") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use the dedicated backups endpoint"})
			return
		}
		if strings.HasPrefix(req.Action, "mailcow_") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use the dedicated mail endpoints"})
			return
		}
		ctx := r.Context()
		tenant, err := s.store.Tenants().ByID(ctx, *req.TenantID)
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "tenant not found"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load tenant failed"})
			return
		}
		setAuditTenant(ctx, &tenant.ID)
		if key := r.Header.Get("Idempotency-Key"); key != "" {
			if !validIdempotencyKey.MatchString(key) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid idempotency key"})
				return
			}
			ctx = jobIdempotencyContext(ctx, p.User.ID, tenant.ID, req.Action, key)
		}
		if req.MaxAttempts < 0 || req.MaxAttempts > 20 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "max_attempts must be between 0 and 20"})
			return
		}
		item, err := s.enqueueAgentActionJob(ctx, p.User, req.Action, &tenant.ID, payloadAny, req.MaxAttempts)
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
	jobID, operation, err := adminJobPath(r.URL.Path)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if operation != "" && r.Method == http.MethodPost {
		s.changeAdminJob(w, r, jobID, operation)
		return
	}
	if operation != "" || r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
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
			Address    string `json:"notification_email"`
			NodeID     *int64 `json:"node_id"`
		}
		if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		clientName := strings.TrimSpace(req.ClientName)
		password := strings.TrimSpace(req.Password)
		setup := password == ""
		if clientName == "" || (req.Address != "" && !notify.ValidAddress(req.Address)) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide a client name and a valid notification email if used"})
			return
		}
		if setup {
			if !s.cfg.Notifications.Enabled() || req.Address == "" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide a password or enable SMTP and supply a notification email"})
				return
			}
			var err error
			password, err = auth.NewToken(32)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "generate password failed"})
				return
			}
		}
		if !setup {
			if err := strongPassword(password); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash password failed"})
			return
		}
		var tenant repository.Tenant
		var user repository.User
		var job repository.Job
		err = s.store.WithDatabaseTransaction(r.Context(), 0, func(ctx context.Context) error {
			tenant, err = s.store.Tenants().Create(ctx, repository.Tenant{ClientName: clientName, Status: "provisioning"})
			if err != nil {
				return err
			}
			if _, err = placement.PlaceTenant(ctx, s.store, tenant.ID, req.NodeID); err != nil {
				return err
			}
			user, err = s.store.Users().Create(ctx, repository.User{
				TenantID: &tenant.ID, Role: repository.RoleClient, Username: clientName, PasswordHash: hash, Status: "active",
			})
			if err != nil {
				return err
			}
			job, err = s.enqueueAgentActionJob(ctx, p.User, "create_linux_user", &tenant.ID, map[string]any{
				"tenant_linux_user": tenant.SystemID,
			})
			if err != nil {
				return err
			}
			if req.Address != "" {
				if err := s.store.Notifications().SetContact(ctx, user.ID, req.Address); err != nil {
					return err
				}
			}
			if s.cfg.Notifications == nil {
				return nil
			}
			if setup {
				return s.cfg.Notifications.IssueReset(ctx, "created", notify.Welcome, user.ID, req.Address)
			}
			return s.cfg.Notifications.EnqueueUser(ctx, "created", notify.Welcome, user.ID, notify.Params{})
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create tenant failed"})
			return
		}

		setAuditTenant(r.Context(), &tenant.ID)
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
		response := map[string]any{}
		err := s.store.WithDatabaseTransaction(r.Context(), tenantID, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, tenantID); err != nil {
				if errors.Is(err, repository.ErrTenantDeletionConflict) {
					return mailRequestError{http.StatusConflict, "customer deletion is in progress or complete"}
				}
				return err
			}
			before, err := s.store.Plans().ForTenant(ctx, tenantID)
			if err != nil {
				return err
			}
			overrides := make(repository.LimitOverrides)
			for _, f := range req.Features {
				name := strings.TrimSpace(f.FeatureName)
				if name == "" {
					return mailRequestError{http.StatusBadRequest, "feature_name is required"}
				}
				if repository.IsPlanLimit(name) {
					if f.Enabled {
						overrides[name] = f.LimitValue
					} else {
						overrides[name] = nil
					}
				}
				item, err := s.store.FeatureToggles().Upsert(ctx, repository.FeatureToggle{
					TenantID: tenantID, FeatureName: name, Enabled: f.Enabled, LimitValue: f.LimitValue,
				})
				if err != nil {
					return err
				}
				results = append(results, item)
			}
			if err := repository.ValidateOverrides(overrides); err != nil {
				return mailRequestError{http.StatusBadRequest, err.Error()}
			}
			if err := s.store.Plans().SetOverrides(ctx, tenantID, overrides); err != nil {
				return err
			}
			queued, err := s.publishPlanChangeJobs(ctx, p.User, tenantID, before)
			if err != nil {
				return err
			}
			for action, key := range map[string]string{"set_disk_quota": "quota_job_id", "set_container_limits": "container_limits_job_id"} {
				if id, ok := queued[action]; ok {
					response[key] = id
				}
			}
			return nil
		})
		if writeQuotaError(w, err, "upsert feature failed") {
			return
		}
		setAuditTenant(r.Context(), &tenantID)
		_ = s.audit(r.Context(), &p.User, "admin.features.update", fmt.Sprintf("tenant:%d", tenantID), "success", fmt.Sprintf(`{"count":%d}`, len(req.Features)))
		response["features"] = results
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
	if target.Role != repository.RoleClient || target.Status != "active" {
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
		UserID:               target.ID,
		TokenID:              sessionToken,
		CSRFToken:            csrfToken,
		ExpiresAt:            time.Now().UTC().Add(s.cfg.SessionTTL),
		LastSeenAt:           time.Now().UTC(),
		RemoteAddr:           s.clientIP(r),
		UserAgent:            r.UserAgent(),
		Impersonate:          true,
		ImpersonatorID:       p.User.ID,
		ExpectedPasswordHash: target.PasswordHash,
		IssuerToken:          p.Session.TokenID,
	}
	if _, err := s.store.Sessions().Create(r.Context(), session); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create session"})
		return
	}
	s.setSessionCookie(w, sessionToken, session.ExpiresAt)
	setAuditTenant(r.Context(), target.TenantID)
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
	impersonatorID := p.Session.ImpersonatorID
	tenantID := p.User.TenantID
	if err := s.store.Sessions().DeleteByTokenID(r.Context(), p.Session.TokenID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "end session failed"})
		return
	}
	_ = s.audit(r.Context(), &p.User, "admin.impersonation.stop", fmt.Sprintf("user:%d", p.User.ID), "success", "{}")
	admin, err := s.store.Users().ByID(r.Context(), impersonatorID)
	if err != nil || admin.Role != repository.RoleAdmin || admin.Status != "active" {
		s.clearSessionCookie(w)
		writeJSON(w, http.StatusOK, map[string]any{"status": "impersonation_ended", "tenant_id": tenantID})
		return
	}
	sessionToken, err := auth.NewToken(32)
	if err != nil {
		s.clearSessionCookie(w)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "session token"})
		return
	}
	csrfToken, err := auth.NewToken(24)
	if err != nil {
		s.clearSessionCookie(w)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "csrf token"})
		return
	}
	session := repository.Session{
		UserID:               admin.ID,
		TokenID:              sessionToken,
		CSRFToken:            csrfToken,
		ExpiresAt:            time.Now().UTC().Add(s.cfg.SessionTTL),
		LastSeenAt:           time.Now().UTC(),
		RemoteAddr:           s.clientIP(r),
		UserAgent:            r.UserAgent(),
		ExpectedPasswordHash: admin.PasswordHash,
	}
	if _, err := s.store.Sessions().Create(r.Context(), session); err != nil {
		s.clearSessionCookie(w)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create session"})
		return
	}
	s.setSessionCookie(w, sessionToken, session.ExpiresAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "impersonation_ended", "csrf_token": csrfToken, "tenant_id": tenantID,
	})
}

func (s *Server) handleAdminAuditLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	filter, err := parseAuditFilter(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	logs, err := s.store.AuditLogs().List(r.Context(), filter)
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
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "mail server is not enabled for this tenant"})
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
		if entry.ActorID == p.User.ID && (p.APIKey == nil || (entry.TenantID != nil && p.User.TenantID != nil && *entry.TenantID == *p.User.TenantID)) {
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
	if !allowFactorChange(w, p) {
		return
	}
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
	if err := s.withCredentialSession(r, p, func(ctx context.Context) error {
		return s.store.AuthFactors().SetEnabled(ctx, factorID, false)
	}); err != nil {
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
	if !allowCredentialChange(w, p) {
		return
	}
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
	err = s.store.ChangePassword(r.Context(), p.User.ID, p.User.PasswordHash, hash, p.Session.TokenID, "")
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "password changed, retry"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update password failed"})
		return
	}
	s.clearUserChallenges(p.User.ID)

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
	setAuditTenant(r.Context(), target.TenantID)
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
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		session, err := s.store.Sessions().ByTokenID(r.Context(), cookie.Value)
		if err == nil && session.Impersonate && session.ExpiresAt.After(time.Now()) {
			user, _ := s.store.Users().ByID(r.Context(), session.UserID)
			setAuditImpersonator(r.Context(), session.ImpersonatorID, user.TenantID)
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "credential changes are forbidden while impersonating"})
			return
		}
	}
	// Rate limit password reset attempts by IP
	resetKey := "reset|" + s.clientIP(r)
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
	setAuditUser(r.Context(), user)
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash password failed"})
		return
	}
	err = s.store.ChangePassword(r.Context(), user.ID, user.PasswordHash, hash, "", req.Token)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired reset token"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update password failed"})
		return
	}
	s.clearUserChallenges(user.ID)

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
	if repository.TenantDeleting(tenant.Status) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "customer deletion is in progress or complete"})
		return
	}
	setAuditTenant(r.Context(), &tenant.ID)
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
	if r.Method != http.MethodGet && !allowFactorChange(w, p) {
		return
	}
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
		if err := s.withCredentialSession(r, p, func(ctx context.Context) error {
			return s.store.RecoveryCodes().CreateBatch(ctx, p.User.ID, hashes)
		}); err != nil {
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
		safe := make([]map[string]any, 0, len(agents))
		for _, a := range agents {
			safe = append(safe, s.publicAgent(a))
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
	raw := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/admin/agents/"), "/")
	idPart, action, _ := strings.Cut(raw, "/")
	agentID, err := strconv.ParseInt(idPart, 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid agent id"})
		return
	}
	if action != "" {
		s.handleAdminAgentAction(w, r, agentID, action)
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
		writeJSON(w, http.StatusOK, s.publicAgent(agent))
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
	if err := placement.ReassignTenant(r.Context(), s.store, tenant.ID, req.AgentID); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	tenant, err = s.store.Tenants().Update(r.Context(), tenant)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update tenant failed"})
		return
	}
	setAuditTenant(r.Context(), &tenant.ID)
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

	backupHealth, backupErr := s.backupHealth(ctx, tenants)
	backupAlerts := map[string]int{"failed": 0, "missing": 0}
	for _, item := range backupHealth {
		if item.Status == "failed" || item.Status == "missing" {
			backupAlerts[item.Status]++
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
			"database": dbOk, "mail": s.currentMailHealth(),
			"backups_enabled": s.cfg.BackupsEnabled, "backup_alerts": backupAlerts, "backup_health_available": backupErr == nil,
		},
		"security": s.computeDashboardSecurity(ctx, tenants),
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
		safe := make([]map[string]any, 0, len(items))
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
		if err := alerting.ValidateTenantWebhook(strings.TrimSpace(req.URL), alerting.TenantWebhooksDevelopment()); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if strings.TrimSpace(req.Events) == "" {
			req.Events = "job.succeeded,job.failed"
		}
		secret, err := auth.NewToken(24)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "generate webhook secret failed"})
			return
		}
		var item repository.Webhook
		tenantID := *p.User.TenantID
		err = s.store.WithDatabaseTransaction(r.Context(), tenantID, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, tenantID); err != nil {
				return err
			}
			var err error
			item, err = s.store.Webhooks().Create(ctx, repository.Webhook{
				TenantID: tenantID, URL: strings.TrimSpace(req.URL), Events: req.Events, Secret: secret, Active: true,
			})
			return err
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

func (s *Server) handleAdminMailcowStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, s.currentMailHealth())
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
		var domains []mailDomainResponse
		for _, item := range items {
			domains = append(domains, withWebmail(item))
		}
		writeJSON(w, http.StatusOK, map[string]any{"domains": domains})
	case http.MethodPost:
		s.createMailDomain(w, r, *tenantID, p.User, false)
	case http.MethodPatch:
		s.updateMailDNSSettings(w, r, *tenantID, p.User)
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
		if !item.MailcowActive {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "domain has not been confirmed by Mailcow"})
			return
		}
		if err := s.requireMailOwnership(r.Context(), item, false); writeQuotaError(w, err, "cannot check domain ownership") {
			return
		}
		job, err := s.enqueueAgentActionJob(r.Context(), p.User, "mailcow_delete_domain", tenantID, map[string]any{
			"domain": item.DomainName, "domain_id": item.ID,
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

func (s *Server) handleTOTPEnroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	p := principalFromContext(r.Context())
	if !allowFactorChange(w, p) {
		return
	}

	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "generate secret"})
		return
	}
	var factor repository.AuthFactor
	err = s.withCredentialSession(r, p, func(ctx context.Context) error {
		factor, err = s.store.AuthFactors().Create(ctx, repository.AuthFactor{
			UserID:    p.User.ID,
			Type:      "totp",
			Secret:    &secret,
			PublicKey: ptr(repository.TokenDigest(p.Session.TokenID)),
			Enabled:   false,
		})
		return err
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
	if !allowFactorChange(w, p) {
		return
	}
	var req struct {
		FactorID int64  `json:"factor_id"`
		Code     string `json:"code"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	key, ip := loginAccountKey(p.User.Username), s.clientIP(r)
	if s.rejectLockedLogin(w, key, ip) {
		return
	}
	factor, err := s.store.AuthFactors().ByID(r.Context(), req.FactorID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.recordLoginFailure(key, ip)
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "factor not found"})
		return
	}
	if factor.UserID != p.User.ID || factor.Type != "totp" || factor.Secret == nil || factor.Enabled || factor.PublicKey == nil || *factor.PublicKey != repository.TokenDigest(p.Session.TokenID) {
		s.recordLoginFailure(key, ip)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	if !auth.VerifyTOTP(*factor.Secret, req.Code, time.Now()) {
		s.recordLoginFailure(key, ip)
		_ = s.audit(r.Context(), &p.User, "auth.mfa.totp.verify", fmt.Sprintf("factor:%d", factor.ID), "denied", `{"reason":"invalid_code"}`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid code"})
		return
	}
	enrollment := strings.HasPrefix(p.Session.TokenID, enrollmentSessionPrefix)
	applied := false
	err = s.withCredentialSession(r, p, func(ctx context.Context) error {
		if enrollment {
			var err error
			applied, err = s.store.AuthFactors().EnableFirstFactor(ctx, p.User.ID, factor.ID)
			return err
		}
		applied = true
		return s.store.AuthFactors().SetEnabled(ctx, factor.ID, true)
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update factor"})
		return
	}
	if !applied {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "MFA already enrolled, sign in again"})
		return
	}
	if enrollment {
		s.clearSessionCookie(w)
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
	if !allowFactorChange(w, p) {
		return
	}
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
	s.pruneChallenges(time.Now())
	if len(s.registrationChallenges) >= maxPendingChallenges {
		s.challengeMu.Unlock()
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "too many pending challenges"})
		return
	}
	s.registrationChallenges[repository.TokenDigest(p.Session.TokenID)] = pendingPasskeyLogin{
		UserID: p.User.ID, SessionData: sessionData, ExpiresAt: time.Now().Add(5 * time.Minute),
		PasswordVersion: repository.TokenDigest(p.User.PasswordHash),
	}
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
	if !allowFactorChange(w, p) {
		return
	}
	var req struct {
		Credential json.RawMessage `json:"credential"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	key, ip := loginAccountKey(p.User.Username), s.clientIP(r)
	if s.rejectLockedLogin(w, key, ip) {
		return
	}
	if len(req.Credential) == 0 {
		s.recordLoginFailure(key, ip)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "credential is required"})
		return
	}

	pending, ok := s.takeRegistrationChallenge(repository.TokenDigest(p.Session.TokenID))
	if !ok || !pending.ExpiresAt.After(time.Now()) || pending.UserID != p.User.ID || pending.PasswordVersion != repository.TokenDigest(p.User.PasswordHash) {
		s.recordLoginFailure(key, ip)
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
	credential, err := s.webauthn.FinishRegistration(waUser, *pending.SessionData, finishRequest)
	if err != nil {
		s.recordLoginFailure(key, ip)
		_ = s.audit(r.Context(), &p.User, "auth.mfa.passkey.register.finish", "user:"+p.User.Username, "denied", `{"reason":"verification_failed"}`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid passkey attestation"})
		return
	}

	serialized, err := json.Marshal(credential)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "serialize credential"})
		return
	}
	enrollment := strings.HasPrefix(p.Session.TokenID, enrollmentSessionPrefix)
	conflict := errors.New("MFA already enrolled, sign in again")
	err = s.withCredentialSession(r, p, func(ctx context.Context) error {
		factor, err := s.store.AuthFactors().Create(ctx, repository.AuthFactor{
			UserID: p.User.ID, Type: "webauthn", PublicKey: ptr(string(serialized)), Enabled: !enrollment,
		})
		if err != nil || !enrollment {
			return err
		}
		applied, err := s.store.AuthFactors().EnableFirstFactor(ctx, p.User.ID, factor.ID)
		if err == nil && !applied {
			return conflict
		}
		return err
	})
	if errors.Is(err, conflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": conflict.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "persist credential"})
		return
	}
	if enrollment {
		s.clearSessionCookie(w)
	}

	_ = s.audit(r.Context(), &p.User, "auth.mfa.passkey.register.finish", "user:"+p.User.Username, "success", "{}")
	writeJSON(w, http.StatusOK, map[string]string{"status": "enabled"})
}

// The frontend can be served on a different origin from the auth API.
func (s *Server) withAuthBrowserOrigin(next http.Handler) http.Handler {
	return s.withBrowserOrigin(next, http.MethodPost)
}

func (s *Server) withBrowserOrigin(next http.Handler, methods ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		w.Header().Set("Cache-Control", "no-store")
		if r.Header.Get("Origin") == s.cfg.WebAuthnOrigin {
			w.Header().Set("Access-Control-Allow-Origin", s.cfg.WebAuthnOrigin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			if r.Method == http.MethodOptions && slices.Contains(methods, r.Header.Get("Access-Control-Request-Method")) {
				w.Header().Set("Access-Control-Allow-Methods", strings.Join(methods, ", "))
				headers := "Content-Type, " + csrfHeaderName
				if strings.HasPrefix(r.URL.Path, "/api/setup/") {
					headers += ", X-Setup-Token"
				}
				if r.Pattern == "/api/admin/tenants/{tenant}/reconcile" ||
					strings.HasPrefix(r.Pattern, "OPTIONS /api/admin/billing/") ||
					r.Pattern == "OPTIONS /api/admin/tenants/{tenant}/billing/apply-coupon" {
					headers += ", Idempotency-Key"
				}
				w.Header().Set("Access-Control-Allow-Headers", headers)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if principalFromContext(r.Context()).APIKey != nil {
			next.ServeHTTP(w, r)
			return
		}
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
		if user.Status != "active" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "account unavailable"})
			return
		}
		setAuditUser(r.Context(), user)
		if session.Impersonate {
			setAuditImpersonator(r.Context(), session.ImpersonatorID, user.TenantID)
		}
		if strings.HasPrefix(session.TokenID, enrollmentSessionPrefix) {
			switch r.URL.Path {
			case "/api/auth/mfa/passkey/register/begin", "/api/auth/mfa/passkey/register/finish", "/api/auth/mfa/totp/enroll", "/api/auth/mfa/totp/verify", "/api/auth/logout":
			default:
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "MFA enrollment required", "code": mfaEnrollmentRequired})
				return
			}
		} else if strings.HasPrefix(session.TokenID, pendingMFASessionPrefix) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "complete MFA to continue"})
			return
		} else if (user.Role == repository.RoleAdmin || user.Role == repository.RoleReseller) && s.requireAdminMFA() && !strings.HasPrefix(session.TokenID, mfaSessionPrefix) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in again to complete MFA"})
			return
		}
		resellerID, resellerStatus := "", ""
		if user.Role == repository.RoleReseller {
			var resellerErr error
			resellerID, resellerStatus, resellerErr = s.resolveResellerPrincipal(r, user)
			if resellerErr != nil || resellerStatus != "active" {
				_ = s.store.Sessions().DeleteByTokenID(r.Context(), session.TokenID)
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "reseller unavailable"})
				return
			}
		}
		// Block suspended tenants
		if user.TenantID != nil && user.Role == repository.RoleClient {
			tenant, tErr := s.store.Tenants().ByID(r.Context(), *user.TenantID)
			if tErr != nil || repository.TenantDeleting(tenant.Status) || ((tenant.Status == "suspended" || tenant.Status == "pending_payment") && !s.allowSuspendedBilling(r, tenant) && !s.allowPendingPaymentBilling(r, tenant)) {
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
			User:           user,
			Session:        session,
			ResellerID:     resellerID,
			ResellerStatus: resellerStatus,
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
		if p.APIKey == nil && (token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(p.Session.CSRFToken)) != 1) {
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
	entry := repository.AuditLog{
		ActorRole: "anonymous", Action: action, Target: target, Result: result,
		Metadata: jobs.RedactAuditDetails(metadata),
	}
	if user != nil {
		entry.ActorID, entry.ActorRole, entry.TenantID = user.ID, user.Role, user.TenantID
	}
	if info, ok := ctx.Value(requestAuditKey{}).(*requestAudit); ok {
		entry.IP, entry.UserAgent, entry.RequestID = info.ip, info.agent, info.id
		if info.apiKey != nil {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal([]byte(entry.Metadata), &fields)
			if fields == nil {
				fields = make(map[string]json.RawMessage)
			}
			fields["via_api_key"], _ = json.Marshal(info.apiKey)
			if info.viaMCP {
				fields["via"] = json.RawMessage(`"mcp"`)
			}
			encoded, _ := json.Marshal(fields)
			entry.Metadata = string(encoded)
		}
		if info.impersonator != 0 {
			entry.ActorID, entry.ActorRole = info.impersonator, repository.RoleAdmin
		}
		if info.tenant != nil {
			entry.TenantID = info.tenant
		}
	}
	_, err := s.store.AuditLogs().Create(ctx, entry)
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
		UserID:               user.ID,
		TokenID:              sessionToken,
		CSRFToken:            csrfToken,
		ExpiresAt:            time.Now().UTC().Add(ttl),
		LastSeenAt:           time.Now().UTC(),
		RemoteAddr:           s.clientIP(r),
		UserAgent:            r.UserAgent(),
		ExpectedPasswordHash: user.PasswordHash,
	}
	if _, err := s.store.Sessions().Create(r.Context(), session); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create session"})
		return
	}

	s.setSessionCookie(w, sessionToken, session.ExpiresAt)
	setAuditUser(r.Context(), user)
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
	return s.enqueueAgentJob(ctx, user, tenantID, jobs.JobPayload{Action: action, Input: inputRaw}, maxAttempts...)
}

func (s *Server) enqueueAgentJob(ctx context.Context, user repository.User, tenantID *int64, payload jobs.JobPayload, maxAttempts ...int) (repository.Job, error) {
	if err := payload.SealSecrets(s.cfg.JobSecrets, tenantID); err != nil {
		return repository.Job{}, err
	}
	payloadRaw, err := json.Marshal(payload)
	if err != nil {
		return repository.Job{}, err
	}
	attempts := jobs.ActionMaxAttempts(payload.Action)
	if len(maxAttempts) > 0 && maxAttempts[0] > 0 {
		attempts = min(attempts, maxAttempts[0])
	}
	var key *string
	if value, ok := ctx.Value(idempotencyKeyContext{}).(string); ok {
		key = &value
	}
	jobType := "agent_action"
	if payload.Action == jobs.WordPressInstallAction || payload.Action == jobs.WordPressUpdateAction || payload.Action == jobs.WordPressStagingAction {
		jobType = payload.Action
	}
	return s.store.Jobs().Create(ctx, repository.Job{
		IdempotencyKey: key,
		Type:           jobType,
		Attempts:       0,
		MaxAttempts:    attempts,
		ActorID:        user.ID,
		TenantID:       tenantID,
		Payload:        string(payloadRaw),
		Status:         repository.JobPending,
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

func (s *Server) enqueueDomainRoutingRefresh(ctx context.Context, user repository.User, tenantID, siteID int64) (int64, repository.JobStatus, error) {
	job, err := s.enqueueAgentActionJob(ctx, user, "update_domain_routing", &tenantID, map[string]any{"site_id": siteID})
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

func (s *Server) enqueueMailForwardingRefresh(ctx context.Context, user repository.User, tenantID int64) (repository.Job, error) {
	return s.enqueueMailcowAliasSync(ctx, user, tenantID)
}

func (s *Server) enqueueMailcowAliasSync(ctx context.Context, user repository.User, tenantID int64) (repository.Job, error) {
	mcDomains, err := s.store.MailcowDomains().ListByTenantID(ctx, tenantID)
	if err != nil {
		return repository.Job{}, err
	}
	var lastJob repository.Job
	for _, domain := range mcDomains {
		if !domain.MailcowActive {
			continue
		}
		verified, err := s.store.MailcowDomains().VerifiedOwnership(ctx, tenantID, domain.DomainName, false)
		if err != nil {
			return repository.Job{}, err
		}
		if !verified {
			continue
		}
		lastJob, err = s.enqueueAgentActionJob(ctx, user, "mailcow_sync_aliases", &tenantID, map[string]any{
			"domain": domain.DomainName, "domain_id": domain.ID,
		})
		if err != nil {
			return repository.Job{}, err
		}
	}
	if lastJob.ID == 0 {
		return s.enqueueAgentActionJob(ctx, user, "mailcow_sync_aliases", &tenantID, map[string]any{"domain": "none"})
	}
	return lastJob, nil
}

func (s *Server) forwardingRuleForTenant(ctx context.Context, tenantID, id int64) (repository.EmailForwardRule, error) {
	rule, err := s.store.EmailForwardRules().ByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return rule, mailRequestError{http.StatusNotFound, "rule not found"}
	}
	if err == nil && rule.TenantID != tenantID {
		return rule, mailRequestError{http.StatusForbidden, "forbidden"}
	}
	return rule, err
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
	if mailconfig.Backend() == "docker-mailserver" {
		local := strings.ToLower(value[:at])
		if len(value) > 254 || len(local) > 64 || strings.HasPrefix(local, "-") ||
			(!(allowCatchAll && local == "") && !mailLocalPart.MatchString(local)) {
			return errors.New("invalid DMS forwarding email address")
		}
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

func (s *Server) sendPasskeyChallenge(w http.ResponseWriter, user repository.User, credentials []webauthnlib.Credential, ip, oidcSession string, totp bool) {
	ticket, options, err := s.beginPasskeyLogin(user, credentials, ip, oidcSession)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "init passkey challenge"})
		return
	}
	methods := []string{"passkey", "recovery_code"}
	if totp {
		methods = append(methods, "totp")
	}
	writeJSON(w, http.StatusOK, map[string]any{"mfa_required": true, "methods": methods, "mfa_ticket": ticket, "passkey_options": options})
}

func (s *Server) beginPasskeyLogin(user repository.User, credentials []webauthnlib.Credential, ip, oidcSession string) (string, protocol.CredentialAssertion, error) {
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
	s.pruneChallenges(time.Now())
	if len(s.loginChallenges) >= maxPendingChallenges {
		s.challengeMu.Unlock()
		return "", empty, errors.New("too many pending challenges")
	}
	s.loginChallenges[repository.TokenDigest(mfaTicket)] = pendingPasskeyLogin{
		OIDCSession:     oidcSession,
		PasswordVersion: repository.TokenDigest(user.PasswordHash),
		AccountKey:      loginAccountKey(user.Username),
		IP:              ip,
		UserID:          user.ID,
		SessionData:     sessionData,
		ExpiresAt:       time.Now().UTC().Add(5 * time.Minute),
	}
	s.challengeMu.Unlock()
	return mfaTicket, *options, nil
}

func (s *Server) takeRegistrationChallenge(session string) (pendingPasskeyLogin, bool) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	data, ok := s.registrationChallenges[session]
	delete(s.registrationChallenges, session)
	return data, ok
}

func (s *Server) takeLoginChallenge(ticket string) (pendingPasskeyLogin, bool) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	key := repository.TokenDigest(ticket)
	data, ok := s.loginChallenges[key]
	delete(s.loginChallenges, key)
	return data, ok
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

func canAccessTenant(user repository.User, tenantID int64) bool {
	if user.Role == repository.RoleAdmin {
		return true
	}
	return user.TenantID != nil && *user.TenantID == tenantID
}

func ptr[T any](v T) *T {
	return &v
}

func IsNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
