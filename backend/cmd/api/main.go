package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/emanuele/hostkit/backend"
	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/api"
	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/mailconfig"
	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/oidc"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage"
	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	mode := agentclient.HostMode()
	if mode != "systemd" && mode != "container" {
		slog.Error("HOSTKIT_HOST_MODE must be systemd or container")
		os.Exit(1)
	}
	slog.Info("configured host mode", "host_mode", mode)
	secrets, err := secretbox.FromEnv(slog.Default())
	if err != nil {
		slog.Error("job encryption setup failed", "error", err)
		os.Exit(1)
	}

	addr := envOrDefault("API_ADDR", ":8080")
	dbPath := storage.DSN()
	backupsEnabled := os.Getenv("HOSTKIT_BACKUPS_ENABLED") == "1"
	if backupsEnabled && os.Getenv("HOSTKIT_SECRET_KEY") == "" {
		slog.Error("backups require a persistent HOSTKIT_SECRET_KEY")
		os.Exit(1)
	}
	agentURL := envOrDefault("AGENT_URL", "https://localhost:8081")

	// --- Startup config validation (P2.6) ---
	rpID := envOrDefault("WEBAUTHN_RPID", "localhost")
	if rpID == "" {
		slog.Error("WEBAUTHN_RPID must not be empty")
		os.Exit(1)
	}

	if _, err := mailconfig.Webmail(); err != nil {
		slog.Error("webmail configuration", "error", err)
		os.Exit(1)
	}
	if mailconfig.Backend() == "docker-mailserver" && mailconfig.WebmailURL() != "" && !mailconfig.SSOConfigured() {
		slog.Warn("Roundcube webmail SSO is disabled until HOSTKIT_WEBMAIL_SSO_SECRET is set")
	}

	var store repository.Store
	dbDriver := storage.Driver(dbPath)
	db, err := sql.Open(dbDriver, dbPath)
	if err != nil {
		slog.Error("open database", "driver", dbDriver, "error", err)
		os.Exit(1)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		slog.Error("database ping failed", "driver", dbDriver, "error", err)
		os.Exit(1)
	}
	slog.Info("database connected", "driver", dbDriver)
	switch dbDriver {
	case "postgres":
		store = postgres.NewStore(db)
	default:
		store = sqlite.NewStore(db)
	}

	if err := jobs.BackfillSecrets(context.Background(), db, dbDriver, secrets); err != nil {
		slog.Error("upgrade legacy job secrets failed", "error", err)
		os.Exit(1)
	}

	agentClient := agentclient.New(agentURL, os.Getenv("AGENT_SHARED_TOKEN"))
	if err := agentClient.ConfigError(); err != nil {
		slog.Error("agent transport configuration failed", "error", err)
		os.Exit(1)
	}

	grace, err := time.ParseDuration(envOrDefault("HOSTKIT_DOMAIN_PROOF_GRACE", "168h"))
	if err != nil || grace < time.Second {
		slog.Error("HOSTKIT_DOMAIN_PROOF_GRACE must be a duration of at least one second")
		os.Exit(1)
	}
	cleanupMaxOpens, err := strconv.Atoi(envOrDefault("HOSTKIT_PG_CLEANUP_MAX_OPENS", "3"))
	if err != nil || cleanupMaxOpens < 1 {
		slog.Error("HOSTKIT_PG_CLEANUP_MAX_OPENS must be a positive integer")
		os.Exit(1)
	}
	cleanupPeriod, err := time.ParseDuration(envOrDefault("HOSTKIT_PG_CLEANUP_PERIOD", "24h"))
	if err != nil || cleanupPeriod < time.Second {
		slog.Error("HOSTKIT_PG_CLEANUP_PERIOD must be at least one second")
		os.Exit(1)
	}
	var stripeBilling *billing.Stripe
	var gatewayBilling *billing.Gateway
	billingProvider := envOrDefault("HOSTKIT_BILLING_PROVIDER", envOrDefault("BILLING_PROVIDER", "none"))
	switch billingProvider {
	case "none", "":
	case "stripe":
		stripeGrace, err := time.ParseDuration(envOrDefault("STRIPE_GRACE_PERIOD", "168h"))
		if err != nil || stripeGrace < time.Second {
			slog.Error("STRIPE_GRACE_PERIOD must be a duration of at least one second")
			os.Exit(1)
		}
		stripeBilling, err = billing.NewStripe(billing.StripeConfig{
			SecretKey: os.Getenv("STRIPE_SECRET_KEY"), WebhookSecret: os.Getenv("STRIPE_WEBHOOK_SECRET"),
			ConnectWebhookSecret: os.Getenv("HOSTKIT_STRIPE_CONNECT_WEBHOOK_SECRET"),
			PublishableKey:       os.Getenv("STRIPE_PUBLISHABLE_KEY"), SuccessURL: os.Getenv("STRIPE_SUCCESS_URL"),
			CancelURL: os.Getenv("STRIPE_CANCEL_URL"), Grace: stripeGrace,
			AutomaticTax:        os.Getenv("STRIPE_AUTOMATIC_TAX") == "1",
			AllowPromotionCodes: os.Getenv("STRIPE_ALLOW_PROMOTION_CODES") == "1",
			TaxRateIDs:          strings.FieldsFunc(os.Getenv("STRIPE_TAX_RATE_IDS"), func(r rune) bool { return r == ',' || unicode.IsSpace(r) }),
		})
		if err != nil {
			slog.Error("Stripe billing configuration failed", "error", err)
			os.Exit(1)
		}
	case "payment_gateway":
		gatewayGrace, err := time.ParseDuration(envOrDefault("HOSTKIT_PAYMENT_GATEWAY_GRACE_PERIOD", envOrDefault("STRIPE_GRACE_PERIOD", "168h")))
		if err != nil || gatewayGrace < time.Second {
			slog.Error("HOSTKIT_PAYMENT_GATEWAY_GRACE_PERIOD must be a duration of at least one second")
			os.Exit(1)
		}
		gatewayBilling, err = billing.NewGateway(billing.GatewayConfig{
			BaseURL: os.Getenv("HOSTKIT_PAYMENT_GATEWAY_URL"), APIKey: os.Getenv("HOSTKIT_PAYMENT_GATEWAY_API_KEY"),
			WebhookSecret: os.Getenv("HOSTKIT_PAYMENT_GATEWAY_WEBHOOK_SECRET"),
			SuccessURL:    firstNonEmpty(os.Getenv("HOSTKIT_PAYMENT_GATEWAY_SUCCESS_URL"), os.Getenv("STRIPE_SUCCESS_URL")),
			PortalURL:     os.Getenv("HOSTKIT_PAYMENT_GATEWAY_PORTAL_URL"), Grace: gatewayGrace,
		})
		if err != nil {
			slog.Error("payment gateway billing configuration failed", "error", err)
			os.Exit(1)
		}
	default:
		slog.Error("billing provider must be none, stripe or payment_gateway")
		os.Exit(1)
	}
	oidcCfg, err := oidc.ConfigFromEnv(os.Getenv)
	if err != nil {
		slog.Error("OIDC configuration failed", "error", err)
		os.Exit(1)
	}
	var oidcClient *oidc.Client
	if oidcCfg.Enabled {
		if oidcCfg.FrontendURL == "" {
			oidcCfg.FrontendURL = envOrDefault("WEBAUTHN_ORIGIN", "http://localhost:3000")
		}
		oidcClient, err = oidc.New(oidcCfg, nil)
		if err != nil {
			slog.Error("OIDC client setup failed", "error", err)
			os.Exit(1)
		}
	}
	keyConfig, err := apikeys.ConfigFromEnv()
	if err != nil {
		slog.Error("API key configuration failed", "error", err)
		os.Exit(1)
	}
	notifications, err := notify.FromEnv(store, secrets)
	if err != nil || (notifications.Enabled() && os.Getenv("HOSTKIT_SECRET_KEY") == "") {
		slog.Error("notification setup failed; SMTP requires valid configuration and a persistent HOSTKIT_SECRET_KEY", "error", err)
		os.Exit(1)
	}
	srv := api.NewServer(store, api.Config{
		Notifications:           notifications,
		APIKeys:                 keyConfig,
		PostgresCleanupMaxOpens: cleanupMaxOpens,
		PostgresCleanupPeriod:   cleanupPeriod,
		Stripe:                  stripeBilling,
		PaymentGateway:          gatewayBilling,
		OIDC:                    oidcClient,
		JobSecrets:              secrets,
		TrustedProxyCIDRs:       os.Getenv("TRUSTED_PROXY_CIDRS"),
		BackupsEnabled:          backupsEnabled,
		BillingDeliveryEnabled:  os.Getenv("BILLING_WEBHOOK_URL") != "",
		AgentClient:             agentClient,
		SessionTTL:              24 * time.Hour,
		DomainProofGrace:        grace,
		CookieSecure:            os.Getenv("COOKIE_INSECURE") == "",
		TOTPIssuer:              envOrDefault("TOTP_ISSUER", "HostKit"),
		WebAuthnRPID:            rpID,
		WebAuthnOrigin:          envOrDefault("WEBAUTHN_ORIGIN", "http://localhost:3000"),
		WebAuthnDisplayName:     envOrDefault("WEBAUTHN_DISPLAY_NAME", "HostKit"),
	})
	srv.SetDBPinger(db)
	if err := srv.BootstrapSetup(context.Background()); err != nil {
		slog.Error("first-run setup bootstrap failed", "error", err)
		os.Exit(1)
	}
	if err := srv.ConfigureDomainDNS(envOrDefault("HOSTKIT_DNS_RESOLVERS", "1.1.1.1,8.8.8.8"), os.Getenv("HOSTKIT_PUBLIC_IPS")); err != nil {
		slog.Error("website DNS configuration", "error", err)
		os.Exit(1)
	}

	mailConfigured := mailconfig.Configured()
	var dnsCheck func(context.Context) error
	zone, token := os.Getenv("HOSTKIT_DNS_HEALTH_ZONE"), os.Getenv("HOSTKIT_CLOUDFLARE_TOKEN")
	if zone != "" || token != "" {
		provider := dnsprovider.NewCloudflare(token)
		dnsCheck = func(ctx context.Context) error { return provider.CheckAccess(ctx, zone) }
	}
	srv.ConfigureReadiness(func(ctx context.Context) error { return backend.CheckSchema(ctx, db, dbDriver) }, agentClient.CheckReadiness, dnsCheck, mailConfigured)
	srv.ConfigureHostReadiness(agentClient.HostReadiness)
	cooldown, err := time.ParseDuration(envOrDefault("ALERT_COOLDOWN", "1h"))
	if err != nil || cooldown < time.Minute {
		slog.Error("ALERT_COOLDOWN must be a duration of at least one minute")
		os.Exit(1)
	}
	var send func(context.Context, alerting.Event) error
	if endpoint := os.Getenv("ALERT_WEBHOOK_URL"); endpoint != "" {
		webhook, err := alerting.NewWebhook(endpoint, os.Getenv("ALERT_WEBHOOK_SECRET"), os.Getenv("ALERT_ALLOW_PRIVATE") == "1")
		if err != nil {
			slog.Error("alert webhook configuration failed", "error", err)
			os.Exit(1)
		}
		send = webhook.Send
	}
	var billingWebhook *alerting.Webhook
	if endpoint := os.Getenv("BILLING_WEBHOOK_URL"); endpoint != "" {
		billingWebhook, err = alerting.NewWebhook(endpoint, os.Getenv("BILLING_WEBHOOK_SECRET"), false)
		if err != nil {
			slog.Error("billing webhook configuration failed", "error", err)
			os.Exit(1)
		}
	}
	notifier := alerting.NewPersisted(cooldown, send, alerting.SQLState{DB: db})
	srv.ConfigureOperations(store.Operations(), notifier)
	srv.ConfigureDiskMonitoring(os.Getenv("HOSTKIT_MONITOR_DISK_PATH"))
	metricsListener, err := net.Listen("tcp", api.MetricsAddrFromEnv(os.Getenv, "127.0.0.1:9090"))
	if err != nil {
		slog.Error("metrics listener failed", "error", err)
		os.Exit(1)
	}
	metricsSrv := &http.Server{Handler: srv.MetricsHandler(api.MetricsTokenFromEnv(os.Getenv)), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
	go func() {
		if err := metricsSrv.Serve(metricsListener); err != nil && err != http.ErrServerClosed {
			slog.Error("metrics listener stopped", "error", err)
		}
	}()

	worker := jobs.NewWorker(store, agentClient, slog.Default(), secrets)
	deletionCooldown, err := time.ParseDuration(envOrDefault("TENANT_DELETION_NAME_COOLDOWN", "720h"))
	cancelMode := envOrDefault("TENANT_DELETION_STRIPE_CANCEL", "immediate")
	if err != nil || deletionCooldown <= 0 || (cancelMode != "immediate" && cancelMode != "period_end") {
		slog.Error("invalid tenant deletion configuration")
		os.Exit(1)
	}
	var cancellation jobs.SubscriptionCanceler
	if stripeBilling != nil {
		cancellation = stripeBilling
	}
	worker.ConfigureTenantDeletion(deletionCooldown, cancellation, cancelMode == "period_end")
	recreation, err := jobs.LoadRecreationConfig()
	if err != nil {
		slog.Error("invalid recreation configuration", "error", err)
		os.Exit(1)
	}
	worker.ConfigureRecreation(recreation, notifier)
	worker.ConfigureNotifications(notifications)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go notifications.Run(ctx)
	go srv.RunForgotPassword(ctx)
	go srv.RunBillingUsage(ctx)
	go srv.RunStripeBilling(ctx)
	if stripeBilling != nil || gatewayBilling != nil {
		slog.Info("hosted billing enabled", "provider", billingProvider)
	}
	if oidcClient != nil {
		slog.Info("OIDC SSO enabled", "issuer", oidcCfg.Issuer)
	}
	if billingWebhook != nil {
		go billing.Run(ctx, store.Billing(), billingWebhook.SendJSON)
	}
	reconcileInterval, err := time.ParseDuration(envOrDefault("HOSTKIT_RECONCILE_INTERVAL", "30m"))
	if err != nil || reconcileInterval < 0 || (reconcileInterval > 0 && reconcileInterval < time.Minute) {
		slog.Error("HOSTKIT_RECONCILE_INTERVAL must be 0 or a duration of at least one minute")
		os.Exit(1)
	}
	quotaInterval, err := time.ParseDuration(envOrDefault("HOSTKIT_DB_USAGE_INTERVAL", "5m"))
	if err != nil || quotaInterval < 0 {
		slog.Error("invalid HOSTKIT_DB_USAGE_INTERVAL")
		os.Exit(1)
	}
	resumePercent, err := strconv.Atoi(envOrDefault("HOSTKIT_DB_QUOTA_RESUME_PERCENT", "90"))
	if err != nil || resumePercent < 1 || resumePercent > 99 {
		slog.Error("HOSTKIT_DB_QUOTA_RESUME_PERCENT must be between 1 and 99")
		os.Exit(1)
	}
	worker.ConfigureQuotaResume(resumePercent)
	srv.ConfigurePostgresCleanup(worker)
	go worker.RunPostgresCleanupExpiry(ctx)
	if reconcileInterval > 0 {
		go worker.RunReconciler(ctx, reconcileInterval)
	}

	go worker.Start(ctx, 2*time.Second)
	go worker.StartTenantDeletion(ctx, 2*time.Second)
	go worker.StartCron(ctx)
	go worker.StartCPanelImports(ctx, 2*time.Second)
	go worker.StartCPanelPulls(ctx, 2*time.Second)
	go worker.RunBackupWorker(ctx, backupsEnabled)
	go worker.RunTenantBackupExpiry(ctx)
	if backupsEnabled {
		go worker.RunBackupScheduler(ctx)
	}

	if quotaInterval > 0 {
		go worker.RunDatabaseUsage(ctx, quotaInterval, resumePercent)
	}
	go srv.RunDomainChecks(ctx)
	if mailConfigured {
		go srv.RunMailChecks(ctx)
	}
	go srv.RunOperations(ctx)

	// --- Agent health monitor (every 30s) ---
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				agents, err := store.Agents().List(ctx)
				if err != nil {
					continue
				}
				for _, a := range agents {
					hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
					client := agentclient.New(a.URL, a.Token)
					if a.SigningKeyID != "" || a.TLSSAN != "" {
						client = agentclient.NewForNode(a.URL, a.Token, a.SigningKeyID, "", 0, a.TLSSAN, nil)
					}
					err := client.Ping(hctx)
					if err == nil {
						report, capErr := client.Capabilities(hctx)
						if capErr == nil {
							raw, _ := json.Marshal(report.AllowedActions)
							_ = store.Agents().UpdateHeartbeat(ctx, a.ID, report.AgentBuild, report.ProtocolVersion, string(raw), report.HostMode, report.Arch)
						} else {
							_ = store.Agents().TouchLastSeen(ctx, a.ID)
						}
					} else if a.Status == "active" {
						slog.Warn("registered agent unreachable", "agent_id", a.ID)
					}
					cancel()
				}
			}
		}
	}()

	auditRetention, err := strconv.Atoi(envOrDefault("HOSTKIT_AUDIT_RETENTION_DAYS", "365"))
	if err != nil || auditRetention < 1 {
		slog.Error("HOSTKIT_AUDIT_RETENTION_DAYS must be a positive integer")
		os.Exit(1)
	}

	// --- Daily maintenance goroutine ---
	go func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				// Audit log retention
				deleted, err := store.AuditLogs().DeleteOlderThanDays(ctx, auditRetention)
				if err != nil {
					slog.Error("audit log cleanup", "error", err)
				} else if deleted > 0 {
					slog.Info("audit log cleanup", "deleted", deleted)
				}

				// Resource usage cleanup (keep 90 days)
				rusageDel, err := store.ResourceUsages().DeleteOlderThanDays(ctx, 90)
				if err != nil {
					slog.Error("resource usage cleanup", "error", err)
				} else if rusageDel > 0 {
					slog.Info("resource usage cleanup", "deleted", rusageDel)
				}

			}
		}
	}()

	httpSrv := &http.Server{
		Addr:         addr,
		Handler:      srv.Handler(),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		slog.Info("shutting down HTTP server")
		_ = metricsSrv.Shutdown(shutdownCtx)
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	slog.Info("hostkit-api listening", "addr", addr)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
