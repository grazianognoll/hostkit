package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type v1ErrorDescription struct {
	Message   string `json:"message"`
	Hint      string `json:"hint"`
	Retryable bool   `json:"retryable"`
}

var v1Errors = map[string]v1ErrorDescription{
	"deploy_in_progress":      {"A deployment is already queued or running for this site.", "Wait for the existing deployment.", true},
	"artifact_too_large":      {"The deployment archive exceeds the upload limit.", "Reduce the compressed artifact size.", false},
	"invalid_request":         {"The request is invalid.", "Check the request parameters and JSON syntax in the OpenAPI document.", false},
	"validation_failed":       {"The supplied fields are invalid.", "Check the field types and resource requirements in the OpenAPI document.", false},
	"unauthenticated":         {"A valid bearer API key is required.", "Send a customer API key in Authorization: Bearer.", false},
	"ambiguous_credentials":   {"The request contains both a cookie and a bearer key.", "Send the bearer key without the session cookie.", false},
	"key_expired":             {"The API key has expired.", "Create a replacement key in the panel.", false},
	"key_revoked":             {"The API key was revoked.", "Use a replacement key issued by the account owner.", false},
	"scope_forbidden":         {"The API key lacks the required scope.", "Use a key with the required_scope shown in this response.", false},
	"key_not_permitted":       {"This API key cannot access the operation.", "Use an eligible customer key for this operation.", false},
	"ip_not_allowed":          {"The client IP is outside the key allowlist.", "Use an allowed egress address or issue a key with the correct allowlist.", false},
	"not_found":               {"The resource was not found.", "List resources in this account and use an ID from the result.", false},
	"method_not_allowed":      {"The HTTP method is unsupported here.", "Use a method listed for this path in the OpenAPI document.", false},
	"conflict":                {"The current resource state prevents the operation.", "Read the resource and any pending job before trying again.", false},
	"quota_exceeded":          {"The requested operation exceeds a quota.", "Read /api/v1/usage and free capacity or request a plan change.", false},
	"rate_limited":            {"The request limit was reached.", "Wait for the Retry-After interval before retrying.", true},
	"feature_not_enabled":     {"The account does not have the required feature.", "Check the plan and contact the hosting administrator to enable the feature.", false},
	"tenant_suspended":        {"The account is unavailable.", "Contact the hosting administrator to restore account access.", false},
	"confirmation_required":   {"The operation requires explicit confirmation.", "Review its consequences and set confirm to true.", false},
	"idempotency_key_reuse":   {"The idempotency key was used for a different request.", "Use a fresh key for a different request.", false},
	"idempotency_in_progress": {"The original request is still in progress.", "Retry the identical request with the same idempotency key.", true},
	"job_failed":              {"The job failed.", "Inspect the resource and contact the hosting administrator if the problem persists.", false},
	"unavailable":             {"A required service is unavailable.", "Check the current resource state before retrying.", true},
	"internal_error":          {"An internal error occurred.", "Give the request ID to the hosting administrator.", false},
}

func writeV1Error(w http.ResponseWriter, status int, code string, details map[string]any) {
	description, ok := v1Errors[code]
	if !ok {
		status, code, description = 500, "internal_error", v1Errors["internal_error"]
	}
	if code == "internal_error" {
		status = 500
	}
	out := map[string]any{"code": code, "message": description.Message, "hint": description.Hint, "param": nil,
		"retryable": description.Retryable, "docs_url": v1Base + "/errors#" + code}
	for key, value := range details {
		out[key] = value
	}
	if status == 429 {
		seconds, err := strconv.Atoi(w.Header().Get("Retry-After"))
		if err != nil || seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		out["retry_after_seconds"] = seconds
	}
	writeJSON(w, status, map[string]any{"error": out, "request_id": w.Header().Get("X-Request-ID")})
}

