package actions

import (
	"slices"
	"strings"
)

const (
	ActionSetTenantSuspension  = "set_tenant_suspension"
	ActionDeleteLinuxUser      = "delete_linux_user"
	ActionCreateLinuxUser      = "create_linux_user"
	ActionScaffoldTenantFiles  = "scaffold_tenant_files"
	ActionDeployTenantStack    = "deploy_tenant_stack"
	ActionRotateSFTPPassword   = "rotate_sftp_password"
	ActionSetSFTPPasswordAuth  = "set_sftp_password_auth"
	ActionSyncAuthorizedKeys   = "sync_authorized_keys"
	ActionUpdateDomainRouting  = "update_domain_routing"
	ActionSiteDeploy           = "site_deploy"
	ActionSiteStart            = "site_start"
	ActionSiteApplyRuntime     = "site_apply_runtime"
	ActionSiteApplyEnvironment = "site_apply_environment"
	ActionSiteRestart          = "site_restart"
	ActionSiteStop             = "site_stop"
	ActionSiteDelete           = "site_delete"
	ActionSiteLogs             = "site_logs"
	ActionWordPressCoreVersion = "wordpress_core_version"
	ActionWordPressPreflight   = "wordpress_preflight"
	ActionWordPressSnapshot    = "wordpress_snapshot"
	ActionWordPressUpdate      = "wordpress_update"
	ActionWordPressHealth      = "wordpress_health"
	ActionWordPressRestore     = "wordpress_restore"
	ActionWordPressInstall     = "wordpress_install"
	ActionCronRun              = "cron_run"
	ActionSiteStatus           = "site_status"

	ActionSetDiskQuota         = "set_disk_quota"
	ActionCollectResourceUsage = "collect_resource_usage"
	ActionSetContainerLimits   = "set_container_limits"
	ActionCollectAccessStats   = "collect_access_stats"
	ActionMysqlCreateDatabase  = "mysql_create_database"
	ActionMysqlDropDatabase    = "mysql_drop_database"
	ActionMysqlCreateUser      = "mysql_create_user"
	ActionMysqlDropUser        = "mysql_drop_user"
	ActionMysqlGrant           = "mysql_grant"
	ActionMysqlRevoke          = "mysql_revoke"
	ActionPostgresRepair       = "postgres_repair_object_grants"

	ActionMailcowHealth         = "mailcow_health"
	ActionMailcowDKIM           = "mailcow_dkim"
	ActionMailcowApplyPlanQuota = "mailcow_apply_plan_quota"
	ActionMailcowUsage          = "mailcow_usage"
	ActionMailcowAddDomain      = "mailcow_add_domain"
	ActionMailcowDeleteDomain   = "mailcow_delete_domain"
	ActionMailcowAddMailbox     = "mailcow_add_mailbox"
	ActionMailcowEditMailbox    = "mailcow_edit_mailbox"
	ActionMailcowDeleteMailbox  = "mailcow_delete_mailbox"
	ActionMailcowSyncAliases    = "mailcow_sync_aliases"

	ActionTenantMigrationStage    = "tenant_migration_stage"
	ActionTenantMigrationSync     = "tenant_migration_sync"
	ActionTenantMigrationVerify   = "tenant_migration_verify"
	ActionTenantMigrationCutover  = "tenant_migration_cutover"
	ActionTenantMigrationCleanup  = "tenant_migration_cleanup"
	ActionTenantMigrationRollback = "tenant_migration_rollback"
)

type actionScope uint8

const (
	scopeFilesystem actionScope = iota + 1
	scopeDatabase
	scopeMail
	scopeBackup
	scopeDiagnostics
)

type Registry struct {
	allowed map[string]actionScope
}

