package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/panelsettings"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const setupCookieName = "hostkit_setup"

func (s *Server) registerSetup(mux *routeMux) {
	mux.Handle("/api/setup/status", s.withBrowserOrigin(http.HandlerFunc(s.handleSetupStatus), GET), sessionOnly)
	mux.Handle("/api/setup/unlock", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleSetupUnlock)), sessionOnly)
	mux.Handle("/api/setup/admin", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleSetupAdmin)), sessionOnly)
	mux.Handle("/api/setup/mfa/enroll", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleSetupMFAEnroll)), sessionOnly)
	mux.Handle("/api/setup/mfa/verify", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleSetupMFAVerify)), sessionOnly)
	mux.Handle("/api/setup/server", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleSetupServer)), sessionOnly)
	mux.Handle("/api/setup/integrations", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleSetupIntegrations)), sessionOnly)
	mux.Handle("/api/setup/validate", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleSetupValidate)), sessionOnly)
	mux.Handle("/api/setup/complete", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleSetupComplete)), sessionOnly)
	admin := s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleAdminSettings), repository.RoleAdmin)))
	mux.Handle("/api/admin/settings", s.withBrowserOrigin(admin, GET, PATCH), sessionOnly)
}

func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	required, completed, err := s.setupRequired(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"required": false, "completed": true, "signup_enabled": s.signupEnabled(r.Context())})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"required": required, "completed": completed, "signup_enabled": s.signupEnabled(r.Context()),
		"panel_host": s.setting(panelsettings.PanelHost), "public_url": s.setting(panelsettings.PublicURL),
	})
}