func v1ErrorCode(status int, code, message string) string {
	switch code {
	case "invalid_api_key":
		return "unauthenticated"
	case "tenant_unavailable":
		return "tenant_suspended"
	}
	if _, ok := v1Errors[code]; ok {
		return code
	}
	if strings.Contains(message, "limit reached") || strings.Contains(message, "exceeds plan limit") ||
		strings.Contains(message, "runtime budget cannot accommodate") || message == "configured sites exceed the tenant runtime budget" || message == "mailbox quota unavailable" {
		if status != 429 {
			return "quota_exceeded"
		}
	}
	if strings.HasSuffix(message, "disabled for this tenant") || message == "backups are disabled" || message == "mail server is not enabled for this tenant" {
		return "feature_not_enabled"
	}
	switch status {
	case 400:
		return "validation_failed"
	case 401:
		return "unauthenticated"
	case 403:
		return "conflict"
	case 404:
		return "not_found"
	case 405:
		return "method_not_allowed"
	case 409:
		return "conflict"
	case 429:
		return "rate_limited"
	case 502, 503, 504:
		return "unavailable"
	default:
		return "internal_error"
	}
}

func (s *Server) v1Render(w http.ResponseWriter, r *http.Request, route v1Route, tenantID int64, wait time.Duration, page v1Page, out *v1Response) {
	var raw map[string]any
	decoder := json.NewDecoder(&out.body)
	decoder.UseNumber()
	_ = decoder.Decode(&raw)
	if out.status >= 400 {
		message, _ := raw["error"].(string)
		code, _ := raw["code"].(string)
		status := out.status
		// Several older handlers use an unqualified forbidden for ownership.
		if message == "forbidden" || message == "domain does not belong to tenant" || message == "mail domain does not belong to tenant" || message == "domain not found" {
			status = 404
		}
		if retry := out.Header().Get("Retry-After"); retry != "" {
			w.Header().Set("Retry-After", retry)
		} else if status == 429 {
			switch message {
			case "wait one hour between backup requests":
				w.Header().Set("Retry-After", "3600")
			case "customer cleanup open limit reached":
				w.Header().Set("Retry-After", strconv.FormatInt(int64(s.cfg.PostgresCleanupPeriod.Seconds()), 10))
			}
		}
		code = v1ErrorCode(status, code, message)
		var details map[string]any
		if code == "quota_exceeded" {
			if code, _ := raw["code"].(string); code == "quota_exceeded" {
				details = map[string]any{"limit": raw["limit"], "current": raw["current"]}
			} else {
				details = s.v1QuotaDetails(r.Context(), tenantID, message)
			}
		}
		if code == "feature_not_enabled" {
			status = 403
		}
		writeV1Error(w, status, code, details)
		return
	}
	if raw == nil {
		raw = make(map[string]any)
	}
	normalized := normalizeV1(raw, false).(map[string]any)
	if failures, ok := raw["publish_errors"].([]any); ok && len(failures) > 0 {
		normalized["publish_failure_count"] = len(failures)
	}
	if route.object == "backup_inventory" {
		for field, object := range map[string]string{"assets": "backup_asset", "mailboxes": "backup_mailbox"} {
			items, _ := normalized[field].([]any)
			for _, item := range items {
				if entry, ok := item.(map[string]any); ok {
					entry["object"] = object
					if object == "backup_asset" {
						entry["id"] = v1String(entry["kind"]) + ":" + v1String(entry["resource_id"])
					}
				}
			}
		}
	}
	if route.list != "" {
		items, ok := normalized[route.list].([]any)
		if normalized[route.list] != nil && !ok {
			writeV1Error(w, 502, "unavailable", nil)
			return
		}
		s.v1RenderPage(w, r, route, tenantID, page, items)
		return
	}
	data := normalized
	if route.result != "" {
		if item, ok := normalized[route.result].(map[string]any); ok {
			data = item
		}
	}
	var jobID int64
	if r.Method != GET || (route.object != "wordpress" && route.object != "wordpress_staging") {
		jobID, _ = strconv.ParseInt(v1String(normalized["job_id"]), 10, 64)
		delete(data, "job_id")
		delete(data, "job_status")
	}
	id := v1String(data["id"])
	if dep := r.PathValue("dep"); dep != "" {
		id = dep
	} else if r.PathValue("id") != "" && route.object != "deployment" {
		id = r.PathValue("id")
	}
	if route.object == "site_environment_entry" {
		data["site_id"] = r.PathValue("id")
		id = v1String(data["name"])
	}
	if id == "" {
		for _, name := range []string{"deleted_domain_id", "deleted_rule_id", "domain_id"} {
			if id = v1String(data[name]); id != "" {
				break
			}
		}
	}
	if id == "" && jobID > 0 {
		id = strconv.FormatInt(jobID, 10)
	}
	if id == "" {
		id = strconv.FormatInt(tenantID, 10)
	}
	if out.status == 204 || (jobID > 0 && (route.object == "site" || route.object == "domain" || route.result != "")) {
		if refreshed := s.v1CurrentResource(r.Context(), tenantID, route.object, id); refreshed != nil {
			data = refreshed
		}
	}
	status := out.status
	if status == 0 || status == 204 {
		status = 200
	}
	if status == 202 && jobID == 0 && route.path != "/cron/{id}/run" {
		status = 200
	}
	if route.dryRun && r.URL.Query().Get("dry_run") == "true" {
		id, status = "preview", 200
		for _, field := range []string{"created_at", "updated_at", "claim_expires_at", "proof_checked_at", "checked_at", "proof_missing_since", "verification_token"} {
			delete(data, field)
		}
		data["dry_run"], data["valid"] = true, true
	}
	if jobID > 0 {
		status = 202
		job := s.v1ReadJob(r.Context(), tenantID, jobID)
		if wait > 0 {
			job = s.v1InlineWait(r.Context(), tenantID, jobID, wait, job)
			if job != nil && job["done"] == true {
				status = 200
				if refreshed := s.v1CurrentResource(r.Context(), tenantID, route.object, id); refreshed != nil {
					data = refreshed
				} else if job["status"] == "succeeded" && route.method == DELETE {
					data = map[string]any{"deleted": true}
				}
			}
		}
		if job == nil {
			job = v1JobState(jobID, "pending")
		}
		data["job"] = job
	}
	data["id"], data["object"] = id, route.object
	if _, ok := data["links"]; !ok && r.Method == GET {
		data["links"] = map[string]string{"self": r.URL.Path}
	}
	writeJSON(w, status, map[string]any{"data": data, "request_id": w.Header().Get("X-Request-ID")})
}

