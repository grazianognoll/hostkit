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
	"maps"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type Client struct {
	baseURL       string
	sharedToken   string
	signingKey    []byte
	httpClient    *http.Client
	configErr     error
	hostReadiness atomic.Pointer[map[string]string]
	keyID         string
	nodeID        string
	generation    string
}

type ExecuteRequest struct {
	Action  string          `json:"action"`
	Tenant  string          `json:"tenant"`
	JobID   int64           `json:"job_id"`
	Payload json.RawMessage `json:"payload"`
}

type ExecuteResponse struct {
	Status string            `json:"status"`
	Output string            `json:"output"`
	Phases []DeploymentPhase `json:"phases,omitempty"`
}

func New(baseURL, sharedToken string) *Client {
	secret := os.Getenv("AGENT_SIGNING_KEY")
	if secret == "" {
		secret = sharedToken
	}
	key := hmac.New(sha256.New, []byte(secret))
	key.Write([]byte("hostkit-agent-execute-v1"))
	transport, err := agentTransport(baseURL)
	return newClient(baseURL, sharedToken, key.Sum(nil), transport, err)
}

func newClient(baseURL, sharedToken string, signingKey []byte, transport http.RoundTripper, configErr error) *Client {
	return &Client{
		configErr:   configErr,
		signingKey:  signingKey,
		baseURL:     strings.TrimRight(baseURL, "/"),
		sharedToken: sharedToken,
		httpClient: &http.Client{
			Transport:     transport,
			Timeout:       3 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func NewForNode(baseURL, sharedToken, keyID, nodeID string, generation int64, tlsSAN string, spkiPins []string) *Client {
	secret := os.Getenv("AGENT_SIGNING_KEY")
	if secret == "" {
		secret = sharedToken
	}
	key := hmac.New(sha256.New, []byte(secret))
	key.Write([]byte("hostkit-agent-execute-v1"))
	transport, err := agentTransportPinned(baseURL, tlsSAN, spkiPins)
	client := newClient(baseURL, sharedToken, key.Sum(nil), transport, err)
	client.keyID = keyID
	client.nodeID = nodeID
	if generation > 0 {
		client.generation = strconv.FormatInt(generation, 10)
	}
	return client
}

func (c *Client) Execute(ctx context.Context, req ExecuteRequest) (ExecuteResponse, error) {
	if c.configErr != nil {
		return ExecuteResponse{}, c.configErr
	}
	if req.Tenant == "" {
		return ExecuteResponse{}, fmt.Errorf("agent tenant is required")
	}
	body, err := json.Marshal(req)
	if err != nil {
		return ExecuteResponse{}, err
	}
	path := "/v1/execute"
	if req.Action == "deploy_release" {
		path = "/v1/deployment/git"
	}
	if req.Action == "cancel_deploy_release" {
		path = "/v1/deployment/cancel"
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return ExecuteResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if err := c.sign(httpReq, body); err != nil {
		return ExecuteResponse{}, err
	}

	client := *c.httpClient
	if req.Action == "cron_run" {
		client.Timeout = 62 * time.Minute
	}
	if req.Action == "deploy_release" {
		client.Timeout = 18 * time.Minute
	}
	if req.Action == "backup_purge" || req.Action == "backup_run" || req.Action == "backup_restore" || req.Action == "cpanel_copy_web" || req.Action == "cpanel_import_mysql" || req.Action == "cpanel_import_mailbox" {
		client.Timeout = 122 * time.Minute
	}
	if strings.HasPrefix(req.Action, "tenant_migration_") {
		client.Timeout = 30 * time.Minute
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return ExecuteResponse{}, fmt.Errorf("agent request failed")
	}
	defer resp.Body.Close()

	raw, err := c.readSignedResponse(resp, httpReq)
	if err != nil {
		return ExecuteResponse{}, err
	}
	if resp.StatusCode != http.StatusOK {
		if req.Action == "backup_restore" && resp.StatusCode == http.StatusBadRequest {
			var detail struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(raw, &detail); err == nil &&
				(detail.Code == "web_restore_recovery" || detail.Code == "database_staging") && detail.Error != "" {
				return ExecuteResponse{}, fmt.Errorf("agent: %s", detail.Error)
			}
		}
		return ExecuteResponse{}, fmt.Errorf("agent error (%d)", resp.StatusCode)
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
	if c.keyID != "" {
		httpReq.Header.Set("X-HostKit-Key-ID", c.keyID)
	}
	if c.nodeID != "" {
		httpReq.Header.Set("X-HostKit-Node-ID", c.nodeID)
	}
	if c.generation != "" {
		httpReq.Header.Set("X-HostKit-Placement-Generation", c.generation)
	}
	mac := hmac.New(sha256.New, c.signingKey)
	if c.keyID != "" || c.nodeID != "" || c.generation != "" {
		fmt.Fprintf(mac, "%s\n%s\n%s\n%s\n%s\n", timestamp, requestID, c.keyID, c.nodeID, c.generation)
	} else {
		fmt.Fprintf(mac, "%s\n%s\n", timestamp, requestID)
	}
	mac.Write(body)
	httpReq.Header.Set("X-Agent-Timestamp", timestamp)
	httpReq.Header.Set("X-Agent-Request-ID", requestID)
	httpReq.Header.Set("X-Agent-Signature", hex.EncodeToString(mac.Sum(nil)))

	return nil
}

type CapabilityReport struct {
	HostMode        string   `json:"host_mode"`
	ProtocolVersion string   `json:"protocol_version"`
	AgentBuild      string   `json:"agent_build"`
	Arch            string   `json:"arch"`
	AllowedActions  []string `json:"allowed_actions"`
}

func (c *Client) Capabilities(ctx context.Context) (CapabilityReport, error) {
	if c.configErr != nil {
		return CapabilityReport{}, c.configErr
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/capabilities", nil)
	if err != nil {
		return CapabilityReport{}, err
	}
	if err := c.sign(req, nil); err != nil {
		return CapabilityReport{}, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return CapabilityReport{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		return CapabilityReport{}, fmt.Errorf("agent capabilities unavailable")
	}
	var report CapabilityReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return CapabilityReport{}, err
	}
	return report, nil
}

func (c *Client) Ping(ctx context.Context) error {
	if c.configErr != nil {
		return c.configErr
	}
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
	if _, err := c.readSignedResponse(resp, req); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("agent ping returned %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) readSignedResponse(resp *http.Response, req *http.Request) ([]byte, error) {
	const limit = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return nil, fmt.Errorf("read agent response failed or exceeded size limit")
	}
	signature, err := hex.DecodeString(resp.Header.Get("X-Agent-Response-Signature"))
	if err != nil || !hmac.Equal(signature, responseMAC(c.signingKey, req, resp.StatusCode, raw)) {
		return nil, fmt.Errorf("invalid agent response signature")
	}
	return raw, nil
}

func responseMAC(key []byte, req *http.Request, status int, raw []byte) []byte {
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "hostkit-agent-response-v1\n%s\n%d\n", req.Header.Get("X-Agent-Request-ID"), status)
	mac.Write(raw)
	return mac.Sum(nil)
}

func (c *Client) ConfigError() error { return c.configErr }

func HostMode() string {
	if mode := os.Getenv("HOSTKIT_HOST_MODE"); mode != "" {
		return mode
	}
	return "systemd"
}

func (c *Client) HostReadiness() map[string]string {
	if report := c.hostReadiness.Load(); report != nil {
		return maps.Clone(*report)
	}
	return nil
}

func (c *Client) CheckReadiness(ctx context.Context) error {
	result, err := c.Execute(ctx, ExecuteRequest{
		Action: "quota_readiness", Tenant: "hostkit-doctor", Payload: json.RawMessage("{}"),
	})
	if err != nil {
		c.hostReadiness.Store(nil)
		return err
	}
	if result.Status == "ok" && HostMode() == "container" {
		var report map[string]string
		if json.Unmarshal([]byte(result.Output), &report) == nil && report["host_mode"] == "container" {
			c.hostReadiness.Store(&report)
			if report["sftp"] == "ok" && (report["quota"] == "ok" || report["quota"] == "measurement_only") {
				return nil
			}
		} else {
			c.hostReadiness.Store(nil)
		}
	}
	if result.Status == "ok" && HostMode() == "systemd" && (result.Output == "ok" || result.Output == "measurement_only") {
		return nil
	}
	return fmt.Errorf("agent host mode, SFTP, or filesystem quota prerequisite failed")
}
