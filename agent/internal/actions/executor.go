package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/emanuele/hostkit/agent/internal/gitdeploy"
)

type Executor struct {
	registry        Registry
	clientsRoot     string
	files           *os.Root
	mailcow         MailBackend
	host            hostCommand
	siteFileHost    siteFileRunner
	gitResolver     gitdeploy.Resolver
	dockerLogs      dockerLogReader
	loops           *loopVolumes
	postgres        postgresHost
	operations      *[64]sync.RWMutex
	cronRuns        *cronRuns
	deleteSiteFiles bool
}

func NewExecutor(registry Registry, clientsRoot string, mc MailBackend) *Executor {
	return &Executor{
		registry:        registry,
		clientsRoot:     clientsRoot,
		mailcow:         mc,
		host:            linuxHost{},
		siteFileHost:    linuxHost{},
		gitResolver:     net.DefaultResolver,
		dockerLogs:      dockerLogHTTP{},
		postgres:        pgxHost{},
		operations:      &[64]sync.RWMutex{},
		cronRuns:        &cronRuns{tenants: make(map[string]*cronActivity)},
		deleteSiteFiles: os.Getenv("HOSTKIT_DELETE_SITE_FILES") == "1",
	}
}

var tenantLinuxUserPattern = regexp.MustCompile(`^t[0-9a-f]{16}$`)

func validateLinuxUser(user string) error {
	if user == "" {
		return fmt.Errorf("tenant_linux_user is required")
	}
	if !tenantLinuxUserPattern.MatchString(user) {
		return fmt.Errorf("tenant_linux_user contains invalid characters")
	}
	return nil
}

func (e *Executor) execute(action string, payload json.RawMessage) (string, error) {
	switch action {
	case ActionRotateSFTPPassword:
		return e.rotateSFTPPassword(payload)
	case ActionSetSFTPPasswordAuth:
		return e.setSFTPPasswordAuth(payload)
	case ActionSyncAuthorizedKeys:
		return e.syncAuthorizedKeys(payload)
	case ActionSiteStatus, ActionSiteStop, ActionSiteDelete, ActionSiteRestart:
		return e.siteCommand(action, payload)
	case ActionSiteApplyEnvironment, ActionSiteApplyRuntime:
		var req struct {
			siteCommandInput
			ApplyLive bool `json:"apply_live"`
		}
		if json.Unmarshal(payload, &req) != nil || req.SiteID <= 0 {
			return "", fmt.Errorf("invalid site configuration job")
		}
		if !req.ApplyLive {
			return "configuration saved for the next deployment or start", nil
		}
		exists, err := e.siteManifestExists(req.SiteID)
		if err != nil {
			return "", err
		}
		if !exists {
			return "", fmt.Errorf("active site has no deployed manifest")
		}
		if _, err := e.files.Lstat(siteStopPath(req.SiteID)); err == nil {
			return "", fmt.Errorf("active site has a stop marker")
		} else if !os.IsNotExist(err) {
			return "", err
		}
		return e.deployTenantStack(payload, action == ActionSiteApplyEnvironment, false, true)
	case ActionSiteStart, ActionSiteDeploy:
		return e.deployTenantStack(payload, false, action == ActionSiteDeploy, true)
	case ActionUpdateDomainRouting:
		return e.refreshSiteRouting(payload)
	case ActionDeployTenantStack:
		return e.deployTenantStack(payload, false, true, false)
	case ActionSetTenantSuspension:
		return e.setSuspension(payload, false)
	case ActionDeleteLinuxUser:
		return e.deleteLinuxUser(payload)
	case ActionCreateLinuxUser:
		return e.createLinuxUser(payload)
	case ActionScaffoldTenantFiles:
		return e.scaffoldTenantFiles(payload)
	case ActionSetDiskQuota:
		return e.setDiskQuota(payload)
	case ActionCollectResourceUsage:
		return e.collectResourceUsage(payload)
	case ActionSetContainerLimits:
		return e.deployTenantStack(payload, true, false, false)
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
	case ActionTenantMigrationStage, ActionTenantMigrationSync, ActionTenantMigrationVerify, ActionTenantMigrationCutover, ActionTenantMigrationCleanup, ActionTenantMigrationRollback:
		return e.tenantMigration(action, payload)
	default:
		return "", fmt.Errorf("action not implemented: %s", action)
	}
}

