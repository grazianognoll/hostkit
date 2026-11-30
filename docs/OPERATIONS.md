# Operations core

Apply the numbered panel migrations and deploy matching backend and agent versions. Stop old workers before applying the queue migrations. Existing running rows have no lease and become eligible for recovery when the new worker starts. The Linux agent needs the same host tools and service credentials described in [Tenant isolation](ISOLATION.md), [Managed customer databases](DATABASES.md), and [Email hosting](EMAIL.md).

## Jobs and recovery

The workers claim ready jobs and serialize dispatch per tenant. A claim has a five-minute lease and renews it every minute. On startup and during normal polling, either worker can reclaim an expired lease for its queue. A stale claim cannot finish or reschedule a reclaimed job. A pending job in backoff retains its place in the tenant queue.

Retryable actions use exponential backoff with jitter. The first delay ranges from 2.5 to 5 seconds. It doubles on later failures up to a 300-second ceiling. The attempt budget includes the initial dispatch and crashed attempts. Exhausted agent jobs move to `dead` with the most recent error. Invalid payloads and other terminal workflow errors can use `failed`. An interrupted restore requires destination verification and ends in `failed` without automatic replay. Backup jobs keep their one-attempt policy.

| Attempt budget | Actions and replay behavior |
| --- | --- |
| 5 | `collect_resource_usage`, `collect_access_stats`, `site_status`, and tenant inventory read current state. The internal PostgreSQL quota repair remeasures usage and applies the existing quota policy. |
| 3 | `create_linux_user` checks the assigned UID and primary group before converging. `rotate_sftp_password` reapplies the same password and SSH policy. `set_sftp_password_auth` and `sync_authorized_keys` write the desired settings and key list. `set_disk_quota` reapplies current limits. `set_tenant_suspension` resumes work from the job-specific host record. `site_start` and `site_stop` converge on running or stopped state. `site_deploy` uses Compose convergence on retry and skips the initial force-recreate flag. |
| 3 | MySQL and PostgreSQL database/user create, drop, grant, and revoke use scoped conditional DDL or reapply the same credential or ACL. Managed jobs verify that the recorded operation is current. |
| 3 | `mailcow_add_domain` checks the existing reservation marker. `mailcow_edit_mailbox` reapplies the stored name, quota, and active flag. `mailcow_delete_mailbox` accepts an already-absent mailbox on confirmation. |
| 1 | Other actions, including mailbox creation, alias synchronization, tenant deletion, backup, and restore. These require the applicable resource workflow after an ambiguous result. |

`POST /api/admin/jobs` and the on-demand reconcile route accept `Idempotency-Key`. Use the same key for repeated submissions of the same intent and a fresh key for new work. The key is scoped to the actor, tenant, and action. Reuse returns the original job even if the submitted contents differ. Periodic scans and automated corrections also use stored keys. Resource-specific endpoints have their own reservation or lifecycle rules and do not use this header. A lease and a database idempotency key do not provide an atomic commit across the panel and an external service. An agent call interrupted before confirmation can have applied its changes.

List jobs at `GET /api/admin/jobs`. The admin retry and cancel routes accept standalone disk-limit and read-only jobs. Retry is allowed from `dead` for payloads without scrubbed credentials. Cancel is allowed from `pending`. Use the applicable tenant, database, website, mail, or backup workflow for other jobs. Terminal payloads remain scrubbed.

## Reconciliation

`HOSTKIT_RECONCILE_INTERVAL` defaults to `30m`. Set it to `0` to disable periodic scans. Enabled intervals must be at least one minute. The backend spaces tenant scans through the interval with jitter. `POST /api/admin/tenants/{id}/reconcile` queues a scan immediately, and `GET` on that path returns drift history. The scan runs in the tenant queue.

The signed agent probe reports Unix account and groups, the suspension marker, configured filesystem quota limits, Compose service states, and Traefik host rules. For configured database engines it reports prefixed databases and accounts, login state, MySQL database-level ACLs, PostgreSQL database CONNECT and public-schema ACLs, and PostgreSQL database quota state. For Mailcow it checks explicitly scoped domains, mailboxes, and tracked aliases. It does not expose password material, arbitrary container labels, or unmanaged mailbox contents.

New Mailcow domains carry a tenant-qualified reservation marker. A legacy domain with only a numeric HostKit reservation marker is reported as unverified in inventory until an operator verifies and updates its description to `HostKit tenant <system_id> domain <panel_domain_id>`. Check the tenant and existing domain reservation against the panel before updating the marker.

The reconciler records the first observation of a drift condition and marks it resolved after a later confirming probe. Unavailable probes create report entries and preserve unresolved drift for the affected service. It can queue repairs for a missing Unix account or required group, missing or stopped services of an active site, wrong disk limits, an inconsistent suspension marker for tenants without managed mail, and PostgreSQL quota-lock drift. Repairs use current panel resources and are deduplicated per drift record. Unexpected services, routes, users, databases, and grants are report-only. The reconciler also reports missing databases, mailboxes, and routes, along with mail limit drift. It leaves repair decisions about those resources to the operator. Existing periodic database usage checks remain the primary quota enforcement loop and share the PostgreSQL repair implementation.

Linux quota reporting uses `xfs_quota` on XFS and quota-tools on ext4. Verify the configured filesystem, mount flags, and CLI output on the target host before relying on automatic correction. See the [Debian XFS quota manual](https://manpages.debian.org/trixie/xfsprogs/xfs_quota.8.en.html) and the [quota-tools manual source](https://kernel.googlesource.com/pub/scm/utils/quota/quota-tools/%2B/e61d46c65899ced9599c93a6128f19d8759fcad8/quota.1).

## Quotas

Site and domain counts, database and database-user counts, mailbox counts and allocations, and per-source-domain alias counts are checked in the same tenant transaction as the write. PostgreSQL locks the tenant row and SQLite starts an immediate write transaction. Feature updates use the same lock. For SQLite deployments serving concurrent requests, use a DSN such as `file:./hostkit.db?_pragma=busy_timeout(10000)` so competing writes can wait for the lock. The database-user cap is `max_database_users`, default 10. Alias counts include disabled aliases and count unique source addresses. The disk measurement and site insertion also share the transaction. The host can still receive writes independently of panel transactions. Kernel quotas are the enforcement layer for those writes.

## Audit

Mutation middleware records the effective actor, tenant when resolved, HTTP method and route, result, peer IP, user agent, and a server-generated `X-Request-ID`. Unauthenticated requests use actor ID 0. Explicit resource events and terminal job outcomes share the same audit table. Audit details omit request bodies, cookies, and authorization headers, and redact sensitive JSON fields. Audit records reject updates in the database. The daily purge removes expired records according to `HOSTKIT_AUDIT_RETENTION_DAYS`, a positive integer that defaults to 365.

Use `GET /api/admin/audit-logs` with `tenant_id`, `actor_id`, `action`, `since`, `until`, `before_id`, and `limit`. Times are RFC 3339. The start is inclusive and the end exclusive. For the next page, pass the last record ID as `before_id`. A failed request-level audit write is logged server-side. Request middleware and the mutation itself are separate database writes.
