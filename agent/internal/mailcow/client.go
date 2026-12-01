package mailcow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

func NewClient(baseURL, apiKey string) *Client {
	return &Client{
		baseURL: baseURL,
		apiKey:  apiKey,
		httpClient: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// --- Request / Response types ---

type AddDomainRequest struct {
	Domain       string `json:"domain"`
	Description  string `json:"description,omitempty"`
	MaxMailboxes int    `json:"mailboxes"`
	MaxAliases   int    `json:"aliases"`
	DefQuota     int    `json:"defquota"` // default mailbox quota MB
	MaxQuota     int    `json:"maxquota"` // max domain quota MB
	Active       int    `json:"active"`   // 1 or 0
}

type EditDomainRequest struct {
	Items []string               `json:"items"`
	Attr  map[string]interface{} `json:"attr"`
}

type AddMailboxRequest struct {
	LocalPart string `json:"local_part"`
	Domain    string `json:"domain"`
	Name      string `json:"name"`
	Password  string `json:"password"`
	Quota     int    `json:"quota"` // MB
	Active    int    `json:"active"`
}

type EditMailboxRequest struct {
	Items []string               `json:"items"`
	Attr  map[string]interface{} `json:"attr"`
}

type AddAliasRequest struct {
	Address string `json:"address"` // source
	GoTo    string `json:"goto"`    // comma-separated destinations
	Active  int    `json:"active"`
}

type EditAliasRequest struct {
	Items []string               `json:"items"`
	Attr  map[string]interface{} `json:"attr"`
}

type Alias struct {
	ID      int    `json:"id"`
	Address string `json:"address"`
	GoTo    string `json:"goto"`
	Active  int    `json:"active"`
}

// --- Domain operations ---

func (c *Client) AddDomain(ctx context.Context, req AddDomainRequest) error {
	return c.post(ctx, "/add/domain", req)
}

func (c *Client) EditDomain(ctx context.Context, req EditDomainRequest) error {
	return c.postConfirmed(ctx, "/edit/domain", req)
}

func (c *Client) DeleteDomain(ctx context.Context, domain string) error {
	return c.post(ctx, "/delete/domain", []string{domain})
}

func (c *Client) GetDomain(ctx context.Context, domain string) (map[string]interface{}, error) {
	var result map[string]interface{}
	err := c.get(ctx, "/get/domain/"+domain, &result)
	return result, err
}

// --- Mailbox operations ---

func (c *Client) AddMailbox(ctx context.Context, req AddMailboxRequest) error {
	return c.post(ctx, "/add/mailbox", req)
}

func (c *Client) EditMailbox(ctx context.Context, req EditMailboxRequest) error {
	return c.postConfirmed(ctx, "/edit/mailbox", req)
}

func (c *Client) DeleteMailbox(ctx context.Context, mailbox string) error {
	return c.post(ctx, "/delete/mailbox", []string{mailbox})
}

// --- Alias operations ---

func (c *Client) AddAlias(ctx context.Context, req AddAliasRequest) error {
	return c.post(ctx, "/add/alias", req)
}

func (c *Client) EditAlias(ctx context.Context, req EditAliasRequest) error {
	return c.post(ctx, "/edit/alias", req)
}

func (c *Client) DeleteAlias(ctx context.Context, ids []string) error {
	return c.post(ctx, "/delete/alias", ids)
}

func (c *Client) GetAliases(ctx context.Context, domain string) ([]Alias, error) {
	var result []Alias
	err := c.get(ctx, "/get/alias/all/"+domain, &result)
	return result, err
}

// --- Health ---

func (c *Client) Ping(ctx context.Context) error {
	var result interface{}
	return c.get(ctx, "/get/status/containers", &result)
}

// --- HTTP helpers ---

func (c *Client) post(ctx context.Context, path string, body interface{}) error {
	return c.postJSON(ctx, path, body, false)
}

func (c *Client) postConfirmed(ctx context.Context, path string, body interface{}) error {
	return c.postJSON(ctx, path, body, true)
}

func (c *Client) postJSON(ctx context.Context, path string, body interface{}, confirm bool) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("mailcow request: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("mailcow %s returned %d: %s", path, resp.StatusCode, string(respBody))
	}

	// mailcow returns JSON arrays with status objects; check for errors
	var results []map[string]interface{}
	if json.Unmarshal(respBody, &results) != nil || len(results) == 0 {
		if confirm {
			return fmt.Errorf("mailcow %s did not acknowledge the edit", path)
		}
		return nil
	}
	for _, result := range results {
		status, _ := result["type"].(string)
		if status == "danger" || confirm && status != "success" {
			msg, _ := result["msg"].(string)
			return fmt.Errorf("mailcow error: %s", msg)
		}
	}
	return nil
}

func (c *Client) get(ctx context.Context, path string, out interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("X-API-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("mailcow request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return fmt.Errorf("mailcow %s returned %d: %s", path, resp.StatusCode, string(body))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
