package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emanuele/hostkit/backend/internal/panelclient"
)

const MaxRequest = 1 << 20
const Version = "2025-11-25"
const GuideURI = "hostkit://docs/agent-guide"
const OpenAPIURI = "hostkit://docs/openapi.json"

type Server struct {
	Catalog *Catalog
	Send    panelclient.Send
	Scopes  func(context.Context) ([]string, error)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func failure(id json.RawMessage, code int, message string) *rpcResponse {
	return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{code, message}}
}

func supportedVersion(version string) bool {
	return slices.Contains([]string{Version, "2025-06-18", "2025-03-26", "2024-11-05"}, version)
}

func (s Server) rpc(ctx context.Context, data []byte) *rpcResponse {
	if !utf8.Valid(data) || !json.Valid(data) {
		return failure(nil, -32700, "Parse error")
	}
	var req rpcRequest
	if json.Unmarshal(data, &req) != nil || req.JSONRPC != "2.0" || req.Method == "" {
		return failure(nil, -32600, "Invalid request")
	}
	if len(req.ID) == 0 {
		return nil
	}
	var id any
	decoder := json.NewDecoder(bytes.NewReader(req.ID))
	decoder.UseNumber()
	_ = decoder.Decode(&id)
	switch id.(type) {
	case string, json.Number:
	default:
		return failure(nil, -32600, "Invalid request ID")
	}
	if len(req.Params) > 0 && req.Params[0] != '{' {
		return failure(req.ID, -32602, "Invalid params")
	}
	result := func(value any) *rpcResponse { return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: value} }
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &params) != nil || params.ProtocolVersion == "" {
			return failure(req.ID, -32602, "Protocol version required")
		}
		version := params.ProtocolVersion
		if !supportedVersion(version) {
			version = Version
		}
		return result(map[string]any{"protocolVersion": version, "capabilities": map[string]any{"tools": struct{}{}, "resources": struct{}{}}, "serverInfo": map[string]string{"name": "hostkit", "version": "1.0.0"}})
	case "ping":
		return result(struct{}{})
	case "tools/list":
		scopes, err := s.Scopes(ctx)
		if err != nil {
			return failure(req.ID, -32000, "Could not read API key permissions")
		}
		tools := []Tool{}
		for _, tool := range s.Catalog.Tools {
			if slices.Contains(scopes, tool.scope) {
				tools = append(tools, tool)
			}
		}
		return result(map[string]any{"tools": tools})
	case "tools/call":
		var params struct {
			Name      string
			Arguments json.RawMessage
		}
		if json.Unmarshal(req.Params, &params) != nil || params.Name == "" {
			return failure(req.ID, -32602, "Tool name required")
		}
		return result(s.call(ctx, params.Name, params.Arguments))
	case "resources/list":
		return result(map[string]any{"resources": []map[string]string{
			{"uri": GuideURI, "name": "HostKit agent guide", "mimeType": "text/plain"},
			{"uri": OpenAPIURI, "name": "HostKit API contract", "mimeType": "application/json"},
		}})
	case "resources/read":
		var params struct{ URI string }
		if json.Unmarshal(req.Params, &params) != nil {
			return failure(req.ID, -32602, "Resource URI required")
		}
		mimeType := "application/json"
		resource := s.Catalog.Document
		switch params.URI {
		case OpenAPIURI:
		case GuideURI:
			resp, err := s.Send(ctx, http.MethodGet, "/llms.txt", nil, "", false)
			if err != nil || resp.Status != 200 {
				return failure(req.ID, -32000, "Agent guide unavailable")
			}
			mimeType, resource = "text/plain", resp.Body
		default:
			return failure(req.ID, -32602, "Unknown resource URI")
		}
		return result(map[string]any{"contents": []map[string]string{{"uri": params.URI, "mimeType": mimeType, "text": string(resource)}}})
	default:
		return failure(req.ID, -32601, "Method not found")
	}
}

func toolResult(summary string, data any, failed bool) map[string]any {
	encoded, _ := json.Marshal(data)
	return map[string]any{"isError": failed, "content": []map[string]string{
		{"type": "text", "text": summary},
		{"type": "text", "text": string(encoded)},
	}}
}

func toolError(code, hint string, retryable bool) map[string]any {
	return toolResult("HostKit operation failed.", map[string]any{"code": code, "hint": hint, "retryable": retryable}, true)
}

