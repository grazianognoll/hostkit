# HostKit API Documentation

The production API uses the same HTTPS origin as the panel. The development API also listens on `http://localhost:8080`.

Authenticated browser mutations require the `X-CSRF-Token` header from the login response.
Browser sessions use the `hostkit_session` HttpOnly cookie. Integrations can send `Authorization: Bearer hk_live_…` on explicitly scoped routes. Send only one credential per request. See the [API key guide](API-KEYS.md) for the scope table, management endpoints, and limits.

---

## Auth

### POST /api/auth/login
Login with username/password, optional TOTP.

**Request:**
```json
{"username": "admin", "password": "secret", "totp_code": "123456"}
```

**Response (200):**
```json
{"user": {"id": 1, "role": "admin", "username": "admin"}, "csrf_token": "..."}
```

**Response (401, TOTP or recovery code required)**

```json
{"mfa_required": true, "methods": ["totp", "recovery_code"]}
```

Passkey challenges return 200 with `mfa_required`, `methods: ["passkey"]`, `mfa_ticket`, and `passkey_options`.

**Response (403, admin enrollment required)**

```json
{"error": "MFA enrollment required", "code": "mfa_enrollment_required", "csrf_token": "..."}
```

The response sets a session cookie valid for up to 10 minutes. Use it with the returned `X-CSRF-Token` for TOTP enrollment, TOTP verification, or logout. After confirming enrollment, make a fresh login request with the password and a TOTP code.

### POST /api/auth/login/passkey/finish
Complete WebAuthn login assertion.

### POST /api/auth/logout
End current session. Requires CSRF.

---

## Account

### GET /api/me
Returns current user info.

### POST /api/me/sftp/password
Rotate SFTP password. Body: `{"new_password": "..."}` (min 12 chars). Returns 202 + job_id.

### POST /api/me/sftp/password-auth-toggle
Toggle SFTP password auth. Body: `{"enabled": false}`. Requires SSH key for key-only mode.

### GET /api/me/ssh-keys
List SSH keys for current tenant.

### POST /api/me/ssh-keys
Add SSH key. Body: `{"label": "my-key", "key_body": "ssh-ed25519 AAAA..."}`. Returns 202 + job_id.

### DELETE /api/me/ssh-keys/{id}
Delete SSH key. Auto-enables password auth if last key removed. Returns 202 + job_id.

---

## Sites & Domains

### GET /api/me/sites
List sites for current tenant.

### POST /api/me/sites
Create a site with `{"name":"main-site","runtime":"php","runtime_version":"8.4"}`. Returns 201. The default runtime is `static` with an empty version. PHP supports `8.2`, `8.3`, and `8.4` (default), and Node.js supports `22` (default). The webroot uses the numeric site ID, independent of the legacy `path` field.

### PATCH /api/me/sites/{id}

Update the runtime of a site owned by the authenticated tenant. Send `{"runtime":"node","runtime_version":"22"}`. Returns 204.

### POST /api/me/sites/deploy

Queue deployment of the authenticated tenant's site inventory. Returns 202 with `job_id` and `job_status`.

### GET /api/me/sites/{id}/domains
List domains for a site.

### POST /api/me/sites/{id}/domains

Adds a hostname claim with body `{"hostname":"example.com"}`. Returns 202 with `item`, including `VerificationToken`, `VerificationStatus`, `ClaimExpiresAt`, `DNSStatus`, and `Settings`. A pending claim does not reserve the hostname globally.

### DELETE /api/me/sites/{id}/domains?domain_id={id}

Returns 202. A verified claim stays reserved until the agent applies route removal. Its response includes `job_id` and `job_status`.

### POST /api/me/domains/{id}/check

Checks TXT ownership and DNS pointing. Returns 200 with the updated `item` and, when verification succeeds, a routing `job_id` if queued. Requests within the one-minute check window receive 429 with `Retry-After`.

### GET /api/me/domains/{id}/dns-status

Returns the stored DNS pointing result. Use the check endpoint to refresh it.

### PATCH /api/me/domains/{id}/routing

