package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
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
	backupDir := envOrDefault("BACKUP_DIR", "/var/backups/hostkit")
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
	go worker.Start(ctx, 2*time.Second)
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
				deleted, err := store.AuditLogs().DeleteOlderThanDays(ctx, 30)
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

				// Database backup
				runDatabaseBackup(dbPath, backupDir, store)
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

func runDatabaseBackup(dbPath, backupDir string, store repository.Store) {
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		slog.Error("create backup dir", "error", err)
		return
	}

	timestamp := time.Now().UTC().Format("20060102-150405")
	dest := filepath.Join(backupDir, fmt.Sprintf("hostkit-%s.db", timestamp))

	// SQLite/Postgres backup via file copy (safe for single-writer SQLite)
	data, err := os.ReadFile(dbPath)
	if err != nil {
		slog.Error("read db for backup", "error", err)
		return
	}
	if err := os.WriteFile(dest, data, 0o600); err != nil {
		slog.Error("write backup", "error", err)
		return
	}

	info, _ := os.Stat(dest)
	var size int64
	if info != nil {
		size = info.Size()
	}

	_, _ = store.BackupLogs().Create(context.Background(), repository.BackupLog{
		Type:      "database",
		Path:      dest,
		SizeBytes: size,
		Status:    "ok",
	})

	slog.Info("database backup completed", "path", dest, "size_bytes", size)

	// Retention: keep 7 daily, delete older
	cleanupBackups(backupDir, 7)
}

func cleanupBackups(dir string, keepDays int) {
	cutoff := time.Now().AddDate(0, 0, -keepDays)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			path := filepath.Join(dir, entry.Name())
			if err := os.Remove(path); err == nil {
				slog.Info("removed old backup", "path", path)
			}
		}
	}
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
