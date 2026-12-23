# HostKit customer API v1

Use the panel's HTTPS origin and the `/api/v1/` base path. Discover the contract at `/api/v1/openapi.json` and agent recipes at `/llms.txt`. These documents and the error catalogue at `/api/v1/errors` are public and cacheable.

Create an API key in the panel with the scopes listed for the intended operations. Customer keys serve tenant resources. Administrator keys serve the scoped billing routes below. Send the key as an Authorization bearer credential and omit cookies. Browser sessions, SSH key management, account password changes and key management use the panel. Legacy `/api/me/*` endpoints retain their own contracts.

## Requests and responses

- Send JSON objects on writes with `Content-Type: application/json`. Use strings for resource IDs, snake_case field names, and RFC 3339 timestamps.
- Successful responses contain `data` and `request_id`. Each top-level resource has an `id` and `object`. Lists return `has_more` and `next_cursor` and order items by descending ID. Request `limit=1` through `limit=200` (default 50), then pass the opaque cursor as `cursor` on the same collection with the same filters. A cursor identifies a position in the current listing, which can change as resources are added or removed.
- Supply `X-Request-ID` to correlate requests. Accepted IDs contain 1–100 letters, digits, periods, underscores or hyphens. Every response includes this header. Each retry or replay can have its own request ID.
- `X-RateLimit-Limit` and `X-RateLimit-Remaining` describe the current key's token bucket. `X-RateLimit-Reset` is a Unix timestamp for replenishment. The headers contain zero when no key budget was applied, including on public discovery routes. Tenant rate limits and operation-specific cooldowns can also return 429. Honor `Retry-After` and `error.retry_after_seconds`.
- Errors have `error.code`, `message`, `hint`, `param` (nullable), `docs_url`, and `retryable`. Missing scopes return 403 with `required_scope`. Quota errors include `limit` and `current` when those values are available. Missing or foreign resource IDs return the same 404. Only a caller that proves possession of a key receives its expiry or revocation state.

`GET /account` returns `data.key` with the authenticated key’s public `prefix`, currently usable `scopes`, and `expires_at` (null for no expiry). Customer keys with `read` also receive tenant and plan details. Administrator keys with `admin:read` or `admin:write` receive only credential metadata and can also use `GET /admin/account`. OpenAPI marks both operations with `x-key-metadata`.

## Safe writes and retries

Use a fresh `Idempotency-Key` header of 1–255 printable ASCII characters for each intended write. The API reserves a key for 24 hours per tenant and API credential, comparing the method, path, normalized query parameters and exact body bytes. Retry with the original credential and identical request. A completed replay returns the stored status and body with the current request ID and `Idempotent-Replay: true`. Private values omitted on replay are indicated by `data.secret_redacted: true`. Request bodies and credentials are excluded from the replay store. The store uses keyed digests for keys and request fingerprints and saves a redacted response.

A different request using the same key returns 422 `idempotency_key_reuse`. An identical request still in progress returns 409 `idempotency_in_progress`. If the API process stops between performing the operation and saving the response, the reservation continues to block re-execution until it expires. Check jobs and the target resource before starting a new operation. Replays reflect the original response. Use job links for current state.

Destructive operations require the JSON boolean `"confirm": true` or `?confirm=true`. Read the operation description before confirming. Restore also requires an explicit `mode`. Backup exports create a new directory in the tenant home, site replacement changes live files, and database import stages into the specified destination database. See [backup modes](BACKUP.md) before selecting a destination.

Use `?dry_run=true` when creating a site, site domain, database or mailbox to get a validated preview under current limits. Successful previews return `dry_run: true` and `valid: true`. They reserve no resources, issue no DNS challenges and enqueue no jobs. Rate limiting and request auditing still apply. A future create request checks current state again.

## Jobs

A queued operation responds with 202 and a `data.job` object containing the job ID, status, and `self` and `wait` links. Use `read` scope to fetch a job or its wait link. Status is `pending`, `running`, `succeeded`, `failed` or `canceled`. Wait returns 200 and `done: false` if its deadline passes before a terminal result. The default wait is 30 seconds, with a 60-second maximum.

