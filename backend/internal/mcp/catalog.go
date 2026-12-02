package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type schema struct {
	AnyOf       []*schema          `json:"anyOf,omitempty"`
	Type        string             `json:"type,omitempty"`
	Properties  map[string]*schema `json:"properties,omitempty"`
	Required    []string           `json:"required,omitempty"`
	Additional  *bool              `json:"additionalProperties,omitempty"`
	Items       *schema            `json:"items,omitempty"`
	Pattern     string             `json:"pattern,omitempty"`
	Format      string             `json:"format,omitempty"`
	WriteOnly   bool               `json:"writeOnly,omitempty"`
	Description string             `json:"description,omitempty"`
	Enum        []any              `json:"enum,omitempty"`
	Const       any                `json:"const,omitempty"`
	Minimum     *int64             `json:"minimum,omitempty"`
	Maximum     *int64             `json:"maximum,omitempty"`
	Default     any                `json:"default,omitempty"`
}

type parameter struct {
	Name        string
	In          string
	Required    bool
	Schema      *schema
	Description string
}
type operation struct {
	ID             string `json:"operationId"`
	Description    string
	Scope          string `json:"x-required-scope"`
	Excluded       string `json:"x-mcp-excluded"`
	Async          bool   `json:"x-async"`
	Destructive    bool   `json:"x-mcp-destructive"`
	APIDestructive bool   `json:"x-destructive"`
	Parameters     []parameter
	RequestBody    struct {
		Content map[string]struct{ Schema *schema }
	}
}

type Tool struct {
	Name                                            string          `json:"name"`
	Description                                     string          `json:"description"`
	InputSchema                                     *schema         `json:"inputSchema"`
	Annotations                                     map[string]bool `json:"annotations"`
	method, path, scope                             string
	parameters                                      []parameter
	async, destructive, apiDestructive, idempotency bool

	bodyConfirm bool
}

type Catalog struct {
	Tools    []Tool
	Excluded map[string]string
	Document json.RawMessage
}

var toolNames = map[string]string{
	"get_sites_id_wordpress_staging":                 "get_wordpress_staging",
	"post_sites_id_wordpress_staging":                "create_wordpress_staging",
	"post_sites_id_wordpress_staging_push":           "push_wordpress_staging",
	"post_sites_id_wordpress_staging_delete":         "delete_wordpress_staging",
	"post_sites_id_wordpress_staging_resume":         "resume_wordpress_staging",
	"get_billing_invoices":                           "list_invoices",
	"get_admin_billing_coupons":                      "list_coupons",
	"post_admin_billing_coupons":                     "create_coupon",
	"post_admin_billing_coupons_archive":             "archive_coupon",
	"get_admin_billing_promotion_codes":              "list_promotion_codes",
	"post_admin_billing_promotion_codes":             "create_promotion_code",
	"post_admin_billing_promotion_codes_archive":     "archive_promotion_code",
	"get_admin_billing_invoices":                     "list_admin_invoices",
	"get_admin_tenants_tenant_billing_invoices":      "list_tenant_invoices",
	"post_admin_tenants_tenant_billing_apply_coupon": "apply_subscription_coupon",

	"get_notifications_preferences":        "get_notification_preferences",
	"patch_notifications_preferences":      "update_notification_preferences",
	"get_sites":                            "list_sites",
	"post_sites":                           "create_site",
	"get_sites_id":                         "get_site",
	"delete_sites_id":                      "delete_site",
	"patch_sites_id":                       "update_site",
	"post_sites_id_deploy":                 "deploy_site",
	"post_sites_id_deployments":            "deploy_site_from_git",
	"post_sites_id_deployments_dep_cancel": "cancel_deployment",
	"get_sites_id_deployments_dep_logs":    "get_deployment_logs",
	"get_sites_id_deployments":             "list_deployments",
	"get_sites_id_deployments_dep":         "get_deployment",
	"get_cron":                             "list_cron_jobs",
	"get_cron_id":                          "get_cron_job",
	"post_cron":                            "create_cron_job",
	"patch_cron_id":                        "update_cron_job",
	"delete_cron_id":                       "delete_cron_job",
	"post_cron_id_run":                     "run_cron_job",
	"get_sites_id_wordpress_versions":      "get_wordpress_versions",
	"get_sites_id_wordpress":               "get_wordpress_status",
	"post_sites_id_wordpress_update":       "update_wordpress",
	"post_sites_id_wordpress_resume":       "resume_wordpress_install",
	"post_sites_id_wordpress":              "install_wordpress",
	"get_sites_id_php":                     "get_site_php",
	"patch_sites_id_php":                   "set_site_php",
	"get_sites_id_logs":                    "get_site_logs",
	"get_sites_id_releases":                "list_releases",
	"post_sites_id_rollback":               "rollback_site",
	"get_sites_id_env":                     "list_site_environment",
	"post_sites_id_env":                    "create_site_environment_variable",
	"patch_sites_id_env_name":              "update_site_environment_variable",
	"delete_sites_id_env_name":             "delete_site_environment_variable",
	"get_sites_site_domains":               "list_site_domains",
	"post_sites_site_domains":              "add_site_domain",
	"post_domains_id_check":                "verify_site_domain",
	"get_databases":                        "list_databases",
	"post_databases":                       "create_database",
	"delete_databases_id":                  "drop_database",
	"post_database_users":                  "create_database_user",
	"post_database_grants":                 "grant_database_access",
	"delete_database_grants_id":            "revoke_database_access",
	"post_mailboxes":                       "create_mailbox",
	"post_mailboxes_id_reset_password":     "reset_mailbox_password",
	"post_mail_aliases":                    "create_mail_alias",
	"post_backups_restores":                "restore_backup",
	"post_backups_runs":                    "run_backup",
	"get_backups_snapshots":                "list_backup_snapshots",
	"get_jobs_id_wait":                     "wait_for_job",
	"get_jobs_id":                          "get_job",
}

