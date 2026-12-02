package actions

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestArchivedTLSValidationRejectsForeignNamesAndKeys(t *testing.T) {
	now := time.Now()
	cert, key := testArchivedTLSPair(t, now, "example.org")
	if !validArchivedTLS("example.org", cert, key, now) {
		t.Fatal("valid pair rejected")
	}
	fromCombined, combinedKey, err := splitArchivedTLSPEM(append(append([]byte{}, key...), cert...))
	if err != nil || !validArchivedTLS("example.org", fromCombined, combinedKey, now) {
		t.Fatal("combined archive PEM pair rejected")
	}
	if _, _, err := splitArchivedTLSPEM(append(append([]byte{}, key...), key...)); err == nil {
		t.Fatal("combined archive with multiple keys accepted")
	}
	multi, multiKey := testArchivedTLSPair(t, now, "example.org", "www.example.org")
	if !validArchivedTLS("example.org", multi, multiKey, now, "www.example.org") {
		t.Fatal("additional hostname from the same site rejected")
	}
	foreign, wrongKey := testArchivedTLSPair(t, now, "example.org", "foreign.example")
	wildcard, wildcardKey := testArchivedTLSPair(t, now, "*.example.org")
	if validArchivedTLS("example.org", foreign, wrongKey, now) ||
		validArchivedTLS("www.example.org", wildcard, wildcardKey, now) ||
		validArchivedTLS("foreign.example", cert, key, now) ||
		validArchivedTLS("example.org", cert, wrongKey, now) ||
		validArchivedTLS("example.org", cert, key, now.Add(2*time.Hour)) ||
		validArchivedTLS("example.org", append(cert, key...), key, now) {
		t.Fatal("unsafe TLS pair passed validation")
	}
}

func testArchivedTLSPair(t *testing.T, now time.Time, hosts ...string) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: hosts,
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private})
}

func TestArchivedTLSFollowsVerifiedSiteLifecycle(t *testing.T) {
	const tenant = "t0123456789abcdef"
	const other = "t1123456789abcdef"
	const host = "example.org"
	const site = 42
	files, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	edge, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer edge.Close()
	for _, directory := range []string{"dynamic", "certs"} {
		if err := edge.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	private := filepath.Join(tlsSiteStorage(site), host)
	if err := files.MkdirAll(private, 0700); err != nil {
		t.Fatal(err)
	}
	cert, key := testArchivedTLSPair(t, time.Now(), host)
	for name, pem := range map[string][]byte{"cert.pem": cert, "key.pem": key} {
		if err := files.WriteFile(filepath.Join(private, name), pem, 0600); err != nil {
			t.Fatal(err)
		}
	}
	e := Executor{files: files}
	config := filepath.Join("dynamic", tlsSiteEdgeName(tenant, site)+".yml")
	otherConfig := filepath.Join("dynamic", tlsSiteEdgeName(other, site)+".yml")
	if err := edge.WriteFile(otherConfig, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := e.writeSiteCertificates(edge, tenant, site, []string{"foreign.example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := edge.Lstat(config); !os.IsNotExist(err) {
		t.Fatal("certificate published with no matching verified hostname")
	}
	if err := e.writeSiteCertificates(edge, tenant, site, []string{host}); err != nil {
		t.Fatal(err)
	}
	raw, err := edge.ReadFile(config)
	if err != nil || !strings.Contains(string(raw), tlsIngressMount+"/certs/"+tlsSiteEdgeName(tenant, site)+"/"+host+"/key.pem") ||
		strings.Contains(string(raw), "PRIVATE KEY-----") {
		t.Fatal("invalid or secret-bearing Traefik configuration")
	}
	if err := e.writeSiteCertificates(edge, tenant, site, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := edge.Lstat(config); !os.IsNotExist(err) {
		t.Fatal("certificate remained published after withdrawal")
	}
	if _, err := edge.Lstat(otherConfig); err != nil {
		t.Fatal("another tenant's configuration changed")
	}
}
