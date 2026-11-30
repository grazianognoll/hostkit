package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

type Executor struct {
	registry    Registry
	clientsRoot string
	mailcow     *mailcow.Client
}

func NewExecutor(registry Registry, clientsRoot string, mc *mailcow.Client) *Executor {
	return &Executor{
		registry:    registry,
		clientsRoot: clientsRoot,
		mailcow:     mc,
	}
}

var tenantLinuxUserPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_-]*$`)

func validateLinuxUser(user string) error {
	if user == "" {
		return fmt.Errorf("tenant_linux_user is required")
	}
	if !tenantLinuxUserPattern.MatchString(user) {
		return fmt.Errorf("tenant_linux_user contains invalid characters")
	}
	return nil
}

func (e *Executor) Execute(action string, payload json.RawMessage) (string, error) {
	if !e.registry.IsAllowed(action) {
		return "", fmt.Errorf("action not allowed: %s", action)
	}
	switch action {
	case ActionRotateSFTPPassword:
		return e.rotateSFTPPassword(payload)
	case ActionSetSFTPPasswordAuth:
		return e.setSFTPPasswordAuth(payload)
	case ActionSyncAuthorizedKeys:
		return e.syncAuthorizedKeys(payload)
	case ActionUpdateDomainRouting:
		return e.updateDomainRouting(payload)
	case ActionDeployTenantStack:
		return e.deployTenantStack(payload)
	case ActionCreateLinuxUser:
		return e.createLinuxUser(payload)
	case ActionScaffoldTenantFiles:
		return e.scaffoldTenantFiles(payload)
	case ActionCollectResourceUsage:
		return e.collectResourceUsage(payload)
	case ActionSetContainerLimits:
		return e.setContainerLimits(payload)
	case ActionCollectAccessStats:
		return e.collectAccessStats(payload)
	case ActionMysqlCreateDatabase:
		return e.mysqlCreateDatabase(payload)
	case ActionMysqlDropDatabase:
		return e.mysqlDropDatabase(payload)
	case ActionMysqlCreateUser:
		return e.mysqlCreateUser(payload)
	case ActionMysqlDropUser:
		return e.mysqlDropUser(payload)
	case ActionMysqlGrant:
		return e.mysqlGrant(payload)
	case ActionMysqlRevoke:
		return e.mysqlRevoke(payload)
	case ActionMailcowAddDomain:
		return e.mailcowAddDomain(payload)
	case ActionMailcowDeleteDomain:
		return e.mailcowDeleteDomain(payload)
	case ActionMailcowAddMailbox:
		return e.mailcowAddMailbox(payload)
	case ActionMailcowEditMailbox:
		return e.mailcowEditMailbox(payload)
	case ActionMailcowDeleteMailbox:
		return e.mailcowDeleteMailbox(payload)
	case ActionMailcowSyncAliases:
		return e.mailcowSyncAliases(payload)
	default:
		return "action accepted (stubbed)", nil
	}
}

func (e *Executor) rotateSFTPPassword(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser string `json:"tenant_linux_user"`
		PasswordHash    string `json:"password_hash"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	if req.PasswordHash == "" {
		return "", fmt.Errorf("password_hash is required")
	}
	if err := ensureClientDir(e.clientsRoot, req.TenantLinuxUser); err != nil {
		return "", err
	}
	path := filepath.Join(e.clientsRoot, req.TenantLinuxUser, ".hostkit", "sftp_password_hash")
	if err := os.WriteFile(path, []byte(req.PasswordHash+"\n"), 0o600); err != nil {
		return "", err
	}
	return "password hash updated", nil
}

