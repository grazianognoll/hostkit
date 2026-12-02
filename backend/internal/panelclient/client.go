package panelclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const MaxResponse = 8 << 20

type Client struct {
	base *url.URL
	key  string
	http *http.Client
}

func New(origin, key string) (*Client, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("invalid panel origin")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())) {
		return nil, errors.New("panel origin requires HTTPS outside loopback")
	}
	return &Client{u, key, &http.Client{Timeout: 7 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

type Response struct {
	Status int
	Body   []byte
}

type Send func(context.Context, string, string, io.Reader, string, bool) (Response, error)

func IdempotencyKey() string {
	var data [16]byte
	_, _ = rand.Read(data[:])
	return hex.EncodeToString(data[:])
}

func (c *Client) Do(ctx context.Context, method, path string, body io.Reader, contentType string, idempotent bool) (Response, error) {
	u, err := url.ParseRequestURI(path)
	if err != nil || u.IsAbs() || strings.HasPrefix(path, "//") || !strings.HasPrefix(path, "/") {
		return Response{}, errors.New("invalid API path")
	}
	u.Scheme, u.Host = c.base.Scheme, c.base.Host
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return Response{}, errors.New("invalid API request")
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if idempotent {
		req.Header.Set("Idempotency-Key", IdempotencyKey())
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Response{}, errors.New("panel request failed")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponse+1))
	if err != nil || len(data) > MaxResponse {
		return Response{}, errors.New("could not read bounded API response")
	}
	if c.key != "" {
		data = []byte(strings.ReplaceAll(string(data), c.key, "[redacted]"))
	}
	return Response{resp.StatusCode, data}, nil
}

type KeyInfo struct {
	Prefix    string     `json:"prefix"`
	Scopes    []string   `json:"scopes"`
	ExpiresAt *time.Time `json:"expires_at"`
}

func KeyDetails(response Response) (KeyInfo, error) {
	var account struct {
		Data struct {
			Key KeyInfo `json:"key"`
		} `json:"data"`
	}
	if response.Status != 200 || json.Unmarshal(response.Body, &account) != nil || account.Data.Key.Scopes == nil {
		return KeyInfo{}, errors.New("could not read API key metadata")
	}
	return account.Data.Key, nil
}

// ReadSecret accepts only private regular files and reads from the same open
// descriptor whose permissions were checked.
func ReadSecret(path string) ([]byte, error) {
	f, err := openPrivate(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(data) > 65536 {
		return nil, errors.New("could not read credential file")
	}
	return data, nil
}
