# HostKit API keys

API keys let scripts, agents, and integrations use selected HostKit API operations over HTTPS. Customers manage keys under **Account → API keys**. Administrators create administrator keys and review or revoke keys across the panel under **Platform → API keys**.

## Create and use a key

1. Sign in directly to the panel, open **API keys**, and select **Create API key**.
2. Select the smallest set of permissions the integration needs. Set an expiration and, for integrations with fixed egress addresses, restrict those addresses with an IPv4 or IPv6 CIDR allowlist.
3. Enter your current password. Copy the displayed key to a secret manager and confirm that you have stored it. HostKit displays the credential only in the creation response.
4. Send the key in the Authorization header. Use a session cookie only for browser sessions and leave it out of bearer requests.

```sh
printf 'Authorization: Bearer %s\n' "$HOSTKIT_API_KEY" | curl --header @- https://panel.example/api/v1/sites
```

The credential format is `hk_live_<prefix>_<secret>`. The prefix is 10 random lower-case base32 characters and identifies the key in inventories and audit entries. The secret is 32 random bytes encoded as unpadded base64url. Treat the full key as a password. Keep it in a secret manager and use your integration's secret injection mechanism.

The [customer API v1](API-V1.md) accepts customer bearer keys and rejects session authentication. Use `/api/v1/openapi.json` for the exact v1 route and scope contract, and `/llms.txt` for agent recipes.

Use **Connect an agent** on the customer API keys page to copy an MCP configuration. HTTP MCP uses the existing key authentication, scopes, IP allowlists and budgets. Audit metadata includes `via: mcp` for HTTP MCP. The CLI and stdio MCP use the v1 API. [Agent setup](AGENTS.md) · [CLI](CLI.md)

## Scopes

Choose each scope explicitly. Add `read` for general inventory or to poll worker jobs. Some operation-specific reads use their service scope, including cron job detail with `sites:write`. For example, a site deployer can have `read` and `deploy`, while creating, deleting, or editing sites also requires `sites:write`.

| Scope | Authorized requests |
| --- | --- |
| `read` | GET for site listings and status, site domains and domain DNS status, database listings, database users and grants, forwarding rules, mail domains, mailboxes and usage, backups, job status, resource usage, and customer audit activity. |
| `sites:write` | Create, delete, and configure sites, add and remove site domains, check domain ownership, and change domain routing. |
| `deploy` | Deploy the tenant stack or deploy, start, and stop individual sites. |
| `databases:write` | Create and manage databases, database users, remote access settings and grants. Requires the tenant's database feature (`mysql`). |
| `mail:write` | Change mail domains, mailboxes and forwarding rules. Requires the tenant's `mailcow` feature. |
| `dns:write` | Edit verified zones through `/api/v1/dns/zones/{domain}/records`. Checking and publishing mail DNS still requires the tenant's `mailcow` feature. [Customer DNS records](DNS-API.md) |
| `backups:write` | Start backups and restore snapshots when backups are enabled. |
| `billing:read` | GET on `/api/me/billing` for plan and subscription data. |
| `admin:read` | GET on exactly `/api/admin/tenants`, `/api/admin/jobs`, `/api/admin/health`, and `/api/admin/plans`. |
| `admin:write` | Reserved. Grants zero routes. |

Administrator keys are a separate credential class created by administrator sessions. They have no tenant and accept only administrator scopes. Reseller keys are created by reseller sessions, bind to one reseller, and accept only `reseller:read`, `reseller:customers:write` and `reseller:plans:write`. All routes use an explicit key allowlist. Sign-in and sign-out, profile and password changes, MFA and recovery, SFTP password and SSH key management, key management, impersonation, billing checkout and portal, and tenant administration mutations require their existing authentication flows.

## Management endpoints

Use a direct session cookie and the `X-CSRF-Token` header on mutations. The admin endpoints below require an administrator session.

