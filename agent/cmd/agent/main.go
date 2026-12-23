package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emanuele/hostkit/agent/internal/actions"
	"github.com/emanuele/hostkit/agent/internal/server"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "site-files-worker" {
		os.Exit(actions.SiteFilesWorker())
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	actions.ApplyRuntimeEnv()

	addr := envOrDefault("AGENT_ADDR", ":8081")
	sharedToken := os.Getenv("AGENT_SHARED_TOKEN")
	if err := validateSharedToken(sharedToken, os.Getenv("AGENT_ALLOW_INSECURE_DEV_TOKEN")); err != nil {
		slog.Error("agent startup refused", "error", err)
		os.Exit(1)
	}

	registry := actions.NewRegistry()
	srv := server.New(registry, sharedToken)
	prepare, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	err := srv.PrepareHost(prepare)
	stop()
	if err != nil {
		slog.Error("host preparation failed", "host_mode", actions.HostMode(), "error", err)
		os.Exit(1)
	}
	preflight, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = srv.CheckBackupTools(preflight)
	cancel()
	if err != nil {
		slog.Error("backup tools unavailable", "error", err)
		os.Exit(1)
	}

	metricsListener, err := net.Listen("tcp", server.MetricsAddrFromEnv(os.Getenv, "127.0.0.1:9091"))
	if err != nil {
		slog.Error("metrics listener failed", "error", err)
		os.Exit(1)
	}
	metricsServer := &http.Server{Handler: srv.MetricsHandler(server.MetricsTokenFromEnv(os.Getenv)), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
	go func() {
		if err := metricsServer.Serve(metricsListener); err != nil {
			slog.Error("metrics listener stopped", "error", err)
		}
	}()

	slog.Info("hostkit-agent listening", "addr", addr, "host_mode", actions.HostMode())
	if err := serveAgent(newActionServer(addr, srv.Handler())); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func newActionServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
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
