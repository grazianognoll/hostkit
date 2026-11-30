package main

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/api"
	"github.com/emanuele/hostkit/backend/internal/jobs"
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
	agentURL := envOrDefault("AGENT_URL", "http://localhost:8081")

	// --- Startup config validation (P2.6) ---
	rpID := envOrDefault("WEBAUTHN_RPID", "localhost")
	if rpID == "" {
		slog.Error("WEBAUTHN_RPID must not be empty")
		os.Exit(1)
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

	// Validate agent reachability at startup (warn, don't block)
	agentClient := agentclient.New(agentURL, os.Getenv("AGENT_SHARED_TOKEN"))
	if resp, err := http.Get(agentURL + "/healthz"); err != nil {
		slog.Warn("agent not reachable at startup", "url", agentURL, "error", err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			slog.Warn("agent health check returned non-200", "url", agentURL, "status", resp.StatusCode)
		} else {
			slog.Info("agent reachable", "url", agentURL)
		}
	}

	srv := api.NewServer(store, api.Config{
		JobSecrets:          secrets,
		BackupsEnabled:      backupsEnabled,
		AgentClient:         agentClient,
		SessionTTL:          24 * time.Hour,
		CookieSecure:        os.Getenv("COOKIE_INSECURE") == "",
		TOTPIssuer:          envOrDefault("TOTP_ISSUER", "HostKit"),
		WebAuthnRPID:        rpID,
		WebAuthnOrigin:      envOrDefault("WEBAUTHN_ORIGIN", "http://localhost:3000"),
		WebAuthnDisplayName: envOrDefault("WEBAUTHN_DISPLAY_NAME", "HostKit"),
	})
	srv.SetDBPinger(db)
	if err := srv.ConfigureDomainDNS(envOrDefault("HOSTKIT_DNS_RESOLVERS", "1.1.1.1,8.8.8.8"), os.Getenv("HOSTKIT_PUBLIC_IPS")); err != nil {
		slog.Error("website DNS configuration", "error", err)
		os.Exit(1)
	}

	worker := jobs.NewWorker(store, agentClient, slog.Default(), secrets)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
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
	if reconcileInterval > 0 {
		go worker.RunReconciler(ctx, reconcileInterval)
	}

	go worker.Start(ctx, 2*time.Second)
	go worker.RunBackupWorker(ctx, backupsEnabled)
	if backupsEnabled {
		go worker.RunBackupScheduler(ctx)
	}

	if quotaInterval > 0 {
		go worker.RunDatabaseUsage(ctx, quotaInterval, resumePercent)
	}
	go srv.RunDomainChecks(ctx)
	go srv.RunMailChecks(ctx)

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
					req, reqErr := http.NewRequestWithContext(hctx, http.MethodGet, a.URL+"/healthz", nil)
					if reqErr != nil {
						cancel()
						continue
					}
					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						if a.Status == "active" {
							slog.Warn("agent unreachable", "agent", a.Name, "url", a.URL, "error", err)
						}
						cancel()
						continue
					}
					resp.Body.Close()
					cancel()
					if resp.StatusCode == http.StatusOK {
						_ = store.Agents().TouchLastSeen(ctx, a.ID)
					}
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
