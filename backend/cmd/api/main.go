package main

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/api"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	_ "modernc.org/sqlite"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	addr := envOrDefault("API_ADDR", ":8080")
	dbPath := envOrDefault("DB_DSN", "./hostkit.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		slog.Error("open database", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	store := sqlite.NewStore(db)
	srv := api.NewServer(store, api.Config{
		SessionTTL:          24 * time.Hour,
		CookieSecure:        os.Getenv("COOKIE_INSECURE") == "",
		TOTPIssuer:          envOrDefault("TOTP_ISSUER", "HostKit"),
		WebAuthnRPID:        envOrDefault("WEBAUTHN_RPID", "localhost"),
		WebAuthnOrigin:      envOrDefault("WEBAUTHN_ORIGIN", "http://localhost:3000"),
		WebAuthnDisplayName: envOrDefault("WEBAUTHN_DISPLAY_NAME", "HostKit"),
	})
	srv.SetDBPinger(db)
	agent := agentclient.New(
		envOrDefault("AGENT_URL", "http://localhost:8081"),
		envOrDefault("AGENT_SHARED_TOKEN", "dev-agent-token"),
	)
	worker := jobs.NewWorker(store, agent, slog.Default())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go worker.Start(ctx, 2*time.Second)

	// Audit log retention: delete entries older than 30 days, daily.
	go func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				deleted, err := store.AuditLogs().DeleteOlderThanDays(ctx, 30)
				if err != nil {
					slog.Error("audit log cleanup", "error", err)
				} else if deleted > 0 {
					slog.Info("audit log cleanup", "deleted", deleted)
				}
			}
		}
	}()

	slog.Info("hostkit-api listening", "addr", addr)
	if err := http.ListenAndServe(addr, srv.Handler()); err != nil {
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
