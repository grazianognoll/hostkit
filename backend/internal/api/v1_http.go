package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type v1Response struct {
	headers http.Header
	body    bytes.Buffer
	status  int
}

func newV1Response() *v1Response          { return &v1Response{headers: make(http.Header)} }
func (w *v1Response) Header() http.Header { return w.headers }
func (w *v1Response) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *v1Response) Write(body []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(body)
}

var v1RequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
var v1ID = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
var v1IdempotencyKey = regexp.MustCompile(`^[ -~]{1,255}$`)

func isV1(r *http.Request) bool {
	return r.URL.Path == v1Base || strings.HasPrefix(r.URL.Path, v1Base+"/")
}

type v1ContextKey uint8

const (
	v1DryRun v1ContextKey = iota
	v1PageKey
)

func isV1DryRun(ctx context.Context) bool {
	active, _ := ctx.Value(v1DryRun).(bool)
	return active
}

func (s *Server) registerV1(mux *routeMux) {
	routes := s.v1Routes()
	document := v1Document(routes)
	s.registerMCP(mux, document)
	for _, route := range routes {
		mux.HandleFunc(route.method+" "+v1Base+route.path, func(w http.ResponseWriter, r *http.Request) {
			s.serveV1(w, r, route)
		}, keyMethods(route.method, route.scope))
	}
	for _, endpoint := range v1DiscoveryEndpoints {
		handler := endpoint.handler
		if handler == nil {
			handler = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "public, max-age=300")
				writeJSON(w, 200, document)
			}
		}
		mux.HandleFunc("GET "+endpoint.path, handler, sessionOnly)
	}
}

type v1DiscoveryEndpoint struct {
	path, description, contentType, schemaType string
	handler                                    http.HandlerFunc
}

var v1DiscoveryEndpoints = []v1DiscoveryEndpoint{
	{v1Base + "/openapi.json", "Read this OpenAPI contract.", "application/json", "object", nil},
	{v1Base + "/errors", "Read the error catalogue.", "text/html", "string", v1ErrorCatalogue},
	{"/llms.txt", "Read the agent guide.", "text/plain", "string", v1LLMs},
}

func publicV1(r *http.Request) bool {
	if r.Method != GET && r.Method != http.MethodHead {
		return false
	}
	for _, endpoint := range v1DiscoveryEndpoints {
		if endpoint.path == r.URL.Path {
			return true
		}
	}
	return false
}

func (s *Server) v1HTTP(mux *routeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isV1(r) && r.URL.Path != "/llms.txt" {
			next.ServeHTTP(w, r)
			return
		}
		id := r.Header.Get("X-Request-ID")
		if !v1RequestID.MatchString(id) || strings.HasPrefix(id, "hk_live_") {
			id = newRequestID()
		}
		w.Header().Set("X-Request-ID", id)
		w.Header().Set("X-RateLimit-Limit", "0")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", "0")
		if publicV1(r) {
			mux.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !hasBearer(r) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeV1Error(w, 401, "unauthenticated", nil)
			return
		}
		if r.URL.Path == v1Base {
			r = r.Clone(r.Context())
			r.URL.Path = v1Base + "/"
			r.URL.RawPath = ""
		}
		// Extend the connection deadline only for the versioned API's wait requests.
		if r.URL.Query().Get("wait") != "" || strings.HasSuffix(r.URL.Path, "/wait") {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(95 * time.Second))
		}
		_, pattern := mux.Handler(r)
		if pattern == "PUT "+v1Base+deploymentCollection {
			controller := http.NewResponseController(w)
			_ = controller.SetReadDeadline(time.Now().Add(5 * time.Minute))
			_ = controller.SetWriteDeadline(time.Now().Add(7 * time.Minute))
		}
		if _, registered := mux.policies[pattern]; !registered && pattern != "" {
			writeV1Error(w, 404, "not_found", nil)
			return
		}
		result := newV1Response()
		result.Header().Set("X-Request-ID", id)
		next.ServeHTTP(result, r)
		for name, values := range result.Header() {
			w.Header()[name] = values
		}
		if result.status == 0 {
			result.status = http.StatusInternalServerError
		}
		if result.status >= 400 {
			var body map[string]json.RawMessage
			_ = json.Unmarshal(result.body.Bytes(), &body)
			if _, ok := body["request_id"]; !ok {
				var code string
				_ = json.Unmarshal(body["code"], &code)
				var scope string
				_ = json.Unmarshal(body["required_scope"], &scope)
				details := map[string]any{}
				if scope != "" {
					details["required_scope"] = scope
				}
				if code == "key_not_permitted" {
					_, pattern := mux.Handler(r)
					if mux.policies[pattern] == nil {
						writeV1Error(w, 404, "not_found", nil)
						return
					}
				}
				writeV1Error(w, result.status, v1ErrorCode(result.status, code, ""), details)
				return
			}
		}
		w.WriteHeader(result.status)
		_, _ = w.Write(result.body.Bytes())
	})
}

