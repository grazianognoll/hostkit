package api

import (
	"net/http"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
)

const v1Base = "/api/v1"
const wordpressStagingPasswordPath = "/sites/{id}/wordpress/staging/password"

func wordpressPasswordRoute(path string) bool {
	return path == wordpressPasswordPath || path == wordpressStagingPasswordPath
}

const wordpressPasswordPath = "/sites/{id}/wordpress-password"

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
	artifact, mcpDestructive    bool
	// Bind the {id} path variable to a legacy query or request body field.
	queryID, bodyID string
	billingQuery    string
	stripeRequired  bool
}

func (s *Server) v1Routes() []v1Route {
	const read, sites, deploy = apikeys.Read, apikeys.SitesWrite, apikeys.Deploy
	const databases, mail, dns, backup = apikeys.DatabasesWrite, apikeys.MailWrite, apikeys.DNSWrite, apikeys.BackupsWrite
	const cronFields = "site_id:id tenant_wide:boolean timezone:string timeout_seconds:integer enabled:boolean"
	const siteFields = "runtime:string runtime_version:string"
	return []v1Route{
		{method: GET, path: "/{$}", scope: read, object: "api", description: "Discover the API contract and account routes.", handler: s.v1Index},
		{method: GET, path: "/account", scope: keyIdentityScope, object: "account", description: "Read key metadata and, for customer keys with read scope, tenant account and plan limits.", handler: s.v1Account},
		{method: GET, path: "/admin/tenants/{id}/deletion", scope: apikeys.AdminWrite, object: "tenant_deletion", description: "Preview customer deletion or read its checkpoints.", handler: s.handleTenantDeletion},
		{method: POST, path: "/admin/tenants/{id}/deletion", scope: apikeys.AdminWrite, object: "tenant_deletion", description: "Queue or resume customer deletion. Review the preview and supply the exact customer name.", handler: s.handleTenantDeletion, fields: "!name:string !confirm:boolean backups:string", mcpDestructive: true},
		{method: POST, path: "/admin/tenants/deletion", scope: apikeys.AdminWrite, object: "tenant_deletion", description: "Queue customer deletion by exact name. Use the ID-based operation to pin an existing customer or retry an operation.", handler: s.handleTenantDeletion, fields: "!name:string !confirm:boolean backups:string"},
		{method: GET, path: "/notifications/preferences", scope: read, object: "notification_preferences", description: "Read your own optional email notification preferences.", handler: s.handleNotificationPreferences},
		{method: PATCH, path: "/notifications/preferences", scope: apikeys.NotificationsWrite, object: "notification_preferences", description: "Update your own quota and certificate email preferences.", handler: s.handleNotificationPreferences, fields: "quota:boolean certificate:boolean"},
		{method: GET, path: "/usage", scope: read, object: "usage", description: "Read usage, effective limits and remaining capacity.", handler: s.v1Usage},
		{method: GET, path: "/billing", scope: apikeys.BillingRead, object: "billing", description: "Read subscription and plan information.", legacyPath: "/api/me/billing", handler: s.handleClientBilling},
		{method: GET, path: "/billing/invoices", scope: apikeys.BillingRead, object: "invoice_page", description: "List this tenant's Stripe invoices, newest first.", stripeRequired: true, handler: s.handleStripeInvoices, billingQuery: "offset"},
		{method: GET, path: "/admin/account", scope: adminIdentityScope, object: "account", description: "Read the administrator API credential metadata.", handler: s.v1Account},
		{method: GET, path: "/admin/billing/coupons", scope: apikeys.AdminRead, object: "coupon_page", description: "List Stripe coupons.", stripeRequired: true, handler: s.handleStripeOffers, billingQuery: "starting_after"},
		{method: POST, path: "/admin/billing/coupons", scope: apikeys.AdminWrite, object: "coupon", description: "Create a Stripe coupon.", stripeRequired: true, handler: s.handleStripeOffers, fields: couponFields, mcpDestructive: true},
		{method: POST, path: "/admin/billing/coupons/archive", scope: apikeys.AdminWrite, object: "coupon", description: "Archive a Stripe coupon and prevent new redemptions.", stripeRequired: true, handler: s.handleStripeOffers, fields: "!id:string", destructive: true},
		{method: GET, path: "/admin/billing/promotion-codes", scope: apikeys.AdminRead, object: "promotion_code_page", description: "List Stripe promotion codes.", stripeRequired: true, handler: s.handleStripeOffers, billingQuery: "starting_after"},
		{method: POST, path: "/admin/billing/promotion-codes", scope: apikeys.AdminWrite, object: "promotion_code", description: "Create a Stripe promotion code.", stripeRequired: true, handler: s.handleStripeOffers, fields: promotionFields, mcpDestructive: true},
		{method: POST, path: "/admin/billing/promotion-codes/archive", scope: apikeys.AdminWrite, object: "promotion_code", description: "Deactivate a Stripe promotion code.", stripeRequired: true, handler: s.handleStripeOffers, fields: "!id:string", destructive: true},
		{method: GET, path: "/admin/billing/invoices", scope: apikeys.AdminRead, object: "invoice_page", description: "List invoices for all current Stripe customers.", stripeRequired: true, handler: s.handleStripeInvoices, billingQuery: "offset"},
		{method: GET, path: "/admin/tenants/{tenant}/billing/invoices", scope: apikeys.AdminRead, object: "invoice_page", description: "List a tenant's Stripe invoices.", stripeRequired: true, handler: s.handleStripeInvoices, billingQuery: "offset"},
		{method: POST, path: "/admin/tenants/{tenant}/billing/apply-coupon", scope: apikeys.AdminWrite, object: "subscription", description: "Apply a coupon to the tenant's current Stripe subscription.", stripeRequired: true, handler: s.handleStripeOffers, fields: "!coupon_id:string", destructive: true},
		{method: GET, path: "/cron", scope: read, object: "cron_job", description: "List this tenant's scheduled jobs.", handler: s.handleCron, list: "items"},
		{method: POST, path: "/cron", scope: sites, object: "cron_job", description: "Create a cron job for an owned site or the tenant's sole active runtime.", handler: s.handleCron, fields: "!schedule:string !command:secret " + cronFields},
		{method: GET, path: "/cron/{id}", scope: sites, object: "cron_job", description: "Read cron settings and the last run output.", handler: s.handleCron},
		{method: PATCH, path: "/cron/{id}", scope: sites, object: "cron_job", description: "Update cron job settings.", handler: s.handleCron, fields: "schedule:string command:secret " + cronFields},
		{method: DELETE, path: "/cron/{id}", scope: sites, object: "cron_job", description: "Delete a cron job.", handler: s.handleCron, destructive: true},
		{method: POST, path: "/cron/{id}/run", scope: sites, object: "cron_job", description: "Queue an immediate run of an enabled cron job.", handler: s.handleCronRun, mcpDestructive: true},
		{method: GET, path: "/sites", scope: read, object: "site", description: "List sites owned by this account.", handler: s.handleMeSites, list: "items"},
		{method: POST, path: "/sites", scope: sites, object: "site", description: "Reserve a site. Upload content separately before deploying.", handler: s.handleMeSites, fields: "!name:string path:string " + siteFields, dryRun: true},
		{method: GET, path: "/sites/{id}", scope: read, object: "site", description: "Read a site configuration.", handler: s.v1Site},
		{method: PATCH, path: "/sites/{id}", scope: sites, object: "site", description: "Change the site runtime and supported version. Queue application without starting draft or stopped sites.", async: true, legacyPath: "/api/me/sites/{id}", handler: s.handleMeSiteSubpath, fields: "!" + siteFields},
		{method: DELETE, path: "/sites/{id}", scope: sites, object: "site", description: "Queue removal of the site and its hosted files.", legacyPath: "/api/me/sites/{id}", handler: s.handleMeSiteSubpath, destructive: true, async: true},
		{method: POST, path: siteFilesPath, scope: sites, object: "site_files", description: "Manage release 0 webroot files. Operations are list, read, download, mkdir, create, edit, upload, move, copy, chmod and delete. Use a relative path or . for the root listing, base64 data for writes, and confirm for deletion. Files are limited to 2 MiB per transfer.", handler: s.v1SiteFiles, fields: "!operation:string !path:string destination:string data:secret mode:string confirm:boolean"},
		{method: GET, path: "/sites/{id}/status", scope: read, object: "site_status", description: "Read the site deployment and live container status.", legacyPath: "/api/me/sites/{id}/status", handler: s.handleMeSiteSubpath},
		{method: POST, path: "/sites/{id}/start", scope: deploy, object: "site", description: "Queue startup of a deployed site.", legacyPath: "/api/me/sites/{id}/start", handler: s.handleMeSiteSubpath, async: true},
		{method: POST, path: "/sites/{id}/restart", scope: deploy, object: "site", description: "Restart the active site's existing containers. Traffic may be interrupted.", legacyPath: "/api/me/sites/{id}/restart", handler: s.handleMeSiteSubpath, async: true},
		{method: POST, path: "/sites/{id}/stop", scope: deploy, object: "site", description: "Queue shutdown of a deployed site. Traffic may be interrupted.", legacyPath: "/api/me/sites/{id}/stop", handler: s.handleMeSiteSubpath, async: true},
		{method: POST, path: "/sites/{id}/deploy", scope: deploy, object: "site", description: "Queue site deployment using the reserved runtime, content and verified domains.", legacyPath: "/api/me/sites/{id}/deploy", handler: s.handleMeSiteSubpath, async: true},
		{method: POST, path: deploymentCollection, scope: deploy, object: "deployment", description: "Queue a Git deployment with an optional one-time build preset override.", async: true, handler: s.handleGitDeployment, fields: "!source:git_source build_preset:string"},
		{method: GET, path: "/sites/{id}/deploy-credential", scope: deploy, object: "deploy_credential", description: "Read the deploy credential configuration and SSH public key.", handler: s.handleDeployCredential},
		{method: PUT, path: "/sites/{id}/deploy-credential", scope: sites, object: "deploy_credential", description: "Set a repository-bound credential or generate an SSH deploy key.", handler: s.handleDeployCredential, fields: "!kind:string !url:string private_key:secret token:secret"},
		{method: DELETE, path: "/sites/{id}/deploy-credential", scope: sites, object: "deploy_credential", description: "Remove the repository credential.", mcpDestructive: true, handler: s.handleDeployCredential},
		{method: GET, path: "/sites/{id}/deploy-webhook", scope: deploy, object: "deploy_webhook", description: "Read deploy webhook configuration.", handler: s.handleDeployHookConfig},
		{method: PUT, path: "/sites/{id}/deploy-webhook", scope: deploy, object: "deploy_webhook", description: "Enable or rotate a deploy webhook. The response contains the one-time secret.", mcpDestructive: true, handler: s.handleDeployHookConfig, fields: "!url:string !branch:string !provider:string"},
		{method: DELETE, path: "/sites/{id}/deploy-webhook", scope: deploy, object: "deploy_webhook", description: "Disable a deploy webhook.", mcpDestructive: true, handler: s.handleDeployHookConfig},
		{method: PUT, path: deploymentCollection, scope: deploy, object: "deployment", description: "Stream a ZIP or gzip-compressed tar archive and queue deployment.", async: true, artifact: true},
		{method: GET, path: deploymentCollection, scope: deploy, object: "deployment", description: "List site deployments.", handler: s.handleSiteDeployment, list: "items"},
		{method: GET, path: deploymentCollection + "/{dep}", scope: deploy, object: "deployment", description: "Read deployment progress.", handler: s.handleSiteDeployment},
		{method: GET, path: deploymentCollection + "/{dep}/logs", scope: deploy, object: "deployment_logs", description: "Read deployment lifecycle events.", handler: s.handleSiteDeployment},
		{method: POST, path: deploymentCollection + "/{dep}/cancel", scope: deploy, object: "deployment", description: "Cancel a queued deployment or interrupt upload, extraction or build before activation.", handler: s.handleSiteDeployment, async: true},
		{method: GET, path: "/sites/{id}/releases", scope: deploy, object: "release", description: "List site releases.", handler: s.handleSiteDeployment, list: "items"},
		{method: POST, path: "/sites/{id}/rollback", scope: deploy, object: "deployment", description: "Activate a retained release, replacing the live release.", mcpDestructive: true, handler: s.handleSiteDeployment, async: true, fields: "release:integer"},
		{method: PUT, path: "/sites/{id}/deployment-settings", scope: sites, object: "deployment_settings", description: "Configure build preset, directories and release retention.", handler: s.handleSiteDeployment, fields: "!retain_releases:integer build_preset:string working_dir:string output_dir:string"},
		{method: POST, path: "/sites/deploy", scope: deploy, object: "deployment", description: "Queue deployment of the tenant site stack.", handler: s.handleMeDeploySites, async: true},
		{method: GET, path: "/sites/{id}/wordpress-versions", scope: read, object: "wordpress_versions", description: "Check the running WordPress core version and available core, plugin, and theme updates from WordPress.org.", legacyPath: "/api/me/sites/{id}/wordpress-versions", handler: s.handleMeSiteSubpath},
		{method: GET, path: "/sites/{id}/wordpress", scope: read, object: "wordpress", description: "Read WordPress installation status and checkpoint.", legacyPath: "/api/me/sites/{id}/wordpress", handler: s.handleMeSiteSubpath},
		{method: POST, path: "/sites/{id}/wordpress", scope: sites, object: "wordpress", description: "Install WordPress on an active PHP site with a verified domain. Explicitly opt in to replacing a non-empty webroot.", legacyPath: "/api/me/sites/{id}/wordpress", handler: s.handleMeSiteSubpath, async: true, mcpDestructive: true, fields: "!title:string !admin_user:string !admin_email:string locale:string confirm_overwrite:boolean"},
		{method: POST, path: "/sites/{id}/wordpress/update", scope: sites, object: "wordpress", description: "Snapshot and update managed WordPress, then automatically restore the snapshot if the update or health check fails.", legacyPath: "/api/me/sites/{id}/wordpress/update", handler: s.handleMeSiteSubpath, async: true, mcpDestructive: true, fields: "!core:string plugins:boolean themes:boolean !confirm:boolean"},
		{method: POST, path: "/sites/{id}/wordpress-resume", scope: sites, object: "wordpress", description: "Resume a WordPress installation or an incomplete update rollback after fixing a host problem.", legacyPath: "/api/me/sites/{id}/wordpress-resume", handler: s.handleMeSiteSubpath, async: true, mcpDestructive: true},
		{method: GET, path: "/sites/{id}/wordpress/staging", scope: read, object: "wordpress_staging", description: "Read the staging link and its current job checkpoint.", legacyPath: "/api/me/sites/{id}/wordpress/staging", handler: s.handleMeSiteSubpath},
		{method: POST, path: "/sites/{id}/wordpress/staging", scope: sites, object: "wordpress_staging", description: "Clone managed WordPress to a subdomain of a verified tenant domain.", legacyPath: "/api/me/sites/{id}/wordpress/staging", handler: s.handleMeSiteSubpath, async: true, mcpDestructive: true, fields: "!hostname:string basic_auth:boolean !confirm:boolean"},
		{method: POST, path: "/sites/{id}/wordpress/staging/push", scope: sites, object: "wordpress_staging", description: "Snapshot live and push files, database or both from staging, with automatic restore on failure.", legacyPath: "/api/me/sites/{id}/wordpress/staging/push", handler: s.handleMeSiteSubpath, async: true, mcpDestructive: true, fields: "!scope:string !name:string !confirm:boolean"},
		{method: POST, path: "/sites/{id}/wordpress/staging/delete", scope: sites, object: "wordpress_staging", description: "Delete the staging clone and its managed database.", legacyPath: "/api/me/sites/{id}/wordpress/staging/delete", handler: s.handleMeSiteSubpath, async: true, mcpDestructive: true, fields: "!confirm:boolean"},
		{method: POST, path: "/sites/{id}/wordpress/staging/resume", scope: sites, object: "wordpress_staging", description: "Resume a staging operation from its last checkpoint.", legacyPath: "/api/me/sites/{id}/wordpress/staging/resume", handler: s.handleMeSiteSubpath, async: true, mcpDestructive: true, fields: "!confirm:boolean"},
		{method: POST, path: wordpressStagingPasswordPath, scope: sites, object: "wordpress_staging_password", description: "Consume the optional staging HTTP basic authentication password once.", legacyPath: "/api/me/sites/{id}/wordpress/staging/password", handler: s.handleMeSiteSubpath, fields: "!confirm:boolean"},
		{method: POST, path: wordpressPasswordPath, scope: sites, object: "wordpress_password", description: "Consume the generated WordPress administrator password once after installation.", legacyPath: "/api/me/sites/{id}/wordpress-password", handler: s.handleMeSiteSubpath},
		{method: GET, path: "/sites/{id}/php", scope: read, object: "site_php", description: "Read saved PHP version and per-site overrides.", legacyPath: "/api/me/sites/{id}/php", handler: s.handleMeSiteSubpath},
		{method: PATCH, path: "/sites/{id}/php", scope: sites, object: "site_php", description: "Update PHP version and overrides. A null setting restores its default. Returns an apply job.", legacyPath: "/api/me/sites/{id}/php", handler: s.handleMeSiteSubpath, async: true, fields: "runtime_version:string settings:php_settings"},
		{method: GET, path: "/sites/{id}/logs", scope: read, object: "site_logs", description: "Read bounded container logs including web access and error streams. Filter by stream, tail, since and until (RFC3339), and literal grep.", legacyPath: "/api/me/sites/{id}/logs", handler: s.handleMeSiteSubpath},
		{method: GET, path: "/sites/{id}/env", scope: read, object: "site_environment", description: "List site environment entries. Secret values are write-only.", handler: s.handleSiteEnvironment},
		{method: GET, path: "/sites/{id}/env/{name}", scope: read, object: "site_environment_entry", description: "Read one environment entry. Secret values are write-only.", handler: s.handleSiteEnvironment},
		{method: POST, path: "/sites/{id}/env", scope: sites, object: "site_environment_entry", description: "Create a variable and queue environment application. Names are uppercase and values cannot contain newlines or NUL.", handler: s.handleSiteEnvironment, fields: "!name:string !value:secret !secret:boolean", async: true},
		{method: PATCH, path: "/sites/{id}/env/{name}", scope: sites, object: "site_environment_entry", description: "Replace the variable value and visibility, then queue environment application.", handler: s.handleSiteEnvironment, fields: "!value:secret !secret:boolean", async: true},
		{method: DELETE, path: "/sites/{id}/env/{name}", scope: sites, object: "site_environment_entry", description: "Remove an environment variable and queue environment application.", handler: s.handleSiteEnvironment, destructive: true, async: true},
		{method: GET, path: "/sites/{site}/domains", scope: read, object: "domain", description: "List active domain claims for a site.", legacyPath: "/api/me/sites/{site}/domains", handler: s.handleMeSiteDomains, list: "items"},
		{method: POST, path: "/sites/{site}/domains", scope: sites, object: "domain", description: "Reserve a hostname and return its DNS ownership challenge.", legacyPath: "/api/me/sites/{site}/domains", handler: s.handleMeSiteDomains, result: "item", fields: "!hostname:string", dryRun: true},
		{method: DELETE, path: "/sites/{site}/domains/{id}", scope: sites, object: "domain", description: "Retire the domain claim and remove its routing.", legacyPath: "/api/me/sites/{site}/domains", handler: s.handleMeSiteDomains, queryID: "domain_id", destructive: true, async: true},
		{method: POST, path: "/domains/{id}/check", scope: sites, object: "domain", description: "Check DNS ownership and queue routing refresh when verification changes.", legacyPath: "/api/me/domains/{id}/check", handler: s.handleMeDomain, result: "item", async: true},
		{method: GET, path: "/domains/{id}/dns-status", scope: read, object: "domain_dns_status", description: "Read cached DNS status for a domain claim.", legacyPath: "/api/me/domains/{id}/dns-status", handler: s.handleMeDomain},
		{method: PATCH, path: "/domains/{id}/routing", scope: sites, object: "domain", description: "Change TLS and canonical redirect settings for a verified site domain.", legacyPath: "/api/me/domains/{id}/routing", handler: s.handleMeDomain, fields: "force_https:boolean canonical:string redirects:redirects", async: true},
		{method: GET, path: "/dns/zones/{domain}/records", scope: dns, object: "dns_records", description: "List editable records in a verified DNS zone. Manual zones list saved publishing instructions.", handler: s.handleDNSZoneRecords},
		{method: POST, path: "/dns/zones/{domain}/records", scope: dns, object: "dns_record_change", description: "Create a DNS record or save an instruction for a manual DNS zone.", handler: s.handleDNSZoneRecords, fields: "!type:string !name:string !content:string !ttl:integer priority:integer"},
		{method: PATCH, path: "/dns/zones/{domain}/records/{record}", scope: dns, object: "dns_record_change", description: "Replace an editable DNS record by ID or update a manual instruction.", handler: s.handleDNSZoneRecords, fields: "!type:string !name:string !content:string !ttl:integer priority:integer"},
		{method: DELETE, path: "/dns/zones/{domain}/records/{record}", scope: dns, object: "dns_record_change", description: "Delete a DNS record or return an instruction for manual removal.", handler: s.handleDNSZoneRecords, destructive: true},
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
		{method: GET, path: "/mail-domains", scope: read, object: "mail_domain", description: "List managed mail domains and their webmail URL when configured.", handler: s.handleMeMailcowDomains, list: "domains"},
		{method: POST, path: "/mail-domains", scope: mail, object: "mail_domain", description: "Queue provisioning of a verified site hostname as a mail domain.", handler: s.handleMeMailcowDomains, result: "domain", fields: "!domain_name:string max_mailboxes:integer max_aliases:integer quota_mb:integer dns_provider:string dns_token:secret", async: true},
		{method: PATCH, path: "/mail-domains/{id}", scope: mail, object: "mail_domain", description: "Configure the DNS provider for a mail domain.", handler: s.handleMeMailcowDomains, queryID: "domain_id", result: "domain", fields: "dns_provider:string dns_token:secret"},
		{method: DELETE, path: "/mail-domains/{id}", scope: mail, object: "mail_domain", description: "Queue deletion of the mail domain and its mail service.", handler: s.handleMeMailcowDomains, queryID: "domain_id", destructive: true, async: true},
		{method: POST, path: "/mail-domains/{id}/dns", scope: dns, object: "mail_dns", description: "Check expected mail DNS records. Set publish to true to publish them through the configured provider.", handler: s.handleMailDNS, queryID: "domain_id", fields: "publish:boolean"},
		{method: GET, path: "/mailboxes", scope: read, object: "mailbox", description: "List managed mailboxes.", handler: s.handleMeMailcowMailboxes, list: "mailboxes"},
		{method: POST, path: "/mailboxes", scope: mail, object: "mailbox", description: "Reserve and provision a mailbox on an active owned mail domain.", handler: s.handleMeMailcowMailboxes, result: "mailbox", fields: "!mailcow_domain_id:id !local_part:string !password:secret display_name:string quota_mb:integer", dryRun: true, async: true},
		{method: PATCH, path: "/mailboxes/{id}", scope: mail, object: "mailbox", description: "Update mailbox settings or reset credentials when required.", handler: s.handleMeMailcowMailboxes, bodyID: "mailbox_id", result: "mailbox", fields: "password:secret display_name:string quota_mb:integer active:boolean", async: true},
		{method: POST, path: "/mailboxes/{id}/reset-password", scope: mail, object: "mailbox_password_reset", description: "Queue a mailbox password reset. Omit the password to generate one returned only in the initial response.", mcpDestructive: true, handler: s.handleMeMailcowMailboxes, bodyID: "mailbox_id", fields: "password:secret", async: true},
		{method: DELETE, path: "/mailboxes/{id}", scope: mail, object: "mailbox", description: "Queue deletion of the mailbox and its mail.", handler: s.handleMeMailcowMailboxes, queryID: "mailbox_id", result: "mailbox", destructive: true, async: true},
		{method: GET, path: "/mailboxes/{id}/usage", scope: read, object: "mailbox_usage", description: "Read live mailbox disk usage in bytes.", handler: s.handleMailUsage, queryID: "mailbox_id"},
		{method: POST, path: "/mailboxes/{id}/webmail", scope: mail, object: "webmail_launch", description: "Create a short-lived mailbox webmail launch. Roundcube SSO returns a one-time token for a POST handoff. Mailcow returns the SOGo login URL because mailbox SSO is not available through the Mailcow API.", handler: s.handleMeWebmailLaunch, queryID: "mailbox_id"},
		{method: GET, path: "/forwarding-rules", scope: read, object: "forwarding_rule", description: "List email forwarding rules.", handler: s.handleMeEmailForwardingRules, list: "items"},
		{method: POST, path: "/forwarding-rules", scope: mail, object: "forwarding_rule", description: "Create a forwarding rule for an owned source address and queue synchronization.", handler: s.handleMeEmailForwardingRules, result: "item", fields: "domain_id:id !source:string !destination:string enabled:boolean", async: true},
		{method: PATCH, path: "/forwarding-rules/{id}", scope: mail, object: "forwarding_rule", description: "Update an existing forwarding rule and queue synchronization.", handler: s.handleMeEmailForwardingRules, bodyID: "rule_id", result: "item", fields: "domain_id:id source:string destination:string enabled:boolean", async: true},
		{method: DELETE, path: "/forwarding-rules/{id}", scope: mail, object: "forwarding_rule", description: "Remove this forwarding rule and queue synchronization.", handler: s.handleMeEmailForwardingRules, queryID: "rule_id", destructive: true, async: true},
		{method: GET, path: "/mail/aliases", scope: read, object: "forwarding_rule", description: "List email forwarding rules.", handler: s.handleMeEmailForwardingRules, list: "items"},
		{method: POST, path: "/mail/aliases", scope: mail, object: "forwarding_rule", description: "Create a forwarding rule for an owned source address and queue synchronization.", handler: s.handleMeEmailForwardingRules, result: "item", fields: "!source:string !destination:string enabled:boolean", async: true},
		{method: PATCH, path: "/mail/aliases/{id}", scope: mail, object: "forwarding_rule", description: "Update an existing forwarding rule and queue synchronization.", handler: s.handleMeEmailForwardingRules, bodyID: "rule_id", result: "item", fields: "source:string destination:string enabled:boolean", async: true},
		{method: DELETE, path: "/mail/aliases/{id}", scope: mail, object: "forwarding_rule", description: "Remove this forwarding rule and queue synchronization.", handler: s.handleMeEmailForwardingRules, queryID: "rule_id", destructive: true, async: true},
		{method: GET, path: "/backups/runs", scope: read, object: "backup_run", description: "List recent backup and restore runs.", handler: s.v1BackupRuns, list: "runs"},
		{method: GET, path: "/backups/{id}", scope: read, object: "backup_run", description: "Read the status and safe result of a backup or restore run.", handler: s.v1BackupRun},
		{method: GET, path: "/backups/assets", scope: read, object: "backup_inventory", description: "List available backup resources and mailbox destinations.", handler: s.handleBackups},
		{method: GET, path: "/backups/snapshots", scope: read, object: "backup_snapshot", description: "List snapshots for target local or s3.", handler: s.handleBackups, list: "snapshots"},
		{method: POST, path: "/backups/runs", scope: backup, object: "backup_run", description: "Queue a backup of tenant resources. Manual backups have a cooldown.", handler: s.handleBackups, async: true},
		{method: POST, path: "/backups/restores", scope: backup, object: "backup_restore", description: "Queue a restore in explicit export, replace or import mode. Replace overwrites site data and import changes the destination.", handler: s.handleBackups, destructive: true, dryRun: true, fields: "!kind:string !resource_id:id !target:string !snapshot:string !mode:string destination_id:id mailbox_id:id", async: true},
		{method: GET, path: "/jobs", scope: read, object: "job", description: "List tenant jobs in descending ID order.", handler: s.v1Jobs, list: "items"},
		{method: GET, path: "/jobs/{id}", scope: read, object: "job", description: "Read a job's current state without reading its private payload.", handler: s.v1Job},
		{method: GET, path: "/jobs/{id}/wait", scope: read, object: "job", description: "Wait for a terminal job state. The current state is returned if the timeout elapses.", handler: s.v1Job},
		{method: GET, path: "/audit-logs", scope: read, object: "audit_log", description: "Read audit entries for the authenticated key creator within this tenant.", handler: s.v1Audit, list: "items"},
		{method: GET, path: "/reseller/overview", scope: apikeys.ResellerRead, object: "reseller_overview", description: "Read this reseller's allocation summary.", handler: s.v1ResellerOverview},
		{method: GET, path: "/reseller/usage", scope: apikeys.ResellerRead, object: "reseller_usage", description: "Read this reseller's current period usage and billing summary.", handler: s.v1ResellerUsage},
		{method: GET, path: "/reseller/customers", scope: apikeys.ResellerRead, object: "reseller_customer", description: "List customers owned by this reseller.", handler: s.v1ResellerCustomers, list: "customers"},
		{method: POST, path: "/reseller/customers", scope: apikeys.ResellerCustomersWrite, object: "reseller_customer", description: "Create a customer owned by this reseller.", handler: s.v1ResellerCustomers, fields: "!client_name:string !password:secret plan_id:id", async: true},
		{method: GET, path: "/reseller/customers/{id}", scope: apikeys.ResellerRead, object: "reseller_customer", description: "Read a customer owned by this reseller.", handler: s.v1ResellerCustomerByID},
		{method: GET, path: "/reseller/plans", scope: apikeys.ResellerRead, object: "reseller_plan", description: "List plans owned by this reseller.", handler: s.v1ResellerPlans, list: "plans"},
		{method: GET, path: "/reseller/plans/{id}", scope: apikeys.ResellerRead, object: "reseller_plan", description: "Read a plan owned by this reseller.", handler: s.v1ResellerPlanByID},
		{method: GET, path: "/reseller/branding", scope: apikeys.ResellerRead, object: "reseller_branding", description: "Read this reseller's white-label branding.", handler: s.v1ResellerBranding},
	}
}
