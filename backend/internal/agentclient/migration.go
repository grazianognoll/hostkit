package agentclient

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

const migrationTransferTimeout = 30 * time.Minute

type MigrationManifest struct {
	Manifest  json.RawMessage `json:"manifest"`
	Signature string          `json:"signature"`
}

func (c *Client) FetchMigrationManifest(ctx context.Context, tenant string, migrationID int64, token string) (MigrationManifest, error) {
	var out MigrationManifest
	body, err := json.Marshal(map[string]any{"tenant": tenant, "migration_id": migrationID, "token": token})
	if err != nil {
		return out, err
	}
	raw, err := c.postSignedJSON(ctx, "/v1/migration/manifest", body)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Manifest) == 0 {
		return out, fmt.Errorf("invalid migration manifest response")
	}
	return out, nil
}

func (c *Client) AcceptMigrationManifest(ctx context.Context, tenant string, migrationID int64, token string, manifest MigrationManifest) error {
	body, err := json.Marshal(map[string]any{
		"tenant": tenant, "migration_id": migrationID, "token": token,
		"manifest": manifest.Manifest, "signature": manifest.Signature,
	})
	if err != nil {
		return err
	}
	_, err = c.postSignedJSON(ctx, "/v1/migration/accept-manifest", body)
	return err
}

func (c *Client) ExportMigrationBundle(ctx context.Context, tenant string, migrationID int64, token string) (io.ReadCloser, string, int64, error) {
	if c.configErr != nil {
		return nil, "", 0, c.configErr
	}
	body, err := json.Marshal(map[string]any{"tenant": tenant, "migration_id": migrationID, "token": token})
	if err != nil {
		return nil, "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/migration/export", bytes.NewReader(body))
	if err != nil {
		return nil, "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.sign(req, body); err != nil {
		return nil, "", 0, err
	}
	client := *c.httpClient
	client.Timeout = migrationTransferTimeout
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", 0, fmt.Errorf("agent export request failed")
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil, "", 0, fmt.Errorf("agent export error (%d)", resp.StatusCode)
	}
	sum := resp.Header.Get("X-HostKit-Bundle-SHA256")
	size, _ := strconv.ParseInt(resp.Header.Get("X-HostKit-Bundle-Bytes"), 10, 64)
	sig, err := hex.DecodeString(resp.Header.Get("X-Agent-Response-Signature"))
	mac := hmac.New(sha256.New, c.signingKey)
	fmt.Fprintf(mac, "hostkit-agent-migration-export-v1\n%s\n%d\n%s\n%d\n", req.Header.Get("X-Agent-Request-ID"), resp.StatusCode, sum, size)
	if err != nil || !hmac.Equal(sig, mac.Sum(nil)) || sum == "" || size <= 0 {
		resp.Body.Close()
		return nil, "", 0, fmt.Errorf("invalid agent export signature")
	}
	return resp.Body, sum, size, nil
}

func (c *Client) ImportMigrationBundle(ctx context.Context, tenant string, migrationID int64, token, checksum string, size int64, body io.Reader) (string, error) {
	if c.configErr != nil {
		return "", c.configErr
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/migration/import", body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-HostKit-Tenant", tenant)
	req.Header.Set("X-HostKit-Migration-ID", strconv.FormatInt(migrationID, 10))
	req.Header.Set("X-HostKit-Migration-Token", token)
	req.Header.Set("X-HostKit-Bundle-SHA256", checksum)
	req.Header.Set("X-HostKit-Bundle-Bytes", strconv.FormatInt(size, 10))
	canonical := []byte(tenant + "\n" + req.Header.Get("X-HostKit-Migration-ID") + "\n" + token + "\n" + checksum + "\n" + req.Header.Get("X-HostKit-Bundle-Bytes"))
	if err := c.sign(req, canonical); err != nil {
		return "", err
	}
	req.ContentLength = size
	client := *c.httpClient
	client.Timeout = migrationTransferTimeout
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("agent import request failed")
	}
	defer resp.Body.Close()
	raw, err := c.readSignedResponse(resp, req)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("agent import error (%d)", resp.StatusCode)
	}
	var parsed struct {
		Status       string `json:"status"`
		BundleSHA256 string `json:"bundle_sha256"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Status != "ok" {
		return "", fmt.Errorf("invalid agent import response")
	}
	if parsed.BundleSHA256 != checksum {
		return "", fmt.Errorf("imported bundle checksum mismatch")
	}
	return parsed.BundleSHA256, nil
}

func (c *Client) postSignedJSON(ctx context.Context, path string, body []byte) ([]byte, error) {
	if c.configErr != nil {
		return nil, c.configErr
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := c.sign(req, body); err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("agent request failed")
	}
	defer resp.Body.Close()
	raw, err := c.readSignedResponse(resp, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("agent error (%d)", resp.StatusCode)
	}
	return raw, nil
}
