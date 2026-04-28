package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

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

func validateLinuxUser(user string) error {
	if user == "" {
		return fmt.Errorf("tenant_linux_user is required")
	}
	if strings.Contains(user, "/") || strings.Contains(user, "..") || strings.Contains(user, "\x00") {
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
	case ActionUpdateMailForwarding:
		return e.updateMailForwarding(payload)
	case ActionCreateLinuxUser:
		return e.createLinuxUser(payload)
	case ActionScaffoldTenantFiles:
		return e.scaffoldTenantFiles(payload)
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
	if err := ensureClientDir(e.clientsRoot, req.TenantLinuxUser); err != nil {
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
	if err := os.WriteFile(backupPath, original, 0o600); err != nil {
		return "", err
	}

	updated, renderErr := renderComposeWithDomains(string(original), req.Domains)
	if renderErr != nil {
		_ = os.WriteFile(composePath, original, 0o600)
		return "", renderErr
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
	logPath := filepath.Join(e.clientsRoot, req.TenantLinuxUser, ".hostkit", "deploy.log")
	line := fmt.Sprintf("%s deploy invoked\n", time.Now().UTC().Format(time.RFC3339))
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		return "", err
	}
	statusPath := filepath.Join(e.clientsRoot, req.TenantLinuxUser, ".hostkit", "stack_status")
	statusContent := fmt.Sprintf("status=deployed\nupdated_at=%s\n", time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(statusPath, []byte(statusContent), 0o600); err != nil {
		return "", err
	}
	return "deploy queued", nil
}

func (e *Executor) updateMailForwarding(payload json.RawMessage) (string, error) {
	var req struct {
		TenantLinuxUser string `json:"tenant_linux_user"`
		Rules           []struct {
			Source      string `json:"source"`
			Destination string `json:"destination"`
			Enabled     bool   `json:"enabled"`
		} `json:"rules"`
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
	mailDir := filepath.Join(e.clientsRoot, req.TenantLinuxUser, ".hostkit", "mail")
	if err := os.MkdirAll(mailDir, 0o700); err != nil {
		return "", err
	}

	mapPath := filepath.Join(mailDir, "virtual_aliases")
	backupPath := mapPath + ".bak"
	existing, err := os.ReadFile(mapPath)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if err := os.WriteFile(backupPath, existing, 0o600); err != nil {
		return "", err
	}

	rendered, err := renderForwardingMap(req.Rules)
	if err != nil {
		_ = os.WriteFile(mapPath, existing, 0o600)
		return "", err
	}
	if err := os.WriteFile(mapPath, []byte(rendered), 0o600); err != nil {
		_ = os.WriteFile(mapPath, existing, 0o600)
		return "", err
	}
	if err := validateForwardingMap(rendered); err != nil {
		_ = os.WriteFile(mapPath, existing, 0o600)
		return "", err
	}

	// Simulate safe reload by recording action. Real deployment will run postfix reload.
	reloadLog := filepath.Join(mailDir, "reload.log")
	entry := fmt.Sprintf("%s postfix reload\n", time.Now().UTC().Format(time.RFC3339))
	f, err := os.OpenFile(reloadLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		_ = os.WriteFile(mapPath, existing, 0o600)
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(entry); err != nil {
		_ = os.WriteFile(mapPath, existing, 0o600)
		return "", err
	}
	return fmt.Sprintf("mail forwarding updated (%d rules)", len(req.Rules)), nil
}

func renderComposeWithDomains(compose string, domains []string) (string, error) {
	start := "# HOSTKIT_MANAGED_DOMAINS_START"
	end := "# HOSTKIT_MANAGED_DOMAINS_END"
	managed, err := managedDomainBlock(domains)
	if err != nil {
		return "", err
	}
	managedSection := start + "\n" + managed + "\n" + end

	if strings.Contains(compose, start) && strings.Contains(compose, end) {
		before, after, ok := splitManagedBlock(compose, start, end)
		if !ok {
			return "", fmt.Errorf("invalid managed block")
		}
		return before + managedSection + after, nil
	}
	if !strings.HasSuffix(compose, "\n") {
		compose += "\n"
	}
	return compose + "\n" + managedSection + "\n", nil
}

func managedDomainBlock(domains []string) (string, error) {
	unique := map[string]struct{}{}
	for _, domain := range domains {
		host := strings.ToLower(strings.TrimSpace(domain))
		if host == "" {
			continue
		}
		if strings.Contains(host, "`") || strings.Contains(host, "'") || strings.Contains(host, "\"") {
			return "", fmt.Errorf("invalid domain %q", domain)
		}
		unique[host] = struct{}{}
	}
	var sorted []string
	for host := range unique {
		sorted = append(sorted, host)
	}
	sort.Strings(sorted)
	var buf bytes.Buffer
	buf.WriteString("x-hostkit-domains:\n")
	if len(sorted) == 0 {
		buf.WriteString("  rules: []\n")
		return buf.String(), nil
	}
	buf.WriteString("  rules:\n")
	for _, host := range sorted {
		buf.WriteString(fmt.Sprintf("    - \"Host(`%s`)\"\n", host))
	}
	return buf.String(), nil
}

func splitManagedBlock(content, start, end string) (string, string, bool) {
	startIdx := strings.Index(content, start)
	endIdx := strings.Index(content, end)
	if startIdx == -1 || endIdx == -1 || endIdx < startIdx {
		return "", "", false
	}
	endIdx += len(end)
	return content[:startIdx], content[endIdx:], true
}

func defaultComposeTemplate() string {
	return "services:\n  web:\n    image: nginx:alpine\n"
}

func renderForwardingMap(rules []struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Enabled     bool   `json:"enabled"`
}) (string, error) {
	var lines []string
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		source := strings.TrimSpace(strings.ToLower(rule.Source))
		destination := strings.TrimSpace(strings.ToLower(rule.Destination))
		if source == "" || destination == "" {
			return "", fmt.Errorf("source and destination are required")
		}
		if strings.Contains(source, " ") || strings.Contains(source, "\n") {
			return "", fmt.Errorf("invalid source %q", source)
		}
		if strings.Contains(destination, "\n") || strings.Contains(destination, "\r") {
			return "", fmt.Errorf("invalid destination %q", destination)
		}
		parts := strings.Split(destination, ",")
		for _, part := range parts {
			item := strings.TrimSpace(part)
			if item == "" || !strings.Contains(item, "@") {
				return "", fmt.Errorf("invalid destination %q", destination)
			}
		}
		lines = append(lines, fmt.Sprintf("%s %s", source, destination))
	}
	sort.Strings(lines)
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func validateForwardingMap(content string) error {
	if content == "" {
		return nil
	}
	for _, line := range strings.Split(strings.TrimSpace(content), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return fmt.Errorf("invalid forwarding line %q", line)
		}
		if !strings.Contains(fields[0], "@") && !strings.HasPrefix(fields[0], "@") {
			return fmt.Errorf("invalid source in line %q", line)
		}
	}
	return nil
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
	if req.Domain == "" {
		return "", fmt.Errorf("domain is required")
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
	if req.Domain == "" {
		return "", fmt.Errorf("domain is required")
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
	if req.LocalPart == "" || req.Domain == "" || req.Password == "" {
		return "", fmt.Errorf("local_part, domain, and password are required")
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
	if req.Mailbox == "" {
		return "", fmt.Errorf("mailbox is required")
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
	if req.Mailbox == "" {
		return "", fmt.Errorf("mailbox is required")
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
	if req.Domain == "" {
		return "", fmt.Errorf("domain is required")
	}

	// Build desired state map: source -> {destination, active}
	type desiredAlias struct {
		destination string
		active      bool
	}
	desired := map[string]desiredAlias{}
	for _, a := range req.Aliases {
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

	// Add or update aliases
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
					return "", fmt.Errorf("mailcow edit alias %s: %w", source, err)
				}
				updated++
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
				return "", fmt.Errorf("mailcow add alias %s: %w", source, err)
			}
			added++
		}
	}

	// Delete aliases no longer desired
	for _, remaining := range currentMap {
		err := e.mailcow.DeleteAlias(context.Background(), []string{strconv.Itoa(remaining.ID)})
		if err != nil {
			return "", fmt.Errorf("mailcow delete alias %s: %w", remaining.Address, err)
		}
		deleted++
	}

	return fmt.Sprintf("mailcow aliases synced for %s: %d added, %d updated, %d deleted", req.Domain, added, updated, deleted), nil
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
