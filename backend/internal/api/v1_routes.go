package api

import (
	"net/http"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
)

const v1Base = "/api/v1"

// Request fields use a compact name:type vocabulary shared by the adapter and
// OpenAPI. A leading ! marks a required field.
type v1Route struct {
	method, path, scope, object string
	description                 string
	legacyPath                  string
	handler                     http.HandlerFunc
	result, list                string
	fields                      string
	destructive, dryRun, async  bool
	// Bind the {id} path variable to a legacy query or request body field.
	queryID, bodyID string
}

func (s *Server) v1Routes() []v1Route {
	const read, sites, deploy = apikeys.Read, apikeys.SitesWrite, apikeys.Deploy
	const databases, mail, dns, backup = apikeys.DatabasesWrite, apikeys.MailWrite, apikeys.DNSWrite, apikeys.BackupsWrite
	const siteFields = "runtime:string runtime_version:string"
	return []v1Route{
		{method: GET, path: "/{$}", scope: read, object: "api", description: "Discover the API contract and account routes.", handler: s.v1Index},
		{method: GET, path: "/account", scope: read, object: "account", description: "Read the authenticated tenant account and plan limits.", handler: s.v1Account},
		{method: GET, path: "/usage", scope: read, object: "usage", description: "Read usage, effective limits and remaining capacity.", handler: s.v1Usage},
		{method: GET, path: "/billing", scope: apikeys.BillingRead, object: "billing", description: "Read subscription and plan information.", legacyPath: "/api/me/billing", handler: s.handleClientBilling},
		{method: GET, path: "/sites", scope: read, object: "site", description: "List sites owned by this account.", handler: s.handleMeSites, list: "items"},
		{method: POST, path: "/sites", scope: sites, object: "site", description: "Reserve a site. Upload content separately before deploying.", handler: s.handleMeSites, fields: "!name:string path:string " + siteFields, dryRun: true},
		{method: GET, path: "/sites/{id}", scope: read, object: "site", description: "Read a site configuration.", handler: s.v1Site},
		{method: PATCH, path: "/sites/{id}", scope: sites, object: "site", description: "Change the site's runtime and optional version. Deploy to apply the change.", legacyPath: "/api/me/sites/{id}", handler: s.handleMeSiteSubpath, fields: "!" + siteFields},
		{method: DELETE, path: "/sites/{id}", scope: sites, object: "site", description: "Queue removal of the site and its hosted files.", legacyPath: "/api/me/sites/{id}", handler: s.handleMeSiteSubpath, destructive: true, async: true},
		{method: GET, path: "/sites/{id}/status", scope: read, object: "site_status", description: "Read the site deployment and live container status.", legacyPath: "/api/me/sites/{id}/status", handler: s.handleMeSiteSubpath},
		{method: POST, path: "/sites/{id}/start", scope: deploy, object: "site", description: "Queue startup of a deployed site.", legacyPath: "/api/me/sites/{id}/start", handler: s.handleMeSiteSubpath, async: true},
		{method: POST, path: "/sites/{id}/stop", scope: deploy, object: "site", description: "Queue shutdown of a deployed site. Traffic may be interrupted.", legacyPath: "/api/me/sites/{id}/stop", handler: s.handleMeSiteSubpath, async: true},
		{method: POST, path: "/sites/{id}/deploy", scope: deploy, object: "site", description: "Queue site deployment using the reserved runtime, content and verified domains.", legacyPath: "/api/me/sites/{id}/deploy", handler: s.handleMeSiteSubpath, async: true},
		{method: POST, path: "/sites/deploy", scope: deploy, object: "deployment", description: "Queue deployment of the tenant site stack.", handler: s.handleMeDeploySites, async: true},
		{method: GET, path: "/sites/{site}/domains", scope: read, object: "domain", description: "List active domain claims for a site.", legacyPath: "/api/me/sites/{site}/domains", handler: s.handleMeSiteDomains, list: "items"},
		{method: POST, path: "/sites/{site}/domains", scope: sites, object: "domain", description: "Reserve a hostname and return its DNS ownership challenge.", legacyPath: "/api/me/sites/{site}/domains", handler: s.handleMeSiteDomains, result: "item", fields: "!hostname:string", dryRun: true},
		{method: DELETE, path: "/sites/{site}/domains/{id}", scope: sites, object: "domain", description: "Retire the domain claim and remove its routing.", legacyPath: "/api/me/sites/{site}/domains", handler: s.handleMeSiteDomains, queryID: "domain_id", destructive: true, async: true},
		{method: POST, path: "/domains/{id}/check", scope: sites, object: "domain", description: "Check DNS ownership and queue routing refresh when verification changes.", legacyPath: "/api/me/domains/{id}/check", handler: s.handleMeDomain, result: "item", async: true},
		{method: GET, path: "/domains/{id}/dns-status", scope: read, object: "domain_dns_status", description: "Read cached DNS status for a domain claim.", legacyPath: "/api/me/domains/{id}/dns-status", handler: s.handleMeDomain},
		{method: PATCH, path: "/domains/{id}/routing", scope: sites, object: "domain", description: "Change TLS and canonical redirect settings for a verified site domain.", legacyPath: "/api/me/domains/{id}/routing", handler: s.handleMeDomain, fields: "force_https:boolean canonical:string redirects:redirects", async: true},
		{method: GET, path: "/databases", scope: read, object: "database", description: "List managed databases and their size limits.", handler: s.handleMeDatabases, list: "databases"},
		{method: POST, path: "/databases", scope: databases, object: "database", description: "Reserve a MySQL or PostgreSQL database and queue provisioning.", handler: s.handleMeDatabases, result: "database", fields: "!name:string engine:string size_limit_mb:integer", dryRun: true, async: true},
		{method: PATCH, path: "/databases/{id}", scope: databases, object: "database", description: "Retry a failed database operation.", handler: s.handleMeDatabases, queryID: "database_id", result: "database", destructive: true, async: true},
		{method: DELETE, path: "/databases/{id}", scope: databases, object: "database", description: "Queue dropping the database and its data.", handler: s.handleMeDatabases, queryID: "database_id", destructive: true, async: true},
		{method: GET, path: "/database-users", scope: read, object: "database_user", description: "List managed database users.", handler: s.handleMeDatabaseUsers, list: "users"},
		{method: POST, path: "/database-users", scope: databases, object: "database_user", description: "Reserve and provision a database user with a caller-supplied password.", handler: s.handleMeDatabaseUsers, result: "user", fields: "!name:string engine:string !password:secret remote_cidrs:strings", async: true},
		{method: PATCH, path: "/database-users/{id}", scope: databases, object: "database_user", description: "Retry a failed operation or reset a password when credentials require reset.", handler: s.handleMeDatabaseUsers, queryID: "user_id", result: "user", fields: "password:secret", destructive: true, async: true},
		{method: PUT, path: "/database-users/{id}/remote-access", scope: databases, object: "database_user", description: "Replace the allowed MySQL remote CIDRs. An empty list disables remote access.", handler: s.handleMeDatabaseUsers, queryID: "user_id", result: "user", fields: "!remote_cidrs:strings password:secret", async: true},
		{method: DELETE, path: "/database-users/{id}", scope: databases, object: "database_user", description: "Queue dropping the database user and its access.", handler: s.handleMeDatabaseUsers, queryID: "user_id", destructive: true, async: true},
		{method: GET, path: "/database-grants", scope: read, object: "database_grant", description: "List grants on the tenant's databases.", handler: s.handleMeDatabaseGrants, list: "grants"},
		{method: POST, path: "/database-grants", scope: databases, object: "database_grant", description: "Grant a privilege to an active user on a database of the same engine.", handler: s.handleMeDatabaseGrants, result: "grant", fields: "!database_id:id !user_id:id privilege:string", async: true},
		{method: PATCH, path: "/database-grants/{id}", scope: databases, object: "database_grant", description: "Retry a failed grant or revoke operation.", handler: s.handleMeDatabaseGrants, queryID: "grant_id", result: "grant", destructive: true, async: true},
		{method: DELETE, path: "/database-grants/{id}", scope: databases, object: "database_grant", description: "Queue revoking this database privilege.", handler: s.handleMeDatabaseGrants, queryID: "grant_id", destructive: true, async: true},
		{method: GET, path: "/databases/{id}/cleanup-window", scope: read, object: "cleanup_window", description: "Read the PostgreSQL quota cleanup window.", handler: s.handlePostgresCleanup, queryID: "database_id"},
		{method: POST, path: "/databases/{id}/cleanup-window", scope: databases, object: "cleanup_window", description: "Open a short cleanup window for an over-quota PostgreSQL database.", handler: s.handlePostgresCleanup, queryID: "database_id"},
		{method: DELETE, path: "/databases/{id}/cleanup-window", scope: databases, object: "cleanup_window", description: "Close the PostgreSQL cleanup window.", handler: s.handlePostgresCleanup, queryID: "database_id", destructive: true},
		{method: POST, path: "/databases/{id}/cleanup-operations", scope: databases, object: "cleanup_operation", description: "Run an allowed PostgreSQL cleanup operation in an open window. Some operations remove tables or data.", handler: s.handlePostgresCleanupOperation, queryID: "database_id", destructive: true, fields: "!operation:string schema:string table:string cascade:boolean full:boolean"},
		{method: GET, path: "/mail-domains", scope: read, object: "mail_domain", description: "List managed mail domains.", handler: s.handleMeMailcowDomains, list: "domains"},
		{method: POST, path: "/mail-domains", scope: mail, object: "mail_domain", description: "Queue provisioning of a verified site hostname as a mail domain.", handler: s.handleMeMailcowDomains, result: "domain", fields: "!domain_name:string max_mailboxes:integer max_aliases:integer quota_mb:integer dns_provider:string dns_token:secret", async: true},
		{method: PATCH, path: "/mail-domains/{id}", scope: mail, object: "mail_domain", description: "Configure the DNS provider for a mail domain.", handler: s.handleMeMailcowDomains, queryID: "domain_id", result: "domain", fields: "dns_provider:string dns_token:secret"},
		{method: DELETE, path: "/mail-domains/{id}", scope: mail, object: "mail_domain", description: "Queue deletion of the mail domain and its mail service.", handler: s.handleMeMailcowDomains, queryID: "domain_id", destructive: true, async: true},
		{method: POST, path: "/mail-domains/{id}/dns", scope: dns, object: "mail_dns", description: "Check expected mail DNS records. Set publish to true to publish them through the configured provider.", handler: s.handleMailDNS, queryID: "domain_id", fields: "publish:boolean"},
		{method: GET, path: "/mailboxes", scope: read, object: "mailbox", description: "List managed mailboxes.", handler: s.handleMeMailcowMailboxes, list: "mailboxes"},
		{method: POST, path: "/mailboxes", scope: mail, object: "mailbox", description: "Reserve and provision a mailbox on an active owned mail domain.", handler: s.handleMeMailcowMailboxes, result: "mailbox", fields: "!mailcow_domain_id:id !local_part:string !password:secret display_name:string quota_mb:integer", dryRun: true, async: true},
		{method: PATCH, path: "/mailboxes/{id}", scope: mail, object: "mailbox", description: "Update mailbox settings or reset credentials when required.", handler: s.handleMeMailcowMailboxes, bodyID: "mailbox_id", result: "mailbox", fields: "password:secret display_name:string quota_mb:integer active:boolean", async: true},
		{method: DELETE, path: "/mailboxes/{id}", scope: mail, object: "mailbox", description: "Queue deletion of the mailbox and its mail.", handler: s.handleMeMailcowMailboxes, queryID: "mailbox_id", result: "mailbox", destructive: true, async: true},
		{method: GET, path: "/mailboxes/{id}/usage", scope: read, object: "mailbox_usage", description: "Read live mailbox disk usage in bytes.", handler: s.handleMailUsage, queryID: "mailbox_id"},
		{method: GET, path: "/forwarding-rules", scope: read, object: "forwarding_rule", description: "List email forwarding rules.", handler: s.handleMeEmailForwardingRules, list: "items"},
		{method: POST, path: "/forwarding-rules", scope: mail, object: "forwarding_rule", description: "Create a forwarding rule for an owned source address and queue synchronization.", handler: s.handleMeEmailForwardingRules, result: "item", fields: "domain_id:id !source:string !destination:string enabled:boolean", async: true},
		{method: PATCH, path: "/forwarding-rules/{id}", scope: mail, object: "forwarding_rule", description: "Update an existing forwarding rule and queue synchronization.", handler: s.handleMeEmailForwardingRules, bodyID: "rule_id", result: "item", fields: "domain_id:id source:string destination:string enabled:boolean", async: true},
		{method: DELETE, path: "/forwarding-rules/{id}", scope: mail, object: "forwarding_rule", description: "Remove this forwarding rule and queue synchronization.", handler: s.handleMeEmailForwardingRules, queryID: "rule_id", destructive: true, async: true},
		{method: GET, path: "/backups/runs", scope: read, object: "backup_run", description: "List recent backup and restore runs.", handler: s.v1BackupRuns, list: "runs"},
		{method: GET, path: "/backups/assets", scope: read, object: "backup_inventory", description: "List available backup resources and mailbox destinations.", handler: s.handleBackups},
		{method: GET, path: "/backups/snapshots", scope: read, object: "backup_snapshot", description: "List snapshots for target local or s3.", handler: s.handleBackups, list: "snapshots"},
		{method: POST, path: "/backups/runs", scope: backup, object: "backup_run", description: "Queue a backup of tenant resources. Manual backups have a cooldown.", handler: s.handleBackups, async: true},
		{method: POST, path: "/backups/restores", scope: backup, object: "backup_restore", description: "Queue a restore in explicit export, replace or import mode. Replace overwrites site data and import changes the destination.", handler: s.handleBackups, destructive: true, fields: "!kind:string !resource_id:id !target:string !snapshot:string !mode:string destination_id:id mailbox_id:id", async: true},
		{method: GET, path: "/jobs", scope: read, object: "job", description: "List tenant jobs in descending ID order.", handler: s.v1Jobs, list: "items"},
		{method: GET, path: "/jobs/{id}", scope: read, object: "job", description: "Read a job's current state without reading its private payload.", handler: s.v1Job},
		{method: GET, path: "/jobs/{id}/wait", scope: read, object: "job", description: "Wait for a terminal job state. The current state is returned if the timeout elapses.", handler: s.v1Job},
		{method: GET, path: "/audit-logs", scope: read, object: "audit_log", description: "Read audit entries for the authenticated key creator within this tenant.", handler: s.v1Audit, list: "items"},
	}
}
