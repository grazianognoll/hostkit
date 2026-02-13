package main

import (
	"log"
	"net/http"
	"os"

	"github.com/emanuele/hostkit/agent/internal/actions"
	"github.com/emanuele/hostkit/agent/internal/server"
)

func main() {
	addr := envOrDefault("AGENT_ADDR", ":8081")
	sharedToken := envOrDefault("AGENT_SHARED_TOKEN", "dev-agent-token")

	registry := actions.NewRegistry()
	srv := server.New(registry, sharedToken)

	log.Printf("hostkit-agent listening on %s", addr)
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
