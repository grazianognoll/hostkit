# Operations core

Apply the numbered panel migrations and deploy matching backend and agent versions. Stop old workers before applying the queue migrations. Existing running rows have no lease and become eligible for recovery when the new worker starts. The Linux agent needs the same host tools and service credentials described in [Tenant isolation](ISOLATION.md), [Managed customer databases](DATABASES.md), and [Email hosting](EMAIL.md).

## Jobs and recovery

The general, backup, and cPanel import workers claim ready jobs and serialize dispatch per tenant. A claim has a five-minute lease and renews it every minute. On startup and during normal polling, either worker can reclaim an expired lease for its queue. A stale claim cannot finish or reschedule a reclaimed job. A pending job in backoff retains its place in the tenant queue.

Retryable actions use exponential backoff with jitter. The first delay ranges from 2.5 to 5 seconds. It doubles on later failures up to a 300-second ceiling. The attempt budget includes the initial dispatch and crashed attempts. Exhausted agent jobs move to `dead` with the most recent error. Invalid payloads and other terminal workflow errors can use `failed`. An interrupted restore requires destination verification and ends in `failed` without automatic replay. Backup jobs keep their one-attempt policy.

| Attempt budget | Actions and replay behavior |
| --- | --- |
| 5 | `collect_resource_usage`, `collect_access_stats`, `site_status`, and tenant inventory read current state. The internal PostgreSQL quota repair remeasures usage and applies the existing quota policy. |
| 3 | `create_linux_user` checks the assigned UID and primary group before converging. `rotate_sftp_password` reapplies the same password and SSH policy. `set_sftp_password_auth` and `sync_authorized_keys` write the desired settings and key list. `set_disk_quota` reapplies current limits. `set_tenant_suspension` resumes work from the job-specific host record. `site_start` and `site_stop` converge on running or stopped state. `site_deploy` uses Compose convergence on retry and skips the initial force-recreate flag. |
| 3 | MySQL and PostgreSQL database/user create, drop, grant, and revoke use scoped conditional DDL or reapply the same credential or ACL. Managed jobs verify that the recorded operation is current. |
| 3 | `mailcow_add_domain` checks the existing reservation marker. `mailcow_edit_mailbox` reapplies the stored name, quota, and active flag. `mailcow_delete_mailbox` accepts an already-absent mailbox on confirmation. |
| 1 | Other actions, including mailbox creation, alias synchronization, backup, and restore. These require the applicable resource workflow after an ambiguous result. |

`POST /api/admin/jobs` and the on-demand reconcile route accept `Idempotency-Key`. Use the same key for repeated submissions of the same intent and a fresh key for new work. The key is scoped to the actor, tenant, and action. Reuse returns the original job even if the submitted contents differ. Periodic scans and automated corrections also use stored keys. Resource-specific endpoints have their own reservation or lifecycle rules and do not use this header. A lease and a database idempotency key do not provide an atomic commit across the panel and an external service. An agent call interrupted before confirmation can have applied its changes.

List jobs at `GET /api/admin/jobs`. The admin retry and cancel routes accept standalone disk-limit and read-only jobs. Retry is allowed from `dead` for payloads without scrubbed credentials. Cancel is allowed from `pending`. Use the applicable tenant, database, website, mail, or backup workflow for other jobs. Terminal payloads remain scrubbed.

## cPanel imports

Use the [cPanel migration runbook](MIGRATION-CPANEL.md) to provision private staging and the agent delivery mount. The dedicated import page supports cancellation of pending requests and resuming exhausted website-copy jobs.

## Reconciliation

`HOSTKIT_RECONCILE_INTERVAL` defaults to `30m`. Set it to `0` to disable periodic scans. Enabled intervals must be at least one minute. The backend spaces tenant scans through the interval with jitter. `POST /api/admin/tenants/{id}/reconcile` queues a scan immediately, and `GET` on that path returns drift history. The scan runs in the tenant queue.

The signed agent probe reports Unix account and groups, the suspension marker, configured filesystem quota limits, Compose service states, and Traefik host rules. For configured database engines it reports prefixed databases and accounts, login state, MySQL database-level ACLs, PostgreSQL database CONNECT and public-schema ACLs, and PostgreSQL database quota state. For Mailcow and DMS it checks explicitly scoped domains, mailboxes, and tracked aliases. It does not expose password material, arbitrary container labels, or unmanaged mailbox contents.

New Mailcow domains carry a tenant-qualified reservation marker. A legacy domain with only a numeric HostKit reservation marker is reported as unverified in inventory until an operator verifies and updates its description to `HostKit tenant <system_id> domain <panel_domain_id>`. Check the tenant and existing domain reservation against the panel before updating the marker.

