package dnsprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const managedComment = "managed-by:hostkit"

type Cloudflare struct {
	baseURL string
	token   string
	client  *http.Client
}

func NewCloudflare(token string) *Cloudflare {
	return &Cloudflare{
		baseURL: "https://api.cloudflare.com/client/v4",
		token:   token,
		client: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

type envelope struct {
	Success bool
	Result  json.RawMessage
	Info    struct {
		TotalPages int    `json:"total_pages"`
		Cursor     string `json:"cursor"`
		NextCursor string `json:"next_cursor"`
	} `json:"result_info"`
}

func (c *Cloudflare) call(ctx context.Context, method, path string, body any) (envelope, error) {
	var out envelope
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return out, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(data))
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return out, fmt.Errorf("Cloudflare request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return out, ErrRecordNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, fmt.Errorf("Cloudflare returned HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return out, fmt.Errorf("invalid Cloudflare response: %w", err)
	}
	if !out.Success {
		return out, fmt.Errorf("Cloudflare rejected the request")
	}
	return out, nil
}

func pages[T any](ctx context.Context, c *Cloudflare, path string, query url.Values) ([]T, error) {
	var out []T
	query.Set("per_page", "50")
	for page := 1; page <= 1000; page++ {
		if query.Get("cursor") == "" {
			query.Set("page", strconv.Itoa(page))
		}
		res, err := c.call(ctx, http.MethodGet, path+"?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		var batch []T
		if err := json.Unmarshal(res.Result, &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if res.Info.NextCursor != "" {
			res.Info.Cursor = res.Info.NextCursor
		}
		if res.Info.Cursor != "" {
			if query.Get("cursor") == res.Info.Cursor {
				return nil, fmt.Errorf("repeated Cloudflare cursor")
			}
			query.Del("page")
			query.Set("cursor", res.Info.Cursor)
		} else if page >= res.Info.TotalPages || query.Get("cursor") != "" {
			return out, nil
		}
	}
	return nil, fmt.Errorf("Cloudflare pagination limit exceeded")
}

func (c *Cloudflare) recordPath(ctx context.Context, zone string) (string, error) {
	type zoneResult struct{ ID, Name string }
	zones, err := pages[zoneResult](ctx, c, "/zones", url.Values{"name": {dnsName(zone)}})
	if err != nil {
		return "", err
	}
	var id string
	for _, result := range zones {
		if dnsName(result.Name) == dnsName(zone) && result.ID != "" {
			if id != "" {
				return "", fmt.Errorf("multiple Cloudflare zones matched %s", zone)
			}
			id = result.ID
		}
	}
	if id == "" {
		return "", fmt.Errorf("Cloudflare zone %s not found", zone)
	}
	return "/zones/" + url.PathEscape(id) + "/dns_records", nil
}

// CheckAccess checks the configured token, or the permissions for a selected
// zone when a zone name is supplied.
func (c *Cloudflare) CheckAccess(ctx context.Context, zone string) error {
	if zone != "" {
		path, err := c.recordPath(ctx, zone)
		if err != nil {
			return err
		}
		_, err = c.call(ctx, http.MethodGet, path+"?per_page=5", nil)
		return err
	}
	result, err := c.call(ctx, http.MethodGet, "/user/tokens/verify", nil)
	if err != nil {
		return err
	}
	var token struct{ Status string }
	if json.Unmarshal(result.Result, &token) != nil || token.Status != "active" {
		return fmt.Errorf("Cloudflare token is inactive")
	}
	return nil
}

func (c *Cloudflare) ListRecords(ctx context.Context, zone string) ([]Record, error) {
	path, err := c.recordPath(ctx, zone)
	if err != nil {
		return nil, err
	}
	return pages[Record](ctx, c, path, url.Values{})
}

func (c *Cloudflare) UpsertRecord(ctx context.Context, zone string, want Record) error {
	switch want.Type {
	case "A", "AAAA", "CNAME", "MX", "TXT":
	default:
		return fmt.Errorf("unsupported DNS record type")
	}
	if !inZone(want.Name, zone) || want.Content == "" {
		return fmt.Errorf("invalid record for zone %s", zone)
	}
	path, err := c.recordPath(ctx, zone)
	if err != nil {
		return err
	}
	records, err := pages[Record](ctx, c, path, url.Values{"name.exact": {dnsName(want.Name)}})
	if err != nil {
		return err
	}
	var id string
	matches := false
	for _, record := range records {
		if dnsName(record.Name) != dnsName(want.Name) {
			continue
		}
		if record.Type != want.Type {
			if record.Type == "CNAME" || want.Type == "CNAME" {
				return fmt.Errorf("DNS record conflicts with %s at %s", record.Type, want.Name)
			}
			continue
		}
		current := CanonicalContent(record.Type, record.Content)
		target := CanonicalContent(want.Type, want.Content)
		sameValue := current == target && record.Priority == want.Priority && !record.Proxied
		if record.Type == "TXT" && !sameValue && TXTVersion(current) != TXTVersion(target) {
			continue
		}
		if record.Comment != managedComment {
			if sameValue {
				matches = true
				continue
			}
			return fmt.Errorf("unmanaged %s record conflicts at %s", want.Type, want.Name)
		}
		if id != "" || record.ID == "" {
			return fmt.Errorf("ambiguous managed records at %s", want.Name)
		}
		matches = matches || sameValue
		id = record.ID
	}
	if matches {
		return nil
	}
	content := want.Content
	if want.Type == "TXT" {
		content = strconv.Quote(CanonicalContent("TXT", content))
	}
	body := map[string]any{"name": dnsName(want.Name), "type": want.Type, "content": content, "ttl": 1, "comment": managedComment}
	if want.Type == "MX" {
		body["priority"] = want.Priority
	}
	if want.Type == "CNAME" || want.Type == "A" || want.Type == "AAAA" {
		body["proxied"] = false
	}
	method := http.MethodPost
	if id != "" {
		method = http.MethodPatch
		path += "/" + url.PathEscape(id)
	}
	_, err = c.call(ctx, method, path, body)
	return err
}

func (c *Cloudflare) DeleteRecord(ctx context.Context, zone, id string) error {
	return c.DeleteManagedRecord(ctx, zone, id, nil)
}

// DeleteManagedRecord checks the live record's management marker and the
// caller's ownership policy immediately before deleting it.
func (c *Cloudflare) DeleteManagedRecord(ctx context.Context, zone, id string, owned func(string) (bool, error)) error {
	if id == "" {
		return fmt.Errorf("DNS record ID is required")
	}
	path, err := c.recordPath(ctx, zone)
	if err != nil {
		return err
	}
	path += "/" + url.PathEscape(id)
	res, err := c.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var record Record
	if err := json.Unmarshal(res.Result, &record); err != nil {
		return err
	}
	if record.ID != id || !inZone(record.Name, zone) || record.Comment != managedComment {
		return fmt.Errorf("refusing to delete an unmanaged DNS record")
	}
	if owned != nil {
		allowed, err := owned(record.Name)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("refusing to delete a DNS record outside the tenant claim")
		}
	}
	_, err = c.call(ctx, http.MethodDelete, path, nil)
	return err
}
