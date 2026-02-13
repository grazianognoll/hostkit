package main

import (
	"context"
	"database/sql"
	"log"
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
	addr := envOrDefault("API_ADDR", ":8080")
	dbPath := envOrDefault("DB_DSN", "./hostkit.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		log.Fatal(err)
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
	agent := agentclient.New(
		envOrDefault("AGENT_URL", "http://localhost:8081"),
		envOrDefault("AGENT_SHARED_TOKEN", "dev-agent-token"),
	)
	worker := jobs.NewWorker(store, agent, log.Default())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go worker.Start(ctx, 2*time.Second)

	log.Printf("hostkit-api listening on %s", addr)
	if err := http.ListenAndServe(addr, srv.Handler()); err != nil {
		log.Fatal(err)
	}
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
