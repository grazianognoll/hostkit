package actions

import (
	"slices"
	"strings"
)

const (
	ActionCreateLinuxUser     = "create_linux_user"
	ActionScaffoldTenantFiles = "scaffold_tenant_files"
	ActionDeployTenantStack   = "deploy_tenant_stack"
	ActionRotateSFTPPassword  = "rotate_sftp_password"
	ActionSetSFTPPasswordAuth = "set_sftp_password_auth"
	ActionSyncAuthorizedKeys  = "sync_authorized_keys"
	ActionUpdateDomainRouting = "update_domain_routing"

	ActionCollectResourceUsage = "collect_resource_usage"
	ActionSetContainerLimits   = "set_container_limits"
	ActionCollectAccessStats   = "collect_access_stats"
	ActionMysqlCreateDatabase  = "mysql_create_database"
	ActionMysqlDropDatabase    = "mysql_drop_database"
	ActionMysqlCreateUser      = "mysql_create_user"
	ActionMysqlDropUser        = "mysql_drop_user"
	ActionMysqlGrant           = "mysql_grant"
	ActionMysqlRevoke          = "mysql_revoke"

	ActionMailcowAddDomain     = "mailcow_add_domain"
	ActionMailcowDeleteDomain  = "mailcow_delete_domain"
	ActionMailcowAddMailbox    = "mailcow_add_mailbox"
	ActionMailcowEditMailbox   = "mailcow_edit_mailbox"
	ActionMailcowDeleteMailbox = "mailcow_delete_mailbox"
	ActionMailcowSyncAliases   = "mailcow_sync_aliases"
)

type Registry struct {
	allowed []string
}

func NewRegistry() Registry {
	allowed := []string{
		ActionCreateLinuxUser,
		ActionScaffoldTenantFiles,
		ActionDeployTenantStack,
		ActionRotateSFTPPassword,
		ActionSetSFTPPasswordAuth,
		ActionSyncAuthorizedKeys,
		ActionUpdateDomainRouting,
		ActionCollectResourceUsage,
		ActionSetContainerLimits,
		ActionCollectAccessStats,
		ActionMysqlCreateDatabase,
		ActionMysqlDropDatabase,
		ActionMysqlCreateUser,
		ActionMysqlDropUser,
		ActionMysqlGrant,
		ActionMysqlRevoke,
		ActionMailcowAddDomain,
		ActionMailcowDeleteDomain,
		ActionMailcowAddMailbox,
		ActionMailcowEditMailbox,
		ActionMailcowDeleteMailbox,
		ActionMailcowSyncAliases,
	}
	slices.Sort(allowed)
	return Registry{allowed: allowed}
}

func (r Registry) IsAllowed(action string) bool {
	return slices.Contains(r.allowed, action)
}

func (r Registry) String() string {
	return strings.Join(r.allowed, ",")
}