func (e *Executor) setSFTPPasswordAuth(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser     string `json:"tenant_linux_user"`
		PasswordAuthEnabled bool   `json:"password_auth_enabled"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	if err := ensureClientDir(e.clientsRoot, req.TenantLinuxUser); err != nil {
		return "", err
	}
	state := "disabled"
	if req.PasswordAuthEnabled {
		state = "enabled"
	}
	record := map[string]any{
		"password_auth_enabled": req.PasswordAuthEnabled,
		"updated_at":            time.Now().UTC().Format(time.RFC3339),
	}
	body, _ := json.Marshal(record)
	path := filepath.Join(e.clientsRoot, req.TenantLinuxUser, ".hostkit", "sftp_auth.json")
	if err := os.WriteFile(path, append(body, '\n'), 0o600); err != nil {
		return "", err
	}
	return "password auth " + state, nil
}

func (e *Executor) syncAuthorizedKeys(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser string   `json:"tenant_linux_user"`
		Keys            []string `json:"keys"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	if err := ensureClientDir(e.clientsRoot, req.TenantLinuxUser); err != nil {
		return "", err
	}
	path := filepath.Join(e.clientsRoot, req.TenantLinuxUser, "public", ".ssh", "authorized_keys")
	content := strings.TrimSpace(strings.Join(req.Keys, "\n"))
	if content != "" {
		content += "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return "", err
	}
	return fmt.Sprintf("authorized_keys synced (%d keys)", len(req.Keys)), nil
}

func (e *Executor) updateDomainRouting(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser string   `json:"tenant_linux_user"`
		Domains         []string `json:"domains"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	composePath := filepath.Join(e.clientsRoot, req.TenantLinuxUser, "compose.yml")
	backupPath := composePath + ".bak"
	original, err := os.ReadFile(composePath)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if len(original) == 0 {
		original = []byte(defaultComposeTemplate())
	}
	updated, err := renderComposeWithDomains(string(original), req.Domains)
	if err != nil {
		return "", err
	}
	if err := ensureClientDir(e.clientsRoot, req.TenantLinuxUser); err != nil {
		return "", err
	}
	if err := os.WriteFile(backupPath, original, 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(composePath, []byte(updated), 0o600); err != nil {
		_ = os.WriteFile(composePath, original, 0o600)
		return "", err
	}
	return fmt.Sprintf("routing updated for %d domains", len(req.Domains)), nil
}

func (e *Executor) deployTenantStack(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser string `json:"tenant_linux_user"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	if err := ensureClientDir(e.clientsRoot, req.TenantLinuxUser); err != nil {
		return "", err
	}

	tenantDir := filepath.Join(e.clientsRoot, req.TenantLinuxUser)
	composePath := filepath.Join(tenantDir, "compose.yml")
	hostkitDir := filepath.Join(tenantDir, ".hostkit")
	logPath := filepath.Join(hostkitDir, "deploy.log")
	statusPath := filepath.Join(hostkitDir, "stack_status")

	// Verify compose.yml exists
	if _, err := os.Stat(composePath); err != nil {
		return "", fmt.Errorf("compose.yml not found at %s — run scaffold_tenant_files first", composePath)
	}

	// Log deploy start
	now := time.Now().UTC().Format(time.RFC3339)
	appendLog(logPath, fmt.Sprintf("%s deploy started\n", now))
	writeStatus(statusPath, "deploying", now)

	// Run docker compose up -d
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, "docker", "compose", "up", "-d", "--remove-orphans")
	cmd.Dir = tenantDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()

	// Log result regardless of outcome
	if err != nil {
		appendLog(logPath, fmt.Sprintf("%s deploy failed: %s\nstderr: %s\n", time.Now().UTC().Format(time.RFC3339), err, stderr.String()))
		writeStatus(statusPath, "failed", time.Now().UTC().Format(time.RFC3339))
		return "", fmt.Errorf("docker compose up failed: %s — %s", err, stderr.String())
	}

	appendLog(logPath, fmt.Sprintf("%s deploy succeeded\n%s\n", time.Now().UTC().Format(time.RFC3339), stdout.String()))
	writeStatus(statusPath, "deployed", time.Now().UTC().Format(time.RFC3339))

	// Verify containers are running
	psCmd := exec.CommandContext(ctx, "docker", "compose", "ps", "--format", "json")
	psCmd.Dir = tenantDir
	psOut, psErr := psCmd.Output()
	if psErr != nil {
		return fmt.Sprintf("deployed but could not verify: %v", psErr), nil
	}

	return fmt.Sprintf("stack deployed for %s\n%s", req.TenantLinuxUser, string(psOut)), nil
}

func appendLog(path, line string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}

func writeStatus(path, status, timestamp string) {
	content := fmt.Sprintf("status=%s\nupdated_at=%s\n", status, timestamp)
	_ = os.WriteFile(path, []byte(content), 0o600)
}