Add `?wait=30s` to a mutation to wait inline for a queued job using that mutation's scope. The API returns 200 with the operation's terminal job status or 202 at timeout. Check the job status even when HTTP returns 200. Each API process admits up to four simultaneous waits per key and 128 total. At capacity, a wait URL returns 429 and a queued mutation returns 202 with `job.wait_limited: true`. Backup jobs can include snapshot identifiers and restore destinations where available. Job results omit raw provider errors.

The usage response includes measured disk and container counts when available, plus plan CPU and memory budgets. Current and remaining CPU or memory are null because the panel does not collect those measurements.

## Cron jobs

| Operation | Scope |
| --- | --- |
| `GET /cron` | `read` |
| `POST /cron`, `GET /cron/{id}`, `PATCH /cron/{id}` | `sites:write` |
| `DELETE /cron/{id}`, `POST /cron/{id}/run` | `sites:write` |

Create with `schedule` and `command`. Optionally supply `site_id` (a string), `timezone` (default `UTC`), `timeout_seconds` (default 60) or `enabled` (default true). Patch the fields you want to change. Set `tenant_wide: true` on a patch to remove a site binding. List and mutation responses omit private command text and output. Read the individual resource to retrieve them.

Delete requires `confirm=true`. The run endpoint returns 202 and the cron resource, with no general worker job ID or inline wait. Poll the cron resource for `requested_at` and the latest `last_status`, `last_run_at`, `last_exit_code` and `last_output`. Reuse the same idempotency key when retrying a run request. [Scheduling and runtime details](CRON.md)

## Examples

Set `PANEL` to the panel's HTTPS origin. Load `HOSTKIT_API_KEY` through your secret manager. This shell function passes the credential to curl on stdin.

```sh
hk() {
  printf 'Authorization: Bearer %s\n' "$HOSTKIT_API_KEY" | curl -sS -H @- "$@"
}

hk "$PANEL/api/v1/usage"

hk -H 'Content-Type: application/json' -H 'Idempotency-Key: create-docs-site-1' \
  -d '{"name":"docs","runtime":"static"}' "$PANEL/api/v1/sites"
```

Use the returned site ID. Upload files through the existing [SFTP workflow](WEBSITES.md), attach a hostname, and publish the TXT verification token at `_hostkit-challenge.<hostname>`.

```sh
hk -H 'Content-Type: application/json' -H 'Idempotency-Key: docs-domain-1' \
  -d '{"hostname":"docs.example.com"}' "$PANEL/api/v1/sites/$SITE_ID/domains"

hk -X POST -H 'Idempotency-Key: verify-docs-domain-1' \
  "$PANEL/api/v1/domains/$DOMAIN_ID/check"
hk "$PANEL/api/v1/domains/$DOMAIN_ID/dns-status"

hk -X POST -H 'Idempotency-Key: deploy-docs-site-1' \
  "$PANEL/api/v1/sites/$SITE_ID/deploy?wait=30s"
```

For a database, create it via `POST /databases` with a name, engine and optional `size_limit_mb`. Create a user via `POST /database-users` with the same engine and a supplied password. Submit `database_id`, `user_id` and `privilege` to `POST /database-grants` after both jobs succeed. The returned database and user names include the tenant prefix.

For mail, verify a hostname, provision it with `POST /mail-domains`, and call `POST /mail-domains/{id}/dns` with `publish: false` for DNS expectations or `publish: true` for a configured publishing provider. Create a mailbox with `POST /mailboxes`, passing `mailcow_domain_id`, `local_part`, and a supplied password. Open webmail with `POST /mailboxes/{id}/webmail`. Roundcube SSO returns a one-time token; Mailcow returns the SOGo login URL. Use the existing mail provider and ownership setup. [Mail setup](EMAIL.md)