func (s *Server) handleSetupUnlock(w http.ResponseWriter, r *http.Request) {
	if !s.allowSetupRequest(w, r) {
		return
	}
	if err := s.requireOpenSetup(r.Context()); err != nil {
		writeJSON(w, http.StatusGone, map[string]string{"error": "setup is locked"})
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if !s.validSetupToken(r.Context(), req.Token) {
		_ = s.audit(r.Context(), nil, "setup.unlock", "setup", "denied", `{"reason":"bad_token"}`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid setup token"})
		return
	}
	s.setSetupCookie(w, req.Token)
	_ = s.audit(r.Context(), nil, "setup.unlock", "setup", "success", "{}")
	writeJSON(w, http.StatusOK, map[string]any{"unlocked": true, "step": s.setupStep(r.Context()), "require_admin_mfa": s.requireAdminMFA()})
}

func (s *Server) handleSetupAdmin(w http.ResponseWriter, r *http.Request) {
	if !s.requireSetupAccess(w, r) {
		return
	}
	var req struct {
		Email           string `json:"email"`
		Password        string `json:"password"`
		RequireAdminMFA *bool  `json:"require_admin_mfa"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if !notify.ValidAddress(email) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter a valid administrator email"})
		return
	}
	if err := strongPassword(req.Password); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "hash password failed"})
		return
	}
	var user repository.User
	err = s.store.WithDatabaseTransaction(r.Context(), 0, func(ctx context.Context) error {
		var err error
		user, err = s.store.Setup().CreatePlatformAdmin(ctx, repository.User{Role: repository.RoleAdmin, Username: email, PasswordHash: hash, Status: "active"})
		if err != nil || req.RequireAdminMFA == nil {
			return err
		}
		return s.store.PanelSettings().Put(ctx, repository.PanelSetting{Key: panelsettings.RequireAdminMFA, Value: stringifySetting(*req.RequireAdminMFA)})
	})
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "could not create administrator"})
		return
	}
	if req.RequireAdminMFA != nil {
		s.cacheAdminPolicy(stringifySetting(*req.RequireAdminMFA))
	}
	_ = s.store.Notifications().SetContact(r.Context(), user.ID, email)
	_ = s.audit(r.Context(), &user, "setup.admin.create", "user:"+user.Username, "success", "{}")
	writeJSON(w, http.StatusCreated, map[string]any{"username": user.Username, "mfa_optional": req.RequireAdminMFA == nil || !*req.RequireAdminMFA, "require_admin_mfa": s.requireAdminMFA()})
}

func (s *Server) handleSetupMFAEnroll(w http.ResponseWriter, r *http.Request) {
	if !s.requireSetupAccess(w, r) {
		return
	}
	admin, err := s.store.Setup().PlatformAdmin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "create the administrator first"})
		return
	}
	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "generate secret"})
		return
	}
	factor, err := s.store.AuthFactors().Create(r.Context(), repository.AuthFactor{UserID: admin.ID, Type: "totp", Secret: &secret, Enabled: false})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create factor"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"factor_id": factor.ID, "secret": secret, "otpauth_url": auth.BuildTOTPURI(secret, admin.Username, s.cfg.TOTPIssuer)})
}

func (s *Server) handleSetupMFAVerify(w http.ResponseWriter, r *http.Request) {
	if !s.requireSetupAccess(w, r) {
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
	admin, err := s.store.Setup().PlatformAdmin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "create the administrator first"})
		return
	}
	factor, err := s.store.AuthFactors().ByID(r.Context(), req.FactorID)
	if err != nil || factor.UserID != admin.ID || factor.Type != "totp" || factor.Secret == nil || !auth.VerifyTOTP(*factor.Secret, req.Code, time.Now()) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid authenticator code"})
		return
	}
	if applied, err := s.store.AuthFactors().EnableFirstFactor(r.Context(), factor.UserID, factor.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enable authenticator failed"})
		return
	} else if !applied && !factor.Enabled {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "MFA already enrolled"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true})
}

func (s *Server) handleSetupServer(w http.ResponseWriter, r *http.Request) {
	if !s.requireSetupAccess(w, r) {
		return
	}
	var req struct {
		RequireAdminMFA *bool  `json:"require_admin_mfa"`
		PanelHost       string `json:"panel_host"`
		PublicDomain    string `json:"public_domain"`
		ACMEEmail       string `json:"acme_email"`
		Timezone        string `json:"timezone"`
		DefaultPlanID   int64  `json:"default_plan_id"`
		MaxSites        int64  `json:"max_sites"`
		MaxDiskMB       int64  `json:"max_disk_mb"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	values := map[string]string{}
	if req.RequireAdminMFA != nil {
		values[panelsettings.RequireAdminMFA] = stringifySetting(*req.RequireAdminMFA)
	}
	if host := strings.TrimSpace(req.PanelHost); host != "" {
		if ip := net.ParseIP(host); ip == nil {
			normalized, err := normalizeHostname(host)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter a valid panel hostname or IP address"})
				return
			}
			host = normalized
		}
		values[panelsettings.PanelHost] = host
		scheme := "https"
		if s.setting(panelsettings.PublicURL) == "" && os.Getenv("COOKIE_INSECURE") == "1" {
			scheme = "http"
		}
		if ip := net.ParseIP(host); ip != nil && strings.Contains(host, ":") {
			values[panelsettings.PublicURL] = scheme + "://[" + host + "]"
		} else {
			values[panelsettings.PublicURL] = scheme + "://" + host
		}
	}
	if domain := strings.TrimSpace(req.PublicDomain); domain != "" {
		normalized, err := normalizeHostname(domain)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter a valid public domain"})
			return
		}
		values[panelsettings.PublicDomain] = normalized
	}
	if email := strings.TrimSpace(req.ACMEEmail); email != "" {
		if !notify.ValidAddress(email) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter a valid ACME email"})
			return
		}
		values[panelsettings.ACMEEmail] = email
	}
	if tz := strings.TrimSpace(req.Timezone); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter a valid timezone"})
			return
		}
		values[panelsettings.Timezone] = tz
	}
	if req.DefaultPlanID > 0 {
		values[panelsettings.SignupDefaultPlan] = strconv.FormatInt(req.DefaultPlanID, 10)
	}
	if req.MaxSites > 0 {
		values[panelsettings.DefaultMaxSites] = strconv.FormatInt(req.MaxSites, 10)
	}
	if req.MaxDiskMB > 0 {
		values[panelsettings.DefaultMaxDiskMB] = strconv.FormatInt(req.MaxDiskMB, 10)
	}
	if err := s.saveSettings(r.Context(), values); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save settings failed"})
		return
	}
	if err := s.applyDefaultPlanLimits(r.Context(), req.MaxSites, req.MaxDiskMB); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update default plan failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true})
}

