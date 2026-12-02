package agentclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

type DeploymentPhase struct {
	Name string `json:"name"`
	At   int64  `json:"at_unix_ms"`
}

func (c *Client) Deploy(ctx context.Context, req ExecuteRequest, digest string, artifact io.Reader, size int64) (ExecuteResponse, error) {
	if c.configErr != nil {
		return ExecuteResponse{}, c.configErr
	}
	metadata, err := json.Marshal(struct {
		ExecuteRequest
		SHA256 string `json:"sha256"`
	}{req, digest})
	if err != nil {
		return ExecuteResponse{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/deployment", artifact)
	if err != nil {
		return ExecuteResponse{}, err
	}
	request.ContentLength = size
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("X-Agent-Deployment", base64.RawURLEncoding.EncodeToString(metadata))
	if err := c.sign(request, metadata); err != nil {
		return ExecuteResponse{}, err
	}
	client := *c.httpClient
	client.Timeout = 15 * time.Minute
	resp, err := client.Do(request)
	if err != nil {
		return ExecuteResponse{}, fmt.Errorf("deployment agent request failed")
	}
	defer resp.Body.Close()
	raw, err := c.readSignedResponse(resp, request)
	if err != nil {
		return ExecuteResponse{}, err
	}
	var parsed ExecuteResponse
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &parsed) != nil || (parsed.Status != "ok" && parsed.Status != "canceled" && parsed.Status != "failed") {
		return ExecuteResponse{}, fmt.Errorf("deployment agent rejected the artifact or activation failed")
	}
	return parsed, nil
}