func ParseCatalog(document []byte) (*Catalog, error) {
	var doc struct {
		Paths map[string]map[string]operation
	}
	if json.Unmarshal(document, &doc) != nil || len(doc.Paths) == 0 {
		return nil, errors.New("invalid API discovery document")
	}
	catalog := &Catalog{Document: document, Excluded: make(map[string]string)}
	names := map[string]bool{}
	for path, methods := range doc.Paths {
		for verb, op := range methods {
			method := strings.ToUpper(verb)
			if method != http.MethodGet && method != http.MethodPost && method != http.MethodPut && method != http.MethodPatch && method != http.MethodDelete {
				return nil, errors.New("unsupported API operation")
			}
			if op.Excluded != "" {
				catalog.Excluded[method+" "+path] = op.Excluded
				continue
			}
			name := toolNames[op.ID]
			if name == "" {
				name = op.ID
			}
			if !toolNamePattern.MatchString(name) || names[name] || op.Scope == "" || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\%") || strings.HasPrefix(path, "//") {
				return nil, errors.New("invalid or duplicate API tool operation")
			}
			names[name] = true
			properties := make(map[string]*schema)
			strict := false
			input := &schema{Type: "object", Properties: properties, Additional: &strict}
			tool := Tool{Name: name, Description: op.Description, InputSchema: input, method: method, path: path, scope: op.Scope, async: op.Async, destructive: op.Destructive || op.APIDestructive, apiDestructive: op.APIDestructive,
				Annotations: map[string]bool{"readOnlyHint": method == http.MethodGet, "destructiveHint": op.Destructive || op.APIDestructive}}
			tool.Description += " Requires " + op.Scope + ". Uses API rate limit."
			if method != http.MethodGet {
				tool.Description += " May consume account quota."
			}
			if tool.async {
				tool.Description += " May queue background work."
			}
			if body := op.RequestBody.Content["application/json"].Schema; body != nil {
				for field, property := range body.Properties {
					properties[field] = property
				}
				input.Required = append(input.Required, body.Required...)
				tool.bodyConfirm = slices.Contains(body.Required, "confirm")
			} else if len(op.RequestBody.Content) > 0 {
				return nil, errors.New("API operation requires an explicit MCP exclusion")
			}
			for _, p := range op.Parameters {
				if p.In == "header" {
					tool.idempotency = tool.idempotency || p.Name == "Idempotency-Key"
					continue
				}
				if p.Name == "wait" || p.Name == "confirm" {
					continue
				}
				if p.Schema == nil || properties[p.Name] != nil || (p.In != "path" && p.In != "query") {
					return nil, errors.New("invalid API tool parameter")
				}
				p.Schema.Description = p.Description
				properties[p.Name] = p.Schema
				tool.parameters = append(tool.parameters, p)
				if p.Required {
					input.Required = append(input.Required, p.Name)
				}
			}
			if tool.destructive && !tool.bodyConfirm {
				properties["confirm"] = &schema{Type: "boolean", Const: true, Description: "Confirm after reviewing the effect of this operation."}
				input.Required = append(input.Required, "confirm")
			}
			if op.Async {
				minimum, maximum := int64(0), int64(60)
				properties["wait_seconds"] = &schema{Type: "integer", Minimum: &minimum, Maximum: &maximum, Default: 20, Description: "Seconds to wait for the job. Use 0 to return immediately."}
			}
			catalog.Tools = append(catalog.Tools, tool)
		}
	}
	sort.Slice(catalog.Tools, func(i, j int) bool { return catalog.Tools[i].Name < catalog.Tools[j].Name })
	return catalog, nil
}

var toolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9_.@-]+$`)

func (s *schema) valid(value any) bool {
	if s.Const != nil && !reflect.DeepEqual(s.Const, value) {
		return false
	}
	if len(s.Enum) > 0 {
		match := false
		for _, option := range s.Enum {
			if reflect.DeepEqual(option, value) {
				match = true
			}
		}
		if !match {
			return false
		}
	}
	if len(s.AnyOf) > 0 {
		for _, branch := range s.AnyOf {
			if branch.valid(value) {
				return true
			}
		}
		return false
	}
	switch s.Type {
	case "null":
		return value == nil
	case "object":
		fields, ok := value.(map[string]any)
		if !ok {
			return false
		}
		for _, name := range s.Required {
			if _, ok := fields[name]; !ok {
				return false
			}
		}
		for name, value := range fields {
			if property := s.Properties[name]; property != nil {
				if !property.valid(value) {
					return false
				}
			} else if s.Additional != nil && !*s.Additional {
				return false
			}
		}
	case "array":
		list, ok := value.([]any)
		if !ok || s.Items == nil {
			return false
		}
		for _, item := range list {
			if !s.Items.valid(item) {
				return false
			}
		}
	case "string":
		str, ok := value.(string)
		if !ok {
			return false
		}
		if s.Pattern != "" {
			matched, err := regexp.MatchString(s.Pattern, str)
			return err == nil && matched
		}
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "number":
		number, ok := value.(json.Number)
		if !ok {
			return false
		}
		_, err := number.Float64()
		return err == nil
	case "integer":
		number, ok := value.(json.Number)
		if !ok {
			return false
		}
		integer, err := number.Int64()
		return err == nil && (s.Minimum == nil || integer >= *s.Minimum) && (s.Maximum == nil || integer <= *s.Maximum)
	default:
		return false
	}
	return true
}

func (t Tool) request(arguments json.RawMessage) (string, []byte, string) {
	args := make(map[string]any)
	if len(arguments) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(arguments))
		decoder.UseNumber()
		if decoder.Decode(&args) != nil || args == nil {
			return "", nil, "invalid_arguments"
		}
	}
	if t.destructive && args["confirm"] != true {
		return "", nil, "confirmation_required"
	}
	if !t.InputSchema.valid(args) {
		return "", nil, "invalid_arguments"
	}
	path := t.path
	query := make(url.Values)
	for _, p := range t.parameters {
		value, ok := args[p.Name]
		if !ok {
			continue
		}
		switch p.In {
		case "path":
			segment := fmt.Sprint(value)
			if !segmentPattern.MatchString(segment) || segment == "." || segment == ".." {
				return "", nil, "invalid_arguments"
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", segment)
		case "query":
			query.Set(p.Name, fmt.Sprint(value))
		}
		delete(args, p.Name)
	}
	if strings.ContainsAny(path, "{}") {
		return "", nil, "invalid_arguments"
	}
	if t.async {
		wait := 20
		if n, ok := args["wait_seconds"].(json.Number); ok {
			wait, _ = strconv.Atoi(string(n))
		}
		if wait > 0 {
			query.Set("wait", strconv.Itoa(wait)+"s")
		}
		delete(args, "wait_seconds")
	}
	if t.destructive {
		if t.apiDestructive && !t.bodyConfirm {
			query.Set("confirm", "true")
		}
		if !t.bodyConfirm {
			delete(args, "confirm")
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var body []byte
	if len(args) > 0 {
		body, _ = json.Marshal(args)
	}
	return "/api/v1" + path, body, ""
}

// Operation identifies the API route used by the tool.
func (t Tool) Operation() string { return t.method + " " + t.path }