var v1SnakeWords = regexp.MustCompile(`([A-Z]+)([A-Z][a-z])`)
var v1SnakeBoundary = regexp.MustCompile(`([a-z0-9])([A-Z])`)

func v1Snake(key string) string {
	return strings.ToLower(v1SnakeBoundary.ReplaceAllString(v1SnakeWords.ReplaceAllString(key, `${1}_${2}`), `${1}_${2}`))
}

func normalizeV1(value any, redact bool) any {
	switch value := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(value))
		for field, item := range value {
			field = v1Snake(field)
			switch field {
			case "error", "last_error", "payload", "detail", "metadata", "publish_errors", "password_hash", "dns_token":
				continue
			}
			if redact && (strings.Contains(field, "password") || strings.Contains(field, "secret") || strings.HasSuffix(field, "_token") || field == "token" || field == "api_key" || field == "credential") {
				continue
			}
			if (field == "id" || strings.HasSuffix(field, "_id")) && item != nil {
				item = v1String(item)
			}
			if strings.HasSuffix(field, "_at") || field == "proof_missing_since" {
				if number, ok := item.(json.Number); ok {
					seconds, _ := number.Int64()
					if seconds == 0 {
						item = nil
					} else {
						item = time.Unix(seconds, 0).UTC().Format(time.RFC3339)
					}
				}
			}
			out[field] = normalizeV1(item, redact)
		}
		return out
	case []any:
		for i := range value {
			value[i] = normalizeV1(value[i], redact)
		}
	}
	return value
}