The reconciler records the first observation of a drift condition and marks it resolved after a later confirming probe. Unavailable probes create report entries and preserve unresolved drift for the affected service. It can queue repairs for a missing Unix account or required group, missing or stopped services of an active site, wrong disk limits, an inconsistent suspension marker for tenants without managed mail, and PostgreSQL quota-lock drift. Repairs use current panel resources and are deduplicated per drift record. Unexpected services, routes, users, databases, and grants are report-only. Existing periodic database usage checks remain the primary quota enforcement loop and share the PostgreSQL repair implementation.

### Recreate missing resources

Set these variables on the API and worker process. Compose passes them through from the deployment environment or its `.env` file.

| Variable | Default | Effect |
| --- | --- | --- |
| `HOSTKIT_RECONCILE_RECREATE` | `off` | `off` keeps the existing reconciliation behavior. `report` marks candidates in drift history without queueing writes. `on` queues eligible recreations. |
| `HOSTKIT_RECONCILE_RECREATE_DATABASES` | `false` | Managed MySQL and PostgreSQL databases. |
| `HOSTKIT_RECONCILE_RECREATE_DB_USERS` | `false` | Managed database logins and recorded MySQL hosts. |
| `HOSTKIT_RECONCILE_RECREATE_GRANTS` | `false` | Managed MySQL database grants and PostgreSQL database and schema grants. |
| `HOSTKIT_RECONCILE_RECREATE_MAIL` | `false` | Active managed domains, previously confirmed mailboxes, and aliases with recorded provider IDs. |
| `HOSTKIT_RECONCILE_RECREATE_ROUTING` | `false` | Verified routes on running, active sites. |
| `HOSTKIT_RECONCILE_RECREATE_PER_HOUR` | `5` | Maximum recreation jobs admitted per tenant in a rolling hour. Failed and interrupted jobs spend a slot. |
| `HOSTKIT_RECONCILE_RECREATE_MAX_MISSING` | `20` | Open the circuit when one tenant inventory shows more missing entries than this threshold. A MySQL account or grant can contribute an entry per host. |

Start in `report` with the classes you intend to enable. In **Admin → Health** or a tenant’s drift history, **Recreate now** requests a fresh inventory and one recreation by drift ID, independent of the mode and class switches. API callers can use `POST /api/admin/tenants/{id}/reconcile?drift_id={drift_id}` with an admin session and CSRF token. Automatic and manual requests both require an active tenant, a successful probe for the affected resource and its prerequisites, an open missing drift item, and a current panel reservation. Both use the same rate limit and circuit breaker. When the circuit opens, check the assigned agent and the affected service endpoints before investigating storage loss or raising the threshold.

A recreated database or mailbox starts empty. Use a verified backup to recover data. Quota-blocked databases and their grants require operator recovery so a recreation cannot bypass the block. MySQL database recreation also requires a clean database-level ACL in MySQL. A dropped database can leave ACLs behind that would take effect if the name were reused. PostgreSQL roles are created with `NOLOGIN`. Each recreated MySQL host account is created locked with a randomly generated password. Mailboxes get a randomly generated, undisclosed password and a panel password-reset flag. The tenant sets a new password in **Databases** or **Mailboxes**. Database recovery resets the password for all recorded hosts of the selected user. The panel clears the reset flag only after the agent confirms the password change. Mail retains the recorded mailbox activation and quota so an active mailbox can receive new deliveries while awaiting a password reset.

Alias recovery adds only the missing address and retains the other provider IDs. Routing refreshes only the running site's web service through Compose and can replace that service container to apply labels. Its site data and volumes are retained. The refresh refuses a site whose observed routes would be withdrawn. Unexpected resources, foreign mail aliases, and non-missing drift are left untouched by recreation.

On confirmation, drift history records the resolution reason `recreated` and audit records identify the `reconciler` actor. The `hostkit_reconcile_recreation_total{class,outcome}` counter tracks decisions and outcomes. Circuit breaks and required password resets appear in the existing alert history and use `ALERT_WEBHOOK_URL` when configured. Tenant webhooks can subscribe to `credentials.reset_required`. Alerts and job records contain no replacement passwords. If a host call was interrupted or could not be confirmed, check the service and drift history before requesting another attempt.

