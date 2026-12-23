package api

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type v1Schema = map[string]any

func v1StringSchema() v1Schema   { return v1Schema{"type": "string"} }
func v1Ref(name string) v1Schema { return v1Schema{"$ref": "#/components/schemas/" + name} }

func v1FieldSchema(kind string) v1Schema {
	switch kind {
	case "id":
		return v1Schema{"type": "string", "pattern": v1ID.String()}
	case "php_settings":
		props := v1Schema{}
		for key, bounds := range repository.PHPNumeric {
			units := ""
			if key == "memory_limit" || key == "post_max_size" || key == "upload_max_filesize" {
				units = " MiB (optional M suffix)"
			}
			props[key] = v1Schema{"anyOf": []v1Schema{{"type": "string"}, {"type": "null"}}, "description": fmt.Sprintf("%d–%d%s", bounds[0], bounds[1], units)}
		}
		for _, key := range []string{"display_errors", "short_open_tag", "opcache.enable", "error_reporting", "date.timezone", "extensions"} {
			props[key] = v1Schema{"anyOf": []v1Schema{{"type": "string"}, {"type": "null"}}}
		}
		for _, key := range []string{"display_errors", "short_open_tag", "opcache.enable"} {
			props[key].(v1Schema)["enum"] = []any{"on", "off", nil}
		}
		props["error_reporting"].(v1Schema)["enum"] = []any{"all", "production", "fatal", nil}
		props["date.timezone"].(v1Schema)["description"] = "IANA timezone."
		props["extensions"].(v1Schema)["description"] = "Comma-separated selection from " + strings.Join(repository.PHPExtensions, ", ") + "."
		return v1Schema{"type": "object", "properties": props, "additionalProperties": false}
	case "git_source":
		return v1Schema{"type": "object", "required": []string{"type", "url", "ref"}, "additionalProperties": false,
			"properties": v1Schema{"type": v1Schema{"type": "string", "enum": []string{"git"}}, "url": v1StringSchema(), "ref": v1StringSchema(), "subdir": v1StringSchema()}}
	case "uri":
		return v1Schema{"type": "string", "format": "uri"}
	case "secret":
		return v1Schema{"type": "string", "format": "password", "writeOnly": true}
	case "objects":
		return v1Schema{"type": "array", "items": v1Schema{"type": "object"}}
	case "strings":
		return v1Schema{"type": "array", "items": v1StringSchema()}
	case "redirects":
		return v1Schema{"type": "array", "items": v1Schema{"type": "object", "required": []string{"from", "to", "code"}, "additionalProperties": false, "properties": v1Schema{
			"from": v1StringSchema(), "to": v1StringSchema(), "code": v1FieldSchema("integer"),
		}}}
	default:
		return v1Schema{"type": kind}
	}
}

func v1SchemaFields(properties v1Schema, fields string) {
	for _, field := range strings.Fields(fields) {
		name, kind, _ := strings.Cut(field, ":")
		switch kind {
		case "nullable_id":
			properties[name] = v1Schema{"type": []string{"string", "null"}, "pattern": v1ID.String()}
		case "nullable_integer":
			properties[name] = v1Schema{"type": []string{"integer", "null"}}
		case "timestamp":
			properties[name] = v1Schema{"type": []string{"string", "null"}, "format": "date-time"}
		default:
			properties[name] = v1FieldSchema(kind)
		}
	}
}

func v1Param(name, location string, required bool, schema v1Schema, description string) v1Schema {
	return v1Schema{"name": name, "in": location, "required": required, "schema": schema, "description": description}
}

func v1JSONResponse(description string, schema v1Schema) v1Schema {
	return v1Schema{"description": description, "headers": v1Schema{
		"X-Request-ID":          v1Schema{"schema": v1StringSchema()},
		"X-RateLimit-Limit":     v1Schema{"schema": v1FieldSchema("integer")},
		"X-RateLimit-Remaining": v1Schema{"schema": v1FieldSchema("integer")},
		"X-RateLimit-Reset":     v1Schema{"schema": v1FieldSchema("integer")},
		"Retry-After":           v1Schema{"schema": v1FieldSchema("integer")},
		"Idempotent-Replay":     v1Schema{"schema": v1FieldSchema("boolean")},
	}, "content": v1Schema{"application/json": v1Schema{"schema": schema}}}
}

