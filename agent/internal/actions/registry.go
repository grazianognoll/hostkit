package actions

import (
	"slices"
	"strings"
)

const (
	ActionCreateLinuxUser      = "create_linux_user"
	ActionScaffoldTenantFiles  = "scaffold_tenant_files"
	ActionDeployTenantStack    = "deploy_tenant_stack"
	ActionRotateSFTPPassword   = "rotate_sftp_password"
	ActionSetSFTPPasswordAuth  = "set_sftp_password_auth"
	ActionSyncAuthorizedKeys   = "sync_authorized_keys"
	ActionUpdateDomainRouting  = "update_domain_routing"
	ActionUpdateMailForwarding = "update_mail_forwarding"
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
		ActionUpdateMailForwarding,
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