Saves settings with body `{"canonical":"","force_https":true,"redirects":[{"from":"/old","to":"https://example.com/new","code":301}]}`. Use `apex` on a verified `www` hostname or `www` on its verified counterpart. Returns 202 with a routing job for verified domains and 204 for pending claims.

### POST /api/admin/domains/verification

Records approval or revocation with body `{"domain_id":123,"verified":true}`. Requires an administrator session and CSRF token. Approval obeys the global verified hostname constraint and returns 409 on a conflicting owner. Accepted updates return 202 with `job_id` and `job_status`.

### Site operations

- `POST /api/me/sites/{id}/deploy` creates or recreates the selected site's services. `POST /api/me/sites/{id}/start` applies the current settings and starts them.
- `POST /api/me/sites/{id}/stop` stops the site's services. `DELETE /api/me/sites/{id}` removes its services and files from the live webroot.
- `GET /api/me/sites/{id}/status` returns the last confirmed deployment state and live Compose service states, including health and exit codes where available.
- Mutating operations require CSRF and return 202 with `job_id` and `job_status`. `GET /api/me/jobs/{id}` returns a tenant-scoped job status.

---

## Email Forwarding

### GET /api/me/email-forwarding-rules
List forwarding rules + DNS guidance.

### POST /api/me/email-forwarding-rules
Create rule. Body: `{"source": "sales@example.com", "destination": "alice@example.com"}`. Returns 202.

### PATCH /api/me/email-forwarding-rules
Update rule. Body: `{"rule_id": 1, "enabled": false}`. Returns 202.

### DELETE /api/me/email-forwarding-rules?rule_id={id}
Delete rule. Returns 202.

---

## MFA

### POST /api/auth/mfa/totp/enroll
Generate TOTP secret. Returns `{factor_id, secret, otpauth_url}`.

### POST /api/auth/mfa/totp/verify
Verify TOTP code to enable factor. Body: `{"factor_id": 1, "code": "123456"}`.

### POST /api/auth/mfa/passkey/register/begin
Start WebAuthn registration ceremony.

### POST /api/auth/mfa/passkey/register/finish
Complete WebAuthn registration. Body: `{"credential": {...}}`.

---

### GET /api/me/resource-usage

Returns the authenticated tenant's live home usage. The response contains `usage.disk_bytes`, `usage.disk_limit_bytes`, `usage.over_quota`, `usage.container_count`, and `usage.measured_at`. Usage at or above the limit blocks site creation with HTTP 403. HTTP 503 means the tenant agent could not provide a fresh measurement.

### POST /api/me/container-limits

Accepts `cpu_cores` and `memory_mb`. Returns HTTP 202 with the clamped settings and a job ID. The job re-renders the tenant’s per-site Compose files and applies the settings through Compose.

## Admin

### GET /api/admin/ping
Admin health check. Returns `{"status": "admin-ok"}`.

### GET /api/admin/tenants
List all tenants.

### POST /api/admin/tenants
Create tenant + client user + provision job.
```json
{"client_name": "acme", "linux_user": "acme", "password": "long-password"}
```
Returns 202 with tenant, user, and job_id.

### GET /api/admin/tenants/{id}/features
List feature toggles for a tenant.

### PATCH /api/admin/tenants/{id}/features
Upsert feature toggles.
```json
{"features": [{"feature_name": "php", "enabled": true, "limit_value": 512}]}
```

Changes to `max_disk_mb` enqueue a quota update and return `quota_job_id`. Changes to `max_cpu_cores`, `max_memory_mb`, or `max_pids` enqueue Compose reconciliation and return `container_limits_job_id`. Poll these jobs for agent confirmation.

### GET /api/admin/jobs
List recent jobs. Query: `?limit=50`.

### GET /api/admin/jobs/{id}
Get job by ID.

### POST /api/admin/jobs
Enqueue an agent action for the tenant selected by `tenant_id`. Host identity is loaded from storage. An optional `max_attempts` lowers that action's budget. An optional `Idempotency-Key` of 1–128 letters, digits, dots, underscores, colons, or hyphens returns the existing job for the same actor, tenant, and action.
```json
{"action":"collect_resource_usage","input":{},"tenant_id":1}
```

