package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type command struct {
	name, method, path, fields, options string
	destructive                         bool
}

var commands = []command{
	{"wordpress staging create", "POST", "/sites/{1}/wordpress/staging", "hostname", "basic-auth wait", true},
	{"wordpress staging push", "POST", "/sites/{1}/wordpress/staging/push", "scope name", "wait", true},
	{"wordpress staging delete", "POST", "/sites/{1}/wordpress/staging/delete", "", "wait", true},
	{"wordpress staging resume", "POST", "/sites/{1}/wordpress/staging/resume", "", "wait", true},
	{"wordpress staging status", "GET", "/sites/{1}/wordpress/staging", "", "", false},
	{"wordpress staging password", "POST", "/sites/{1}/wordpress/staging/password", "", "", true},
	{"billing invoices", "GET", "/billing/invoices", "", "offset", false},
	{"admin coupons list", "GET", "/admin/billing/coupons", "", "starting-after", false},
	{"admin coupons create", "POST", "/admin/billing/coupons", "duration", "name percent-off amount-off currency months max-redemptions expires-at plan-ids", false},
	{"admin coupons archive", "POST", "/admin/billing/coupons/archive", "id", "", true},
	{"login", "", "", "", "api-url key-stdin admin", false},
	{"whoami", "", "", "", "admin", false},
	{"tenants preview", "GET", "/admin/tenants/{1}/deletion", "", "", false},
	{"tenants delete", "POST", "/admin/tenants/{1}/deletion", "", "confirm purge-backups", false},
	{"notifications get", "GET", "/notifications/preferences", "", "", false},
	{"notifications set", "PATCH", "/notifications/preferences", "", "quota certificate", false},
	{"cron list", "GET", "/cron", "", "limit cursor", false},
	{"cron show", "GET", "/cron/{1}", "", "", false},
	{"cron create", "POST", "/cron", "schedule", "site timezone timeout-seconds enabled", false},
	{"cron update", "PATCH", "/cron/{1}", "", "schedule command-stdin site tenant-wide timezone timeout-seconds enabled", false},
	{"cron delete", "DELETE", "/cron/{1}", "", "", true},
	{"cron run", "POST", "/cron/{1}/run", "", "", false},
	{"sites list", "GET", "/sites", "", "limit cursor", false},
	{"sites create", "POST", "/sites", "name", "runtime", false},
	{"sites show", "GET", "/sites/{1}", "", "", false},
	{"sites delete", "DELETE", "/sites/{1}", "", "wait", true},
	{"deploy", "POST", "/sites/{1}/deploy", "", "git ref tar wait", false},
	{"logs", "GET", "/sites/{1}/logs", "", "f deployment tail stream since until grep", false},
	{"wordpress install", "POST", "/sites/{1}/wordpress", "title admin_user admin_email", "locale confirm-overwrite wait", true},
	{"wordpress versions", "GET", "/sites/{1}/wordpress-versions", "", "", false},
	{"wordpress status", "GET", "/sites/{1}/wordpress", "", "", false},
	{"wordpress update", "POST", "/sites/{1}/wordpress/update", "", "major plugins themes wait", true},
	{"wordpress resume", "POST", "/sites/{1}/wordpress-resume", "", "wait", true},
	{"wordpress password", "POST", "/sites/{1}/wordpress-password", "", "", true},
	{"php get", "GET", "/sites/{1}/php", "", "", false},
	{"php set", "PATCH", "/sites/{1}/php", "key=value ...", "wait", false},
	{"rollback", "POST", "/sites/{1}/rollback", "", "release wait", true},
	{"env set", "PATCH", "/sites/{1}/env/{2}", "", "public create wait", false},
	{"env unset", "DELETE", "/sites/{1}/env/{2}", "", "wait", true},
	{"env list", "GET", "/sites/{1}/env", "", "", false},
	{"db create", "POST", "/databases", "name", "engine wait", false},
	{"db list", "GET", "/databases", "", "limit cursor", false},
	{"db user", "POST", "/database-users", "name", "engine wait", false},
	{"db grant", "POST", "/database-grants", "database_id user_id", "privilege wait", false},
	{"mail domains", "GET", "/mail-domains", "", "limit cursor", false},
	{"mail domain", "POST", "/mail-domains", "domain_name", "wait", false},
	{"mail mailbox", "POST", "/mailboxes", "mailcow_domain_id local_part", "wait", false},
	{"mail webmail", "POST", "/mailboxes/{1}/webmail", "", "", false},
	{"mail alias", "POST", "/mail/aliases", "source destination", "wait", false},
	{"domains add", "POST", "/sites/{1}/domains", "hostname", "", false},
	{"domains verify", "POST", "/domains/{1}/check", "", "wait", false},
	{"backups run", "POST", "/backups/runs", "", "wait", false},
	{"backups list", "GET", "/backups/runs", "", "target limit cursor", false},
	{"backups restore", "POST", "/backups/restores", "kind resource_id target snapshot mode", "destination mailbox wait", true},
	{"jobs wait", "GET", "/jobs/{1}/wait", "", "timeout", false},
	{"api", "", "", "METHOD PATH", "data yes", false},
	{"completion", "", "", "bash|zsh", "", false},
}

