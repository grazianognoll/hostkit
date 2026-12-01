package alerting

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"time"
)

type resolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

var specialNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("fec0::/10"),
}

func publicIP(addr netip.Addr) bool {
	addr = addr.Unmap()
	if addr.Zone() != "" || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, prefix := range specialNetworks {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// PublicDial resolves once per connection and dials the validated numeric
// address. Transport TLS still verifies the original hostname.
func PublicDial(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return checkedDial(net.DefaultResolver, dialer.DialContext)(ctx, network, address)
}

func checkedDial(resolver resolver, dial func(context.Context, string, string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ip, err := netip.ParseAddr(host)
		addrs := []netip.Addr{ip}
		if err != nil {
			addrs, err = resolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
		}
		for _, addr := range addrs {
			if !publicIP(addr) {
				return nil, errors.New("destination resolves to a blocked address")
			}
		}
		err = errors.New("no reachable public address")
		for _, addr := range addrs {
			var conn net.Conn
			conn, err = dial(ctx, network, net.JoinHostPort(addr.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, err
	}
}

type Webhook struct {
	url    string
	key    []byte
	client *http.Client
}

func NewWebhook(raw, key string, allowPrivate bool) (*Webhook, error) {
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Hostname() == "" || endpoint.Scheme != "https" ||
		endpoint.User != nil || endpoint.Fragment != "" || len(key) < 32 {
		return nil, errors.New("webhook requires an HTTPS URL and a signing key of at least 32 bytes")
	}
	return &Webhook{url: endpoint.String(), key: []byte(key), client: guardedWebhookClient(allowPrivate)}, nil
}

func TenantWebhooksDevelopment() bool {
	return os.Getenv("HOSTKIT_DEV_UNSAFE_TENANT_WEBHOOKS") == "1"
}

func ValidateTenantWebhook(raw string, development bool) error {
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" ||
		(endpoint.Scheme != "https" && !(development && endpoint.Scheme == "http")) {
		return errors.New("webhook requires an HTTPS URL without userinfo or fragment")
	}
	if ip, err := netip.ParseAddr(endpoint.Hostname()); err == nil && !development && !publicIP(ip) {
		return errors.New("webhook destination is blocked")
	}
	return nil
}

func NewTenantWebhookClient(development bool) *http.Client {
	return guardedWebhookClient(development)
}

func guardedWebhookClient(allowPrivate bool) *http.Client {
	transport := &http.Transport{DialContext: PublicDial, TLSHandshakeTimeout: 5 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second, IdleConnTimeout: 30 * time.Second, MaxIdleConns: 64}
	if allowPrivate {
		transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}
	return &http.Client{
		Transport: transport, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (w *Webhook) Send(ctx context.Context, event Event) error {
	body, err := json.Marshal(struct {
		Condition
		At time.Time `json:"at"`
	}{event.Condition, event.At})
	if err != nil {
		return err
	}
	return w.SendJSON(ctx, body, "")
}

// SendJSON signs the exact body. eventID stays constant across retries.
func (w *Webhook) SendJSON(ctx context.Context, body []byte, eventID string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, w.key)
	fmt.Fprintln(mac, timestamp)
	mac.Write(body)
	req.Header.Set("Content-Type", "application/json")
	if eventID != "" {
		req.Header.Set("X-HostKit-Event-ID", eventID)
	}
	req.Header.Set("X-HostKit-Timestamp", timestamp)
	req.Header.Set("X-HostKit-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := w.client.Do(req)
	if err != nil {
		return errors.New("webhook request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}
