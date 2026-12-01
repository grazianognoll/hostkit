package agentclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agenttest"
)

func TestAgentMutualTLS(t *testing.T) {
	dir := t.TempDir()
	key := func() *ecdsa.PrivateKey {
		t.Helper()
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	caKey := key()
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	issue := func(cert, signer *x509.Certificate, public *ecdsa.PublicKey, private *ecdsa.PrivateKey) []byte {
		t.Helper()
		der, err := x509.CreateCertificate(rand.Reader, cert, signer, public, private)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	ca := issue(template, template, &caKey.PublicKey, caKey)
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	leaf := func(serial int64, usage x509.ExtKeyUsage, ip net.IP) (string, string) {
		t.Helper()
		k := key()
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: template.NotBefore, NotAfter: template.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{usage}, KeyUsage: x509.KeyUsageDigitalSignature}
		if ip != nil {
			cert.IPAddresses = []net.IP{ip}
		}
		der, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return write(cert.SerialNumber.String()+".crt", issue(cert, template, &k.PublicKey, caKey)), write(cert.SerialNumber.String()+".key", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
	}
	clientCert, clientKey := leaf(2, x509.ExtKeyUsageClientAuth, nil)
	t.Setenv("AGENT_TLS_CA", write("ca.crt", ca))
	t.Setenv("AGENT_TLS_CERT", clientCert)
	t.Setenv("AGENT_TLS_KEY", clientKey)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca)
	for _, tc := range []struct {
		name       string
		ip         net.IP
		maxVersion uint16
		wantOK     bool
	}{
		{"valid", net.ParseIP("127.0.0.1"), tls.VersionTLS13, true},
		{"wrong server identity", net.ParseIP("192.0.2.1"), tls.VersionTLS13, false},
		{"TLS 1.2 rejected", net.ParseIP("127.0.0.1"), tls.VersionTLS12, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cert, private := leaf(3, x509.ExtKeyUsageServerAuth, tc.ip)
			identity, err := tls.LoadX509KeyPair(cert, private)
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if len(r.TLS.VerifiedChains) == 0 || r.TLS.Version != tls.VersionTLS13 {
					t.Error("unverified handshake")
				}
				agenttest.Sign(w, r, 204, nil)
				w.WriteHeader(204)
			}))
			srv.TLS = &tls.Config{Certificates: []tls.Certificate{identity}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert, MaxVersion: tc.maxVersion}
			srv.StartTLS()
			defer srv.Close()
			client := New(srv.URL, "token")
			if err := client.Ping(t.Context()); (err == nil) != tc.wantOK {
				t.Fatalf("ping = %v", err)
			}
			if tc.wantOK {
				anonymous := New(srv.URL, "token")
				anonymous.httpClient.Transport.(*http.Transport).TLSClientConfig.Certificates = nil
				if err := anonymous.Ping(t.Context()); err == nil {
					t.Fatal("server accepted missing client identity")
				}
			}
		})
	}
	t.Setenv("AGENT_ALLOW_INSECURE_HTTP", "1")
	if err := New("http://127.0.0.1:8081", "token").ConfigError(); err == nil {
		t.Fatal("HTTP accepted with TLS configuration")
	}
}
