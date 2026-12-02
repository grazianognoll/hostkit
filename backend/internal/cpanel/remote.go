package cpanel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

var (
	ErrRemote = errors.New("cPanel API request failed")
	ErrSource = errors.New("invalid cPanel API source")
	hostLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	apiToken  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,512}$`)
)

type SourceCredentials struct {
	Token string `json:"token"`
	Pin   string `json:"tls_pin"`
}

func NewSource(source repository.CPanelSource, credentials SourceCredentials, box *secretbox.Box) (repository.CPanelSource, error) {
	if source.Kind == "" {
		source.Kind = "whm"
	}
	if source.Port == 0 {
		source.Port = 2087
		if source.Kind == "cpanel" {
			source.Port = 2083
		}
	}
	source.Host = strings.ToLower(source.Host)
	if _, err := newRemote(source, credentials); err != nil {
		return source, err
	}
	raw, err := json.Marshal(credentials)
	if err != nil {
		return source, err
	}
	source.Secret, err = box.Seal(raw, sourceAAD(source.ID))
	return source, err
}

func sourceAAD(id string) []byte { return []byte("cpanel-source:" + id) }

func OpenSource(source repository.CPanelSource, box *secretbox.Box) (*Remote, error) {
	raw, err := box.Open(source.Secret, sourceAAD(source.ID))
	var credentials SourceCredentials
	if err != nil || json.Unmarshal(raw, &credentials) != nil {
		return nil, ErrSource
	}
	return newRemote(source, credentials)
}

type Remote struct {
	source repository.CPanelSource
	token  string
	client *http.Client
}

func newRemote(source repository.CPanelSource, credentials SourceCredentials) (*Remote, error) {
	if !sourceAlias.MatchString(source.ID) || !pkgacctUser.MatchString(source.Username) || !apiToken.MatchString(credentials.Token) ||
		!((source.Kind == "whm" && source.Port == 2087) || (source.Kind == "cpanel" && source.Port == 2083)) {
		return nil, ErrSource
	}
	if ip, err := netip.ParseAddr(source.Host); err == nil {
		if !allowedSourceIP(ip, source.AllowPrivate) {
			return nil, ErrSource
		}
	} else {
		if len(source.Host) > 253 || !strings.Contains(source.Host, ".") {
			return nil, ErrSource
		}
		for _, label := range strings.Split(source.Host, ".") {
			if !hostLabel.MatchString(label) {
				return nil, ErrSource
			}
		}
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if credentials.Pin != "" {
		pin, err := decodePin(strings.TrimSpace(credentials.Pin))
		if err != nil {
			return nil, err
		}
		cfg.VerifyConnection = func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 || sha256.Sum256(state.PeerCertificates[0].RawSubjectPublicKeyInfo) != pin {
				return ErrRemote
			}
			return nil
		}
	}
	endpoint := sourceAddress(source.Host, source.Port)
	tr := &http.Transport{
		TLSClientConfig: cfg, TLSHandshakeTimeout: 8 * time.Second, ResponseHeaderTimeout: 20 * time.Second,
		// WHM exposes mutating operations through GET. Avoid transport retries on reused connections.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if network != "tcp" || address != endpoint {
				return nil, ErrRemote
			}
			return dialSource(ctx, source, source.Port)
		},
	}
	return &Remote{source: source, token: credentials.Token, client: &http.Client{
		Transport: tr, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (r *Remote) Close() { r.client.CloseIdleConnections() }

func decodePin(pin string) ([32]byte, error) {
	var out [32]byte
	if len(pin) > 16384 {
		return out, ErrSource
	}
	if block, rest := pem.Decode([]byte(pin)); block != nil && len(bytes.TrimSpace(rest)) == 0 {
		switch block.Type {
		case "CERTIFICATE":
			cert, err := x509.ParseCertificate(block.Bytes)
			if err == nil {
				return sha256.Sum256(cert.RawSubjectPublicKeyInfo), nil
			}
		case "PUBLIC KEY":
			if _, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
				return sha256.Sum256(block.Bytes), nil
			}
		}
	}
	hash := strings.TrimPrefix(pin, "sha256/")
	for _, decode := range []func(string) ([]byte, error){hex.DecodeString, base64.StdEncoding.DecodeString, base64.RawStdEncoding.DecodeString} {
		decoded, err := decode(hash)
		if err == nil && len(decoded) == len(out) {
			copy(out[:], decoded)
			return out, nil
		}
	}
	return out, ErrSource
}

func allowedSourceIP(ip netip.Addr, private bool) bool {
	ip = ip.Unmap()
	if ip.Zone() != "" || ip == netip.MustParseAddr("fd00:ec2::254") || ip == netip.MustParseAddr("fd20:ce::254") || ip == netip.MustParseAddr("168.63.129.16") {
		return false
	}
	return alerting.PublicIP(ip) || (private && ip.IsPrivate() && ip.IsGlobalUnicast())
}

func sourceAddress(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }

func dialSource(ctx context.Context, source repository.CPanelSource, port int) (net.Conn, error) {
	if port != source.Port && !(source.Kind == "whm" && port == 22) {
		return nil, ErrRemote
	}
	if port != 22 && port != 2087 && port != 2083 {
		return nil, ErrRemote
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ip, err := netip.ParseAddr(source.Host)
	addrs := []netip.Addr{ip}
	if err != nil {
		addrs, err = net.DefaultResolver.LookupNetIP(ctx, "ip", source.Host)
	}
	if err != nil {
		return nil, ErrRemote
	}
	for _, addr := range addrs {
		if !allowedSourceIP(addr, source.AllowPrivate) {
			return nil, ErrRemote
		}
	}
	var dialer net.Dialer
	for _, addr := range addrs {
		conn, err := dialer.DialContext(ctx, "tcp", sourceAddress(addr.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, ErrRemote
}

func (r *Remote) call(ctx context.Context, function string, args url.Values, out any) error {
	if args == nil {
		args = make(url.Values)
	}
	prefix := "/execute/"
	if r.source.Kind == "whm" {
		prefix = "/json-api/"
		args.Set("api.version", "1")
	}
	endpoint := url.URL{Scheme: "https", Host: sourceAddress(r.source.Host, r.source.Port), Path: prefix + function, RawQuery: args.Encode()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return ErrRemote
	}
	req.Header.Set("Authorization", r.source.Kind+" "+r.source.Username+":"+r.token)
	resp, err := r.client.Do(req)
	if err != nil {
		return ErrRemote
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ErrRemote
	}
	const limit = 8 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || bytes.Contains(body, []byte(r.token)) {
		return ErrRemote
	}
	var response struct {
		Data     json.RawMessage
		Metadata struct{ Result int }
		Result   struct {
			Data   json.RawMessage
			Status int
		}
	}
	// Parse escaped JSON too, so a reflected token cannot reach an API result.
	var decoded any
	if json.Unmarshal(body, &decoded) != nil {
		return ErrRemote
	}
	canonical, err := json.Marshal(decoded)
	if err != nil || bytes.Contains(canonical, []byte(r.token)) || json.Unmarshal(body, &response) != nil {
		return ErrRemote
	}
	if r.source.Kind == "whm" && response.Metadata.Result == 1 && (out == nil || json.Unmarshal(response.Data, out) == nil) {
		return nil
	}
	if r.source.Kind == "cpanel" && response.Result.Status == 1 && (out == nil || json.Unmarshal(response.Result.Data, out) == nil) {
		return nil
	}
	return ErrRemote
}

type RemoteAccount struct {
	User   string          `json:"user"`
	Domain string          `json:"domain,omitempty"`
	Parked json.RawMessage `json:"parked,omitempty"`
	Addon  json.RawMessage `json:"addon,omitempty"`
}

func (r *Remote) Accounts(ctx context.Context) ([]RemoteAccount, error) {
	if r.source.Kind == "cpanel" {
		_, err := r.Backups(ctx)
		return []RemoteAccount{{User: r.source.Username}}, err
	}
	var result struct {
		Accounts []RemoteAccount `json:"acct"`
	}
	err := r.call(ctx, "listaccts", nil, &result)
	return result.Accounts, err
}

func (r *Remote) Backups(ctx context.Context) ([]string, error) {
	if r.source.Kind != "cpanel" {
		return nil, ErrSource
	}
	var list []string
	err := r.call(ctx, "Backup/list_backups", nil, &list)
	return list, err
}

func (r *Remote) StartUAPI(ctx context.Context) error {
	if r.source.Kind != "cpanel" {
		return ErrSource
	}
	return r.call(ctx, "Backup/fullbackup_to_homedir", url.Values{"homedir": {"include"}}, nil)
}