func (s *Server) handleSetupIntegrations(w http.ResponseWriter, r *http.Request) {
	if !s.requireSetupAccess(w, r) {
		return
	}
	var req map[string]any
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	values := map[string]string{}
	for _, key := range []string{
		panelsettings.SMTPHost, panelsettings.SMTPPort, panelsettings.SMTPUsername, panelsettings.SMTPPassword, panelsettings.SMTPFrom,
		panelsettings.MailHost, panelsettings.WebmailHost, panelsettings.MailBackend, panelsettings.CloudflareToken,
		panelsettings.StripeSecret, panelsettings.StripeWebhook, panelsettings.StripePublishable,
		panelsettings.BackupS3Endpoint, panelsettings.BackupS3Bucket, panelsettings.BackupS3Region,
		panelsettings.BackupS3AccessKey, panelsettings.BackupS3SecretKey, panelsettings.BackupS3Prefix,
		panelsettings.SignupPlans,
	} {
		if raw, ok := req[strings.ToLower(key)]; ok {
			values[key] = stringifySetting(raw)
		}
		if raw, ok := req[key]; ok {
			values[key] = stringifySetting(raw)
		}
	}
	if enabled, ok := req["signup_enabled"]; ok {
		values[panelsettings.SignupEnabled] = panelsettings.NormalizeBool(stringifySetting(enabled))
	}
	if require, ok := req["signup_require_stripe"]; ok {
		values[panelsettings.SignupRequireStripe] = panelsettings.NormalizeBool(stringifySetting(require))
	}
	if free, ok := req["signup_allow_free"]; ok {
		values[panelsettings.SignupAllowFree] = panelsettings.NormalizeBool(stringifySetting(free))
	}
	if stringifySetting(req["stripe_secret_key"]) != "" || stringifySetting(req["STRIPE_SECRET_KEY"]) != "" {
		values[panelsettings.BillingProvider] = "stripe"
		public := s.setting(panelsettings.PublicURL)
		if public == "" {
			public = s.cfg.WebAuthnOrigin
		}
		if s.setting(panelsettings.StripeSuccessURL) == "" {
			values[panelsettings.StripeSuccessURL] = strings.TrimRight(public, "/") + "/billing"
			values[panelsettings.StripeCancelURL] = strings.TrimRight(public, "/") + "/billing"
		}
	}
	if err := s.saveSettings(r.Context(), values); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.ApplyRuntimeSettings(r.Context()); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true, "smtp_enabled": s.cfg.Notifications != nil && s.cfg.Notifications.Enabled(), "stripe_enabled": s.stripe() != nil})
}