func (s *Server) serveV1(w http.ResponseWriter, r *http.Request, route v1Route) {
	if r.Method != route.method {
		writeV1Error(w, 405, "method_not_allowed", nil)
		return
	}
	if route.stripeRequired && s.cfg.Stripe == nil {
		writeV1Error(w, http.StatusNotFound, "not_found", nil)
		return
	}
	for _, field := range []string{"site", "id", "dep", "tenant"} {
		if strings.Contains(route.path, "{"+field+"}") && !validV1ID(r.PathValue(field)) {
			writeV1Error(w, 404, "not_found", nil)
			return
		}
	}
	if !v1CheckQuery(w, r, route) {
		return
	}
	if route.object == "tenant_deletion" {
		route.handler(w, r)
		return
	}
	p := principalFromContext(r.Context())
	var tenantID int64
	if p.User.TenantID != nil {
		tenantID = *p.User.TenantID
	}
	legacy := r.Clone(r.Context())
	page, ok := s.v1ParsePage(w, r, route, tenantID)
	if !ok {
		return
	}
	legacy = legacy.WithContext(context.WithValue(legacy.Context(), v1PageKey, page))
	query := make(url.Values)
	wait, err := v1Duration(r.URL.Query().Get("wait"))
	if err != nil || (r.Method == GET && wait != 0) {
		writeV1Error(w, 400, "invalid_request", map[string]any{"param": "wait"})
		return
	}

	if route.artifact {
		s.uploadDeployment(w, r, route, tenantID, p.APIKey.ID, wait, page)
		return
	}

	var body []byte
	if r.Method != GET {
		limit := s.cfg.MaxBodyBytes
		if route.path == siteFilesPath {
			limit = siteFilesBodyBytes
		}
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			writeV1Error(w, 400, "invalid_request", nil)
			return
		}
	}

	if (route.path == siteFilesPath || route.path == wordpressPasswordPath) && len(r.Header.Values("Idempotency-Key")) != 0 {
		writeV1Error(w, 400, "invalid_request", map[string]any{"param": "Idempotency-Key"})
		return
	}
	// Stripe handles idempotency for administrator mutations. The tenant
	// reservation ledger requires a tenant foreign key.
	var complete func(*v1Response)
	if tenantID != 0 {
		complete, ok = s.v1Reserve(w, r, tenantID, p.APIKey.ID, body)
	}
	if !ok {
		return
	}
	response := newV1Response()
	response.Header().Set("X-Request-ID", w.Header().Get("X-Request-ID"))
	s.v1Dispatch(response, r, legacy, route, tenantID, wait, page, query, body)
	if complete != nil {
		complete(response)
	}
	for name, values := range response.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(response.status)
	_, _ = w.Write(response.body.Bytes())
}

