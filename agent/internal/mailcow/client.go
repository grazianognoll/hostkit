package mailcow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

func NewClient(baseURL, apiKey string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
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
	MaxQuota     int    `json:"maxquota"` // max mailbox quota MiB
	Quota        int    `json:"quota"`    // aggregate domain quota MiB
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
	Password2 string `json:"password2"`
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
	return c.postConfirmed(ctx, "/add/domain", req)
}

func (c *Client) EditDomain(ctx context.Context, req EditDomainRequest) error {
	return c.postConfirmed(ctx, "/edit/domain", req)
}

func (c *Client) DeleteDomain(ctx context.Context, domain string) error {
	return c.postConfirmed(ctx, "/delete/domain", []string{domain})
}

func (c *Client) GetDomain(ctx context.Context, domain string) (map[string]interface{}, error) {
	var result map[string]interface{}
	err := c.get(ctx, "/get/domain/"+domain, &result)
	return result, err
}

// --- Mailbox operations ---

func (c *Client) AddMailbox(ctx context.Context, req AddMailboxRequest) error {
	req.Password2 = req.Password
	return c.postConfirmed(ctx, "/add/mailbox", req)
}

func (c *Client) EditMailbox(ctx context.Context, req EditMailboxRequest) error {
	return c.postConfirmed(ctx, "/edit/mailbox", req)
}

func (c *Client) DeleteMailbox(ctx context.Context, mailbox string) error {
	err := c.postConfirmed(ctx, "/delete/mailbox", []string{mailbox})
	if err == nil {
		return nil
	}
	var result map[string]json.RawMessage
	if readErr := c.get(ctx, "/get/mailbox/"+url.PathEscape(mailbox), &result); readErr == nil && result != nil &&
		(len(result) == 0 || string(result["username"]) == "null") {
		return nil
	}
	return err
}

// --- Alias operations ---

func (c *Client) AddAlias(ctx context.Context, req AddAliasRequest) (int, error) {
	results, err := c.postResults(ctx, "/add/alias", req)
	if err != nil {
		return 0, err
	}
	for _, result := range results {
		var msg []json.RawMessage
		if json.Unmarshal(result.Message, &msg) != nil || len(msg) != 3 {
			continue
		}
		var code, address string
		json.Unmarshal(msg[0], &code)
		json.Unmarshal(msg[1], &address)
		id, err := strconv.Atoi(strings.Trim(string(msg[2]), `"`))
		if code == "alias_added" && strings.EqualFold(address, req.Address) && err == nil && id > 0 {
			return id, nil
		}
	}
	return 0, fmt.Errorf("mailcow did not return the new alias ID")
}

func (c *Client) EditAlias(ctx context.Context, req EditAliasRequest) error {
	return c.postConfirmed(ctx, "/edit/alias", req)
}

func (c *Client) DeleteAlias(ctx context.Context, ids []string) error {
	return c.postConfirmed(ctx, "/delete/alias", ids)
}

func (c *Client) GetAliases(ctx context.Context, domain string) ([]Alias, error) {
	var result emptyObjectList[Alias]
	err := c.get(ctx, "/get/alias/all/"+domain, &result)
	return result, err
}

// MailboxAddresses lists the live mailboxes for a single domain.
func (c *Client) MailboxAddresses(ctx context.Context, domain string) ([]string, error) {
	var mailboxes emptyObjectList[struct {
		Username string `json:"username"`
	}]
	if err := c.get(ctx, "/get/mailbox/all/"+url.PathEscape(domain), &mailboxes); err != nil {
		return nil, err
	}
	addresses := make([]string, 0, len(mailboxes))
	for _, mailbox := range mailboxes {
		addresses = append(addresses, mailbox.Username)
	}
	return addresses, nil
}

// HasAliasDomains checks for alias domains that Mailcow would remove with the target.
func (c *Client) HasAliasDomains(ctx context.Context, domain string) (bool, error) {
	var aliases emptyObjectList[struct {
		Target string `json:"target_domain"`
	}]
	if err := c.get(ctx, "/get/alias-domain/all", &aliases); err != nil {
		return false, err
	}
	for _, alias := range aliases {
		if alias.Target == "" {
			return false, fmt.Errorf("invalid Mailcow alias domain inventory")
		}
		if strings.EqualFold(alias.Target, domain) {
			return true, nil
		}
	}
	return false, nil
}

type emptyObjectList[T any] []T

func (l *emptyObjectList[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("{}")) {
		*l = nil
		return nil
	}
	return json.Unmarshal(data, (*[]T)(l))
}

type response struct {
	Type    string          `json:"type"`
	Message json.RawMessage `json:"msg"`
}

func (c *Client) postConfirmed(ctx context.Context, path string, body any) error {
	_, err := c.postResults(ctx, path, body)
	return err
}

func (c *Client) postResults(ctx context.Context, path string, body any) ([]response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", c.apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mailcow request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mailcow %s returned HTTP %d", path, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var results []response
	if json.Unmarshal(raw, &results) != nil {
		var single response
		if json.Unmarshal(raw, &single) == nil {
			results = []response{single}
		}
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("mailcow %s did not acknowledge the operation", path)
	}
	for _, result := range results {
		if result.Type != "success" {
			return nil, fmt.Errorf("mailcow %s rejected the operation", path)
		}
	}
	return results, nil
}

func (c *Client) Ping(ctx context.Context) error {
	var result any
	return c.get(ctx, "/get/status/containers", &result)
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
		return fmt.Errorf("mailcow %s returned HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}
