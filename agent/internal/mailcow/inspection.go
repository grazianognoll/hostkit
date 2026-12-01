package mailcow

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

type Health struct {
	Backend string            `json:"backend"`
	Version string            `json:"version"`
	Checks  map[string]string `json:"checks"`
}

func (c *Client) Health(ctx context.Context, host string) Health {
	report := Health{Backend: "mailcow", Checks: make(map[string]string)}
	var containers map[string]struct{ State string }
	if err := c.get(ctx, "/get/status/containers", &containers); err != nil {
		report.Checks["containers"] = err.Error()
	} else if len(containers) == 0 {
		report.Checks["containers"] = "Mailcow returned no containers"
	} else {
		report.Checks["containers"] = "ok"
		for name, container := range containers {
			if container.State != "running" {
				report.Checks["container:"+name] = "state: " + container.State
			}
		}
	}
	var version struct{ Version string }
	if err := c.get(ctx, "/get/status/version", &version); err != nil {
		report.Checks["version"] = err.Error()
	} else if version.Version == "" {
		report.Checks["version"] = "Mailcow returned no version"
	} else {
		report.Version = version.Version
		report.Checks["version"] = "ok"
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	for _, port := range []string{"25", "587", "993"} {
		key := "tcp:" + port
		if host == "" {
			report.Checks[key] = "HOSTKIT_MAIL_HOST is required"
			continue
		}
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		if err != nil {
			report.Checks[key] = err.Error()
		} else {
			conn.Close()
			report.Checks[key] = "ok"
		}
	}
	return report
}

type DKIM struct {
	Selector string `json:"dkim_selector"`
	TXT      string `json:"dkim_txt"`
}

func (c *Client) EnsureDKIM(ctx context.Context, domain string) (DKIM, error) {
	var raw map[string]json.RawMessage
	path := "/get/dkim/" + domain
	if err := c.get(ctx, path, &raw); err != nil {
		return DKIM{}, err
	}
	if raw != nil && len(raw) == 0 {
		err := c.postConfirmed(ctx, "/add/dkim", map[string]any{"domains": domain, "dkim_selector": "dkim", "key_size": 2048})
		// Concurrent callers may generate a key before this request.
		if readErr := c.get(ctx, path, &raw); readErr != nil {
			return DKIM{}, readErr
		}
		if len(raw) == 0 && err != nil {
			return DKIM{}, err
		}
	}
	var key DKIM
	json.Unmarshal(raw["dkim_selector"], &key.Selector)
	json.Unmarshal(raw["dkim_txt"], &key.TXT)
	if strings.HasPrefix(key.TXT, `"`) {
		key.TXT = strings.Join(strings.Split(strings.Trim(key.TXT, `"`), `" "`), "")
	}
	if key.Selector == "" || !strings.HasPrefix(key.TXT, "v=DKIM1;") {
		return DKIM{}, fmt.Errorf("Mailcow returned an invalid DKIM record")
	}
	return key, nil
}

type MailboxUsage struct {
	Username string `json:"username"`
	Bytes    int64  `json:"bytes"`
}

func (c *Client) MailboxUsage(ctx context.Context, address string) (MailboxUsage, error) {
	var result struct {
		Username string          `json:"username"`
		Bytes    json.RawMessage `json:"quota_used"`
	}
	if err := c.get(ctx, "/get/mailbox/"+url.PathEscape(address), &result); err != nil {
		return MailboxUsage{}, err
	}
	var bytes int64
	if !strings.EqualFold(result.Username, address) ||
		json.Unmarshal([]byte(strings.Trim(string(result.Bytes), `"`)), &bytes) != nil ||
		string(result.Bytes) == "null" || bytes < 0 {
		return MailboxUsage{}, fmt.Errorf("Mailcow returned invalid mailbox usage")
	}
	return MailboxUsage{Username: result.Username, Bytes: bytes}, nil
}

type MailboxState struct {
	Exists bool
	Active bool
	Quota  int64
}

func (c *Client) MailboxState(ctx context.Context, address string) (MailboxState, error) {
	var raw map[string]json.RawMessage
	if err := c.get(ctx, "/get/mailbox/"+url.PathEscape(address), &raw); err != nil {
		return MailboxState{}, err
	}
	if raw == nil {
		return MailboxState{}, fmt.Errorf("invalid Mailcow mailbox response")
	}
	if len(raw) == 0 || string(raw["username"]) == "null" {
		return MailboxState{}, nil
	}

	var username string
	if json.Unmarshal(raw["username"], &username) != nil || username != address {
		return MailboxState{}, fmt.Errorf("unexpected Mailcow mailbox")
	}
	var quota int64
	if json.Unmarshal([]byte(strings.Trim(string(raw["quota"]), `"`)), &quota) != nil || quota < 0 || string(raw["quota"]) == "null" {
		return MailboxState{}, fmt.Errorf("invalid Mailcow mailbox quota")
	}
	active := strings.Trim(string(raw["active"]), `"`)
	if active != "1" && active != "0" && active != "true" && active != "false" {
		return MailboxState{}, fmt.Errorf("invalid Mailcow mailbox active flag")
	}
	return MailboxState{Exists: true, Active: active == "1" || active == "true", Quota: quota}, nil
}
