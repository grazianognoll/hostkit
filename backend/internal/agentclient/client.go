package agentclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Client struct {
	baseURL     string
	sharedToken string
	httpClient  *http.Client
}

type ExecuteRequest struct {
	Action  string          `json:"action"`
	JobID   int64           `json:"job_id"`
	Payload json.RawMessage `json:"payload"`
}

type ExecuteResponse struct {
	Status string `json:"status"`
	Output string `json:"output"`
}

func New(baseURL, sharedToken string) *Client {
	return &Client{
		baseURL:     strings.TrimRight(baseURL, "/"),
		sharedToken: sharedToken,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

func (c *Client) Execute(ctx context.Context, req ExecuteRequest) (ExecuteResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return ExecuteResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/execute", bytes.NewReader(body))
	if err != nil {
		return ExecuteResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Agent-Token", c.sharedToken)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return ExecuteResponse{}, err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return ExecuteResponse{}, fmt.Errorf("agent error (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed ExecuteResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExecuteResponse{}, err
	}
	return parsed, nil
}