func renderComposeWithDomains(compose string, domains []string) (string, error) {
	unique := make(map[string]struct{}, len(domains))
	for _, domain := range domains {
		if err := validateHostname(domain); err != nil {
			return "", err
		}
		unique[domain] = struct{}{}
	}
	rules := make([]string, 0, len(unique))
	for host := range unique {
		rules = append(rules, fmt.Sprintf("Host(`%s`)", host))
	}
	sort.Strings(rules)
	return renderComposeExtension(compose, "x-hostkit-domains", map[string][]string{"rules": rules})
}

func renderComposeExtension(compose, key string, value any) (string, error) {
	decoder := yaml.NewDecoder(strings.NewReader(compose))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return "", fmt.Errorf("decode compose: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return "", fmt.Errorf("compose must contain a top-level mapping")
	}
	if err := decoder.Decode(&yaml.Node{}); err != io.EOF {
		return "", fmt.Errorf("compose must contain a single YAML document")
	}

	root := document.Content[0]
	var replacement yaml.Node
	if err := replacement.Encode(value); err != nil {
		return "", err
	}
	found := false
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value != key {
			continue
		}
		if found {
			return "", fmt.Errorf("duplicate compose key %q", key)
		}
		existing := root.Content[i+1]
		replacement.Anchor = existing.Anchor
		replacement.HeadComment = existing.HeadComment
		replacement.LineComment = existing.LineComment
		replacement.FootComment = existing.FootComment
		*existing = replacement
		found = true
	}
	if !found {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &replacement)
	}

	var result bytes.Buffer
	encoder := yaml.NewEncoder(&result)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return "", err
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	return result.String(), nil
}

func defaultComposeTemplate() string {
	return "services:\n  web:\n    image: nginx:alpine\n"
}

func (e *Executor) createLinuxUser(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser string `json:"tenant_linux_user"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	if err := ensureClientDir(e.clientsRoot, req.TenantLinuxUser); err != nil {
		return "", err
	}
	marker := filepath.Join(e.clientsRoot, req.TenantLinuxUser, ".hostkit", "user_created")
	content := fmt.Sprintf("created_at=%s\nlinux_user=%s\n", time.Now().UTC().Format(time.RFC3339), req.TenantLinuxUser)
	if err := os.WriteFile(marker, []byte(content), 0o600); err != nil {
		return "", err
	}
	return fmt.Sprintf("linux user directory created for %s", req.TenantLinuxUser), nil
}

func (e *Executor) scaffoldTenantFiles(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser string `json:"tenant_linux_user"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	if err := ensureClientDir(e.clientsRoot, req.TenantLinuxUser); err != nil {
		return "", err
	}
	base := filepath.Join(e.clientsRoot, req.TenantLinuxUser)

	// Ensure nginx directory
	nginxDir := filepath.Join(base, "nginx")
	if err := os.MkdirAll(nginxDir, 0o700); err != nil {
		return "", err
	}

	// compose.yml
	composePath := filepath.Join(base, "compose.yml")
	if _, err := os.Stat(composePath); os.IsNotExist(err) {
		if err := os.WriteFile(composePath, []byte(defaultComposeTemplate()), 0o600); err != nil {
			return "", err
		}
	}

	// nginx/default.conf
	nginxConf := filepath.Join(nginxDir, "default.conf")
	if _, err := os.Stat(nginxConf); os.IsNotExist(err) {
		conf := "server {\n    listen 80;\n    server_name _;\n    root /var/www/html;\n    index index.html;\n}\n"
		if err := os.WriteFile(nginxConf, []byte(conf), 0o600); err != nil {
			return "", err
		}
	}

	// public/www/index.html
	wwwDir := filepath.Join(base, "public", "www")
	if err := os.MkdirAll(wwwDir, 0o700); err != nil {
		return "", err
	}
	indexPath := filepath.Join(wwwDir, "index.html")
	if _, err := os.Stat(indexPath); os.IsNotExist(err) {
		html := "<!DOCTYPE html>\n<html><head><title>Welcome</title></head>\n<body><h1>Site is ready</h1></body></html>\n"
		if err := os.WriteFile(indexPath, []byte(html), 0o600); err != nil {
			return "", err
		}
	}

	// .ssh/authorized_keys
	sshDir := filepath.Join(base, "public", ".ssh")
	authKeysPath := filepath.Join(sshDir, "authorized_keys")
	if _, err := os.Stat(authKeysPath); os.IsNotExist(err) {
		if err := os.WriteFile(authKeysPath, []byte(""), 0o600); err != nil {
			return "", err
		}
	}

	return fmt.Sprintf("tenant files scaffolded for %s", req.TenantLinuxUser), nil
}

