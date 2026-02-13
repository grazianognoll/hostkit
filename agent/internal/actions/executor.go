package actions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Executor struct {
	registry    Registry
	clientsRoot string
}

func NewExecutor(registry Registry, clientsRoot string) *Executor {
	return &Executor{
		registry:    registry,
		clientsRoot: clientsRoot,
	}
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
	if req.TenantLinuxUser == "" || req.PasswordHash == "" {
		return "", fmt.Errorf("tenant_linux_user and password_hash are required")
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
	if req.TenantLinuxUser == "" {
		return "", fmt.Errorf("tenant_linux_user is required")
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
	if req.TenantLinuxUser == "" {
		return "", fmt.Errorf("tenant_linux_user is required")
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
	if req.TenantLinuxUser == "" {
		return "", fmt.Errorf("tenant_linux_user is required")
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
	if req.TenantLinuxUser == "" {
		return "", fmt.Errorf("tenant_linux_user is required")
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
	if req.TenantLinuxUser == "" {
		return "", fmt.Errorf("tenant_linux_user is required")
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