func v1Operation(route v1Route) v1Schema {
	params := []v1Schema{v1Param("X-Request-ID", "header", false, v1Schema{"type": "string", "pattern": v1RequestID.String()}, "Optional request correlation ID.")}
	for _, id := range []string{"site", "id", "dep", "tenant"} {
		if strings.Contains(route.path, "{"+id+"}") {
			params = append(params, v1Param(id, "path", true, v1FieldSchema("id"), "Resource ID from this account."))
		}
	}
	for _, field := range []string{"name", "domain", "record"} {
		if strings.Contains(route.path, "{"+field+"}") {
			params = append(params, v1Param(field, "path", true, v1StringSchema(), "Resource identifier within the account."))
		}
	}
	switch route.billingQuery {
	case "offset":
		params = append(params, v1Param("offset", "query", false, v1Schema{"type": "integer", "minimum": 0, "maximum": 1000000}, "Next offset from the previous page."))
	case "starting_after":
		params = append(params, v1Param("starting_after", "query", false, v1StringSchema(), "Pass the last item ID when the previous page has more results."))
	}
	if route.path == "/sites/{id}/logs" {
		params = append(params,
			v1Param("tail", "query", false, v1Schema{"type": "integer", "minimum": 1, "maximum": 5000, "default": 200}, "Maximum lines returned."),
			v1Param("since", "query", false, v1Schema{"type": "string", "format": "date-time"}, "Only logs since this RFC3339 timestamp."),
			v1Param("until", "query", false, v1Schema{"type": "string", "format": "date-time"}, "Only logs before this RFC3339 timestamp."),
			v1Param("grep", "query", false, v1Schema{"type": "string", "maxLength": 256}, "Case-sensitive literal substring of redacted log lines."),
			v1Param("stream", "query", false, v1Schema{"type": "string", "enum": []string{"access", "error", "php", "stdout", "stderr", "all"}, "default": "all"}, "Nginx access (stdout), web errors (stderr), or PHP-FPM errors. Legacy streams combine containers."))
	}
	if route.path == deploymentCollection+"/{dep}/logs" {
		params = append(params, v1Param("cursor", "query", false, v1StringSchema(), "Next event cursor from the previous response."))
	}
	if route.list != "" {
		params = append(params,
			v1Param("limit", "query", false, v1Schema{"type": "integer", "minimum": 1, "maximum": 200, "default": 50}, "Number of results to return."),
			v1Param("cursor", "query", false, v1StringSchema(), "Opaque next_cursor from the previous response."))
	}
	if route.path == "/backups/snapshots" {
		params = append(params, v1Param("target", "query", true, v1Schema{"type": "string", "enum": []string{"local", "s3"}}, "Backup repository to inspect."))
	}
	if route.path == "/jobs/{id}/wait" {
		params = append(params, v1Param("timeout", "query", false, v1Schema{"type": "string", "default": "30s"}, "Positive Go duration up to 60s."))
	}
	properties := v1Schema{"id": v1StringSchema(), "object": v1Schema{"const": route.object}, "links": v1Schema{"type": "object", "additionalProperties": v1StringSchema()}}
	object := v1Schema{"type": "object", "required": []string{"id", "object"}, "properties": properties}
	data := object
	required := []string{"data", "request_id"}
	envelopeProps := v1Schema{"data": data, "request_id": v1StringSchema()}
	if route.list != "" {
		envelopeProps["data"] = v1Schema{"type": "array", "items": object}
		envelopeProps["has_more"] = v1FieldSchema("boolean")
		envelopeProps["next_cursor"] = v1Schema{"type": []string{"string", "null"}}
		required = append(required, "has_more", "next_cursor")
	}
	if route.object == "job" {
		properties["status"] = v1Schema{"type": "string", "enum": []string{"pending", "running", "succeeded", "failed", "canceled"}}
		properties["done"] = v1FieldSchema("boolean")
		properties["summary"] = v1StringSchema()
		properties["failure"] = v1Schema{"type": "object", "properties": v1Schema{"code": v1StringSchema(), "message": v1StringSchema(), "hint": v1StringSchema()}}
	}
	switch route.object {
	case "invoice_page", "coupon_page", "promotion_code_page":
		kind := strings.TrimSuffix(route.object, "_page")
		item := v1Schema{"id": v1StringSchema()}
		v1SchemaFields(item, v1ResourceFields[kind])
		properties["items"] = v1Schema{"type": "array", "items": v1Schema{"type": "object", "properties": item}}
		if kind == "invoice" {
			item["status"] = v1Schema{"type": "string", "enum": []string{"draft", "open", "paid", "void", "uncollectible"}}
			properties["next_offset"] = v1Schema{"type": []string{"integer", "null"}}
		} else {
			properties["has_more"] = v1FieldSchema("boolean")
		}
	case "tenant_deletion":
		properties["name"] = v1StringSchema()
		properties["status"] = v1Schema{"type": "string", "enum": []string{"provisioning", "active", "suspended", "deleting", "deletion_failed", "deleted"}}
		properties["inventory"] = v1Schema{"type": "object", "additionalProperties": v1FieldSchema("strings")}
		properties["deletion"] = v1Schema{"type": "object", "properties": v1Schema{
			"job_id": v1FieldSchema("integer"), "name": v1StringSchema(), "completed": v1FieldSchema("strings"),
			"backups": v1Schema{"type": "string", "enum": []string{"keep", "purge"}}, "failed_step": v1StringSchema(),
			"reserved_until": v1FieldSchema("integer"), "backups_expire_at": v1FieldSchema("integer"), "backups_purged_at": v1FieldSchema("integer"),
		}}
	}
	if route.dryRun {
		properties["dry_run"] = v1FieldSchema("boolean")
		properties["valid"] = v1FieldSchema("boolean")
	}
	v1SchemaFields(properties, v1ResourceFields[route.object])

	if route.path == siteFilesPath {
		properties["entries"] = v1Schema{"type": "array", "items": v1Schema{
			"type": "object", "required": []string{"name", "directory", "size"}, "properties": v1Schema{
				"name": v1StringSchema(), "directory": v1FieldSchema("boolean"), "size": v1FieldSchema("integer"),
			},
		}}
		properties["truncated"] = v1FieldSchema("boolean")
		properties["data"] = v1Schema{"type": "string", "contentEncoding": "base64"}
	}
	envelope := v1Schema{"type": "object", "required": required, "properties": envelopeProps}
	responses := v1Schema{"200": v1JSONResponse("Successful request.", envelope), "default": v1JSONResponse("Error with a stable machine code.", v1Ref("ErrorEnvelope"))}
	slug := strings.NewReplacer("/", "_", "-", "_", "{", "", "}", "").Replace(strings.Trim(route.path, "/"))
	if route.path == "/{$}" {
		slug = "index"
	}
	operation := v1Schema{"description": route.description, "operationId": strings.ToLower(route.method) + "_" + slug, "x-required-scope": route.scope,
		"x-destructive": route.destructive, "parameters": params, "responses": responses,
		"x-error-codes": []string{"invalid_request", "unauthenticated", "key_expired", "key_revoked", "scope_forbidden", "ip_not_allowed", "not_found", "rate_limited", "feature_not_enabled", "tenant_suspended", "unavailable", "internal_error"}}
	if route.scope == keyIdentityScope || route.scope == adminIdentityScope {
		operation["x-key-metadata"] = true
		if route.scope == adminIdentityScope {
			operation["x-admin-key-only"] = true
		}
		delete(operation, "x-required-scope")
		operation["x-mcp-excluded"] = "Key metadata is consumed automatically during tool discovery."
		properties["key"] = v1Schema{"type": "object", "required": []string{"prefix", "scopes", "expires_at"}, "properties": v1Schema{
			"prefix": v1StringSchema(), "scopes": v1FieldSchema("strings"), "expires_at": v1Schema{"type": []string{"string", "null"}, "format": "date-time"},
		}}
	}
	operation["x-async"] = route.async
	if route.object == "tenant_deletion" && route.method == POST {
		operation["x-destructive"] = true
	}
	if route.mcpDestructive {
		operation["x-mcp-destructive"] = true
	}
	if route.path == "/admin/tenants/deletion" {
		operation["x-mcp-excluded"] = "Use the ID-based tool after reviewing the targeted customer."
	}
	if wordpressPasswordRoute(route.path) {
		operation["x-mcp-excluded"] = "One-time credentials are available through the panel, API and CLI."
	}
	if route.artifact {
		operation["x-mcp-excluded"] = "Binary streaming upload is available through the CLI and API."
	}
	if route.method == GET {
		return operation
	}
	if route.async {
		properties["job"] = v1Ref("Job")
		responses["202"] = v1JSONResponse("Queued asynchronous operation.", envelope)
	}
	if route.method == POST && (route.path == "/sites" || route.path == "/cron") {
		responses["201"] = v1JSONResponse("Resource created.", envelope)
	}
	if route.path == "/cron/{id}/run" {
		responses["202"] = v1JSONResponse("Cron run queued. Poll the cron job for its last result.", envelope)
	}
	if route.method == PUT && route.path == "/sites/{id}/deploy-webhook" {
		properties["secret"] = v1StringSchema()
	} else if route.object != "tenant_deletion" && route.path != siteFilesPath && !wordpressPasswordRoute(route.path) {
		params = append(params, v1Param("Idempotency-Key", "header", false, v1Schema{"type": "string", "pattern": v1IdempotencyKey.String()}, "Replay an identical mutation for 24 hours."))
	}
	if route.object == "tenant_deletion" {
		responses["202"] = v1JSONResponse("Deletion queued.", envelope)
	} else if route.object != "cron_job" && !route.stripeRequired && !wordpressPasswordRoute(route.path) {
		params = append(params, v1Param("wait", "query", false, v1StringSchema(), "Wait for a queued job with a positive Go duration up to 60s."))
	}
	if route.dryRun {
		params = append(params, v1Param("dry_run", "query", false, v1FieldSchema("boolean"), "Validate and preview without reserving a resource or queueing a job."))
	}
	requestProps := v1Schema{}
	var requiredFields []string
	for _, field := range strings.Fields(route.fields) {
		name, kind, _ := strings.Cut(field, ":")
		name, isRequired := strings.CutPrefix(name, "!")
		if isRequired {
			requiredFields = append(requiredFields, name)
		}
		schema := v1FieldSchema(kind)
		switch name {
		case "core":
			schema["enum"] = []string{"minor", "major", "none"}
		case "confirm":
			schema["const"] = true
		case "backups":
			schema["enum"] = []string{"keep", "purge"}
			schema["default"] = "keep"
		case "engine":
			schema["enum"] = []string{"mysql", "postgres"}
		case "runtime":
			schema["enum"] = []string{"static", "php", "node"}
		case "privilege":
			schema["enum"] = []string{"ALL", "SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "ALTER"}
		case "mode":
			if route.path == siteFilesPath {
				schema["enum"] = []string{"0600", "0640", "0644", "0700", "0750", "0755"}
			} else {
				schema["enum"] = []string{"export", "replace", "import"}
			}
		case "target":
			schema["enum"] = []string{"local", "s3"}
		case "kind":
			if route.object == "deploy_credential" {
				schema["enum"] = []string{"ssh", "https"}
			} else {
				schema["enum"] = []string{"web", "mysql", "postgres", "mail"}
			}
		case "snapshot":
			schema["pattern"] = v1SnapshotID.String()
		case "operation":
			if route.path == siteFilesPath {
				schema["enum"] = []string{"list", "read", "download", "edit", "upload", "create", "mkdir", "move", "copy", "chmod", "delete"}
			} else {
				schema["enum"] = []string{"list", "drop", "truncate", "vacuum"}
			}
		case "canonical":
			schema["enum"] = []string{"", "apex", "www"}
		case "type":
			if strings.HasPrefix(route.path, "/dns/") {
				schema["enum"] = []string{"A", "AAAA", "CNAME", "TXT", "MX", "SRV", "CAA"}
			}
		case "timeout_seconds":
			schema["minimum"], schema["maximum"] = 1, 3600
		case "ttl":
			schema["minimum"], schema["maximum"] = 60, 86400
		case "runtime_version":
			if route.object == "site_php" {
				schema["enum"] = []string{"8.2", "8.3", "8.4"}
			}
		case "build_preset":
			schema["enum"] = []string{"none", "npm", "composer"}
		case "provider":
			if route.object == "deploy_webhook" {
				schema["enum"] = []string{"github", "gitlab"}
			}
		case "dns_provider":
			schema["enum"] = []string{"manual", "cloudflare"}
		}
		requestProps[name] = schema
	}
	codes := append(operation["x-error-codes"].([]string), "validation_failed", "conflict", "quota_exceeded", "idempotency_key_reuse", "idempotency_in_progress")
	if route.destructive {
		requestProps["confirm"] = v1Schema{"const": true}
		params = append(params, v1Param("confirm", "query", false, v1Schema{"const": true}, "Explicitly confirm this destructive action. Can also be supplied in the request body."))
		codes = append(codes, "confirmation_required")
	}
	if len(requestProps) > 0 {
		schema := v1Schema{"type": "object", "properties": requestProps, "additionalProperties": false}
		if len(requiredFields) > 0 {
			schema["required"] = requiredFields
		}
		if route.object == "notification_preferences" {
			schema["minProperties"] = 1
		}
		operation["requestBody"] = v1Schema{"required": len(requiredFields) > 0 || route.object == "notification_preferences", "content": v1Schema{"application/json": v1Schema{"schema": schema}}}
	}
	if route.artifact {
		binary := v1Schema{"schema": v1Schema{"type": "string", "format": "binary"}}
		operation["requestBody"] = v1Schema{"required": true, "content": v1Schema{"application/gzip": binary, "application/zip": binary}}
		codes = append(codes, "artifact_too_large", "deploy_in_progress")
		responses["413"] = v1JSONResponse("Archive exceeds the upload limit.", v1Ref("ErrorEnvelope"))
	}
	if route.path == "/sites/{id}/rollback" || (route.path == deploymentCollection && route.method == POST) {
		codes = append(codes, "deploy_in_progress")
	}
	operation["parameters"], operation["x-error-codes"] = params, codes
	return operation
}

var v1ResourceFields = map[string]string{
	"invoice":        "tenant_id:id number:string created:integer period_start:integer period_end:integer status:string subtotal:integer tax:integer discount:integer total:integer currency:string hosted_invoice_url:string invoice_pdf:string",
	"coupon":         "name:string percent_off:number amount_off:integer currency:string duration:string duration_in_months:integer times_redeemed:integer max_redemptions:integer redeem_by:integer valid:boolean applies_to:object archived:boolean",
	"promotion_code": "code:string promotion:object active:boolean expires_at:timestamp times_redeemed:integer max_redemptions:integer archived:boolean",

	"deploy_credential": "configured:boolean kind:string url:string public_key:string",
	"deploy_webhook":    "enabled:boolean path:string url:string branch:string provider:string",

	"account":                  "name:string system_id:string status:string created_at:timestamp plan:object limits:object",
	"usage":                    "limits:object sites:object domains:object databases:object mailboxes:object disk_bytes:object containers:object runtime_services:object cpu_cores:object memory_mb:object measured_at:timestamp",
	"site":                     "name:string path:string runtime:string runtime_version:string deployment_status:string created_at:timestamp updated_at:timestamp",
	"site_status":              "deployment_status:string",
	"deployment":               "site_id:id release_number:integer operation:string status:string phases:objects created_at:timestamp",
	"deployment_logs":          "entries:objects next_cursor:string done:boolean",
	"notification_preferences": "quota:boolean certificate:boolean",
	"deployment_settings":      "retain_releases:integer build_preset:string working_dir:string output_dir:string",
	"release":                  "number:integer source:string git_url:string git_ref:string git_commit:string trigger_kind:string artifact_sha256:string status:string created_at:timestamp activated_at:timestamp size_bytes:integer pruned:boolean",
	"cron_job":                 "tenant_id:id site_id:nullable_id schedule:string command:string timezone:string timeout_seconds:integer enabled:boolean next_at:timestamp requested_at:timestamp last_run_at:timestamp last_status:string last_exit_code:nullable_integer last_output:string created_at:timestamp updated_at:timestamp",
	"wordpress":                "site_id:id job_id:id update_job_id:id update_phase:integer update_status:string update_reason:string database_id:id database_user_id:id version:string admin_user:string hostname:string staging:boolean status:string phase:integer job_status:string error:string created_at:timestamp updated_at:timestamp",
	"wordpress_versions":       "installed_version:string available_version:string latest_version:string check_failed:boolean plugin_updates:integer theme_updates:integer extension_check_failed:boolean",
	"wordpress_password":       "password:string",
	"site_php":                 "runtime_version:string settings:php_settings",
	"site_logs":                "text:string",
	"site_environment":         "entries:objects",
	"site_environment_entry":   "site_id:id name:string value:string secret:boolean updated_at:timestamp fingerprint:string",
	"mailbox_password_reset":   "password:string",
	"dns_records":              "manual:boolean records:objects",
	"dns_record_change":        "manual:boolean instruction:string record:object previous:object",
	"domain":                   "site_id:id hostname:string verification_status:string verification_token:string claim_expires_at:timestamp settings:object",
	"domain_dns_status":        "domain_id:id hostname:string dns_status:string",
	"database":                 "db_name:string engine:string size_limit_mb:integer status:string",
	"database_user":            "username:string engine:string status:string remote_cidrs:string",
	"database_grant":           "database_id:id user_id:id privilege:string status:string",
	"cleanup_window":           "remaining_opens:integer",
	"mail_domain":              "domain_name:string mailcow_active:boolean max_mailboxes:integer quota_mb:integer webmail_url:uri",
	"mailbox":                  "mailcow_domain_id:id local_part:string display_name:string quota_mb:integer active:boolean",
	"mailbox_usage":            "bytes:integer",
	"webmail_launch":           "sso:boolean method:string action:uri token:string expires_at:timestamp mailbox:string hint:string",
	"forwarding_rule":          "source:string destination:string enabled:boolean",
	"job":                      "created_at:timestamp updated_at:timestamp started_at:timestamp finished_at:timestamp",
	"backup_run":               "type:string status:string created_at:timestamp started_at:timestamp finished_at:timestamp",
	"audit_log":                "action:string target:string result:string actor_id:id created_at:timestamp",

	"wordpress_staging":          "live_site_id:id staging_site_id:id job_id:id hostname:string operation:string phase:integer ready:boolean basic_auth:boolean job_status:string reason:string",
	"wordpress_staging_password": "username:string password:string",
}

func v1Document(routes []v1Route) json.RawMessage {
	data, err := json.Marshal(v1OpenAPI(routes))
	if err != nil {
		panic(err)
	}
	return data
}

func v1OpenAPI(routes []v1Route) v1Schema {
	paths := v1Schema{}
	for _, route := range routes {
		path := strings.TrimSuffix(route.path, "{$}")
		methods, ok := paths[path].(v1Schema)
		if !ok {
			methods = v1Schema{}
			paths[path] = methods
		}
		methods[strings.ToLower(route.method)] = v1Operation(route)
	}
	for _, endpoint := range v1DiscoveryEndpoints {
		if !strings.HasPrefix(endpoint.path, v1Base+"/") {
			continue
		}
		paths[strings.TrimPrefix(endpoint.path, v1Base)] = v1Schema{"get": v1Schema{
			"description": endpoint.description, "x-mcp-excluded": "Public API discovery document, available directly over HTTP.", "security": []any{},
			"responses": v1Schema{"200": v1Schema{"description": endpoint.description, "content": v1Schema{
				endpoint.contentType: v1Schema{"schema": v1FieldSchema(endpoint.schemaType)},
			}}},
		}}
	}
	errorSchema := v1Schema{"type": "object", "required": []string{"error", "request_id"}, "properties": v1Schema{
		"request_id": v1StringSchema(), "error": v1Schema{"type": "object", "required": []string{"code", "message", "hint", "param", "retryable"},
			"properties": v1Schema{"code": v1Schema{"type": "string", "enum": v1ErrorNames()}, "message": v1StringSchema(), "hint": v1StringSchema(),
				"param": v1Schema{"type": []string{"string", "null"}}, "retryable": v1FieldSchema("boolean"), "docs_url": v1StringSchema(),
				"required_scope": v1StringSchema(), "retry_after_seconds": v1FieldSchema("integer"),
				"limit": v1Schema{"type": []string{"integer", "null"}}, "current": v1Schema{"type": []string{"integer", "null"}}}},
	}}
	jobSchema := v1Schema{"type": "object", "required": []string{"id", "object", "status", "links", "done"}, "properties": v1Schema{
		"id": v1FieldSchema("id"), "object": v1Schema{"const": "job"}, "status": v1Schema{"type": "string", "enum": []string{"pending", "running", "succeeded", "failed", "canceled"}},
		"links": v1Schema{"type": "object", "additionalProperties": v1StringSchema()}, "done": v1FieldSchema("boolean"), "summary": v1StringSchema(), "wait_limited": v1FieldSchema("boolean"),
	}}
	return v1Schema{"openapi": "3.1.0", "info": v1Schema{"title": "HostKit customer API", "version": "1.0.0",
		"description": "Bearer-key customer API. Every protected operation requires the named scope. See /llms.txt for recipes."},
		"servers": []v1Schema{{"url": v1Base}}, "security": []v1Schema{{"bearerKey": []string{}}}, "paths": paths,
		"components": v1Schema{"securitySchemes": v1Schema{"bearerKey": v1Schema{"type": "http", "scheme": "bearer", "bearerFormat": "hk_live"}},
			"schemas": v1Schema{"ErrorEnvelope": errorSchema, "Job": jobSchema}}}
}

func v1ErrorNames() []string {
	codes := make([]string, 0, len(v1Errors))
	for code := range v1Errors {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	return codes
}

func v1ErrorCatalogue(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	var out strings.Builder
	out.WriteString("<!doctype html><html lang=\"en\"><meta charset=\"utf-8\"><title>HostKit API errors</title><main><h1>HostKit API errors</h1>")
	for _, code := range v1ErrorNames() {
		desc := v1Errors[code]
		out.WriteString("<section id=\"" + code + "\"><h2>" + code + "</h2><p>" + html.EscapeString(desc.Message) + " " + html.EscapeString(desc.Hint) + "</p></section>")
	}
	out.WriteString("</main></html>")
	_, _ = io.WriteString(w, out.String())
}

func v1LLMs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = io.WriteString(w, `# HostKit customer API

Use the panel HTTPS origin with /api/v1/. Read [OpenAPI](/api/v1/openapi.json).
Send Authorization: Bearer hk_live_… using a customer API key. Omit cookies.
MCP clients can connect to /mcp with the same customer credential.
Administrators with admin:write can preview, queue and retry deletion at /api/v1/admin/tenants/{id}/deletion or via MCP. POST requires JSON confirm: true and the exact customer name.
IDs are JSON strings. Timestamps use RFC 3339. Read data and request_id.
Lists accept limit (50 by default, up to 200) and the previous next_cursor.
Read [error codes](/api/v1/errors). Follow the error hint and Retry-After when present.

For mutations, send a unique Idempotency-Key and reuse it for identical retries for 24h.
Secrets omitted from replay are marked secret_redacted. Use confirm=true for destructive actions.
Use dry_run=true on create previews or /backups/restores to inspect the destination before confirming.
Most queued operations return 202 with data.job. Poll its self or wait link with read scope. Cron run requests return the cron resource.
Add wait=30s to a mutation to wait inline for the job. Check done and status. Maximum wait is 60s.

| Scope | Operations |
| --- | --- |
| read | Account, usage, resource lists and status, audit, jobs |
| sites:write | Sites, runtimes, environment, domain claims, routing and cron detail and mutations |
| deploy | Deploy, start, stop and restart |
| databases:write | Databases, users, grants, cleanup |
| mail:write | Mail domains, mailboxes, forwarding |
| dns:write | Verified zone records, mail DNS check and publish |
| backups:write | Run and restore backups |
| billing:read | Subscription and plan |
| notifications:write | Update your optional notification preferences |

Paths below are relative to /api/v1.

- Static site: POST /sites with {"name":"docs","runtime":"static"}. Upload files through the existing SFTP workflow, add and verify a hostname, then POST /sites/{id}/deploy and wait for the job.
- Domain: POST /sites/{site}/domains with {"hostname":"docs.example.com"}. Publish verification_token as TXT at _hostkit-challenge.docs.example.com, POST /domains/{id}/check and inspect GET /domains/{id}/dns-status.
- Database: POST /databases with name and engine. POST /database-users with name, matching engine and password. After both jobs succeed, POST /database-grants with database_id, user_id and the least privilege needed.
- Site operations: POST /sites/{id}/restart to restart existing containers. GET /sites/{id}/logs with tail, since, until, stream and grep. Read or update PHP settings and version at /sites/{id}/php. Manage variables using /sites/{id}/env. Secret values are write-only.
- Cron: GET /cron with read. With sites:write, POST /cron with schedule and command, POST /cron/{id}/run for an enabled job, and GET /cron/{id} to poll its latest result. MCP run and delete require confirmation.
- DNS: Use /dns/zones/{domain}/records for a verified zone. Apply instructions at the provider for manual zones.
- Mailbox: Provision a verified hostname via POST /mail-domains and check DNS via POST /mail-domains/{id}/dns. POST /mailboxes with mailcow_domain_id, local_part and password. Use /mail/aliases for forwarding and POST /mailboxes/{id}/reset-password to rotate a mailbox password. POST /mailboxes/{id}/webmail to open webmail. Roundcube returns a one-time token; Mailcow returns the SOGo login URL.
- Backups: POST /backups/runs and wait. GET /backups/assets and /backups/snapshots?target=local. POST /backups/restores with kind, resource_id, target, snapshot, explicit mode and confirm=true. Check the job before retrying.
`)
}