func (e *Executor) deployTenantStack(payload json.RawMessage, update, recreate, targeted bool) (_ string, resultErr error) {
	var req containerInput
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if (targeted && (req.SiteID <= 0 || len(req.Sites) != 1 || req.Sites[0].ID != req.SiteID)) || (!targeted && req.SiteID != 0) {
		return "", fmt.Errorf("site deployment does not match its site ID")
	}
	tenantDir, err := e.trustedTenantPath(req.Tenant)
	if err != nil {
		return "", err
	}
	if err := e.checkComposeFile(); err != nil && !(os.IsNotExist(err) && (len(req.Sites) > 0 || req.HasPanelSites)) {
		return "", err
	}
	if err := e.host.checkChroot(tenantDir); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	project := composeProject(req.Tenant)
	if err := e.checkComposeProject(ctx, project, tenantDir); err != nil {
		return "", err
	}
	if err := e.requireAccount(ctx, req.AccountInput); err != nil {
		return "", err
	}
	if !update {
		if err := e.checkDiskLimit(req.DiskLimitMB); err != nil {
			return "", err
		}
	}
	req.adjustPHPBudget = update && !targeted
	const composePath = "compose.yml"
	original, err := e.files.ReadFile(composePath)
	if os.IsNotExist(err) && (len(req.Sites) > 0 || req.HasPanelSites) {
		original = []byte(defaultComposeTemplate())
	} else if err != nil {
		return "", err
	}
	content, err := hardenedCompose(original, req, update && !req.KeepLower)
	if err != nil {
		return "", err
	}
	if err := ensureClientDir(e.files); err != nil {
		return "", err
	}
	retiring := make(map[string]bool)
	seen := make(map[int64]bool, len(req.Sites))
	for i, site := range req.Sites {
		if site.ID <= 0 || seen[site.ID] {
			return "", fmt.Errorf("invalid or duplicate site ID")
		}
		seen[site.ID] = true
		if !update && site.Runtime == "php" {
			continue
		}
		exists, err := e.siteManifestExists(site.ID)
		if err != nil {
			return "", err
		}
		if !exists {
			continue
		}
		prior, err := e.readSiteManifest(site.ID)
		if err != nil {
			return "", err
		}
		if update {
			if err := site.useDeployedRuntime(prior); err != nil {
				return "", err
			}
			req.Sites[i] = site
		}
		fpm := fmt.Sprintf("site-%d-fpm", site.ID)
		if _, exists := prior.Services[fpm]; exists && site.Runtime != "php" {
			retiring[fpm] = true
		}
	}
	startedPHPTransition := false
	waitTimeout := "100"
	if targeted && !update && req.Sites[0].Runtime == "php" {
		exists, err := e.siteManifestExists(req.SiteID)
		if err != nil {
			return "", err
		}
		var previous siteManifest
		if exists {
			previous, err = e.readSiteManifest(req.SiteID)
		}
		if err != nil {
			return "", err
		}
		if _, php := previous.Services[fmt.Sprintf("site-%d-fpm", req.SiteID)]; php {
			req.validatePHP = true
			if _, err := e.files.Lstat(siteStopPath(req.SiteID)); os.IsNotExist(err) {
				manifestPath := siteManifestPath(req.SiteID)
				priorManifest, err := e.files.ReadFile(manifestPath)
				if err != nil {
					return "", err
				}
				envPath := siteEnvPath(req.SiteID)
				priorEnv, envErr := e.files.ReadFile(envPath)
				if envErr != nil && !os.IsNotExist(envErr) {
					return "", envErr
				}
				// Leave time for rollback within the worker's three-minute agent call.
				waitTimeout = "55"
				defer func() {
					if resultErr == nil {
						return
					}
					current, err := e.files.ReadFile(manifestPath)
					var restoreErr error
					if err != nil || !bytes.Equal(current, priorManifest) {
						restoreErr = atomicWrite(e.files, manifestPath, priorManifest, 0600)
					}
					if restoreErr == nil {
						restoreErr = e.restorePHPEnvironment(envPath, priorEnv, envErr == nil, req.UID)
					}
					if restoreErr == nil && startedPHPTransition {
						service := fmt.Sprintf("site-%d-", req.SiteID)
						rollbackCtx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
						defer cancel()
						restoreErr = e.recreateSite(rollbackCtx, req.Tenant, tenantDir, req.SiteID, []string{service + "web", service + "fpm"})
					}
					if restoreErr != nil {
						resultErr = errors.Join(resultErr, fmt.Errorf("PHP configuration rollback failed: %w", restoreErr))
					}
				}()
			} else if err != nil {
				return "", err
			}
		}
	}
	var stop []string
	if len(req.Sites) > 0 {
		req.allocated, stop, err = e.allocateRuntime(ctx, tenantDir, req, replacingSiteServices(req.Sites), retiring, 0)
	} else if !req.HasPanelSites {
		content, err = e.limitLegacyRuntime(ctx, tenantDir, req, content)
	}
	if err != nil {
		return "", err
	}
	for _, site := range req.Sites {
		if err := e.removePreviousFPM(ctx, tenantDir, req.Tenant, site); err != nil {
			return "", err
		}
	}
	files, err := e.siteComposeFiles(content, req)
	if err != nil {
		return "", err
	}
	for _, site := range req.Sites {
		if err := e.ensureSiteNetworks(ctx, req.Tenant, site); err != nil {
			return "", err
		}
	}
	if err := atomicWrite(e.files, composePath, content, 0600); err != nil {
		return "", err
	}
	startedPHPTransition = req.validatePHP
	if err := e.stopRuntimeTransition(ctx, stop); err != nil {
		return "", err
	}
	if req.HasPanelSites && len(req.Sites) == 0 {
		return "no panel sites to start", nil
	}
	args := []string{"compose", "--project-name", project, "--env-file", os.DevNull}
	for _, file := range files {
		args = append(args, "-f", file)
	}
	args = append(args, "--project-directory", tenantDir, "up", "-d", "--wait", "--wait-timeout", waitTimeout)
	if req.SiteID == 0 && len(req.Sites) == 0 && !req.HasPanelSites {
		args = append(args, "--remove-orphans")
	}
	if recreate && !req.Retry && len(req.Sites) > 0 {
		args = append(args, "--force-recreate")
	}
	logPath := filepath.Join(".hostkit", "deploy.log")
	statusPath := filepath.Join(".hostkit", "stack_status")
	now := time.Now().UTC().Format(time.RFC3339)
	e.writeStatus(statusPath, "deploying", now)
	_, err = e.host.run(ctx, tenantDir, nil, nil, "docker", args...)
	if err == nil && len(req.Sites) == 0 {
		var out []byte
		out, err = e.listContainers(ctx, req.Tenant, tenantDir, "--no-trunc", "-q")
		if err == nil && len(bytes.Fields(out)) == 0 {
			err = fmt.Errorf("no running tenant containers after Compose up")
		}
	}
	if err != nil {
		e.appendLog(logPath, fmt.Sprintf("%s deploy failed: %v\n", now, err))
		e.writeStatus(statusPath, "failed", now)
		return "", err
	}
	for _, site := range req.Sites {
		if err := e.syncSiteCertificates(req.Tenant, site.ID, site.Domains); err != nil {
			return "", err
		}
	}
	if req.SiteID > 0 {
		if err := e.files.Remove(siteStopPath(req.SiteID)); err != nil && !os.IsNotExist(err) {
			return "", err
		}
	}
	e.appendLog(logPath, fmt.Sprintf("%s deploy succeeded\n", now))
	e.writeStatus(statusPath, "deployed", now)
	return fmt.Sprintf("stack deployed for %s", req.Tenant), nil
}