### POST /api/admin/jobs/{id}/retry

Retry an eligible standalone job from `dead`. Returns 204 after requeuing. Jobs whose secrets were scrubbed and resource lifecycle jobs require their dedicated workflow.

### POST /api/admin/jobs/{id}/cancel

Cancel an eligible standalone job in `pending`. Returns 204 after cancellation. Running jobs must finish or expire.

### POST /api/admin/tenants/{id}/reconcile

Queue a signed tenant inventory and drift comparison. Returns 202 with `job_id`. Accepts the same optional `Idempotency-Key` header.

### GET /api/admin/tenants/{id}/reconcile

List open and resolved drift, newest first. Optional `before_id` and `limit` parameters paginate the results. Each item has `kind`, `resource`, `expected`, `actual`, `detected_at`, and `resolved_at`.


### POST /api/admin/impersonation/start
Start impersonating a client user. Body: `{"target_user_id": 1}`.
Impersonated requests use the initiating administrator as the audit actor. Password and authentication factor mutations return 403 during impersonation.
Returns new csrf_token. Creates audit marker.

### POST /api/admin/impersonation/stop
End impersonation session. Clears cookie. Creates audit marker.

### GET /api/admin/audit-logs

Get audit entries newest first. Filters are `tenant_id`, `actor_id`, exact `action`, RFC 3339 `since` and `until`, and exclusive `before_id`. `limit` defaults to 100 and allows up to 500. Mutating and authenticated API key responses include an `X-Request-ID` header for correlation with audit entries. API key audit entries include `via_api_key` with the key ID and public prefix.

### GET /api/admin/mailcow/status
Return the selected backend name, version and last mail checks from the default agent. The route name is shared by Mailcow and Docker Mailserver.

`GET /healthz/mail` returns only readiness and check time.

---

## Mail hosting (requires the `mailcow` feature toggle)

### GET /api/me/mailcow/domains
List mail domains for the current tenant. Mail domain responses and MCP results include `webmail_url` when webmail is configured.

### POST /api/me/mailcow/domains
Queue a mail domain after the tenant verifies its hostname in Sites & Domains. The domain becomes active after confirmation. Accepts `dns_provider` (`manual` or `cloudflare`) and optional `dns_token`.
```json
{"domain_name": "example.com", "max_mailboxes": 10, "quota_mb": 1024}
```
Returns 202 with domain and job_id. Enqueues `mailcow_add_domain` agent action.

### DELETE /api/me/mailcow/domains?domain_id={id}
Queue domain removal. The reservation stays in place until the selected backend confirms removal. Returns 202 and a job ID.

### PATCH /api/me/mailcow/domains?domain_id={id}
Set `dns_provider` and optional `dns_token` for a tenant domain. An empty Cloudflare token selects the operator token.

### POST /api/me/mailcow/dns?domain_id={id}
Send `{"publish":false}` to get expected and observed DNS records and their status. Send `{"publish":true}` for a Cloudflare domain to attempt publishing before checking DNS. The response includes any per-record publication errors.

### POST /api/admin/mailcow/domains/override?tenant_id={id}
Queue domain provisioning on behalf of the specified tenant. Uses the same body and 24-hour DNS proof requirement as the tenant domain POST.

### DELETE /api/admin/mailcow/domains?domain_id={id}&force=true

Queue an audited forced deletion of an active mail reservation. Requires an administrator session and its CSRF token. The agent requires the tenant and domain marker even when force is enabled. Returns 202 with the domain and job IDs.

### GET /api/me/mailcow/usage?mailbox_id={id}
Return the current number of bytes the mail server reports for the tenant's mailbox.

### GET /api/me/mailcow/mailboxes
List mailboxes for current tenant.

### POST /api/me/mailcow/mailboxes
Create mailbox.
```json
{"mailcow_domain_id": 1, "local_part": "admin", "display_name": "Admin", "password": "secure123", "quota_mb": 256}
```
Returns 202 with mailbox and job_id.