// --- Mailcow actions ---

func (e *Executor) requireMailcow() error {
	if e.mailcow == nil {
		return fmt.Errorf("mailcow integration not configured (MAILCOW_API_URL / MAILCOW_API_KEY not set)")
	}
	return nil
}

func (e *Executor) mailcowAddDomain(payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		Domain       string `json:"domain"`
		MaxMailboxes int    `json:"max_mailboxes"`
		MaxAliases   int    `json:"max_aliases"`
		QuotaMB      int    `json:"quota_mb"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateHostname(req.Domain); err != nil {
		return "", err
	}
	if req.MaxMailboxes <= 0 {
		req.MaxMailboxes = 10
	}
	if req.MaxAliases <= 0 {
		req.MaxAliases = 50
	}
	if req.QuotaMB <= 0 {
		req.QuotaMB = 1024
	}
	err := e.mailcow.AddDomain(context.Background(), mailcow.AddDomainRequest{
		Domain:       req.Domain,
		MaxMailboxes: req.MaxMailboxes,
		MaxAliases:   req.MaxAliases,
		DefQuota:     256,
		MaxQuota:     req.QuotaMB,
		Active:       1,
	})
	if err != nil {
		return "", fmt.Errorf("mailcow add domain: %w", err)
	}
	return fmt.Sprintf("mailcow domain %s added", req.Domain), nil
}

func (e *Executor) mailcowDeleteDomain(payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		Domain string `json:"domain"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateHostname(req.Domain); err != nil {
		return "", err
	}
	if err := e.mailcow.DeleteDomain(context.Background(), req.Domain); err != nil {
		return "", fmt.Errorf("mailcow delete domain: %w", err)
	}
	return fmt.Sprintf("mailcow domain %s deleted", req.Domain), nil
}

func (e *Executor) mailcowAddMailbox(payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		LocalPart string `json:"local_part"`
		Domain    string `json:"domain"`
		Name      string `json:"name"`
		Password  string `json:"password"`
		QuotaMB   int    `json:"quota_mb"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateHostname(req.Domain); err != nil {
		return "", err
	}
	if req.LocalPart == "" || strings.ContainsAny(req.LocalPart, "@\r\n") || req.Password == "" {
		return "", fmt.Errorf("valid local_part and password are required")
	}
	if req.QuotaMB <= 0 {
		req.QuotaMB = 256
	}
	err := e.mailcow.AddMailbox(context.Background(), mailcow.AddMailboxRequest{
		LocalPart: req.LocalPart,
		Domain:    req.Domain,
		Name:      req.Name,
		Password:  req.Password,
		Quota:     req.QuotaMB,
		Active:    1,
	})
	if err != nil {
		return "", fmt.Errorf("mailcow add mailbox: %w", err)
	}
	return fmt.Sprintf("mailcow mailbox %s@%s created", req.LocalPart, req.Domain), nil
}

func (e *Executor) mailcowEditMailbox(payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		Mailbox string `json:"mailbox"` // full address
		Name    string `json:"name"`
		QuotaMB *int   `json:"quota_mb"`
		Active  *bool  `json:"active"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateMailHostname(req.Mailbox); err != nil {
		return "", err
	}
	attr := map[string]interface{}{}
	if req.Name != "" {
		attr["name"] = req.Name
	}
	if req.QuotaMB != nil {
		attr["quota"] = *req.QuotaMB
	}
	if req.Active != nil {
		if *req.Active {
			attr["active"] = 1
		} else {
			attr["active"] = 0
		}
	}
	if len(attr) == 0 {
		return "no changes", nil
	}
	err := e.mailcow.EditMailbox(context.Background(), mailcow.EditMailboxRequest{
		Items: []string{req.Mailbox},
		Attr:  attr,
	})
	if err != nil {
		return "", fmt.Errorf("mailcow edit mailbox: %w", err)
	}
	return fmt.Sprintf("mailcow mailbox %s updated", req.Mailbox), nil
}