func (e *Executor) appendLog(path, line string) {
	f, err := e.files.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}

func (e *Executor) writeStatus(path, status, timestamp string) {
	content := fmt.Sprintf("status=%s\nupdated_at=%s\n", status, timestamp)
	_ = e.files.WriteFile(path, []byte(content), 0o600)
}

func defaultComposeTemplate() string {
	return "services:\n  web:\n    image: " + siteNginxImage + "\n"
}

func (e *Executor) scaffoldTenantFiles(payload json.RawMessage) (string, error) {
	var req AccountInput
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := e.checkDiskLimit(req.DiskLimitMB); err != nil {
		return "", err
	}
	if err := ensureClientDir(e.files); err != nil {
		return "", err
	}

	// Ensure nginx directory
	nginxDir := "nginx"
	if err := e.files.MkdirAll(nginxDir, 0o700); err != nil {
		return "", err
	}

	// compose.yml
	composePath := "compose.yml"
	if _, err := e.files.Stat(composePath); os.IsNotExist(err) {
		if err := e.files.WriteFile(composePath, []byte(defaultComposeTemplate()), 0o600); err != nil {
			return "", err
		}
	}

	// nginx/default.conf
	nginxConf := filepath.Join(nginxDir, "default.conf")
	if _, err := e.files.Stat(nginxConf); os.IsNotExist(err) {
		conf := "server {\n    listen 80;\n    server_name _;\n    root /var/www/html;\n    index index.html;\n}\n"
		if err := e.files.WriteFile(nginxConf, []byte(conf), 0o600); err != nil {
			return "", err
		}
	}

	// public/www/index.html
	wwwDir := filepath.Join("public", "www")
	if err := e.files.MkdirAll(wwwDir, 0o700); err != nil {
		return "", err
	}
	indexPath := filepath.Join(wwwDir, "index.html")
	if _, err := e.files.Stat(indexPath); os.IsNotExist(err) {
		html := "<!DOCTYPE html>\n<html><head><title>Welcome</title></head>\n<body><h1>Site is ready</h1></body></html>\n"
		if err := e.files.WriteFile(indexPath, []byte(html), 0o600); err != nil {
			return "", err
		}
	}

	return fmt.Sprintf("tenant files scaffolded for %s", req.Tenant), nil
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
	tenantDir, err := e.trustedTenantPath(req.TenantLinuxUser)
	if err != nil {
		return "", err
	}

	diskBytes, err := e.diskUsage()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Count running containers via docker compose
	var containerCount int
	psOut, err := e.listContainers(ctx, req.TenantLinuxUser, tenantDir, "--no-trunc", "-q")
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

	// Look for nginx access logs in common locations
	logPaths := []string{
		filepath.Join("logs", "access.log"),
		filepath.Join(".hostkit", "logs", "access.log"),
		filepath.Join("nginx", "access.log"),
	}

	var logPath string
	for _, p := range logPaths {
		if _, err := e.files.Stat(p); err == nil {
			logPath = p
			break
		}
	}

	if logPath == "" {
		return `{"total_requests":0,"unique_ips":0,"top_paths":[],"bytes_total":0,"note":"no access log found"}`, nil
	}

	data, err := e.files.ReadFile(logPath)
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

func (e *Executor) mysqlExec(sql string) (string, error) {
	return e.mysqlExecContext(context.Background(), sql)
}

func (e *Executor) mysqlExecContext(parent context.Context, sql string) (string, error) {
	host := os.Getenv("MYSQL_HOST")
	if host == "" {
		host = "mysql"
	}
	port := os.Getenv("MYSQL_PORT")
	if port == "" {
		port = "3306"
	}
	admin := os.Getenv("HOSTKIT_MYSQL_ADMIN_USER")
	if admin == "" {
		admin = "hostkit_agent"
	}
	if !mysqlUserPattern.MatchString(admin) || admin == "root" || mysqlTenantAccountPattern.MatchString(admin) {
		return "", fmt.Errorf("invalid MySQL admin username")
	}
	password := os.Getenv("HOSTKIT_MYSQL_ADMIN_PASSWORD")
	if password == "" {
		return "", fmt.Errorf("HOSTKIT_MYSQL_ADMIN_PASSWORD not configured")
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 || strings.ContainsAny(host, "\r\n\x00") {
		return "", fmt.Errorf("invalid MySQL connection configuration")
	}
	args := []string{
		"--no-defaults", "--batch", "--skip-column-names", "--binary-mode", "--skip-force",
		"--default-character-set=utf8mb4", "--protocol=TCP", "--host=" + host, "--port=" + port, "--user=" + admin,
	}
	tlsArgs, err := mysqlTLSArgs()
	if err != nil {
		return "", err
	}
	args = append(args, tlsArgs...)
	output, err := e.host.run(ctx, "", strings.NewReader(sql), []string{"MYSQL_PWD=" + password}, "mysql", args...)
	return string(output), err
}

var (
	mysqlDatabasePattern      = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	mysqlUserPattern          = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	mysqlTenantAccountPattern = regexp.MustCompile(`^t[0-9a-f]{16}_`)
)

func validateDBName(name string) error {
	if !mysqlDatabasePattern.MatchString(name) {
		return fmt.Errorf("database name must contain 1–64 lowercase letters, digits, or underscores")
	}
	return nil
}

func mysqlAccount(username string) (string, error) {
	host := os.Getenv("HOSTKIT_MYSQL_INTERNAL_HOST")
	if host == "" {
		host = "172.30.%"
	}
	if !validMySQLNetworkHost(host) {
		return "", fmt.Errorf("invalid internal MySQL account host")
	}
	network, err := mysqlAccountAtHost(username, host)
	if err != nil {
		return "", err
	}
	local, err := mysqlAccountAtHost(username, "localhost")
	if err != nil {
		return "", err
	}
	return network + ", " + local, nil
}

func validMySQLNetworkHost(host string) bool {
	prefix, ok := strings.CutSuffix(host, ".%")
	octets := strings.Split(prefix, ".")
	if !ok || (len(octets) != 2 && len(octets) != 3) {
		return false
	}
	for _, octet := range octets {
		value, err := strconv.ParseUint(octet, 10, 8)
		if err != nil || strconv.FormatUint(value, 10) != octet {
			return false
		}
	}
	return (octets[0] == "10") || (octets[0] == "192" && octets[1] == "168") ||
		(octets[0] == "172" && octets[1] >= "16" && octets[1] <= "31" && len(octets[1]) == 2)
}

func mysqlAccountAtHost(username, host string) (string, error) {
	if !mysqlUserPattern.MatchString(username) {
		return "", fmt.Errorf("username must contain 1–32 lowercase letters, digits, or underscores")
	}
	if host != "localhost" && host != "%" && !validMySQLNetworkHost(host) {
		if _, err := mysqlRemotePrefix(host); err != nil {
			return "", fmt.Errorf("invalid MySQL account host")
		}
	}
	return "`" + username + "`@`" + host + "`", nil
}

var mysqlEscapes = strings.NewReplacer(
	"\\", `\\`,
	"'", "''",
	"\x00", `\0`,
	"\n", `\n`,
	"\r", `\r`,
	"\x1a", `\Z`,
)

func validMySQLPassword(password string) bool {
	if len(password) < 8 || !utf8.ValidString(password) {
		return false
	}
	for _, r := range password {
		if unicode.IsControl(r) && !strings.ContainsRune("\x00\n\r\x1a", r) {
			return false
		}
	}
	return true
}

func mysqlCreateUserSQL(username, password string, remoteHosts ...string) (string, error) {
	account, err := mysqlAccount(username)
	if err != nil {
		return "", err
	}
	if !validMySQLPassword(password) {
		return "", fmt.Errorf("invalid MySQL password")
	}
	// Set the escaping mode on this connection before interpreting the password.
	accounts := strings.Split(account, ", ")
	for i := range accounts {
		accounts[i] += " IDENTIFIED BY '" + mysqlEscapes.Replace(password) + "'"
	}
	sql := "SET SESSION sql_mode = '';\nCREATE USER IF NOT EXISTS " + strings.Join(accounts, ", ") + ";\n"
	remote := make([]string, 0, len(remoteHosts))
	remoteLogin := make([]string, 0, len(remoteHosts))
	for _, host := range remoteHosts {
		if _, err := mysqlRemotePrefix(host); err != nil {
			return "", err
		}
		account, err := mysqlAccountAtHost(username, host)
		if err != nil {
			return "", err
		}
		remote = append(remote, account)
		remoteLogin = append(remoteLogin, account+" IDENTIFIED BY '"+mysqlEscapes.Replace(password)+"'")
	}
	if len(remote) != 0 {
		sql += "CREATE USER IF NOT EXISTS " + strings.Join(remoteLogin, ", ") + " REQUIRE SSL;\n"
		sql += "ALTER USER " + strings.Join(remote, ", ") + " REQUIRE SSL;\n"
	}
	return sql, nil
}

func (e *Executor) mysqlCreateDatabase(payload json.RawMessage) (string, error) {
	var req struct {
		RecreateOnly bool   `json:"recreate_only"`
		DBName       string `json:"db_name"`
		SizeLimitMB  int    `json:"size_limit_mb"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateDBName(req.DBName); err != nil {
		return "", err
	}
	if req.RecreateOnly {
		// MySQL can retain database ACLs after a database is dropped.
		// Creating the name would make these grants effective again.
		acl, err := e.mysqlExec("SELECT EXISTS(SELECT 1 FROM mysql.db WHERE BINARY '" + req.DBName + "' LIKE BINARY Db);")
		if err != nil || strings.TrimSpace(acl) != "0" {
			return "", fmt.Errorf("MySQL database recreation requires a clean grant inventory")
		}
	}
	if err := e.createMySQLDatabase(context.Background(), req.DBName, req.RecreateOnly); err != nil {
		return "", err
	}
	return fmt.Sprintf("database %s created", req.DBName), nil
}

func (e *Executor) createMySQLDatabase(ctx context.Context, name string, fresh bool) error {
	if err := validateDBName(name); err != nil {
		return err
	}
	ifNotExists := " IF NOT EXISTS"
	if fresh {
		ifNotExists = ""
	}
	_, err := e.mysqlExecContext(ctx, fmt.Sprintf("CREATE DATABASE%s `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;", ifNotExists, name))
	return err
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
	_, err := e.mysqlExec(fmt.Sprintf("DROP DATABASE IF EXISTS `%s`;", req.DBName))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("database %s dropped", req.DBName), nil
}

func (e *Executor) mysqlCreateUser(payload json.RawMessage) (string, error) {
	var req struct {
		RecreateOnly bool     `json:"recreate_only"`
		RecreateHost string   `json:"recreate_host"`
		Username     string   `json:"username"`
		Password     string   `json:"password"`
		RemoteCIDRs  []string `json:"remote_cidrs"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	hosts, err := mysqlRemoteHosts(req.RemoteCIDRs)
	if err != nil {
		return "", err
	}
	if req.RecreateOnly {
		account, remote, err := mysqlRecreationAccount(req.Username, req.RecreateHost, hosts)
		if err != nil || !validMySQLPassword(req.Password) {
			return "", fmt.Errorf("invalid locked MySQL account reservation")
		}
		tls := ""
		if remote {
			tls = " REQUIRE SSL"
		}
		statement := "SET SESSION sql_mode = '';\nCREATE USER " + account + " IDENTIFIED BY '" + mysqlEscapes.Replace(req.Password) + "'" + tls + " ACCOUNT LOCK;"
		if _, err := e.mysqlExec(statement); err != nil {
			return "", fmt.Errorf("locked MySQL account creation failed")
		}
		return "locked MySQL account confirmed", nil
	}
	sql, err := mysqlCreateUserSQL(req.Username, req.Password, hosts...)
	if err != nil {
		return "", err
	}
	if _, err := e.mysqlExec(sql); err != nil {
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
	account, err := e.mysqlManagedAccounts(req.Username)
	if err != nil {
		return "", err
	}
	_, err = e.mysqlExec(fmt.Sprintf("DROP USER IF EXISTS %s;", account))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("user %s dropped", req.Username), nil
}

func mysqlGrantDatabase(name string) string {
	// Database-level privileges interpret underscores as wildcards unless escaped.
	return strings.ReplaceAll(name, "_", `\_`)
}

func (e *Executor) mysqlGrant(payload json.RawMessage) (string, error) {
	var req struct {
		RecreateOnly bool     `json:"recreate_only"`
		RecreateHost string   `json:"recreate_host"`
		RemoteCIDRs  []string `json:"remote_cidrs"`
		DBName       string   `json:"db_name"`
		Username     string   `json:"username"`
		Privilege    string   `json:"privilege"`
		OverQuota    bool     `json:"over_quota"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateDBName(req.DBName); err != nil {
		return "", err
	}
	priv := strings.ToUpper(strings.TrimSpace(req.Privilege))
	allowed := map[string]bool{"ALL": true, "SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "CREATE": true, "DROP": true, "ALTER": true}
	if !allowed[priv] {
		return "", fmt.Errorf("privilege must be one of: ALL, SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, ALTER")
	}
	if req.OverQuota {
		priv = mysqlQuotaPrivilege(priv)
		if priv == "" {
			return "grant recorded while database is over quota", nil
		}
	}
	var account string
	var err error
	if req.RecreateOnly {
		hosts, hostErr := mysqlRemoteHosts(req.RemoteCIDRs)
		if hostErr != nil {
			return "", hostErr
		}
		account, _, err = mysqlRecreationAccount(req.Username, req.RecreateHost, hosts)
	} else {
		account, err = e.mysqlManagedAccounts(req.Username)
	}
	if err != nil {
		return "", err
	}
	_, err = e.mysqlExec(fmt.Sprintf("GRANT %s ON `%s`.* TO %s;", priv, mysqlGrantDatabase(req.DBName), account))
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
	priv := strings.ToUpper(strings.TrimSpace(req.Privilege))
	if priv == "" {
		priv = "ALL"
	}
	allowed := map[string]bool{"ALL": true, "SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "CREATE": true, "DROP": true, "ALTER": true}
	if !allowed[priv] {
		return "", fmt.Errorf("privilege must be one of: ALL, SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, ALTER")
	}
	account, err := e.mysqlManagedAccounts(req.Username)
	if err != nil {
		return "", err
	}
	_, err = e.mysqlExec(fmt.Sprintf("REVOKE IF EXISTS %s ON `%s`.* FROM %s IGNORE UNKNOWN USER;", priv, mysqlGrantDatabase(req.DBName), account))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("revoked %s on %s from %s", priv, req.DBName, req.Username), nil
}

func ensureClientDir(root *os.Root) error {
	hostkitDir := ".hostkit"

	if err := root.Mkdir(hostkitDir, 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := root.Lstat(hostkitDir)
	if err != nil {
		return err
	}
	if !info.IsDir() || !trustedOwner(info) || info.Mode().Perm() != 0700 {
		return fmt.Errorf("invalid agent tenant state directory")
	}
	return nil
}