var switches = []string{"basic-auth", "admin", "json", "yes", "wait", "f", "public", "create", "key-stdin", "purge-backups", "command-stdin", "tenant-wide", "confirm-overwrite", "major", "plugins", "themes"}
var fileRoute = regexp.MustCompile(`^/api/v1/sites/[1-9][0-9]{0,18}/files$`)
var resourceID = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
var envName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
var gitCommit = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)

func wordsContain(words, word string) bool { return slices.Contains(strings.Fields(words), word) }

func parse(args []string) (command, []string, map[string]string, error) {
	var positional []string
	options := map[string]string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			positional = append(positional, args[i+1:]...)
			i = len(args)
			continue
		case !strings.HasPrefix(arg, "-") || arg == "-":
			positional = append(positional, arg)
			continue
		case !strings.HasPrefix(arg, "--") && arg != "-f":
			return command{}, nil, nil, errors.New("unknown option")
		}
		name, value, provided := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if name == "api-key" {
			return command{}, nil, nil, errors.New("API keys must come from the environment or stdin")
		}
		boolean := slices.Contains(switches, name)
		known := boolean
		for _, cmd := range commands {
			known = known || wordsContain(cmd.options, name)
		}
		if !known {
			return command{}, nil, nil, errors.New("unknown option")
		}
		if _, exists := options[name]; exists {
			return command{}, nil, nil, errors.New("duplicate option")
		}
		if boolean {
			if provided {
				return command{}, nil, nil, errors.New("unexpected option value")
			}
			value = "true"
		} else if !provided {
			i++
			if i == len(args) || strings.HasPrefix(args[i], "--") {
				return command{}, nil, nil, errors.New("missing option value")
			}
			value = args[i]
		}
		options[name] = value
	}
	for _, cmd := range commands {
		prefix := strings.Fields(cmd.name)
		if len(positional) < len(prefix) || !slices.Equal(prefix, positional[:len(prefix)]) {
			continue
		}
		for option := range options {
			if option != "json" && !(option == "yes" && cmd.destructive) && !wordsContain(cmd.options, option) {
				return command{}, nil, nil, errors.New("option is not valid for this command")
			}
		}
		return cmd, positional[len(prefix):], options, nil
	}
	return command{}, nil, nil, errors.New("unknown command")
}

type operation struct {
	method, path, archive         string
	body                          []byte
	destructive, idempotent, wait bool
}

func genericOperation(args []string) (operation, error) {
	var op operation
	if len(args) != 2 {
		return op, errors.New("api requires METHOD and PATH")
	}
	op.method = strings.ToUpper(args[0])
	switch op.method {
	case "GET", "HEAD":
	case "POST", "PUT", "PATCH", "DELETE":
		op.destructive = true
	default:
		return op, errors.New("unsupported HTTP method")
	}
	path := args[1]
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return op, errors.New("invalid API path")
	}
	if path != "/llms.txt" && path != "/api/v1" && !strings.HasPrefix(path, "/api/v1/") {
		path = "/api/v1" + path
	}
	op.path = path
	endpoint, _, _ := strings.Cut(path, "?")
	op.idempotent = op.destructive && !fileRoute.MatchString(endpoint) &&
		!strings.HasSuffix(endpoint, "/wordpress-password") && !strings.HasSuffix(endpoint, "/wordpress/staging/password") &&
		!(op.method == "PUT" && strings.HasSuffix(endpoint, "/deploy-webhook"))
	return op, nil
}

