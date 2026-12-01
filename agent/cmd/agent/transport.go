package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net/http"
	"os"
)

func agentTLSConfig() (*tls.Config, error) {
	cert, key, ca := os.Getenv("AGENT_TLS_CERT"), os.Getenv("AGENT_TLS_KEY"), os.Getenv("AGENT_TLS_CA")
	if cert == "" && key == "" && ca == "" && os.Getenv("AGENT_ALLOW_INSECURE_HTTP") == "1" {
		slog.Warn("INSECURE DEVELOPMENT MODE: agent listener accepts cleartext HTTP")
		return nil, nil
	}
	if cert == "" || key == "" || ca == "" {
		return nil, fmt.Errorf("set AGENT_TLS_CERT, AGENT_TLS_KEY and AGENT_TLS_CA")
	}
	identity, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return nil, fmt.Errorf("load agent server key pair: %w", err)
	}
	pem, err := os.ReadFile(ca)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("invalid agent TLS CA")
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{identity}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}, nil
}

func serveAgent(srv *http.Server) error {
	config, err := agentTLSConfig()
	if err != nil {
		return err
	}
	if config == nil {
		return srv.ListenAndServe()
	}
	srv.TLSConfig = config
	return srv.ListenAndServeTLS("", "")
}
