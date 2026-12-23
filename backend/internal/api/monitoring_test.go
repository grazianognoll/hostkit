package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type healthPinger struct{ err error }

func (p healthPinger) PingContext(context.Context) error { return p.err }

func TestReadinessAndLiveness(t *testing.T) {
	s := NewServer(nil, Config{})
	private := errors.New("private.internal token123")
	s.SetDBPinger(healthPinger{err: private})
	success := func(context.Context) error { return nil }
	failure := func(context.Context) error { return private }
	s.ConfigureReadiness(success, failure, success, true)
	s.mailHealth.Store(&mailHealth{Status: "ok", CheckedAt: time.Now()})
	for _, item := range []struct {
		path   string
		code   int
		checks []string
	}{
		{"/healthz", 200, nil},
		{"/readyz", 503, []string{`"database":"unavailable"`, `"migrations":"ok"`, `"agent":"unavailable"`, `"mail":"ok"`, `"dns":"ok"`}},
	} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, item.path, nil))
		if item.path == "/healthz" {
			for key, want := range map[string]string{
				"X-Content-Type-Options": "nosniff",
				"X-Frame-Options":        "DENY",
				"Referrer-Policy":        "no-referrer",
			} {
				if w.Header().Get(key) != want {
					t.Errorf("%s header %s=%q", item.path, key, w.Header().Get(key))
				}
			}
			if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
				t.Errorf("missing CSP on %s", item.path)
			}
			if w.Header().Get("Strict-Transport-Security") != "" {
				t.Errorf("HSTS set without Secure cookies")
			}
		}
		if w.Code != item.code || strings.Contains(w.Body.String(), private.Error()) {
			t.Fatalf("%s: %d %s", item.path, w.Code, w.Body.String())
		}
		for _, check := range item.checks {
			if !strings.Contains(w.Body.String(), check) {
				t.Errorf("missing %s in %s", check, w.Body.String())
			}
		}
	}
	s.SetDBPinger(healthPinger{})
	s.ConfigureReadiness(success, success, nil, false)
	report := s.checkReadiness(context.Background())
	if report.Status != "ok" || report.Checks["mail"] != "disabled" || report.Checks["dns"] != "disabled" {
		t.Fatalf("%+v", report)
	}
}

type monitoringRepo struct {
	repository.OperationsRepository
}

func (monitoringRepo) JobCounts(context.Context) ([]repository.JobCount, error) {
	return []repository.JobCount{
		{Status: repository.JobPending, Action: "untrusted-action", Count: 2, Oldest: time.Unix(10, 0)},
		{Status: repository.JobPending, Action: "another-untrusted-action", Count: 1, Oldest: time.Unix(20, 0)},
	}, nil
}
func (monitoringRepo) TerminalCounts(context.Context, time.Time) ([]repository.JobCount, error) {
	return []repository.JobCount{{Status: repository.JobFailed, Action: "tenant_inventory", Count: 5}}, nil
}
func (monitoringRepo) DriftCounts(context.Context) ([]repository.DriftCount, error) {
	return []repository.DriftCount{{Kind: "malicious-kind", Count: 1, Oldest: time.Unix(10, 0)}}, nil
}