func (c command) operation(args []string, options map[string]string, readInput func(bool) (string, error)) (operation, error) {
	if c.name == "api" {
		return genericOperation(args)
	}
	op := operation{method: c.method, path: c.path, destructive: c.destructive, wait: options["wait"] != "" || c.name == "jobs wait"}
	if c.name == "tenants delete" && len(args) == 0 {
		op.path = "/admin/tenants/deletion"
	}
	values := map[string]any{}
	numPath := 0
	for index, pattern := range []*regexp.Regexp{resourceID, envName} {
		placeholder := fmt.Sprintf("{%d}", index+1)
		if !strings.Contains(op.path, placeholder) {
			continue
		}
		numPath++
		if len(args) <= index || !pattern.MatchString(args[index]) {
			return op, errors.New("invalid or missing resource identifier")
		}
		op.path = strings.ReplaceAll(op.path, placeholder, args[index])
	}
	fields := strings.Fields(c.fields)
	if c.name == "php set" {
		if len(args) <= numPath {
			return op, errors.New("provide at least one PHP key=value")
		}
		fields = nil
	} else if len(args) != numPath+len(fields) {
		return op, errors.New("wrong number of arguments")
	}
	for i, field := range fields {
		values[field] = args[numPath+i]
	}
	for option, field := range map[string]string{"runtime": "runtime", "engine": "engine", "privilege": "privilege", "destination": "destination_id", "mailbox": "mailbox_id"} {
		if value, ok := options[option]; ok {
			values[field] = value
		}
	}
	query := url.Values{}
	for _, name := range []string{"limit", "cursor", "tail", "timeout"} {
		if value, ok := options[name]; ok {
			query.Set(name, value)
		}
	}
	switch c.name {
	case "wordpress staging create":
		values["basic_auth"] = options["basic-auth"] != ""
		values["confirm"] = true
	case "wordpress staging push", "wordpress staging delete", "wordpress staging resume", "wordpress staging password":
		values["confirm"] = true
	case "wordpress update":
		core := "minor"
		if options["major"] != "" {
			core = "major"
		}
		values["core"], values["confirm"] = core, true
		values["plugins"], values["themes"] = options["plugins"] != "", options["themes"] != ""
	case "wordpress install":
		if locale := options["locale"]; locale != "" {
			values["locale"] = locale
		}
		if options["confirm-overwrite"] != "" {
			values["confirm_overwrite"] = true
		}
	case "billing invoices", "admin coupons list":
		for _, name := range []string{"offset", "starting-after"} {
			if value := options[name]; value != "" {
				query.Set(strings.ReplaceAll(name, "-", "_"), value)
			}
		}
	case "admin coupons create":
		for _, name := range []string{"name", "currency"} {
			if value, ok := options[name]; ok {
				values[name] = value
			}
		}
		if value, ok := options["plan-ids"]; ok {
			values["plan_ids"] = strings.Split(value, ",")
		}
		if value, ok := options["percent-off"]; ok {
			n, err := strconv.ParseFloat(value, 64)
			if err != nil || !(n > 0 && n <= 100) {
				return op, errors.New("percent-off must be greater than 0 and at most 100")
			}
			values["percent_off"] = n
		}
		for _, name := range []string{"amount-off", "months", "max-redemptions", "expires-at"} {
			if value, ok := options[name]; ok {
				n, err := strconv.ParseInt(value, 10, 64)
				if err != nil || n < 1 {
					return op, fmt.Errorf("%s must be a positive integer", name)
				}
				values[strings.ReplaceAll(name, "-", "_")] = n
			}
		}
	case "tenants delete":
		if options["confirm"] == "" {
			return op, errors.New("provide the exact customer name with --confirm NAME")
		}
		values["name"], values["confirm"] = options["confirm"], true
		if options["purge-backups"] != "" {
			values["backups"] = "purge"
		}
	case "cron create", "cron update":
		if c.name == "cron create" || options["command-stdin"] != "" {
			text, err := readInput(false)
			if err != nil {
				return op, err
			}
			values["command"] = text
		}
		for _, name := range []string{"schedule", "timezone"} {
			if value, ok := options[name]; ok {
				values[name] = value
			}
		}
		if site, ok := options["site"]; ok {
			if !resourceID.MatchString(site) || options["tenant-wide"] != "" {
				return op, errors.New("provide a valid site ID or --tenant-wide")
			}
			values["site_id"] = site
		}
		if options["tenant-wide"] != "" {
			values["tenant_wide"] = true
		}
		if timeout, ok := options["timeout-seconds"]; ok {
			seconds, err := strconv.Atoi(timeout)
			if err != nil || seconds < 1 || seconds > 3600 {
				return op, errors.New("timeout must be 1 to 3600 seconds")
			}
			values["timeout_seconds"] = seconds
		}
		if enabled, ok := options["enabled"]; ok {
			if enabled != "true" && enabled != "false" {
				return op, errors.New("enabled must be true or false")
			}
			values["enabled"] = enabled == "true"
		}
		if len(values) == 0 {
			return op, errors.New("provide a cron setting to update")
		}
	case "deploy":
		git, ref, archive := options["git"], options["ref"], options["tar"]
		if (git != "") != (ref != "") || git != "" && archive != "" {
			return op, errors.New("use --git and --ref together, or --tar alone")
		}
		if git != "" {
			if !strings.HasPrefix(ref, "refs/") && !gitCommit.MatchString(ref) {
				ref = "refs/heads/" + ref
			}
			op.path = strings.TrimSuffix(op.path, "/deploy") + "/deployments"
			values["source"] = map[string]string{"type": "git", "url": git, "ref": ref}
		}
		if archive != "" {
			op.method = "PUT"
			op.path = strings.TrimSuffix(op.path, "/deploy") + "/deployments"
			op.archive = archive
		}
	case "php set":
		settings := map[string]any{}
		for _, pair := range args[numPath:] {
			key, value, ok := strings.Cut(pair, "=")
			if !ok || key == "" {
				return op, errors.New("expected a PHP key=value pair")
			}
			if key == "runtime_version" {
				if values[key] != nil || value == "" {
					return op, errors.New("provide one PHP runtime_version")
				}
				values[key] = value
				continue
			}
			if _, exists := settings[key]; exists {
				return op, errors.New("duplicate PHP setting")
			}
			settings[key] = value
			if value == "" && key != "extensions" {
				settings[key] = nil
			}
		}
		if len(settings) > 0 {
			values["settings"] = settings
		}
	case "logs":
		if deployment := options["deployment"]; deployment != "" {
			if !resourceID.MatchString(deployment) {
				return op, errors.New("deployment logs require a numeric ID")
			}
			for _, name := range []string{"tail", "stream", "since", "until", "grep"} {
				if _, ok := options[name]; ok {
					return op, errors.New("site log filters cannot be used with --deployment")
				}
			}
			op.path = strings.TrimSuffix(op.path, "/logs") + "/deployments/" + deployment + "/logs"
		}
		for _, name := range []string{"stream", "since", "until", "grep"} {
			value, present := options[name]
			if !present {
				continue
			}
			if name == "since" || name == "until" {
				if duration, err := time.ParseDuration(value); err == nil && duration > 0 {
					value = time.Now().UTC().Add(-duration).Format(time.RFC3339)
				}
			}
			query.Set(name, value)
		}
	case "notifications set":
		for _, name := range []string{"quota", "certificate"} {
			if value, ok := options[name]; ok {
				if value != "true" && value != "false" {
					return op, fmt.Errorf("--%s must be true or false", name)
				}
				values[name] = value == "true"
			}
		}
		if len(values) == 0 {
			return op, errors.New("provide --quota or --certificate")
		}
	case "rollback":
		if release, ok := options["release"]; ok {
			id, err := strconv.ParseInt(release, 10, 64)
			if err != nil || id <= 0 {
				return op, errors.New("release must be a positive integer")
			}
			values["release"] = id
		}
	case "env set":
		value, err := readInput(true)
		if err != nil {
			return op, err
		}
		values["value"], values["secret"] = value, options["public"] == ""
		if options["create"] != "" {
			op.method = "POST"
			op.path = strings.TrimSuffix(op.path, "/"+args[1])
			values["name"] = args[1]
		}
	case "db user", "mail mailbox":
		password, err := readInput(false)
		if err != nil {
			return op, err
		}
		values["password"] = password
	case "backups list":
		if target := options["target"]; target != "" {
			op.path = "/backups/snapshots"
			query.Set("target", target)
		}
	}
	if op.destructive && c.name != "rollback" && !strings.HasPrefix(c.name, "wordpress ") {
		query.Set("confirm", "true")
	}
	if options["wait"] != "" {
		query.Set("wait", "60s")
	}
	if len(query) > 0 {
		op.path += "?" + query.Encode()
	}
	op.path = "/api/v1" + op.path
	op.idempotent = op.method != "GET" && c.name != "tenants delete" && c.name != "wordpress password" && c.name != "wordpress staging password"
	if len(values) > 0 {
		op.body, _ = json.Marshal(values)
	}
	return op, nil
}