func NewRegistry() Registry {
	return Registry{allowed: map[string]actionScope{
		ActionBackupDeletionInventory: scopeBackup,
		ActionBackupPurge:             scopeBackup,
		ActionTenantDeletionSuspend:   scopeFilesystem,
		ActionTenantEraseInventory:    scopeFilesystem,
		ActionTenantErase:             scopeFilesystem,

		ActionDoctor:               scopeDiagnostics,
		ActionQuotaReadiness:       scopeDiagnostics,
		ActionBackupRun:            scopeBackup,
		ActionBackupList:           scopeBackup,
		ActionBackupUsage:          scopeBackup,
		ActionBackupRestore:        scopeBackup,
		ActionSetTenantSuspension:  scopeFilesystem,
		ActionTenantInventory:      scopeFilesystem,
		ActionDeleteLinuxUser:      scopeFilesystem,
		ActionCreateLinuxUser:      scopeFilesystem,
		ActionScaffoldTenantFiles:  scopeFilesystem,
		ActionDeployTenantStack:    scopeFilesystem,
		ActionRotateSFTPPassword:   scopeFilesystem,
		ActionSetSFTPPasswordAuth:  scopeFilesystem,
		ActionSyncAuthorizedKeys:   scopeFilesystem,
		ActionUpdateDomainRouting:  scopeFilesystem,
		ActionSiteDeploy:           scopeFilesystem,
		ActionDeployRelease:        scopeFilesystem,
		ActionRollbackRelease:      scopeFilesystem,
		ActionSiteStart:            scopeFilesystem,
		ActionSiteStop:             scopeFilesystem,
		ActionSiteRestart:          scopeFilesystem,
		ActionSiteApplyRuntime:     scopeFilesystem,
		ActionSiteApplyEnvironment: scopeFilesystem,
		ActionSiteDelete:           scopeFilesystem,
		ActionSiteFiles:            scopeFilesystem,
		ActionSiteLogs:             scopeFilesystem,
		ActionCronRun:              scopeFilesystem,
		ActionWordPressPreflight:   scopeFilesystem,
		ActionWordPressCoreVersion: scopeFilesystem,
		ActionWordPressSnapshot:    scopeFilesystem,
		ActionWordPressUpdate:      scopeFilesystem,
		ActionWordPressHealth:      scopeFilesystem,
		ActionWordPressRestore:     scopeFilesystem,
		ActionWordPressInstall:     scopeFilesystem,
		ActionSiteStatus:           scopeFilesystem,
		ActionCPanelCopyWeb:        scopeFilesystem,
		ActionCPanelImportMySQL:    scopeFilesystem,
		ActionCPanelMySQLUser:      scopeFilesystem,
		ActionCPanelImportMailbox:  scopeFilesystem,
		ActionCPanelImportTLS:      scopeFilesystem,
		ActionSetDiskQuota:         scopeFilesystem,
		ActionCollectResourceUsage: scopeFilesystem,
		ActionSetContainerLimits:   scopeFilesystem,
		ActionCollectAccessStats:   scopeFilesystem,
		ActionMysqlCreateDatabase:  scopeDatabase,
		"mysql_set_remote":         scopeDatabase,
		"mysql_database_usage":     scopeDatabase,
		"postgres_database_usage":  scopeDatabase,
		"mysql_apply_quota":        scopeDatabase,
		ActionPostgresCleanup:      scopeDatabase,
		"postgres_apply_quota":     scopeDatabase,
		"postgres_create_database": scopeDatabase,
		"postgres_drop_database":   scopeDatabase,
		"postgres_create_user":     scopeDatabase,
		"postgres_drop_user":       scopeDatabase,
		"mysql_set_password":       scopeDatabase,
		"postgres_set_password":    scopeDatabase,
		ActionPostgresRepair:       scopeDatabase,
		"postgres_grant":           scopeDatabase,
		"postgres_revoke":          scopeDatabase,

		ActionMysqlDropDatabase:     scopeDatabase,
		ActionMysqlCreateUser:       scopeDatabase,
		ActionMysqlDropUser:         scopeDatabase,
		ActionMysqlGrant:            scopeDatabase,
		ActionMysqlRevoke:           scopeDatabase,
		ActionMailcowHealth:         scopeMail,
		ActionMailcowDKIM:           scopeMail,
		ActionMailcowUsage:          scopeMail,
		ActionMailcowApplyPlanQuota: scopeMail,
		ActionMailcowAddDomain:      scopeMail,
		ActionMailcowDeleteDomain:   scopeMail,
		ActionMailcowAddMailbox:     scopeMail,
		ActionMailcowEditMailbox:    scopeMail,
		ActionMailcowDeleteMailbox:  scopeMail,
		ActionMailcowSyncAliases:    scopeMail,

		ActionWordPressStagingTransfer: scopeFilesystem,
		ActionWordPressStagingHealth:   scopeFilesystem,
		ActionWordPressStagingDelete:   scopeFilesystem,

		ActionTenantMigrationStage:    scopeFilesystem,
		ActionTenantMigrationSync:     scopeFilesystem,
		ActionTenantMigrationVerify:   scopeFilesystem,
		ActionTenantMigrationCutover:  scopeFilesystem,
		ActionTenantMigrationCleanup:  scopeFilesystem,
		ActionTenantMigrationRollback: scopeFilesystem,
	}}
}

func (r Registry) IsAllowed(action string) bool {
	_, ok := r.allowed[action]
	return ok
}

func (r Registry) String() string {
	names := make([]string, 0, len(r.allowed))
	for name := range r.allowed {
		names = append(names, name)
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}