func v1String(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case json.Number:
		return value.String()
	}
	return ""
}

func v1ReplayBody(body []byte) string {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil {
		return ""
	}
	if raw := envelope["data"]; raw != nil {
		var data any
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		if decoder.Decode(&data) != nil {
			return ""
		}
		redacted := normalizeV1(data, true)
		cleaned, _ := json.Marshal(redacted)
		if string(raw) != string(cleaned) {
			if object, ok := redacted.(map[string]any); ok {
				object["secret_redacted"] = true
			}
			cleaned, _ = json.Marshal(redacted)
			envelope["data"] = cleaned
		}
	}
	delete(envelope, "request_id")
	encoded, _ := json.Marshal(envelope)
	return string(encoded)
}

type v1Page struct {
	limit  int
	cursor string
}

func (s *Server) v1MAC(parts ...string) string {
	mac := hmac.New(sha256.New, s.cfg.APIKeys.Pepper)
	for _, part := range parts {
		fmt.Fprintf(mac, "%d:", len(part))
		mac.Write([]byte(part))
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) v1CursorSignature(r *http.Request, tenantID int64, cursor string) string {
	return s.v1MAC("cursor", strconv.FormatInt(tenantID, 10), r.URL.Path, r.URL.Query().Get("target"), cursor)
}

func (s *Server) v1ParsePage(w http.ResponseWriter, r *http.Request, route v1Route, tenantID int64) (v1Page, bool) {
	page := v1Page{limit: 50}
	if route.list == "" {
		return page, true
	}
	if limit := r.URL.Query().Get("limit"); limit != "" {
		size, err := strconv.Atoi(limit)
		if err != nil || size < 1 || size > 200 {
			writeV1Error(w, 400, "invalid_request", map[string]any{"param": "limit"})
			return page, false
		}
		page.limit = size
	}
	if token := r.URL.Query().Get("cursor"); token != "" {
		start, signature, _ := strings.Cut(token, ".")
		raw, err := base64.RawURLEncoding.DecodeString(start)
		if err != nil || len(raw) > 128 || !hmac.Equal([]byte(signature), []byte(s.v1CursorSignature(r, tenantID, start))) {
			writeV1Error(w, 400, "invalid_request", map[string]any{"param": "cursor"})
			return page, false
		}
		page.cursor = string(raw)
	}
	return page, true
}
func (p v1Page) before() int64 {
	if p.cursor == "" {
		return math.MaxInt64
	}
	id, _ := strconv.ParseInt(p.cursor, 10, 64)
	return id
}

func v1IDCompare(a, b string) int {
	if validV1ID(a) && validV1ID(b) && len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

func (s *Server) v1RenderPage(w http.ResponseWriter, r *http.Request, route v1Route, tenantID int64, page v1Page, items []any) {
	objects := make([]map[string]any, 0, len(items))
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := v1String(object["id"])
		if id == "" {
			id = v1String(object["snapshot_id"])
		}
		if id == "" {
			id = v1String(object["job_id"])
		}
		if id == "" || (page.cursor != "" && v1IDCompare(id, page.cursor) >= 0) {
			continue
		}
		object["id"], object["object"] = id, route.object
		objects = append(objects, object)
	}
	sort.SliceStable(objects, func(i, j int) bool { return v1IDCompare(v1String(objects[i]["id"]), v1String(objects[j]["id"])) > 0 })
	more := len(objects) > page.limit
	var cursor any
	if more {
		objects = objects[:page.limit]
		raw := base64.RawURLEncoding.EncodeToString([]byte(v1String(objects[len(objects)-1]["id"])))
		cursor = raw + "." + s.v1CursorSignature(r, tenantID, raw)
	}
	writeJSON(w, 200, map[string]any{"data": objects, "has_more": more, "next_cursor": cursor, "request_id": w.Header().Get("X-Request-ID")})
}
