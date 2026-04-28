package main

import (
	"log/slog"
	"net/http"
	"os"

	"github.com/emanuele/hostkit/agent/internal/actions"
	"github.com/emanuele/hostkit/agent/internal/server"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	addr := envOrDefault("AGENT_ADDR", ":8081")
	sharedToken := envOrDefault("AGENT_SHARED_TOKEN", "dev-agent-token")

	registry := actions.NewRegistry()
	srv := server.New(registry, sharedToken)

	slog.Info("hostkit-agent listening", "addr", addr)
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