### PATCH /api/me/mailcow/mailboxes
Edit mailbox.
```json
{"mailbox_id": 1, "display_name": "New Name", "quota_mb": 512, "active": false}
```
Returns 202 + job_id.

### DELETE /api/me/mailcow/mailboxes?mailbox_id={id}
Delete mailbox. Returns 202 + job_id.

### POST /api/me/mailcow/webmail
Launch webmail for a tenant mailbox. Body: `{"mailbox_id":1}`. Docker Mailserver with Roundcube SSO returns a one-time token and a POST action. Mailcow returns the SOGo login URL and a hint because Mailcow has no mailbox SSO API. The token is single-use, expires in 60 seconds, and is never a mailbox password.

**Mail backend:** All email forwarding rule changes enqueue `mailcow_sync_aliases` jobs to sync aliases to mailcow.

---

## Tenant

### GET /api/tenants/{id}/profile
View tenant profile (admin or matching tenant only).

---

## Health

### GET /healthz
Reports process liveness. Use `GET /readyz` for database, migration and agent checks.

---

## Agent API (Internal)

Base URL: `http://localhost:8081`. Requires `X-Agent-Token` header.

### GET /healthz
Reports process liveness.

### GET /actions
List allowed actions.

### POST /v1/execute
Execute a scoped action. Tenant jobs use the immutable system ID loaded from storage. Database and Unix resource names are bound to that ID. Mailbox requests carry the owned domain.
```json
{"action":"create_linux_user","tenant":"t0000000000000001","job_id":1,"payload":{"tenant_linux_user":"t0000000000000001","unix_uid":20000}}
```

Send `X-Agent-Token`, `X-Agent-Timestamp` (Unix seconds), `X-Agent-Request-ID` (16 random bytes encoded as hex), and `X-Agent-Signature` (hex HMAC-SHA256). Derive the request-signing key with HMAC-SHA256 over `hostkit-agent-execute-v1` using `AGENT_SIGNING_KEY` or the token as the key. Sign the timestamp and request ID, each followed by a newline, then the exact JSON request body. The agent accepts timestamps within 60 seconds and rejects reused request IDs during their validity window. Health and action listing are separate global endpoints.

The signed `POST /v1/ping` is used for readiness. Doctor sends the allowlisted, read-only `host_prerequisites` action with the reserved `hostkit-doctor` identity and empty object payload. Tenant identities cannot invoke that action. Authenticated `GET /actions` lists the current allowlist.

## Tenant backups

- `GET /api/me/backups` returns the signed-in customer's run history and current restore resources. Add `target=local` or `target=s3` to list restic snapshots for that repository.
- `GET /api/admin/backups` returns the per-tenant health and repository sizes. Add `tenant_id` for the same run and snapshot views available to a customer.
- `POST /api/me/backups` or `POST /api/admin/backups?tenant_id=123` with `{"action":"backup"}` queues a manual backup. Mutations require CSRF. A successful enqueue returns HTTP 202 with `job_id`. Ongoing backup or restore work returns HTTP 409. Manual backup rate limiting returns HTTP 429.
- For restore, post `{"action":"restore","restore":{...}}`. The restore object requires `kind` (`web`, `mysql`, `postgres` or `mail`), `resource_id`, `target`, the full `snapshot` ID, `mode` and `confirm:true`. Modes are `export` for every kind, `replace` for web, and `import` for databases and mail. Database import requires the same-engine `destination_id`. A mail request can specify `mailbox_id` to select one current mailbox. Poll run history for the outcome. [Tenant backups](BACKUP.md)

### Operations monitoring

- `GET /healthz` reports process liveness. Backend `GET /readyz` reports dependency readiness with HTTP 200 or 503 and sanitized check states.
- `GET /api/admin/health` returns readiness, a sampled queue summary, dead letters, open drift and recent alerts. Optional `dead_before` and `drift_before` use the returned `next_dead` and `next_drift` as pagination cursors. The endpoint requires an admin session.
- Metrics are served at `GET /metrics` on a separate listener. See [Operations core](OPERATIONS.md) for configuration and alerting.