func (e *Executor) mailcowDeleteMailbox(payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		Mailbox string `json:"mailbox"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateMailHostname(req.Mailbox); err != nil {
		return "", err
	}
	if err := e.mailcow.DeleteMailbox(context.Background(), req.Mailbox); err != nil {
		return "", fmt.Errorf("mailcow delete mailbox: %w", err)
	}
	return fmt.Sprintf("mailcow mailbox %s deleted", req.Mailbox), nil
}

func (e *Executor) mailcowSyncAliases(payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		Domain  string `json:"domain"`
		Aliases []struct {
			Source      string `json:"source"`
			Destination string `json:"destination"`
			Active      bool   `json:"active"`
		} `json:"aliases"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	// Older API jobs use this sentinel when there are no Mailcow domains.
	if req.Domain == "none" && len(req.Aliases) == 0 {
		return "no aliases to sync", nil
	}
	if err := validateHostname(req.Domain); err != nil {
		return "", err
	}

	// Build desired state map: source -> {destination, active}
	type desiredAlias struct {
		destination string
		active      bool
	}
	desired := map[string]desiredAlias{}
	for _, a := range req.Aliases {
		if err := validateMailHostname(a.Source); err != nil {
			return "", err
		}
		for _, destination := range strings.Split(a.Destination, ",") {
			if err := validateMailHostname(destination); err != nil {
				return "", err
			}
		}
		desired[strings.ToLower(a.Source)] = desiredAlias{
			destination: a.Destination,
			active:      a.Active,
		}
	}

	// Fetch current aliases from mailcow
	current, err := e.mailcow.GetAliases(context.Background(), req.Domain)
	if err != nil {
		return "", fmt.Errorf("mailcow get aliases: %w", err)
	}

	// Build current state map: source -> mailcow alias
	currentMap := map[string]mailcow.Alias{}
	for _, a := range current {
		currentMap[strings.ToLower(a.Address)] = a
	}

	var added, updated, deleted int
	var errs []string

	// Add or update aliases (best-effort: continue on individual failures)
	for source, d := range desired {
		activeInt := 0
		if d.active {
			activeInt = 1
		}
		if existing, ok := currentMap[source]; ok {
			// Update if changed
			if existing.GoTo != d.destination || existing.Active != activeInt {
				err := e.mailcow.EditAlias(context.Background(), mailcow.EditAliasRequest{
					Items: []string{strconv.Itoa(existing.ID)},
					Attr: map[string]interface{}{
						"goto":   d.destination,
						"active": activeInt,
					},
				})
				if err != nil {
					errs = append(errs, fmt.Sprintf("edit %s: %v", source, err))
				} else {
					updated++
				}
			}
			delete(currentMap, source)
		} else {
			// Add new
			err := e.mailcow.AddAlias(context.Background(), mailcow.AddAliasRequest{
				Address: source,
				GoTo:    d.destination,
				Active:  activeInt,
			})
			if err != nil {
				errs = append(errs, fmt.Sprintf("add %s: %v", source, err))
			} else {
				added++
			}
		}
	}

	// Delete aliases no longer desired
	for _, remaining := range currentMap {
		err := e.mailcow.DeleteAlias(context.Background(), []string{strconv.Itoa(remaining.ID)})
		if err != nil {
			errs = append(errs, fmt.Sprintf("delete %s: %v", remaining.Address, err))
		} else {
			deleted++
		}
	}

	summary := fmt.Sprintf("mailcow aliases synced for %s: %d added, %d updated, %d deleted", req.Domain, added, updated, deleted)
	if len(errs) > 0 {
		return "", fmt.Errorf("%s; errors: %s", summary, strings.Join(errs, "; "))
	}
	return summary, nil
}

