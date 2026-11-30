package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emanuele/hostkit/agent/internal/actions"
	"github.com/emanuele/hostkit/agent/internal/server"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	addr := envOrDefault("AGENT_ADDR", ":8081")
	sharedToken := os.Getenv("AGENT_SHARED_TOKEN")
	if err := validateSharedToken(sharedToken, os.Getenv("AGENT_ALLOW_INSECURE_DEV_TOKEN")); err != nil {
		slog.Error("agent startup refused", "error", err)
		os.Exit(1)
	}

	registry := actions.NewRegistry()
	srv := server.New(registry, sharedToken)
	preflight, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := srv.CheckBackupTools(preflight)
	cancel()
	if err != nil {
		slog.Error("backup tools unavailable", "error", err)
		os.Exit(1)
	}

	slog.Info("hostkit-agent listening", "addr", addr)
	if err := http.ListenAndServe(addr, srv.Handler()); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func validateSharedToken(token, override string) error {
	if strings.TrimSpace(token) != token {
		return fmt.Errorf("AGENT_SHARED_TOKEN must have no surrounding whitespace")
	}
	if utf8.RuneCountInString(token) >= 32 {
		return nil
	}
	if override == "1" {
		slog.Warn("INSECURE DEVELOPMENT MODE: AGENT_SHARED_TOKEN is shorter than 32 characters")
		return nil
	}
	return fmt.Errorf("AGENT_SHARED_TOKEN must contain at least 32 characters")
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
