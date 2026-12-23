package agentclient

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sync"
)

var warnInsecureHTTP sync.Once

func agentTransport(rawURL string) (*http.Transport, error) {
	return agentTransportPinned(rawURL, "", nil)
}

func agentTransportPinned(rawURL, tlsSAN string, spkiPins []string) (*http.Transport, error) {
	endpoint, err := url.Parse(rawURL)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return nil, fmt.Errorf("invalid agent URL")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	cert, key, ca := os.Getenv("AGENT_TLS_CERT"), os.Getenv("AGENT_TLS_KEY"), os.Getenv("AGENT_TLS_CA")
	if endpoint.Scheme == "http" && os.Getenv("AGENT_ALLOW_INSECURE_HTTP") == "1" && cert == "" && key == "" && ca == "" {
		warnInsecureHTTP.Do(func() { slog.Warn("INSECURE DEVELOPMENT MODE: agent requests use cleartext HTTP") })
		return transport, nil
	}
	if endpoint.Scheme != "https" || cert == "" || key == "" || ca == "" {
		return nil, fmt.Errorf("agent requires HTTPS and AGENT_TLS_CERT, AGENT_TLS_KEY and AGENT_TLS_CA")
	}
	identity, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return nil, fmt.Errorf("load agent client key pair: %w", err)
	}
	pem, err := os.ReadFile(ca)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("invalid agent TLS CA")
	}
	serverName := endpoint.Hostname()
	if tlsSAN != "" {
		serverName = tlsSAN
	}
	transport.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{identity}, ServerName: serverName,
		VerifyPeerCertificate: pinVerifier(spkiPins),
	}
	return transport, nil
}

func pinVerifier(pins []string) func([][]byte, [][]*x509.Certificate) error {
	if len(pins) == 0 {
		return nil
	}
	allowed := map[string]bool{}
	for _, pin := range pins {
		if pin != "" {
			allowed[pin] = true
		}
	}
	if len(allowed) == 0 {
		return nil
	}
	return func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
		for _, raw := range rawCerts {
			cert, err := x509.ParseCertificate(raw)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
			if allowed[hex.EncodeToString(sum[:])] || allowed[base64.StdEncoding.EncodeToString(sum[:])] {
				return nil
			}
		}
		return fmt.Errorf("agent certificate SPKI pin mismatch")
	}
}