func (e *Executor) collectResourceUsage(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser string `json:"tenant_linux_user"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	tenantDir := filepath.Join(e.clientsRoot, req.TenantLinuxUser)
	if _, err := os.Stat(tenantDir); err != nil {
		return "", fmt.Errorf("tenant directory not found: %s", tenantDir)
	}

	// Measure disk usage via du
	var diskBytes int64
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	duCmd := exec.CommandContext(ctx, "du", "-sb", tenantDir)
	duOut, err := duCmd.Output()
	if err == nil {
		parts := strings.Fields(string(duOut))
		if len(parts) > 0 {
			fmt.Sscanf(parts[0], "%d", &diskBytes)
		}
	}

	// Count running containers via docker compose
	var containerCount int
	psCmd := exec.CommandContext(ctx, "docker", "compose", "ps", "-q")
	psCmd.Dir = tenantDir
	psOut, err := psCmd.Output()
	if err == nil {
		lines := strings.Split(strings.TrimSpace(string(psOut)), "\n")
		for _, line := range lines {
			if strings.TrimSpace(line) != "" {
				containerCount++
			}
		}
	}

	result := fmt.Sprintf(`{"disk_bytes":%d,"container_count":%d}`, diskBytes, containerCount)
	return result, nil
}

// --- Container resource limits ---

func (e *Executor) setContainerLimits(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser string  `json:"tenant_linux_user"`
		CPUCores        float64 `json:"cpu_cores"`
		MemoryMB        int     `json:"memory_mb"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}
	if req.CPUCores <= 0 {
		req.CPUCores = 1.0
	}
	if req.MemoryMB <= 0 {
		req.MemoryMB = 512
	}

	tenantDir := filepath.Join(e.clientsRoot, req.TenantLinuxUser)
	composePath := filepath.Join(tenantDir, "compose.yml")
	if _, err := os.Stat(composePath); err != nil {
		return "", fmt.Errorf("compose.yml not found — scaffold first")
	}

	original, err := os.ReadFile(composePath)
	if err != nil {
		return "", err
	}
	content, err := renderComposeExtension(string(original), "x-hostkit-resources", struct {
		CPUCores float64 `yaml:"cpu_cores"`
		MemoryMB int     `yaml:"memory_mb"`
	}{math.Round(req.CPUCores*100) / 100, req.MemoryMB})
	if err != nil {
		return "", err
	}
	_ = os.WriteFile(composePath+".bak", original, 0o600)

	if err := os.WriteFile(composePath, []byte(content), 0o600); err != nil {
		_ = os.WriteFile(composePath, original, 0o600)
		return "", err
	}

	// Apply limits via docker compose update (recreate with new resource constraints)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// Docker compose supports deploy.resources in swarm mode, but for standalone
	// we use --memory and --cpus flags via docker update on running containers
	psCmd := exec.CommandContext(ctx, "docker", "compose", "ps", "-q")
	psCmd.Dir = tenantDir
	psOut, err := psCmd.Output()
	if err != nil {
		return fmt.Sprintf("limits written to compose.yml but no running containers to update: %v", err), nil
	}

	containerIDs := strings.Fields(strings.TrimSpace(string(psOut)))
	var updated int
	for _, cid := range containerIDs {
		if cid == "" {
			continue
		}
		updateCmd := exec.CommandContext(ctx, "docker", "update",
			"--memory", fmt.Sprintf("%dm", req.MemoryMB),
			"--cpus", fmt.Sprintf("%.2f", req.CPUCores),
			cid)
		if err := updateCmd.Run(); err != nil {
			appendLog(filepath.Join(tenantDir, ".hostkit", "deploy.log"),
				fmt.Sprintf("%s container limit update failed for %s: %v\n", time.Now().UTC().Format(time.RFC3339), cid, err))
		} else {
			updated++
		}
	}

	return fmt.Sprintf("resource limits set: %.2f CPU, %dMB RAM — %d containers updated", req.CPUCores, req.MemoryMB, updated), nil
}

// --- Access stats collection ---