## Plans and billing usage

These endpoints require an admin session and the usual CSRF header for mutations.

| Method and path | Behavior |
| --- | --- |
| `GET /api/admin/plans` | Lists the catalog. |
| `POST /api/admin/plans` | Creates a plan and returns it with HTTP 201. |
| `GET /api/admin/plans/{plan}` | Reads one plan by its numeric ID. |
| `PUT /api/admin/plans/{plan}` | Replaces a plan and queues changed controls for assigned tenants. |
| `DELETE /api/admin/plans/{plan}` | Deletes an unassigned plan and returns HTTP 204. The default and assigned plans return HTTP 409. |
| `GET /api/admin/tenants/{tenant}/plan` | Returns the assigned plan, explicit overrides, effective limits, current panel counts and the last daily storage measurements if available. |
| `PATCH /api/admin/tenants/{tenant}/plan` | Accepts `plan_id`, an `overrides` object, or both. Assigning a plan keeps existing overrides. An override value of `null` restores inheritance for that field. Omitted keys retain their values. |
| `GET /api/admin/tenants/{tenant}/billing/usage?from=2026-11-01&to=2026-12-01` | Returns the requested UTC days, daily records, and `summary` by metric with `samples`, `peak` and `average`. The start is inclusive, the end exclusive, and the maximum range is two years. Unknown measurements are null and excluded from aggregates. |

Plan creation and replacement require a `name` and a lowercase hyphenated `slug`. Optional fields include `active` (default true), `price_cents` (default zero), `currency` (default USD), `interval` (`monthly`, `yearly`, or `none`), and `limits`. These price fields are metadata. Omitted plan limits take the defaults below. The legacy admin feature update route still translates known numeric quota fields into overrides.

| Limit key | Default |
| --- | ---: |
| `max_sites` | 10 |
| `max_domains` | 20 |
| `max_databases` | 5 |
| `max_database_users` | 10 |
| `max_database_size_mb` | 1,000,000 MiB per database |
| `max_mailboxes` | 2,147,483,647 per tenant |
| `mailcow_mailboxes` | 10 per mail domain |
| `mailcow_mailbox_quota_mb` | 256 MiB |
| `mailcow_quota_mb` | 1,024 MiB per mail domain |
| `mailcow_aliases` | 50 per mail domain |
| `max_disk_mb` | 10,240 MiB |
| `max_cpu_cores` | 2 |
| `max_memory_mb` | 1,024 MiB |
| `max_pids` | 256 |
| `backup_interval_days` | 1 |
| `backup_start_minute_utc` | 120 |
| `backup_window_minutes` | 180 |
| `backup_keep_daily` | 7 |
| `backup_keep_weekly` | 4 |
| `backup_keep_monthly` | 6 |

Billing deliveries contain `id`, `type`, `tenant_id`, `occurred_at` (Unix seconds), and `data`. Supported types are `tenant.created`, `tenant.suspended`, `tenant.unsuspended`, `tenant.deleted`, `plan.changed` and `usage.daily`. Plan events include the new plan and overrides. Usage events include the daily record. Lifecycle events carry an empty data object. See [Operations](OPERATIONS.md) for signing, retries, and configuration.

### Admin tenant detail and billing outbox

- `GET /api/admin/billing/outbox?offset=0` lists recent deliveries across all tenants, including deleted tenants.

- `GET /api/admin/tenants/{tenant}` returns that tenant's identity and service state.
- `GET /api/admin/tenants/{tenant}/billing/outbox?offset=0` returns up to 50 delivery summaries and `delivery_enabled`. It omits event payloads.
- `POST /api/admin/tenants/{tenant}/billing/outbox` with `{"event_id":"..."}` makes a failed, pending delivery for that tenant eligible again and returns 204. It returns 409 when delivery is disabled or the event is ineligible. The original event ID and attempt count remain unchanged.
