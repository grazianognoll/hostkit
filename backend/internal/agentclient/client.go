package agentclient

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	baseURL     string
	sharedToken string
	signingKey  []byte
	httpClient  *http.Client
}

type ExecuteRequest struct {
	Action  string          `json:"action"`
	Tenant  string          `json:"tenant"`
	JobID   int64           `json:"job_id"`
	Payload json.RawMessage `json:"payload"`
}

type ExecuteResponse struct {
	Status string `json:"status"`
	Output string `json:"output"`
}

func New(baseURL, sharedToken string) *Client {
	secret := os.Getenv("AGENT_SIGNING_KEY")
	if secret == "" {
		secret = sharedToken
	}
	key := hmac.New(sha256.New, []byte(secret))
	key.Write([]byte("hostkit-agent-execute-v1"))
	return &Client{
		signingKey:  key.Sum(nil),
		baseURL:     strings.TrimRight(baseURL, "/"),
		sharedToken: sharedToken,
		httpClient: &http.Client{
			Timeout:       3 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (c *Client) Execute(ctx context.Context, req ExecuteRequest) (ExecuteResponse, error) {
	if req.Tenant == "" {
		return ExecuteResponse{}, fmt.Errorf("agent tenant is required")
	}
	body, err := json.Marshal(req)
	if err != nil {
		return ExecuteResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/execute", bytes.NewReader(body))
	if err != nil {
		return ExecuteResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if err := c.sign(httpReq, body); err != nil {
		return ExecuteResponse{}, err
	}

	client := *c.httpClient
	if req.Action == "backup_run" || req.Action == "backup_restore" {
		client.Timeout = 122 * time.Minute
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return ExecuteResponse{}, fmt.Errorf("agent request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if req.Action == "backup_restore" && resp.StatusCode == http.StatusBadRequest {
			var detail struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&detail); err == nil &&
				detail.Code == "web_restore_recovery" && detail.Error != "" {
				return ExecuteResponse{}, fmt.Errorf("agent: %s", detail.Error)
			}
		}
		return ExecuteResponse{}, fmt.Errorf("agent error (%d)", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return ExecuteResponse{}, fmt.Errorf("read agent response failed")
	}
	var parsed ExecuteResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExecuteResponse{}, fmt.Errorf("invalid agent response")
	}
	return parsed, nil
}

func (c *Client) sign(httpReq *http.Request, body []byte) error {
	httpReq.Header.Set("X-Agent-Token", c.sharedToken)

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	requestID := hex.EncodeToString(nonce[:])
	// Sign the exact JSON bytes transmitted, including action, tenant and payload.
	mac := hmac.New(sha256.New, c.signingKey)
	fmt.Fprintf(mac, "%s\n%s\n", timestamp, requestID)
	mac.Write(body)
	httpReq.Header.Set("X-Agent-Timestamp", timestamp)
	httpReq.Header.Set("X-Agent-Request-ID", requestID)
	httpReq.Header.Set("X-Agent-Signature", hex.EncodeToString(mac.Sum(nil)))

	return nil
}

func (c *Client) Ping(ctx context.Context) error {
	body := []byte("hostkit-agent-ping-v1")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/ping", bytes.NewReader(body))
	if err != nil {
		return err
	}
	if err := c.sign(req, body); err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("agent ping returned %d", resp.StatusCode)
	}
	return nil
}
