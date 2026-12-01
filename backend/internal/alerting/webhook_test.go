package alerting

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type lookupFunc func() []netip.Addr

func (f lookupFunc) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return f(), nil
}

func TestCheckedDialPinsResolution(t *testing.T) {
	ctx := context.Background()
	for _, literal := range []string{"127.0.0.1", "10.1.2.3", "169.254.169.254", "::1", "fe80::1", "fc00::1", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "100.100.100.200", "64:ff9b::a00:1"} {
		t.Run(literal, func(t *testing.T) {
			ip := netip.MustParseAddr(literal)
			lookup := lookupFunc(func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("1.1.1.1"), ip} })
			dial := checkedDial(lookup, func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("blocked address reached dial")
				return nil, nil
			})
			for _, host := range []string{literal, "mixed.example"} {
				if _, err := dial(ctx, "tcp", net.JoinHostPort(host, "443")); err == nil {
					t.Fatal("blocked address accepted")
				}
			}
		})
	}
	calls := 0
	lookup := lookupFunc(func() []netip.Addr {
		calls++
		if calls == 1 {
			return []netip.Addr{netip.MustParseAddr("1.1.1.1")}
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	})
	dials := 0
	dial := checkedDial(lookup, func(_ context.Context, _, address string) (net.Conn, error) {
		dials++
		if address != "1.1.1.1:443" {
			t.Fatalf("dialed unresolved address %s", address)
		}
		a, b := net.Pipe()
		b.Close()
		return a, nil
	})
	conn, err := dial(ctx, "tcp", "rebind.example:443")
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if _, err := dial(ctx, "tcp", "rebind.example:443"); err == nil || dials != 1 || calls != 2 {
		t.Fatal("rebound DNS result reached dial")
	}
}

func TestWebhookSignatureAndNoRedirect(t *testing.T) {
	key := strings.Repeat("k", 32)
	var called atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/hook" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		at := r.Header.Get("X-HostKit-Timestamp")
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write(append([]byte(at+"\n"), body...))
		if at == "" || r.Header.Get("X-HostKit-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
			t.Error("wrong signature")
		}
		http.Redirect(w, r, "/private", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	if _, err := NewWebhook("http://example.test", key, false); err == nil {
		t.Fatal("accepted HTTP")
	}
	if _, err := NewWebhook("https://name:pass@example.test", key, false); err == nil {
		t.Fatal("accepted userinfo")
	}
	hook, err := NewWebhook(srv.URL+"/hook", key, true)
	if err != nil {
		t.Fatal(err)
	}
	hook.client.Transport = srv.Client().Transport
	if err := hook.Send(context.Background(), Event{Condition: Condition{Name: "test"}, At: time.Now()}); err == nil || called.Load() != 1 {
		t.Fatal("redirect followed or accepted")
	}
}

func TestNotifierCooldownRecoveryAndFailure(t *testing.T) {
	now := time.Now()
	ctx := context.Background()
	calls := 0
	n := New(time.Hour, func(context.Context, Event) error {
		calls++
		if calls == 1 {
			return errors.New("unavailable")
		}
		return nil
	})
	active := []Condition{{Name: "BackupMissing", Resource: "tenant1"}, {Name: "BackupMissing", Resource: "tenant1"}}
	n.Evaluate(ctx, now, active)
	n.Evaluate(ctx, now.Add(time.Minute), active)
	n.Evaluate(ctx, now.Add(time.Hour), active)
	n.Evaluate(ctx, now.Add(time.Hour+time.Minute), active)
	n.Evaluate(ctx, now.Add(2*time.Hour), nil)
	n.Evaluate(ctx, now.Add(2*time.Hour+time.Second), active)
	recent := n.Recent()
	if calls != 4 || len(recent) != 4 || recent[3].Delivery != "failed" || recent[0].Delivery != "sent" {
		t.Fatalf("unexpected alerts %+v", recent)
	}
}

func TestBillingWebhookSignsExactEventAndSendsID(t *testing.T) {
	key := strings.Repeat("b", 32)
	const body = `{"id":"plan.changed:test","type":"plan.changed","tenant_id":7,"data":{"plan_id":2}}`
	const eventID = "plan.changed:test"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil || string(raw) != body || r.Header.Get("X-HostKit-Event-ID") != eventID {
			t.Errorf("webhook body/ID %s %v", raw, err)
		}
		ts := r.Header.Get("X-HostKit-Timestamp")
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write([]byte(ts + "\n" + body))
		if ts == "" || r.Header.Get("X-HostKit-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
			t.Error("invalid billing signature")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	hook, err := NewWebhook(srv.URL, key, false)
	if err != nil {
		t.Fatal(err)
	}
	hook.client.Transport = srv.Client().Transport
	if err := hook.SendJSON(t.Context(), []byte(body), eventID); err != nil {
		t.Fatal(err)
	}
}

func TestTenantWebhookPolicy(t *testing.T) {
	for _, raw := range []string{
		"http://example.com/hook", "https://user:pass@example.com/", "https://127.0.0.1/",
		"https://[::ffff:10.1.2.3]/", "https://[fe80::1%25en0]/", "https://169.254.169.254/",
		"https://example.com/#secret", "https:opaque", "/relative",
	} {
		if ValidateTenantWebhook(raw, false) == nil {
			t.Errorf("accepted invalid destination %s", raw)
		}
	}
	if err := ValidateTenantWebhook("https://example.com/webhook?token=opaque", false); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	if err := ValidateTenantWebhook(srv.URL, true); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := NewTenantWebhookClient(true).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Body.Close()
	if result.StatusCode != http.StatusTemporaryRedirect || hits.Load() != 1 {
		t.Fatalf("redirect result = %d, hits = %d", result.StatusCode, hits.Load())
	}
	// Delivery checks even preexisting destinations that bypass registration.
	if response, err := NewTenantWebhookClient(false).Do(req); err == nil {
		response.Body.Close()
		t.Fatal("guarded transport reached a private address")
	}
}