func TestMetricsBoundedAndAuthenticated(t *testing.T) {
	s := NewServer(nil, Config{})
	s.ConfigureOperations(monitoringRepo{}, alerting.New(time.Hour, nil))
	now := time.Unix(4000, 0)
	snapshot, err := s.collectCore(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	s.operations.core.Store(snapshot)
	handler := s.Handler()
	for _, path := range []string{"/bad-tenant-path", "/api/admin/tenants/untrusted-id/reconcile", "/metrics"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if path == "/metrics" && w.Code != http.StatusNotFound {
			t.Fatal("metrics exposed on public listener")
		}
	}
	mux := &routeMux{ServeMux: http.NewServeMux(), patterns: make(map[string]struct{}), policies: make(map[string]keyPolicy)}
	mux.HandleFunc("/example/{id}/", func(http.ResponseWriter, *http.Request) {}, sessionOnly)
	s.operations.instrument(mux, mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodConnect, "/example/redirect-private-id", nil))
	metrics := s.MetricsHandler("test-secret")
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	metrics.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	req.Header.Set("Authorization", "Bearer test-secret")
	metrics.ServeHTTP(w, req)
	body := w.Body.String()
	for _, needle := range []string{`route="unmatched"`, `route="/api/admin/tenants/{tenant}/reconcile"`, `hostkit_http_errors_total{class="client",route="unmatched"}`, `hostkit_http_request_duration_seconds_bucket`, `hostkit_job_queue_depth{action="other",state="pending"} 3`, `hostkit_job_oldest_queued_seconds 3990`, `hostkit_drift_open{kind="other"} 1`, `hostkit_reconciler_runs_last_hour{state="failed"} 5`, `go_goroutines`, `process_resident_memory_bytes`} {
		if !strings.Contains(body, needle) {
			t.Errorf("missing metric %s", needle)
		}
	}
	for _, secret := range []string{"bad-tenant-path", "untrusted-id", "untrusted-action", "malicious-kind", "test-secret", "redirect-private-id"} {
		if strings.Contains(body, secret) {
			t.Errorf("unexpected label %s", secret)
		}
	}
}

func TestReadinessExternalProbeCache(t *testing.T) {
	var calls atomic.Int32
	probe := cachedReadinessProbe(func(context.Context) error {
		calls.Add(1)
		return nil
	})
	for range 10 {
		if err := probe(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("external probe was repeated")
	}
}

func TestCertificateProbeChecksHostAndObservesExpiredLeaf(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	caPub, caKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "hostkit-test-ca"},
		NotBefore: now.Add(-72 * time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	cert := x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: []string{"expired.example.test"},
		NotBefore: now.Add(-48 * time.Hour), NotAfter: now.Add(-24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.CreateCertificate(rand.Reader, &cert, ca, public, caKey)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("certificate check sent HTTP traffic") }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{raw, caDER}, PrivateKey: private}}}
	srv.StartTLS()
	defer srv.Close()
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if _, port, err := net.SplitHostPort(addr); err != nil || port != "443" {
			t.Fatalf("unexpected probe target %q", addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	got, err := certificateExpiry(ctx, "expired.example.test", dial, roots)
	if err != nil || !got.Equal(cert.NotAfter) {
		t.Fatalf("expiry %s: %v", got, err)
	}
	if _, err := certificateExpiry(ctx, "other.example.test", dial, roots); err == nil {
		t.Fatal("mismatched hostname accepted")
	}
	if _, err := certificateExpiry(ctx, "expired.example.test", dial, x509.NewCertPool()); err == nil {
		t.Fatal("untrusted issuer accepted")
	}
	for _, host := range []string{"127.0.0.1", "https://example.test", "example.test:1234"} {
		if _, err := certificateExpiry(ctx, host, func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("malformed hostname reached dial")
			return nil, nil
		}, roots); err == nil {
			t.Fatalf("accepted %q", host)
		}
	}
}

func TestReadMailboxUsageRejectsCrossTenantBeforeDispatch(t *testing.T) {
	tenant := repository.Tenant{ID: 1}
	domain := repository.MailcowDomain{ID: 7, TenantID: 1}
	box := repository.MailcowMailbox{TenantID: 2, MailcowDomainID: 7}
	if _, err := readMailboxUsage(t.Context(), nil, tenant, domain, box); err == nil {
		t.Fatal("accepted foreign mailbox")
	}
}

func TestFilesystemAvailable(t *testing.T) {
	dir := t.TempDir()
	if _, err := filesystemAvailable(dir + "/missing"); err == nil {
		t.Fatal("missing mount accepted")
	}
	if ratio, err := filesystemAvailable(dir); err != nil || ratio < 0 || ratio > 1 {
		t.Fatalf("disk available ratio %f: %v", ratio, err)
	}
}