Linux quota reporting uses `xfs_quota` on XFS and quota-tools on ext4. Verify the configured filesystem, mount flags, and CLI output on the target host before relying on automatic correction. See the [Debian XFS quota manual](https://manpages.debian.org/trixie/xfsprogs/xfs_quota.8.en.html) and the [quota-tools manual source](https://kernel.googlesource.com/pub/scm/utils/quota/quota-tools/%2B/e61d46c65899ced9599c93a6128f19d8759fcad8/quota.1).

## Quotas

Site and domain counts, database and database-user counts, mailbox counts and allocations, and per-source-domain alias counts are checked in the same tenant transaction as the write. PostgreSQL locks the tenant row and SQLite starts an immediate write transaction. Plan changes and legacy quota updates use the same tenant lock. For SQLite deployments serving concurrent requests, use a DSN such as `file:./hostkit.db?_pragma=busy_timeout(10000)` so competing writes can wait for the lock. The database-user cap is `max_database_users`, default 10. Alias counts include disabled aliases and count unique source addresses. The disk measurement and site insertion also share the transaction. The host can still receive writes independently of panel transactions. Kernel quotas are the enforcement layer for those writes.

## Audit

Mutation middleware records the effective actor, tenant when resolved, HTTP method and route, result, resolved client IP, user agent, and a server-generated `X-Request-ID`. Unauthenticated requests use actor ID 0. Explicit resource events and terminal job outcomes share the same audit table. Audit details omit request bodies, cookies, and authorization headers, and redact sensitive JSON fields. Audit records reject updates in the database. The daily purge removes expired records according to `HOSTKIT_AUDIT_RETENTION_DAYS`, a positive integer that defaults to 365.

Use `GET /api/admin/audit-logs` with `tenant_id`, `actor_id`, `action`, `since`, `until`, `before_id`, and `limit`. Times are RFC 3339. The start is inclusive and the end exclusive. For the next page, pass the last record ID as `before_id`. A failed request-level audit write is logged server-side. Request middleware and the mutation itself are separate database writes.

## Health checks

Use the backend `GET /healthz` for process liveness and `GET /readyz` for readiness. Readiness returns HTTP 503 if a required check is unavailable. Its JSON contains status values for database connectivity, the full embedded migration manifest for the selected database driver, the default agent's authenticated ping, and optional mail and DNS checks. Optional checks return `disabled` until configured. Agent and DNS provider probes share their results for five seconds. Backend startup still requires a reachable database and successful job-secret backfill. Apply the SQLite or PostgreSQL migrations before starting the API.

Deploy matching backend and agent versions. The agent serves dependency-free liveness at `GET /healthz`. The backend checks the agent with a signed, replay-protected `POST /v1/ping` and uses the same ping for registered agents. Use the same `AGENT_SIGNING_KEY` on both sides.

Set `HOSTKIT_MAIL_BACKEND` and `HOSTKIT_MAIL_HOST` on the backend and agent. The API samples the selected provider’s version, service health and connectivity to SMTP, submission and IMAPS every minute. A failed, stale or mismatched probe fails readiness. Mailbox usage probes require the tenant-qualified domain reservation. [Mail configuration](EMAIL.md)

Set `HOSTKIT_CLOUDFLARE_TOKEN` to enable the deployment-level DNS provider check. Set `HOSTKIT_DNS_HEALTH_ZONE` to check that the token can find and read records from a specific zone. With only a token, the check verifies its active status. Tenant-managed DNS tokens are outside global readiness. The readiness response reports status only.

## Metrics and alerts

Prometheus scraping, listener security, metric names, dashboards, and alert recommendations are in [Observability](OBSERVABILITY.md). Set `METRICS_ADDR` independently for each process. Defaults are `127.0.0.1:9090` on the backend and `127.0.0.1:9091` on the agent. `HOSTKIT_METRICS_ADDR` overrides that address when set. Set `METRICS_TOKEN` or `HOSTKIT_METRICS_TOKEN` to require `Authorization: Bearer <token>` on `/metrics`. Keep this listener on loopback or a protected monitoring network. Use TLS termination if scrapes cross an untrusted network. The Compose variables are `BACKEND_METRICS_ADDR` and `AGENT_METRICS_ADDR` with an optional shared `METRICS_TOKEN`. The example Compose stack leaves these ports unpublished. For a scraper on the same Compose network, bind to the container interfaces and point Prometheus at the service names.

The backend instruments HTTP route patterns and refreshes queue, drift, and default agent observations every 30 seconds. Terminal job outcomes and reconciler runs represent the trailing hour. Dead letters are the current dead state. Backup failures represent the trailing 24 hours. Tenant observations run every five minutes, subject to probe completion. Backup labels use the tenant system ID, certificate labels use the panel domain ID, and registered agent labels use the panel agent ID. Queue actions and drift kinds use fixed label sets. The agent records allowlisted action counts, durations, errors, and rejected signatures and scopes.

Disk quota observations come from signed tenant usage probes. Database observations use the database usage worker's persisted measurements and enforcement state. Mail quota probes compare observed mailbox usage with mailbox and domain limits. Counts represent confirmed overages, so an unavailable measurement can leave an overage unobserved. Certificate probes connect to TCP port 443 for active verified website domains and report the matching leaf's expiry, including expired certificates. They use public DNS answers and report probe failures separately. Certificate expiry observation alone does not establish trust-chain validity. For disk pressure from the backend itself, set `HOSTKIT_MONITOR_DISK_PATH` to a filesystem visible to the backend. For storage mounted only on an agent host, scrape node_exporter there.

Use [the Prometheus example](../deploy/prometheus/prometheus.yml) with [alert rules](../deploy/prometheus/alerts.yml). Adjust scrape targets and configure Alertmanager for external routing. Defaults include a 100-job backlog, oldest job over 15 minutes, a failure rate over 10 percent after at least five completions in the last hour, open dead letters, backup age beyond its configured schedule plus two hours (26 hours for daily backups, measured from tenant creation until its first success), backup failures, TLS leaf expiry within 14 days, tenant quota overages, mail health, drift open over an hour, and disk pressure below 10 percent available. Dashboard queries and the HTTP error-rate recommendation are listed in [Observability](OBSERVABILITY.md).

## Built-in notifications and admin view

The installed conditions also produce local alert history at `/admin/health`. Prometheus applies its own hold times. The built-in evaluator samples every 30 seconds, deduplicates by condition and resource, and resends active alerts after `ALERT_COOLDOWN` (one hour by default). The database atomically claims each send and stores cooldowns and the 100 most recent delivery attempts across replicas and restarts. A condition can notify again after recovery. Recovery requires a complete snapshot and two minutes without an observation from a replica. The frontend uses the existing admin session, MFA and CSRF rules. It offers dead-letter retry for eligible jobs, tenant reconciliation, and filtered audit history. Use the dedicated resource workflow for other dead letters.

For webhook delivery, set `ALERT_WEBHOOK_URL` and `ALERT_WEBHOOK_SECRET` (at least 32 bytes). The backend sends POST JSON with `name`, optional `resource`, and `at`. Verify `X-HostKit-Signature` as `sha256=<hex HMAC-SHA256>` of the exact `X-HostKit-Timestamp` Unix timestamp, a newline, and the unmodified request body. Check timestamp freshness and make receiving actions idempotent. HTTPS is required. Redirects and environment HTTP proxies are disabled. The client checks resolved addresses at dial time and connects to a validated numeric address while verifying TLS against the URL hostname. Set `ALERT_ALLOW_PRIVATE=1` only when delivering to a trusted internal HTTPS receiver. Delivery failures appear in recent alerts and are retried on a later poll. A process that exits after claiming an alert leaves a `claimed` history entry, and the cooldown still applies.


## Plans and quota changes

The migrations seed the default plan and copy enabled, non-null legacy limits into tenant overrides. Existing feature switches still control service availability. New tenants inherit the default plan. Admins can create plans, assign one to a tenant, and set or clear individual overrides with the admin API. Deactivating a plan prevents new assignments. Existing assignments continue to use its limits. The default plan must stay active. Assigned plans cannot be deleted.

Plan and override changes update admission checks immediately. Changes to disk, container, database-size, and managed-mail controls queue tenant-scoped jobs in the same transaction. Workers read current limits when they run. Container limits and MySQL quota changes that cannot run during suspension are queued when the tenant resumes. A lowered count cap blocks new allocations while existing resources remain in service. The per-database size cap is applied together with the database's own configured size limit. Schedule changes reevaluate backup eligibility immediately when backups are enabled, and retention applies on the next backup. The existing schedule worker reads the effective policy each minute.

Mail changes lower existing mailbox allocations before lowering the domain limit and apply increases after updating the domain. The worker shares the domain budget when the previous allocations exceed it. Existing mailboxes retain a minimum allocation of 1 MiB. Mailcow requires its count limits to cover existing objects and its domain edit API treats a zero alias limit as unchanged. On reapplication, the agent sends a positive alias cap, with a minimum of one and a floor set by existing aliases. The panel enforces the requested admission caps. Verify the tenant-qualified reservation marker for older Mailcow domains before applying plan changes. Inspect failed jobs and reconciliation drift for allocations or domains that Mailcow rejects. [Mailcow quota implementation](https://github.com/mailcow/mailcow-dockerized/blob/master/data/web/inc/functions.mailbox.inc.php)

## Usage and billing webhooks

For incoming Stripe webhooks and subscription enforcement, see [Stripe billing](BILLING.md). The usage sampler and outbound HostKit billing webhook are configured independently.

The backend takes one snapshot per active or suspended tenant per UTC day. It checks for missing snapshots on startup and every five minutes, subject to probe completion. Disk, database and mailbox byte totals come from scoped agent probes. Backup storage comes from restic's deduplicated raw-data size on configured targets when backups are enabled and a repository credential exists. Unavailable measurements are stored as null, including MySQL usage during suspension. The sampler records successful fields alongside unavailable ones. It does not backfill days while HostKit was offline. Resource counts include panel records, including pending ones. The invoice-period API reports sample counts, peaks, averages and daily records so downstream billing can choose its own policy for missing data.

Set `BILLING_WEBHOOK_URL` to a public HTTPS receiver and `BILLING_WEBHOOK_SECRET` to a key of at least 32 bytes. The outbox stores lifecycle, plan and daily usage events even when delivery is disabled. Pending events are eligible when a receiver is configured. The database stores attempts, next attempt time, lease, delivery timestamp and the latest error in `billing_outbox`. Failures retry indefinitely with exponential backoff starting at five seconds and capped at one hour. A crashed worker's lease expires after one minute. Delivery is at least once. Deduplicate by the signed body’s `id`, also sent as `X-HostKit-Event-ID`. Delivery order can differ from event time. The sender uses the same signing format and public-only DNS-checked dialer as alert delivery. Existing tenants do not receive retroactive creation events. The `tenant.deleted` hook reflects completed cleanup and a soft-deleted tenant record. [Customer deletion](TENANT-DELETION.md)

## Trusted reverse proxies

Set `TRUSTED_PROXY_CIDRS` on the backend to a comma-separated list of CIDRs for proxies authorized to supply forwarding headers. The default empty value uses the direct peer. For a trusted peer, HostKit walks `X-Forwarded-For` from right to left, skips malformed IP literals and trusted hops, and uses the first untrusted IP. It uses the peer if no address qualifies or the combined header exceeds 4096 bytes. Forwarded ports and IPv6 zone identifiers are ignored. The resolved IP is used for request audits, session metadata, login throttling and password-reset rate limits.

If Traefik is directly internet-facing, leave its forwarded-header trust unset so it discards incoming client-supplied forwarding headers. If a load balancer precedes Traefik, configure that load balancer's actual egress addresses in `entryPoints.websecure.forwardedHeaders.trustedIPs` and on any other entry point receiving its traffic. The corresponding static CLI flag is `--entrypoints.websecure.forwardedheaders.trustedips=192.0.2.10/32` with your upstream addresses substituted. Keep Traefik's `forwardedHeaders.insecure` disabled. On HostKit, trust the source address Traefik actually uses to reach the backend and any authorized upstream proxy entries that should be skipped. Restrict direct access to the backend and keep trusted CIDRs narrow. [Traefik v3.6 entry point settings](https://doc.traefik.io/traefik/v3.6/reference/install-configuration/entrypoints/)

## Admin plans, tenant details and billing

Use **Plans** to create or edit a plan, assign it to a tenant, and set numeric overrides. Clearing an override restores the plan's value. The default plan is always active. Delete an unused non-default plan without a Stripe Price from the catalog.

Open a tenant from **Tenants** to manage service status and plan limits and check usage, recent drift and audit. A successful `create_linux_user` job moves a `provisioning` tenant to `active`. Paid signups stay `pending_payment` until checkout is verified. **Reconcile now** queues an inventory job, which also reattaches shared database containers to active site networks. Review the job result and refresh the page to see updated drift. Tenant backup controls use the same permissions and confirmation as the global backup panel.

Use **Billing** to see each tenant’s billing provider, subscription status and next renewal. Select a tenant, inspect daily usage for a UTC date range, or check delivery state and attempts. Clear the tenant selection to see all deliveries, including events for deleted tenants. The end date is exclusive. Missing measurements are absent from summary samples. **Retry** moves a pending failed delivery's next attempt to the current time, preserving its event ID and attempt count. The worker still handles delivery and can schedule later retries on failure.

## Customer deletion

Use the deletion preview and keep the assigned agent, DNS credentials, billing provider, and backup targets available until the relevant cleanup steps finish. [Customer deletion and recovery](TENANT-DELETION.md)

## Customer email delivery

In **Admin → Notifications**, check recent delivery attempts, relay acceptance, skips and dead letters. SMTP mail uses a separate leased outbox from the operator alert and billing webhook queues. If SMTP acceptance is uncertain, the delivery is dead-lettered and the relay logs can establish whether it was accepted. [Delivery states and operator setup](NOTIFICATIONS.md)