| Method and path | Purpose |
| --- | --- |
| POST `/api/me/api-keys` | Creates a key. Pass `name`, `scopes`, `current_password`, and optionally `expires_in_days`, `ip_allowlist`, and `rate_limit_per_minute`. Returns the public `item` and the full credential in `secret` once. |
| GET `/api/me/api-keys` | Lists public key metadata for the tenant, or the administrator's own administrator keys. Also returns the available scopes and configuration limits for the form. |
| DELETE `/api/me/api-keys/{id}` | Revokes one key within the caller's management boundary. Repeating the request succeeds. |
| POST `/api/me/api-keys/revoke-all` | Revokes every key for the tenant, or the caller's own administrator keys. |
| GET `/api/admin/api-keys` | Lists public key metadata across tenants and administrators. |
| DELETE `/api/admin/api-keys/{id}` | Revokes a key anywhere in the panel. |
| POST `/api/admin/tenants/{tenant}/api-keys/revoke-all` | Revokes every key for a tenant. |

`expires_in_days` defaults to 90 and accepts integers from 1 through 365. If enabled by an operator, pass the string `"never"` for a non-expiring key. The allowlist accepts up to 32 CIDRs. Omitting it permits any client IP. Names support up to 100 UTF-8 bytes.

## Security and operation

- HostKit stores HMAC-SHA256 of the secret with a server-side pepper. These credentials have 256 bits of random entropy, so HMAC provides an inexpensive fixed-size verifier. Human-chosen passwords use Argon2id. Unknown prefixes and incorrect secrets use the same verifier path and response. Authentication checks the currently stored creator, tenant, expiry, and revocation. A disabled creator's keys are revoked, deleting the creator removes their keys, and tenant suspension blocks all their keys.
- Untrusted peer proxy headers are ignored. Configure `TRUSTED_PROXY_CIDRS` with only the proxies authorized to forward client IPs. HostKit applies the allowlist to the resulting client IP.
- The default is 60 requests per minute per key. Each API process uses a token bucket with the per-key rate as both its burst capacity and per-minute refill, plus the existing tenant limiter. Limits are applied per API process. A throttled request receives `429` and a `Retry-After` header. Creation requires a separate rate-limited password check.
- Customer tenants can have 20 active keys by default. The same limit applies per administrator for administrator keys. Expired and revoked keys stay in the inventory and release their active quota.
- The audit log records key requests with `via_api_key` containing the numerical ID and public prefix. Key creation and revocation are audited. Requests that prove possession of an expired, revoked, or disallowed-IP key produce rate-limited rejection events. Last-used time and IP update at most once per minute per key.
- Invalid, expired, and revoked credentials receive `401`. IP restrictions, tenant suspension, missing scopes, and use on session-only routes receive `403`. Requests with both a session cookie and a bearer key receive `400`.

### Environment

| Variable | Behavior |
| --- | --- |
| `HOSTKIT_API_KEY_PEPPER` | Optional dedicated high-entropy pepper of at least 32 bytes. For example, generate it with `openssl rand -hex 32` and store it with other server secrets. Use the same value on every API instance. |
| `HOSTKIT_SECRET_KEY` | Existing service encryption key. If a dedicated pepper is absent, the API derives one using HKDF-SHA256 with the label `hostkit/api-keys/pepper/v1`. |
| `HOSTKIT_DEV_MODE` | When set to `1` and neither key variable is present, uses an ephemeral pepper and existing API keys stop authenticating on restart. Without a configured pepper outside development, key authentication and creation are unavailable. |
| `HOSTKIT_API_KEY_MAX_ACTIVE` | Active key cap, default 20, valid range 1–1000. |
| `HOSTKIT_API_KEY_MAX_RATE_PER_MINUTE` | Server rate ceiling, default 300, valid range 60–10000. |
| `HOSTKIT_API_KEY_ALLOW_NON_EXPIRING` | Set to `1` to allow creating keys with no expiration. |
| `TRUSTED_PROXY_CIDRS` | Comma-separated CIDRs of trusted proxies used to resolve the client IP. |

### Rotate or respond to a leak

For planned rotation, create a replacement with matching or narrower scopes, update and test the integration, then revoke the old key. Reserve an active-key slot for the overlap. Changing the effective pepper invalidates all existing credentials. Plan to reissue keys if the pepper changes.

For a leak, immediately revoke the affected key or use **Revoke all keys** if the exposure is uncertain. An administrator can revoke a tenant's entire inventory through the management API. Review the affected prefixes and times in audit activity, then issue replacements and update integrations.