func (s Server) call(ctx context.Context, name string, args json.RawMessage) any {
	index, found := slices.BinarySearchFunc(s.Catalog.Tools, name, func(tool Tool, name string) int { return strings.Compare(tool.Name, name) })
	if !found {
		return toolError("unknown_tool", "Call tools/list to discover available operations.", false)
	}
	tool := s.Catalog.Tools[index]
	path, body, code := tool.request(args)
	if code == "confirmation_required" {
		return toolError(code, "Review the impact with the operator and pass confirm: true to proceed.", false)
	}
	if code != "" {
		return toolError(code, "Use arguments matching the tool input schema.", false)
	}
	var reader io.Reader
	contentType := ""
	if len(body) > 0 {
		reader = bytes.NewReader(body)
		contentType = "application/json"
	}
	resp, err := s.Send(ctx, tool.method, path, reader, contentType, tool.idempotency)
	if err != nil {
		return toolError("unavailable", "Check connectivity and inspect the resource or job before repeating a write.", true)
	}
	if resp.Status >= 300 {
		var envelope struct {
			Error struct {
				Code, Hint string
				Retryable  bool
			}
		}
		if json.Unmarshal(resp.Body, &envelope) == nil && toolNamePattern.MatchString(envelope.Error.Code) {
			return toolError(envelope.Error.Code, envelope.Error.Hint, envelope.Error.Retryable)
		}
		return toolError("api_error", fmt.Sprintf("The panel returned HTTP %d.", resp.Status), resp.Status >= 500 || resp.Status == 429)
	}
	if !json.Valid(resp.Body) {
		return toolError("invalid_response", "Check the panel API response.", false)
	}
	var envelope struct {
		Data struct {
			Secret, Password string
			Done             *bool
			Job              struct{ Status string }
		}
	}
	_ = json.Unmarshal(resp.Body, &envelope)
	summary := "HostKit operation completed."
	if resp.Status == 202 || envelope.Data.Done != nil && !*envelope.Data.Done {
		summary = "Operation queued or still running. Use the returned job or deployment ID to check progress."
	}
	jobStatus := envelope.Data.Job.Status
	failed := jobStatus == "failed" || jobStatus == "canceled"
	if failed {
		summary = "The job ended without succeeding."
	}
	if envelope.Data.Secret != "" || envelope.Data.Password != "" {
		summary += " The response contains a one-time credential. Store it securely and keep it out of logs and prompts."
	}
	if failed {
		return toolResult(summary, map[string]any{"code": "job_" + jobStatus, "hint": "Inspect the returned job before trying again.", "retryable": false, "response": json.RawMessage(resp.Body)}, true)
	}
	return toolResult(summary, json.RawMessage(resp.Body), false)
}

func (s Server) Stdio(ctx context.Context, in io.Reader, out io.Writer, token string) error {
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 4096), MaxRequest+1)
	for lines.Scan() {
		if len(lines.Bytes()) > MaxRequest {
			return fmt.Errorf("MCP request exceeds size limit")
		}
		if token != "" && containsCredential(lines.Bytes(), token) {
			response, _ := json.Marshal(failure(nil, -32600, "Credential present in request"))
			if _, err := out.Write(append(response, '\n')); err != nil {
				return err
			}
			continue
		}
		requestCtx, cancel := WithDeadline(ctx)
		response := s.rpc(requestCtx, lines.Bytes())
		cancel()
		if response == nil {
			continue
		}
		data, err := json.Marshal(response)
		if err != nil {
			return err
		}
		if _, err = out.Write(append(redactCredential(data, token), '\n')); err != nil {
			return err
		}
	}
	return lines.Err()
}

// HTTP serves a stateless JSON transport. The enclosing panel authenticates
// and rate-limits every request before it reaches this method.
func (s Server) HTTP(w http.ResponseWriter, r *http.Request, token string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if version := r.Header.Get("MCP-Protocol-Version"); version != "" && !supportedVersion(version) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	if r.Body == nil {
		r.Body = http.NoBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxRequest))
	if err != nil {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	if token != "" && (bytes.Contains(body, []byte(token)) || containsCredential(body, token)) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	response := s.rpc(r.Context(), body)
	if response == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	data, err := json.Marshal(response)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if response.Error != nil && (response.Error.Code == -32700 || response.Error.Code == -32600) {
		w.WriteHeader(http.StatusBadRequest)
	}
	_, _ = w.Write(append(redactCredential(data, token), '\n'))
}

func WithDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 85*time.Second)
}

// Check decoded strings too, so JSON escapes cannot disguise the bearer key.
func containsCredential(body []byte, credential string) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	for {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		if value, ok := token.(string); ok && strings.Contains(value, credential) {
			return true
		}
	}
}

func redactCredential(data []byte, token string) []byte {
	if token == "" {
		return data
	}
	return bytes.ReplaceAll(data, []byte(token), []byte("[redacted]"))
}
