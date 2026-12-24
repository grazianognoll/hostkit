package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"strings"
	"unicode"
)

var ErrScope = errors.New("scope rejected")

func (e *Executor) Execute(action, tenant string, payload json.RawMessage) (string, error) {
	return e.ExecuteContext(context.Background(), action, tenant, payload)
}

func (e *Executor) ExecuteContext(ctx context.Context, action, tenant string, payload json.RawMessage) (string, error) {
	scope := e.registry.allowed[action]
	if scope == 0 {
		return "", fmt.Errorf("action not allowed: %s", action)
	}
	if scope == scopeDiagnostics {
		if tenant != "hostkit-doctor" {
			return "", fmt.Errorf("%w: diagnostics require the service identity", ErrScope)
		}
		if action == ActionQuotaReadiness {
			var fields map[string]json.RawMessage
			if json.Unmarshal(payload, &fields) != nil || fields == nil || len(fields) != 0 {
				return "", fmt.Errorf("expected empty diagnostics object")
			}
			if containerMode() {
				body, err := json.Marshal(e.containerReadiness())
				return string(body), err
			}
			status := e.checkQuotaMount(ctx)
			if status != "ok" && status != "measurement_only" {
				return "", fmt.Errorf("quota prerequisite failed")
			}
			return status, nil
		}
		return e.prerequisites(ctx, payload)
	}
	if action == ActionMailcowHealth {
		if tenant != "hostkit-mail-health" {
			return "", fmt.Errorf("%w: mail health requires the service identity", ErrScope)
		}
		return e.inspectMail(ctx, action, tenant, payload)
	}
	if err := validateLinuxUser(tenant); err != nil {
		return "", fmt.Errorf("%w: invalid tenant", ErrScope)
	}

	ctx = context.WithValue(ctx, dmsTenantKey{}, tenant)

	if action == ActionTenantDeletionSuspend {
		var req suspensionInput
		if json.Unmarshal(payload, &req) != nil || req.Tenant != tenant {
			return "", ErrScope
		}
		if _, err := req.uid(); err != nil || req.JobID <= 0 || req.Suspended == nil || !*req.Suspended {
			return "", fmt.Errorf("invalid deletion suspension request")
		}
		defer e.cronRuns.suspend(tenant)()
	}

	lock := &e.operations[crc32.ChecksumIEEE([]byte(tenant))%uint32(len(e.operations))]
	shared := action == ActionSiteStatus || action == ActionSiteLogs || action == ActionBackupList || action == ActionBackupUsage || action == ActionWordPressCoreVersion ||
		action == ActionCollectResourceUsage || action == ActionCollectAccessStats
	if action == ActionSiteFiles {
		var files struct {
			Operation string `json:"operation"`
		}
		if json.Unmarshal(payload, &files) == nil && (files.Operation == "list" || files.Operation == "read" || files.Operation == "download") {
			shared = true
		}
	}
	switch {
	case shared:
		// Read-only requests may overlap each other, but still fail fast while a
		// mutating tenant operation holds the lock. The panel loads the status of
		// every site at once, so an exclusive try-lock made all but one fail.
		if !lock.TryRLock() {
			return "", fmt.Errorf("tenant operation in progress")
		}
		defer lock.RUnlock()
	case action == ActionCronRun || action == ActionSiteFiles:
		if !lock.TryLock() {
			return "", fmt.Errorf("tenant operation in progress")
		}
		defer lock.Unlock()
	default:
		lock.Lock()
		defer lock.Unlock()
	}
	if containerMode() && action != ActionCreateLinuxUser && action != ActionDeleteLinuxUser && action != ActionTenantErase && action != ActionTenantEraseInventory && action != ActionBackupPurge && action != ActionBackupDeletionInventory && action != ActionBackupList &&
		(scope == scopeFilesystem || scope == scopeBackup || action == ActionTenantInventory) {
		if err := e.checkTenantVolume(ctx, tenant); err != nil {
			return "", err
		}
	}
	if action == ActionTenantInventory {
		return e.tenantInventory(ctx, tenant, payload)
	}
	if action != ActionSetTenantSuspension && action != ActionTenantDeletionSuspend {
		files, err := e.openTenant(tenant, false)
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		if files != nil {
			state, err := readSuspension(files)
			files.Close()
			if err != nil {
				return "", err
			}
			if state.Blocked && !allowedDuringSuspension(action) {
				return "", fmt.Errorf("tenant services are suspended")
			}
		}
	}
	switch scope {
	case scopeBackup:
		return e.executeBackup(ctx, action, tenant, payload)
	case scopeFilesystem:
		var input struct {
			LinuxUser string `json:"tenant_linux_user"`
		}
		if err := json.Unmarshal(payload, &input); err != nil {
			return "", err
		}
		if input.LinuxUser != tenant {
			return "", fmt.Errorf("%w: filesystem user does not match tenant", ErrScope)
		}
		if action == ActionTenantEraseInventory {
			return e.tenantEraseInventory(ctx, tenant, payload)
		}
		if action == ActionTenantErase {
			return e.eraseTenantHost(ctx, tenant, payload)
		}
		if action == ActionDeleteLinuxUser {
			return e.execute(action, payload)
		}
		if action == ActionTenantDeletionSuspend {
			info, err := os.Lstat(e.clientsRoot)
			if err != nil && !os.IsNotExist(err) {
				return "", err
			}
			if err == nil && (!info.IsDir() || !trustedOwner(info)) {
				return "", fmt.Errorf("untrusted clients root")
			}
		}
		files, err := e.openTenant(tenant, createsTenantDirectory(action))
		if err != nil {
			if os.IsNotExist(err) {
				switch action {
				case ActionSiteLogs:
					return "", nil
				case ActionSiteStatus:
					return "[]", nil
				case ActionUpdateDomainRouting, ActionSiteStop, ActionSiteDelete, ActionWordPressStagingDelete:
					return "no site on this host", nil
				case ActionTenantMigrationSync, ActionTenantMigrationVerify, ActionTenantMigrationCutover, ActionTenantMigrationCleanup, ActionTenantMigrationRollback:
					return e.tenantMigration(action, payload)
				}
			}
			if os.IsNotExist(err) && action == ActionCollectResourceUsage {
				return `{"disk_bytes":0,"container_count":0}`, nil
			}
			if os.IsNotExist(err) && action == ActionCollectAccessStats {
				return `{"total_requests":0,"unique_ips":0,"top_paths":[],"bytes_total":0,"note":"no access log found"}`, nil
			}
			return "", err
		}
		defer files.Close()
		scoped := *e
		scoped.files = files
		if action == ActionTenantDeletionSuspend {
			return scoped.setSuspension(payload, true)
		}
		if action == ActionCPanelCopyWeb {
			return scoped.copyCPanelWeb(ctx, tenant, payload)
		}
		if action == ActionCPanelImportMySQL {
			return scoped.importCPanelMySQL(ctx, tenant, payload)
		}
		if action == ActionCPanelMySQLUser {
			return scoped.importCPanelMySQLUser(ctx, tenant, payload)
		}
		if action == ActionCPanelImportMailbox {
			return scoped.importCPanelMailbox(ctx, tenant, payload)
		}
		if action == ActionCPanelImportTLS {
			return scoped.importCPanelTLS(ctx, tenant, payload)
		}
		if action == ActionDeployRelease || action == ActionRollbackRelease {
			return scoped.deployment(ctx, action, payload)
		}
		if action == ActionSiteFiles {
			return scoped.siteFiles(ctx, tenant, payload)
		}
		if IsWordPressStagingAction(action) {
			return scoped.stagingWordPress(ctx, action, payload)
		}
		if action == ActionWordPressInstall || action == ActionWordPressPreflight || action == ActionWordPressCoreVersion || IsWordPressUpdateAction(action) {
			return scoped.installWordPress(ctx, action, payload)
		}
		if action == ActionCronRun {
			ctx, done, err := e.cronRuns.start(ctx, tenant)
			if err != nil {
				return "", err
			}
			defer done()
			return scoped.runCron(ctx, payload)
		}
		if action == ActionSiteLogs {
			return scoped.siteLogs(ctx, payload)
		}
		return scoped.execute(action, payload)
	case scopeDatabase:
		if err := validateDatabaseScope(action, tenant, payload); err != nil {
			return "", err
		}
		if action == "mysql_set_password" {
			return e.mysqlResetPassword(ctx, payload)
		}
		if action == "mysql_set_remote" {
			return e.mysqlSetRemote(tenant, payload)
		}
		if action == "mysql_apply_quota" {
			return e.applyMySQLQuota(tenant, payload)
		}
		if action == "mysql_database_usage" || action == "postgres_database_usage" {
			return e.databaseUsage(action, payload)
		}
		if strings.HasPrefix(action, "postgres_") {
			return e.postgresAction(ctx, action, tenant, payload)
		}
	case scopeMail:
		if err := validateMailScope(action, payload); err != nil {
			return "", err
		}
		return e.executeMail(ctx, action, tenant, payload)
	}
	return e.execute(action, payload)
}