func (s *Server) v1Dispatch(w http.ResponseWriter, r, legacy *http.Request, route v1Route, tenantID int64, wait time.Duration, page v1Page, query url.Values, body []byte) {
	if r.Method != GET && !s.v1PrepareMutation(w, r, legacy, route, body) {
		return
	}
	if route.billingQuery != "" {
		query = r.URL.Query()
	}
	if route.queryID != "" {
		query.Set(route.queryID, r.PathValue("id"))
	}
	if route.path == "/backups/snapshots" {
		target := r.URL.Query().Get("target")
		if target != "local" && target != "s3" {
			writeV1Error(w, 400, "validation_failed", map[string]any{"param": "target"})
			return
		}
		query.Set("target", target)
	}
	if route.path == "/sites/{id}/logs" || route.path == deploymentCollection+"/{dep}/logs" {
		query = r.URL.Query()
	}
	if route.legacyPath != "" {
		legacy.URL.Path = strings.NewReplacer("{id}", r.PathValue("id"), "{site}", r.PathValue("site")).Replace(route.legacyPath)
	}
	if route.path != "/jobs/{id}/wait" {
		legacy.URL.RawQuery = query.Encode()
	}

	out := newV1Response()
	route.handler(out, legacy)
	s.v1Render(w, r, route, tenantID, wait, page, out)
}

func v1CheckQuery(w http.ResponseWriter, r *http.Request, route v1Route) bool {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeV1Error(w, 400, "invalid_request", map[string]any{"param": "query"})
		return false
	}
	for name, entries := range values {
		allowed := name == route.billingQuery
		switch name {
		case "limit":
			allowed = route.list != ""
		case "cursor":
			allowed = route.list != "" || route.path == deploymentCollection+"/{dep}/logs"
		case "tail", "since", "until", "stream", "grep":
			allowed = route.path == "/sites/{id}/logs"
		case "target":
			allowed = route.path == "/backups/snapshots"
		case "timeout":
			allowed = route.path == "/jobs/{id}/wait"
		case "wait":
			allowed = r.Method != GET && route.object != "cron_job" && !route.stripeRequired
		case "confirm":
			allowed = route.destructive
		case "dry_run":
			allowed = route.dryRun
		}
		if !allowed || len(entries) != 1 || entries[0] == "" {
			writeV1Error(w, 400, "invalid_request", map[string]any{"param": "query"})
			return false
		}
	}
	return true
}

func validV1ID(id string) bool {
	_, err := strconv.ParseInt(id, 10, 64)
	return err == nil && v1ID.MatchString(id)
}

func (s *Server) v1PrepareMutation(w http.ResponseWriter, r, legacy *http.Request, route v1Route, body []byte) bool {
	input := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(body)) != 0 && (json.Unmarshal(body, &input) != nil || input == nil) {
		writeV1Error(w, 400, "invalid_request", nil)
		return false
	}
	confirmed := r.URL.Query().Get("confirm") == "true" || string(input["confirm"]) == "true"
	if route.destructive {
		delete(input, "confirm")
	}
	if route.destructive && !confirmed && !(route.path == "/backups/restores" && r.URL.Query().Get("dry_run") == "true") {
		writeV1Error(w, 400, "confirmation_required", map[string]any{"hint": route.description + " Resubmit with confirm set to true."})
		return false
	}
	if dry := r.URL.Query().Get("dry_run"); dry != "" {
		if !route.dryRun || (dry != "true" && dry != "false") {
			writeV1Error(w, 400, "invalid_request", map[string]any{"param": "dry_run"})
			return false
		}
		*legacy = *legacy.WithContext(context.WithValue(legacy.Context(), v1DryRun, dry == "true"))
	}
	if field := v1ValidateFields(route.fields, input); field != "" {
		writeV1Error(w, 400, "validation_failed", map[string]any{"param": field})
		return false
	}
	if route.bodyID != "" {
		input[route.bodyID] = json.RawMessage(r.PathValue("id"))
	}
	switch {
	case route.path == "/backups/restores":
		input["confirm"] = json.RawMessage("true")
		restore, _ := json.Marshal(input)
		input = map[string]json.RawMessage{"action": json.RawMessage(`"restore"`), "restore": restore}
	case route.path == "/backups/runs":
		input["action"] = json.RawMessage(`"backup"`)
	}
	encoded, _ := json.Marshal(input)
	legacy.Body = io.NopCloser(bytes.NewReader(encoded))
	legacy.ContentLength = int64(len(encoded))
	return true
}