func (e *Executor) collectAccessStats(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser string `json:"tenant_linux_user"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateLinuxUser(req.TenantLinuxUser); err != nil {
		return "", err
	}

	tenantDir := filepath.Join(e.clientsRoot, req.TenantLinuxUser)

	// Look for nginx access logs in common locations
	logPaths := []string{
		filepath.Join(tenantDir, "logs", "access.log"),
		filepath.Join(tenantDir, ".hostkit", "logs", "access.log"),
		filepath.Join(tenantDir, "nginx", "access.log"),
	}

	var logPath string
	for _, p := range logPaths {
		if _, err := os.Stat(p); err == nil {
			logPath = p
			break
		}
	}

	if logPath == "" {
		return `{"total_requests":0,"unique_ips":0,"top_paths":[],"bytes_total":0,"note":"no access log found"}`, nil
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		return "", fmt.Errorf("read access log: %w", err)
	}

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	ips := map[string]int{}
	paths := map[string]int{}
	var totalRequests int
	var totalBytes int64

	for _, line := range lines {
		if line == "" {
			continue
		}
		totalRequests++

		// Parse common log format: IP - - [date] "METHOD PATH PROTO" STATUS BYTES
		fields := strings.Fields(line)
		if len(fields) >= 1 {
			ips[fields[0]]++
		}
		// Extract request path (field index 6 typically: "GET /path HTTP/1.1")
		if len(fields) >= 7 {
			paths[fields[6]]++
		}
		// Extract bytes (last or second-to-last field)
		if len(fields) >= 10 {
			var b int64
			fmt.Sscanf(fields[9], "%d", &b)
			totalBytes += b
		}
	}

	// Top 10 paths
	type pathCount struct {
		Path  string `json:"path"`
		Count int    `json:"count"`
	}
	var topPaths []pathCount
	for p, c := range paths {
		topPaths = append(topPaths, pathCount{p, c})
	}
	sort.Slice(topPaths, func(i, j int) bool { return topPaths[i].Count > topPaths[j].Count })
	if len(topPaths) > 10 {
		topPaths = topPaths[:10]
	}

	result, _ := json.Marshal(map[string]any{
		"total_requests": totalRequests,
		"unique_ips":     len(ips),
		"top_paths":      topPaths,
		"bytes_total":    totalBytes,
		"log_file":       logPath,
	})
	return string(result), nil
}

// --- MySQL management actions ---

func (e *Executor) mysqlExec(sql string, sensitive bool) (string, error) {
	host := os.Getenv("MYSQL_HOST")
	if host == "" {
		host = "mysql"
	}
	port := os.Getenv("MYSQL_PORT")
	if port == "" {
		port = "3306"
	}
	rootPass := os.Getenv("MYSQL_ROOT_PASSWORD")
	if rootPass == "" {
		return "", fmt.Errorf("MYSQL_ROOT_PASSWORD not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "mysql", "--batch", "--binary-mode", "--skip-force", "--default-character-set=utf8mb4", "-h", host, "-P", port, "-u", "root")
	cmd.Env = append(cmd.Environ(), "MYSQL_PWD="+rootPass)
	cmd.Stdin = strings.NewReader(sql)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	if !sensitive {
		cmd.Stderr = &stderr
	}
	if err := cmd.Run(); err != nil {
		if stderr.Len() > 0 {
			return "", fmt.Errorf("mysql exec: %w — %s", err, stderr.String())
		}
		return "", fmt.Errorf("mysql exec: %w", err)
	}
	return stdout.String(), nil
}

var (
	mysqlDatabasePattern = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	mysqlUserPattern     = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
)

func validateDBName(name string) error {
	if !mysqlDatabasePattern.MatchString(name) {
		return fmt.Errorf("database name must contain 1–64 lowercase letters, digits, or underscores")
	}
	return nil
}

func mysqlAccount(username string) (string, error) {
	if !mysqlUserPattern.MatchString(username) {
		return "", fmt.Errorf("username must contain 1–32 lowercase letters, digits, or underscores")
	}
	// The account host is fixed to the existing wildcard. No host is accepted from the payload.
	return "`" + username + "`@`%`", nil
}

var mysqlEscapes = strings.NewReplacer(
	"\\", `\\`,
	"'", "''",
	"\x00", `\0`,
	"\n", `\n`,
	"\r", `\r`,
	"\x1a", `\Z`,
)

func mysqlCreateUserSQL(username, password string) (string, error) {
	account, err := mysqlAccount(username)
	if err != nil {
		return "", err
	}
	if len(password) < 8 {
		return "", fmt.Errorf("password must be at least 8 characters")
	}
	if !utf8.ValidString(password) {
		return "", fmt.Errorf("password must be valid UTF-8")
	}
	for _, r := range password {
		if unicode.IsControl(r) && !strings.ContainsRune("\x00\n\r\x1a", r) {
			return "", fmt.Errorf("password contains an unsupported control character")
		}
	}
	// Set the escaping mode on this connection before interpreting the password.
	return fmt.Sprintf("SET SESSION sql_mode = '';\nCREATE USER IF NOT EXISTS %s IDENTIFIED BY '%s';\n",
		account, mysqlEscapes.Replace(password)), nil
}

func (e *Executor) mysqlCreateDatabase(payload json.RawMessage) (string, error) {
	var req struct {
		DBName      string `json:"db_name"`
		SizeLimitMB int    `json:"size_limit_mb"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateDBName(req.DBName); err != nil {
		return "", err
	}
	_, err := e.mysqlExec(fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;", req.DBName), false)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("database %s created", req.DBName), nil
}

func (e *Executor) mysqlDropDatabase(payload json.RawMessage) (string, error) {
	var req struct {
		DBName string `json:"db_name"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateDBName(req.DBName); err != nil {
		return "", err
	}
	_, err := e.mysqlExec(fmt.Sprintf("DROP DATABASE IF EXISTS `%s`;", req.DBName), false)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("database %s dropped", req.DBName), nil
}

func (e *Executor) mysqlCreateUser(payload json.RawMessage) (string, error) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	sql, err := mysqlCreateUserSQL(req.Username, req.Password)
	if err != nil {
		return "", err
	}
	if _, err := e.mysqlExec(sql, true); err != nil {
		return "", err
	}
	return fmt.Sprintf("user %s created", req.Username), nil
}

func (e *Executor) mysqlDropUser(payload json.RawMessage) (string, error) {
	var req struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	account, err := mysqlAccount(req.Username)
	if err != nil {
		return "", err
	}
	_, err = e.mysqlExec(fmt.Sprintf("DROP USER IF EXISTS %s;", account), false)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("user %s dropped", req.Username), nil
}

func (e *Executor) mysqlGrant(payload json.RawMessage) (string, error) {
	var req struct {
		DBName    string `json:"db_name"`
		Username  string `json:"username"`
		Privilege string `json:"privilege"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateDBName(req.DBName); err != nil {
		return "", err
	}
	account, err := mysqlAccount(req.Username)
	if err != nil {
		return "", err
	}
	priv := strings.ToUpper(strings.TrimSpace(req.Privilege))
	allowed := map[string]bool{"ALL": true, "SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "CREATE": true, "DROP": true, "ALTER": true}
	if !allowed[priv] {
		return "", fmt.Errorf("privilege must be one of: ALL, SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, ALTER")
	}
	_, err = e.mysqlExec(fmt.Sprintf("GRANT %s ON `%s`.* TO %s; FLUSH PRIVILEGES;", priv, req.DBName, account), false)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("granted %s on %s to %s", priv, req.DBName, req.Username), nil
}

func (e *Executor) mysqlRevoke(payload json.RawMessage) (string, error) {
	var req struct {
		DBName    string `json:"db_name"`
		Username  string `json:"username"`
		Privilege string `json:"privilege"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateDBName(req.DBName); err != nil {
		return "", err
	}
	account, err := mysqlAccount(req.Username)
	if err != nil {
		return "", err
	}
	priv := strings.ToUpper(strings.TrimSpace(req.Privilege))
	if priv == "" {
		priv = "ALL"
	}
	allowed := map[string]bool{"ALL": true, "SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "CREATE": true, "DROP": true, "ALTER": true}
	if !allowed[priv] {
		return "", fmt.Errorf("privilege must be one of: ALL, SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, ALTER")
	}
	_, err = e.mysqlExec(fmt.Sprintf("REVOKE %s ON `%s`.* FROM %s; FLUSH PRIVILEGES;", priv, req.DBName, account), false)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("revoked %s on %s from %s", priv, req.DBName, req.Username), nil
}

func ensureClientDir(root, linuxUser string) error {
	hostkitDir := filepath.Join(root, linuxUser, ".hostkit")
	sshDir := filepath.Join(root, linuxUser, "public", ".ssh")
	if err := os.MkdirAll(hostkitDir, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		return err
	}
	return nil
}