func allowedDuringSuspension(action string) bool {
	switch action {
	case ActionDeleteLinuxUser:
		// A container account can be removed without changing the suspended home.
		return containerMode()
	case ActionTenantEraseInventory, ActionTenantErase, ActionBackupPurge, ActionBackupDeletionInventory, ActionBackupRun, ActionBackupList, ActionBackupUsage, ActionBackupRestore, ActionMailcowUsage, ActionMailcowApplyPlanQuota, "postgres_database_usage", "postgres_apply_quota", ActionSiteStatus, ActionSetDiskQuota, ActionCollectResourceUsage, ActionCollectAccessStats, ActionMysqlDropDatabase, ActionMysqlDropUser, "postgres_drop_database", "postgres_drop_user", ActionMailcowDeleteMailbox, ActionMailcowDeleteDomain:
		return true
	default:
		return false
	}
}

func createsTenantDirectory(action string) bool {
	switch action {
	case ActionTenantDeletionSuspend, ActionCreateLinuxUser, ActionScaffoldTenantFiles, ActionDeployTenantStack,
		ActionSiteDeploy, ActionSiteStart, ActionTenantMigrationStage:
		return true
	default:
		return false
	}
}

func (e *Executor) openTenant(tenant string, create bool) (*os.Root, error) {
	if create {
		if err := os.MkdirAll(e.clientsRoot, 0o755); err != nil {
			return nil, err
		}
	}
	clients, err := os.OpenRoot(e.clientsRoot)
	if err != nil {
		return nil, err
	}
	defer clients.Close()

	if create {
		if err := clients.Mkdir(tenant, 0o700); err != nil && !os.IsExist(err) {
			return nil, err
		}
	}
	info, err := clients.Lstat(tenant)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !trustedOwner(info) {
		return nil, fmt.Errorf("tenant path must be an agent-controlled directory")
	}
	files, err := clients.OpenRoot(tenant)
	if err != nil {
		return nil, err
	}
	opened, err := files.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		files.Close()
		return nil, fmt.Errorf("tenant directory changed while opening")
	}
	return files, nil
}