```sh
hk -X POST -H 'Idempotency-Key: backup-before-upgrade-1' "$PANEL/api/v1/backups/runs"
hk "$PANEL/api/v1/backups/assets"
hk "$PANEL/api/v1/backups/snapshots?target=local"

hk -H 'Content-Type: application/json' -H 'Idempotency-Key: restore-docs-export-1' \
  -d "{\"kind\":\"web\",\"resource_id\":\"$SITE_ID\",\"target\":\"local\",\"snapshot\":\"$SNAPSHOT_ID\",\"mode\":\"export\",\"confirm\":true}" \
  "$PANEL/api/v1/backups/restores"
```

## Operator setup

Apply the SQLite or PostgreSQL migrations with the normal upgrade procedure. Use the existing [API-key configuration](API-KEYS.md#environment), with a stable pepper shared by all API instances so digests and cursors remain valid across instances and restarts. Key budgets and wait slots are local to each process. The database coordinates replay reservations across processes.

Route `/api/*`, `/llms.txt`, and `/mcp` to the Go API. The systemd production and Compose-only Traefik overlays include these routes. [Agent setup](AGENTS.md) If the panel uses Next.js as its proxy, set `HOSTKIT_API_UPSTREAM` at build time and runtime. Keep external proxy response deadlines long enough for the operation and its requested wait. Next.js allows up to 100 seconds for its upstream rewrites. API key scopes, feature toggles, mail, DNS, backup, and agent configuration remain prerequisites for the corresponding operations.

## Site operations

| Scope | Operation | Behavior |
| --- | --- | --- |
| `read` | `GET /sites/{id}/env` or `GET /sites/{id}/env/{name}` | Read metadata and non-secret values |
| `sites:write` | `POST /sites/{id}/env` | Create a variable with `name`, `value`, and explicit `secret` |
| `sites:write` | `PATCH /sites/{id}/env/{name}` | Replace `value` and `secret` |
| `sites:write` | `DELETE /sites/{id}/env/{name}?confirm=true` | Remove a variable |
| `sites:write` | `PATCH /sites/{id}` | Queue a validated runtime change. Supported versions are PHP 8.2, 8.3 and 8.4, and Node 22 |
| `deploy` | `POST /sites/{id}/restart` | Restart existing containers for an active site |
| `read` | `GET /sites/{id}/php` | Read the saved PHP version and overrides |
| `sites:write` | `PATCH /sites/{id}/php` | Update the PHP version or overrides and queue an apply job |
| `read` | `GET /sites/{id}/logs?tail=200&stream=access` | Return recent logs in `data.text` |

PHP configuration accepts `runtime_version` and a `settings` object with string values. Use a JSON `null` value to restore the default for a setting. For example:

```json
{"runtime_version":"8.4","settings":{"memory_limit":"32M","max_execution_time":"60","extensions":"intl,gd","display_errors":null}}
```

Omitted settings retain their saved values. Check the apply job for the live result. [PHP settings and image setup](WEBSITES.md#php-settings)

Site log streams are `access` (web stdout), `error` (web stderr), and `php` (FPM stderr). `all` is the default. Legacy `stdout` and `stderr` selectors still combine matching containers. Use `since` and `until` RFC3339 timestamps and `grep` for a case-sensitive literal substring of up to 256 UTF-8 bytes. Filtering runs after masking and applies within the bounded tail.

Environment mutations return the apply job. Use the job status to confirm application. A successful job for a draft or stopped site saves the change for its next deployment or start. Secret values are write-only. Environment list results use `data.entries`. Read the [website operations guide](WEBSITES.md#environment-and-logs) for value limits, Compose requirements and log retention.

Log reads accept `tail` from 1 to 5,000, optional RFC 3339 `since`, and `stream` set to `all`, `stdout` or `stderr`. The tenant shares a dedicated log bucket across its API keys and panel sessions.

## DNS, mail and backups

- Manage verified customer zones with `dns:write`. Manual zones return publication instructions. [Customer DNS records](DNS-API.md)
- List aliases using `GET /mail/aliases` with `read`. Use `mail:write` to create an alias or update and delete it by ID. The source hostname must be an active, verified managed mail domain. An alias can change its local part or destination within the same source domain. Mailcow and Docker Mailserver use their existing managed-alias synchronization and limits.
- Use `PATCH /mailboxes/{id}` to edit `quota_mb`. Use `POST /mailboxes/{id}/reset-password` with `mail:write` for a password rotation. Supply `password` or omit it to generate one. The generated password appears only in the original response. Save it securely and wait for the job to succeed before using it.
- Use `GET /backups/{id}` with `read` for run details. Call `POST /backups/restores?dry_run=true` with `backups:write` using the intended selection. The preview resolves owned source and destination resources and describes the replacement or import without queueing work. It does not contact the repository to confirm snapshot contents or availability. Use the snapshot listing before confirming a restore.

## Site deployments

Upload a raw ZIP or tar.gz with `PUT /sites/{id}/deployments` using the `deploy` scope. Send `application/zip` or `application/gzip` and use the normal idempotency and job wait options. For example, with the authenticated `hk` helper above:

```sh
hk -X PUT -H 'Content-Type: application/gzip' -H 'Idempotency-Key: docs-artifact-1' \
  --data-binary @site.tar.gz "$PANEL/api/v1/sites/$SITE_ID/deployments"
```

Read the returned job or poll the deployment and its `logs` link. Use `GET /sites/{id}/releases` to list releases and `POST /sites/{id}/rollback` to activate a retained release. [Deployment API and limits](DEPLOYS.md)

Queue a Git deployment with `POST /sites/{id}/deployments` and the `deploy` scope. This mutation supports the usual idempotency key and job wait options.

```sh
hk -X POST -H 'Content-Type: application/json' \
  -d '{"source":{"type":"git","url":"https://github.com/org/repo.git","ref":"refs/heads/main"}}' \
  "$PANEL/api/v1/sites/$SITE_ID/deployments"
```

Use `PUT /sites/{id}/deploy-credential` with `sites:write` to store a write-only HTTPS token or generate/import an SSH deploy key. `GET /sites/{id}/deploy-credential` accepts `deploy` and returns the public key and configuration only. Credential deletion requires `sites:write`.

With `deploy`, `GET /sites/{id}/deploy-webhook` returns webhook configuration, `PUT` enables or rotates the hook with a one-time secret, and `DELETE` disables it. The PUT rejects idempotency keys. The provider posts to the returned `/hooks/deploy/...` path on the HTTPS API origin and authenticates with the configured webhook secret. [Git deployment and webhook setup](DEPLOYS.md)

### Administrator customer deletion

`GET /api/v1/admin/tenants/{id}/deletion` previews the inventory and returns status and checkpoints once queued. POST on the same route requires a JSON boolean `confirm: true`, the exact customer `name`, and optional `backups: "keep" | "purge"`. It returns HTTP 202 when queued. The CLI name-only form uses POST on `/api/v1/admin/tenants/deletion` with the same body. All routes require an administrator key with `admin:write`. Repeat POST with the original backup choice after a failed step. [Customer deletion](TENANT-DELETION.md)

## Site files

`POST /api/v1/sites/{id}/files` uses `sites:write` for release 0 browsing and file changes. A root listing takes `{"operation":"list","path":"."}` and returns `data.entries` and `data.truncated`. Read and download return base64 in `data.data`. Mutations require a relative path, and deletion also requires `confirm: true`. Requests with an `Idempotency-Key` are rejected for this endpoint. [Complete file operation contract](FILES.md)

## Customer notification preferences

`GET /api/v1/notifications/preferences` requires `read`. `PATCH /api/v1/notifications/preferences` requires `notifications:write` and accepts at least one of `quota` and `certificate` as Boolean fields. The authenticated key owner determines whose preferences are used. [Customer notifications](NOTIFICATIONS.md)

### WordPress

- `POST /sites/{id}/wordpress` (`sites:write`) queues installation. The JSON body requires `title`, `admin_user`, and `admin_email`. Optional `locale` selects a localized build, and `confirm_overwrite: true` allows replacement of a non-empty webroot.
- `GET /sites/{id}/wordpress` (`read`) returns the installation and job states, saved installation phase, current recorded version, and administrator username when available. `update_job_id`, `update_phase`, `update_status`, and `update_reason` describe the latest managed update.
- `GET /sites/{id}/wordpress-versions` (`read`) checks the active install. It returns `installed_version` and the latest WordPress.org core version as `available_version` and `latest_version`, including when the site is already on that version. If WordPress.org is unreachable, the installed version is returned with `check_failed: true`. Extension checks return `plugin_updates` and `theme_updates` as counts when available, including zero. A failed extension check sets `extension_check_failed: true`.
- `POST /sites/{id}/wordpress/update` (`sites:write`) queues an update and returns 202. Send `core` as `minor`, `major`, or `none`, optional `plugins` and `themes` booleans, and JSON `confirm: true`. Select at least one update. The update phases are snapshot (0), update (1), health check (2), restore (3), and finished (4). A successful restore after failure records `rolled_back` with a reason and finishes the update job as failed.
- `POST /sites/{id}/wordpress-resume` (`sites:write`) resumes a failed install that reached provisioning or retries an incomplete rollback after automatic retries are exhausted.
- `POST /sites/{id}/wordpress-password` (`sites:write`) consumes the encrypted administrator password once after success. It returns 404 when unavailable and rejects `Idempotency-Key`.

Staging mutations use the live site ID, require `sites:write` and a JSON body with `confirm: true`. Asynchronous staging requests return 202 with a job reference.

- `GET /sites/{id}/wordpress/staging` (`read`) returns the link, hostname, operation, checkpoint, and job status. An absent link returns `ready: false`.
- `POST /sites/{id}/wordpress/staging` creates a clone. Supply `hostname` under a verified tenant domain and optionally set `basic_auth: true`.
- `POST /sites/{id}/wordpress/staging/push` snapshots live, then copies the specified `scope` of `files`, `database`, or `both`. Supply the exact live site `name`.
- `POST /sites/{id}/wordpress/staging/delete` deletes the clone and its managed resources.
- `POST /sites/{id}/wordpress/staging/resume` retries a dead staging job from its last checkpoint, including an incomplete push rollback.
- `POST /sites/{id}/wordpress/staging/password` consumes the optional HTTP password once. A successful response contains `username` and `password`. The route rejects `Idempotency-Key` and returns 404 when credentials are unavailable.

MCP exposes `get_wordpress_staging`, `create_wordpress_staging`, `push_wordpress_staging`, `delete_wordpress_staging`, and `resume_wordpress_staging`. Use the panel, CLI, or API to claim the HTTP password.


[WordPress setup and recovery](WORDPRESS.md)

## Stripe billing

| Method and path | Scope | Behavior |
| --- | --- | --- |
| `GET /api/v1/billing/invoices` | `billing:read` | List invoices for the authenticated tenant’s current Stripe customer. |
| `GET /api/v1/admin/billing/invoices` | `admin:read` | List cached invoices across tenants. |
| `GET /api/v1/admin/tenants/{tenant}/billing/invoices` | `admin:read` | List cached invoices for the specified tenant. |
| `GET /api/v1/admin/billing/coupons` and `GET /api/v1/admin/billing/promotion-codes` | `admin:read` | List offers in the configured Stripe account. |
| `POST /api/v1/admin/billing/coupons` and `POST /api/v1/admin/billing/promotion-codes` | `admin:write` | Create a coupon or promotion code. |
| `POST /api/v1/admin/billing/{coupons,promotion-codes}/archive` | `admin:write` | Archive by `id` with `confirm: true`. |
| `POST /api/v1/admin/tenants/{tenant}/billing/apply-coupon` | `admin:write` | Apply `coupon_id` to the bound subscription with `confirm: true`. |

Invoice pages return `data.items` and `data.next_offset`. Pass that offset in `?offset=` when present. Invoice timestamps use Unix seconds and amounts use minor units. Offer pages return `data.items` and `data.has_more`. Pass the last item’s ID in `?starting_after=` when there are more results. Offer writes accept `Idempotency-Key` for identical retries. Authenticated Stripe-specific routes return 404 when billing is disabled. [Stripe billing setup](BILLING.md)