func (s *Server) handleSetupValidate(w http.ResponseWriter, r *http.Request) {
	if !s.requireSetupAccess(w, r) {
		return
	}
	var req struct {
		Kind   string            `json:"kind"`
		Values map[string]string `json:"values"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	// A test must not persist an integration that may later be switched off.
	setting := func(key string) string {
		if req.Values != nil && !s.envLocked[key] {
			switch key {
			case panelsettings.SMTPHost, panelsettings.SMTPUsername, panelsettings.SMTPPassword, panelsettings.SMTPFrom,
				panelsettings.MailHost, panelsettings.WebmailHost, panelsettings.CloudflareToken,
				panelsettings.StripeSecret, panelsettings.StripeWebhook, panelsettings.BackupS3Endpoint,
				panelsettings.BackupS3Bucket, panelsettings.BackupS3AccessKey, panelsettings.BackupS3SecretKey:
				return strings.TrimSpace(req.Values[key])
			}
		}
		return s.setting(key)
	}
	var err error
	switch req.Kind {
	case "mail":
		for _, key := range []string{panelsettings.MailHost, panelsettings.WebmailHost} {
			if _, err = normalizeHostname(setting(key)); err != nil {
				err = errors.New("enter valid mail and webmail hostnames")
				break
			}
		}
	case "smtp":
		port := setting(panelsettings.SMTPPort)
		if port == "" {
			port = "587"
		}
		if port != "587" && port != "465" {
			err = errors.New("SMTP probe is limited to ports 587 and 465")
			break
		}
		err = notify.ProbeSMTP(ctx, notify.SMTPConfig{
			Host: setting(panelsettings.SMTPHost), Port: port,
			Username: setting(panelsettings.SMTPUsername), Password: setting(panelsettings.SMTPPassword),
			From: setting(panelsettings.SMTPFrom), PublicURL: setting(panelsettings.PublicURL),
		})
	case "cloudflare":
		token := setting(panelsettings.CloudflareToken)
		if token == "" {
			err = errors.New("Cloudflare token is missing")
		} else {
			err = dnsprovider.NewCloudflare(token).CheckAccess(ctx, os.Getenv("HOSTKIT_DNS_HEALTH_ZONE"))
		}
	case "stripe":
		secret := setting(panelsettings.StripeSecret)
		webhook := setting(panelsettings.StripeWebhook)
		if secret == "" || webhook == "" {
			err = errors.New("Stripe secret and webhook secrets are required")
		} else {
			_, err = billing.NewStripe(billing.StripeConfig{SecretKey: secret, WebhookSecret: webhook, SuccessURL: firstNonEmpty(setting(panelsettings.StripeSuccessURL), "https://localhost/billing"), CancelURL: firstNonEmpty(setting(panelsettings.StripeCancelURL), "https://localhost/billing")})
		}
	case "s3":
		if setting(panelsettings.BackupS3Endpoint) == "" || setting(panelsettings.BackupS3Bucket) == "" || setting(panelsettings.BackupS3AccessKey) == "" || setting(panelsettings.BackupS3SecretKey) == "" {
			err = errors.New("S3 endpoint, bucket, access key and secret are required")
		} else if !strings.HasPrefix(setting(panelsettings.BackupS3Endpoint), "https://") {
			err = errors.New("S3 endpoint must use HTTPS")
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown validation kind"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSetupComplete(w http.ResponseWriter, r *http.Request) {
	if !s.requireSetupAccess(w, r) {
		return
	}
	admin, err := s.store.Setup().PlatformAdmin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "create the administrator first"})
		return
	}
	if err := s.ApplyRuntimeSettings(r.Context()); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	prefix := ""
	loginRequired := false
	if s.requireAdminMFA() {
		factors, err := s.store.AuthFactors().ListByUserID(r.Context(), admin.ID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load authentication factors"})
			return
		}
		totp, passkey := enabledMethods(factors)
		if passkey {
			// Setup does not perform a WebAuthn assertion. An existing key needs a normal login.
			loginRequired = true
		} else if totp {
			prefix = mfaSessionPrefix
		} else {
			prefix = enrollmentSessionPrefix
		}
	}
	_ = s.checkReadiness(r.Context())
	if err := s.store.Setup().Complete(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "complete setup failed"})
		return
	}
	s.clearSetupCookie(w)
	_ = s.audit(r.Context(), &admin, "setup.complete", "setup", "success", "{}")
	if loginRequired {
		writeJSON(w, http.StatusOK, map[string]bool{"login_required": true})
		return
	}
	s.createSessionAndRespond(w, r, admin, prefix, `{"setup":true}`)
}

func (s *Server) handleAdminSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, s.publicSettings(r.Context()))
		return
	}
	var req map[string]any
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	values := map[string]string{}
	for key, raw := range req {
		canon := strings.ToUpper(key)
		if !panelsettings.Known(key) && panelsettings.Known(canon) {
			key = canon
		}
		if !panelsettings.Known(key) {
			continue
		}
		if key == panelsettings.RequireAdminMFA {
			if _, ok := raw.(bool); !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "require_admin_mfa must be a boolean"})
				return
			}
		}
		values[key] = stringifySetting(raw)
	}
	if err := s.saveSettings(r.Context(), values); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.ApplyRuntimeSettings(r.Context()); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	p := principalFromContext(r.Context())
	_ = s.audit(r.Context(), &p.User, "admin.settings.update", "settings", "success", "{}")
	writeJSON(w, http.StatusOK, s.publicSettings(r.Context()))
}

func (s *Server) BootstrapSetup(ctx context.Context) error {
	if s.store.Setup() == nil {
		return nil
	}
	for _, key := range panelsettings.Keys() {
		if key != panelsettings.RequireAdminMFA && os.Getenv(key) != "" {
			s.envLocked[key] = true
		}
	}
	exists, err := s.store.Setup().PlatformAdminExists(ctx)
	if err != nil {
		return err
	}
	state, err := s.store.Setup().State(ctx)
	if err != nil {
		return err
	}
	if exists && !state.Completed && state.TokenHash == "" && os.Getenv("HOSTKIT_SETUP_TOKEN") == "" {
		if err := s.store.Setup().Complete(ctx); err != nil {
			return err
		}
	}
	if !exists && !state.Completed {
		token := strings.TrimSpace(os.Getenv("HOSTKIT_SETUP_TOKEN"))
		if token == "" && state.TokenHash == "" {
			generated, err := auth.NewToken(24)
			if err != nil {
				return err
			}
			token = generated
			if path := os.Getenv("HOSTKIT_SETUP_TOKEN_FILE"); path != "" {
				_ = os.WriteFile(path, []byte(token+"\n"), 0o600)
			}
		}
		if token != "" {
			if err := s.store.Setup().SaveTokenHash(ctx, hashSetupToken(token)); err != nil {
				return err
			}
		}
	}
	return s.ApplyRuntimeSettings(ctx)
}

func (s *Server) ApplyRuntimeSettings(ctx context.Context) error {
	items, err := s.store.PanelSettings().List(ctx)
	if err != nil {
		return err
	}
	next := map[string]string{}
	for _, item := range items {
		value := item.Value
		if item.Secret && s.cfg.JobSecrets != nil && strings.HasPrefix(value, "enc:v1:") {
			plain, err := s.cfg.JobSecrets.Open(value, []byte("panel-setting:"+item.Key))
			if err != nil {
				return err
			}
			value = string(plain)
		}
		next[item.Key] = value
	}
	s.runtimeMu.Lock()
	s.runtimeSettings = next
	s.runtimeMu.Unlock()

	if s.cfg.Notifications != nil {
		host := s.setting(panelsettings.SMTPHost)
		if host == "" {
			_ = s.cfg.Notifications.ConfigureSMTP(notify.SMTPConfig{})
		} else {
			publicURL := s.setting(panelsettings.PublicURL)
			if publicURL == "" {
				publicURL = os.Getenv("HOSTKIT_PUBLIC_URL")
			}
			if err := s.cfg.Notifications.ConfigureSMTP(notify.SMTPConfig{
				Host: host, Port: s.setting(panelsettings.SMTPPort), Username: s.setting(panelsettings.SMTPUsername),
				Password: s.setting(panelsettings.SMTPPassword), From: s.setting(panelsettings.SMTPFrom), PublicURL: publicURL,
			}); err != nil {
				return err
			}
		}
	}
	if provider := s.setting(panelsettings.BillingProvider); provider == "stripe" || s.setting(panelsettings.StripeSecret) != "" {
		success := firstNonEmpty(s.setting(panelsettings.StripeSuccessURL), strings.TrimRight(firstNonEmpty(s.setting(panelsettings.PublicURL), s.cfg.WebAuthnOrigin), "/")+"/billing")
		cancel := firstNonEmpty(s.setting(panelsettings.StripeCancelURL), success)
		stripeBilling, err := billing.NewStripe(billing.StripeConfig{
			SecretKey: s.setting(panelsettings.StripeSecret), WebhookSecret: s.setting(panelsettings.StripeWebhook),
			ConnectWebhookSecret: firstNonEmpty(s.setting(panelsettings.StripeConnectWebhook), os.Getenv("HOSTKIT_STRIPE_CONNECT_WEBHOOK_SECRET")),
			PublishableKey:       s.setting(panelsettings.StripePublishable), SuccessURL: success, CancelURL: cancel,
			Grace: 7 * 24 * time.Hour,
		})
		if err != nil {
			return err
		}
		s.runtimeMu.Lock()
		s.cfg.Stripe = stripeBilling
		s.runtimeMu.Unlock()
	}
	return s.writeRuntimeEnv()
}

func (s *Server) saveSettings(ctx context.Context, values map[string]string) error {
	for key, value := range values {
		if !panelsettings.Known(key) {
			continue
		}
		if s.envLocked[key] && os.Getenv(key) != "" {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			_ = s.store.PanelSettings().Delete(ctx, key)
			continue
		}
		stored := value
		secret := panelsettings.Secret(key)
		if secret {
			if s.cfg.JobSecrets == nil {
				return errors.New("secret storage unavailable")
			}
			sealed, err := s.cfg.JobSecrets.Seal([]byte(value), []byte("panel-setting:"+key))
			if err != nil {
				return err
			}
			stored = sealed
		}
		if err := s.store.PanelSettings().Put(ctx, repository.PanelSetting{Key: key, Value: stored, Secret: secret}); err != nil {
			return err
		}
		if key == panelsettings.RequireAdminMFA {
			s.cacheAdminPolicy(value)
		}
	}
	return nil
}

func (s *Server) cacheAdminPolicy(value string) {
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	s.runtimeSettings[panelsettings.RequireAdminMFA] = value
}

// Unlike integration settings, an explicit platform policy overrides the environment default.
func (s *Server) requireAdminMFA() bool {
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	if value, ok := s.runtimeSettings[panelsettings.RequireAdminMFA]; ok {
		return value != "0"
	}
	return !s.cfg.DisableAdminMFA
}

func (s *Server) publicSettings(ctx context.Context) map[string]any {
	out := map[string]any{"signup_enabled": s.signupEnabled(ctx), "env_precedence": []string{}}
	for _, key := range panelsettings.Keys() {
		value := s.setting(key)
		locked := s.envLocked[key]
		if locked {
			out["env_precedence"] = append(out["env_precedence"].([]string), key)
		}
		if panelsettings.Secret(key) {
			out[strings.ToLower(key)+"_configured"] = value != ""
			continue
		}
		out[strings.ToLower(key)] = value
	}
	out["require_admin_mfa"] = s.requireAdminMFA()
	plans, _ := s.store.Plans().List(ctx)
	out["plans"] = plans
	return out
}

func (s *Server) setupRequired(ctx context.Context) (bool, bool, error) {
	state, err := s.store.Setup().State(ctx)
	if err != nil {
		return false, true, err
	}
	exists, err := s.store.Setup().PlatformAdminExists(ctx)
	if err != nil {
		return false, true, err
	}
	if state.Completed {
		return false, true, nil
	}
	if exists && state.TokenHash == "" {
		return false, true, nil
	}
	return true, false, nil
}

func (s *Server) requireOpenSetup(ctx context.Context) error {
	required, _, err := s.setupRequired(ctx)
	if err != nil {
		return err
	}
	if !required {
		return errors.New("setup locked")
	}
	return nil
}

func (s *Server) requireSetupAccess(w http.ResponseWriter, r *http.Request) bool {
	if !s.allowSetupRequest(w, r) {
		return false
	}
	if err := s.requireOpenSetup(r.Context()); err != nil {
		writeJSON(w, http.StatusGone, map[string]string{"error": "setup is locked"})
		return false
	}
	token := r.Header.Get("X-Setup-Token")
	if token == "" {
		if cookie, err := r.Cookie(setupCookieName); err == nil {
			token = cookie.Value
		}
	}
	if !s.validSetupToken(r.Context(), token) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "setup token required"})
		return false
	}
	return true
}

func (s *Server) validSetupToken(ctx context.Context, token string) bool {
	state, err := s.store.Setup().State(ctx)
	if err != nil || state.Completed || state.TokenHash == "" || token == "" {
		return false
	}
	sum := hashSetupToken(token)
	return subtle.ConstantTimeCompare([]byte(sum), []byte(state.TokenHash)) == 1
}

func (s *Server) allowSetupRequest(w http.ResponseWriter, r *http.Request) bool {
	bucket := "setup:"
	// Allow testing all five draft integrations without spending the wizard's save budget.
	if r.URL.Path == "/api/setup/validate" {
		bucket = "setup-validate:"
	}
	if s.setupLimiter != nil && !s.setupLimiter.Allow(bucket+s.clientIP(r), time.Now()) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many setup attempts"})
		return false
	}
	return true
}

func (s *Server) setSetupCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{Name: setupCookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.cfg.CookieSecure, MaxAge: 3600})
}

func (s *Server) clearSetupCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: setupCookieName, Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.cfg.CookieSecure, MaxAge: -1})
}

func (s *Server) setupStep(ctx context.Context) int {
	exists, _ := s.store.Setup().PlatformAdminExists(ctx)
	if !exists {
		return 1
	}
	if s.setting(panelsettings.PanelHost) == "" {
		return 2
	}
	return 3
}

func (s *Server) setting(key string) string {
	if s.envLocked[key] {
		if value := os.Getenv(key); value != "" {
			return value
		}
	}
	if value := os.Getenv(key); value != "" && s.envLocked[key] {
		return value
	}
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	if value := s.runtimeSettings[key]; value != "" {
		return value
	}
	return os.Getenv(key)
}

func (s *Server) cloudflareToken() string {
	if token := s.setting(panelsettings.CloudflareToken); token != "" {
		return token
	}
	return os.Getenv("HOSTKIT_CLOUDFLARE_TOKEN")
}

func (s *Server) signupEnabled(ctx context.Context) bool {
	return panelsettings.NormalizeBool(s.setting(panelsettings.SignupEnabled)) == "1"
}

func (s *Server) applyDefaultPlanLimits(ctx context.Context, maxSites, maxDisk int64) error {
	if maxSites <= 0 && maxDisk <= 0 {
		return nil
	}
	plan, err := s.store.Plans().ByID(ctx, 1)
	if err != nil {
		return err
	}
	if maxSites > 0 {
		plan.Limits["max_sites"] = maxSites
	}
	if maxDisk > 0 {
		plan.Limits["max_disk_mb"] = maxDisk
	}
	_, err = s.store.Plans().Save(ctx, plan)
	return err
}

func (s *Server) writeRuntimeEnv() error {
	path := os.Getenv("HOSTKIT_RUNTIME_ENV")
	if path == "" {
		return nil
	}
	var b strings.Builder
	for _, key := range []string{
		panelsettings.MailHost, panelsettings.WebmailHost, panelsettings.MailBackend,
		panelsettings.BackupS3Endpoint, panelsettings.BackupS3Bucket, panelsettings.BackupS3Region,
		panelsettings.BackupS3AccessKey, panelsettings.BackupS3SecretKey, panelsettings.BackupS3Prefix,
	} {
		if value := s.setting(key); value != "" {
			fmt.Fprintf(&b, "%s=%s\n", key, value)
		}
	}
	if err := os.MkdirAll(filepathDir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepathDir(path), ".runtime-env-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.WriteString(b.String()); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Chmod(path, 0o600)
}

func filepathDir(path string) string { return filepath.Dir(path) }

func hashSetupToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func strongPassword(password string) error {
	if len(password) < 12 {
		return errors.New("password must be at least 12 characters")
	}
	var upper, lower, digit bool
	for _, r := range password {
		switch {
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= '0' && r <= '9':
			digit = true
		}
	}
	if !upper || !lower || !digit {
		return errors.New("password must include upper, lower, and numeric characters")
	}
	return nil
}

func stringifySetting(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if v {
			return "1"
		}
		return "0"
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case json.Number:
		return v.String()
	default:
		return fmt.Sprint(v)
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