func validateDatabaseScope(action, tenant string, payload json.RawMessage) error {
	var input struct {
		Database string `json:"db_name"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(payload, &input); err != nil {
		return err
	}
	if err := validateLinuxUser(tenant); err != nil {
		return err
	}
	prefix := tenant + "_"
	matches := func(name string) bool {
		return strings.HasPrefix(name, prefix) && len(name) > len(prefix)
	}
	switch action {
	case ActionPostgresCleanup, "mysql_database_usage", "postgres_database_usage", "postgres_apply_quota", "mysql_apply_quota", ActionMysqlCreateDatabase, ActionMysqlDropDatabase, "postgres_create_database", "postgres_drop_database":
		if matches(input.Database) {
			return nil
		}
	case "mysql_set_password", "mysql_set_remote", ActionMysqlCreateUser, ActionMysqlDropUser, "postgres_create_user", "postgres_drop_user", "postgres_set_password":
		if matches(input.Username) {
			return nil
		}
	case ActionMysqlGrant, ActionMysqlRevoke, "postgres_grant", "postgres_revoke", ActionPostgresRepair:
		if matches(input.Database) && matches(input.Username) {
			return nil
		}
	}
	return fmt.Errorf("%w: database resource does not match tenant prefix", ErrScope)
}

func addressInDomain(address, domain string, allowCatchAll bool) bool {
	local, host, ok := strings.Cut(address, "@")
	return ok && (allowCatchAll || local != "") && strings.EqualFold(host, domain) && !strings.ContainsFunc(local, unicode.IsControl)
}

func validateMailScope(action string, payload json.RawMessage) error {
	var input struct {
		Domain  string `json:"domain"`
		Mailbox string `json:"mailbox"`
		Aliases []struct {
			Source string `json:"source"`
		} `json:"aliases"`
	}
	if err := json.Unmarshal(payload, &input); err != nil {
		return err
	}
	if action == ActionMailcowSyncAliases && input.Domain == "none" && len(input.Aliases) == 0 {
		return nil
	}
	if err := validateHostname(input.Domain); err != nil {
		return err
	}
	switch action {
	case ActionMailcowEditMailbox, ActionMailcowDeleteMailbox, ActionMailcowUsage:
		if !addressInDomain(input.Mailbox, input.Domain, false) {
			return fmt.Errorf("%w: mailbox does not match tenant domain", ErrScope)
		}
	case ActionMailcowSyncAliases:
		for _, alias := range input.Aliases {
			if !addressInDomain(alias.Source, input.Domain, true) {
				return fmt.Errorf("%w: alias source does not match tenant domain", ErrScope)
			}
		}
	}
	return nil
}