func v1ValidateFields(fields string, input map[string]json.RawMessage) string {
	allowed := make(map[string]string)
	for _, entry := range strings.Fields(fields) {
		name, fieldType, _ := strings.Cut(entry, ":")
		name, required := strings.CutPrefix(name, "!")
		allowed[name] = fieldType
		if required && len(input[name]) == 0 {
			return name
		}
	}
	for name, value := range input {
		fieldType := allowed[name]
		var destination any
		switch fieldType {
		case "id", "string", "secret":
			destination = new(string)
		case "integer":
			destination = new(int64)
		case "number":
			destination = new(float64)
		case "boolean":
			destination = new(bool)
		case "strings":
			destination = new([]string)
		case "git_source", "php_settings":
			destination = new(map[string]json.RawMessage)
		case "redirects":
			destination = new([]repository.DomainRedirect)
		default:
			return "body"
		}
		if string(value) == "null" || json.Unmarshal(value, destination) != nil {
			return name
		}
		if fieldType == "id" {
			id := *destination.(*string)
			if !validV1ID(id) {
				return name
			}
			input[name] = json.RawMessage(id)
		}
	}
	return ""
}

func (s *Server) v1Reserve(w http.ResponseWriter, r *http.Request, tenantID, keyID int64, body []byte) (func(*v1Response), bool) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) == 0 {
		return nil, true
	}
	if r.Method == GET || (r.Method == PUT && strings.HasSuffix(r.URL.Path, "/deploy-webhook")) || len(values) != 1 || !v1IdempotencyKey.MatchString(values[0]) {
		writeV1Error(w, 400, "invalid_request", map[string]any{"param": "Idempotency-Key"})
		return nil, false
	}
	now := time.Now()
	requestDigest := s.v1MAC("request", r.URL.Query().Encode(), string(body))
	entry := repository.APIIdempotency{
		TenantID: tenantID, APIKeyID: keyID, KeyDigest: s.v1MAC("key", values[0]),
		Method: r.Method, Path: r.URL.EscapedPath(), RequestDigest: requestDigest, ExpiresAt: now.Add(24 * time.Hour).Unix(),
	}
	store := s.store.APIIdempotency()
	existing, reserved, err := store.Reserve(r.Context(), entry, now)
	switch {
	case err != nil:
		writeV1Error(w, 503, "unavailable", nil)
	case reserved:
		return func(response *v1Response) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			entry.Status = response.status
			entry.Response = v1ReplayBody(response.body.Bytes())
			entry.RetryAfter = response.Header().Get("Retry-After")
			// Keep the reservation on storage failure to avoid repeating the operation.
			if err := store.Complete(ctx, entry); err != nil {
				response.body.Reset()
				response.status = 0
				writeV1Error(response, 503, "unavailable", nil)
			}
		}, true
	case existing.Method != entry.Method || existing.Path != entry.Path || !hmac.Equal([]byte(existing.RequestDigest), []byte(requestDigest)):
		writeV1Error(w, 422, "idempotency_key_reuse", nil)
	case existing.Status == 0:
		w.Header().Set("Retry-After", "1")
		writeV1Error(w, 409, "idempotency_in_progress", nil)
	default:
		var envelope map[string]json.RawMessage
		if json.Unmarshal([]byte(existing.Response), &envelope) != nil || envelope == nil {
			writeV1Error(w, 500, "internal_error", nil)
			return nil, false
		}
		envelope["request_id"], _ = json.Marshal(w.Header().Get("X-Request-ID"))
		w.Header().Set("Idempotent-Replay", "true")
		if existing.RetryAfter != "" {
			w.Header().Set("Retry-After", existing.RetryAfter)
		}
		writeJSON(w, existing.Status, envelope)
	}
	return nil, false
}
