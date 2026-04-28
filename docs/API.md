# HostKit API Documentation

Base URL: `http://localhost:8080`

All mutating endpoints require the `X-CSRF-Token` header (value from login response).
Session is managed via `hostkit_session` HttpOnly cookie.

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

**Response (200, MFA required):**
```json
{"mfa_required": true, "methods": ["totp"]}
```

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
Create site. Body: `{"name": "main-site"}`. Returns 201.

### GET /api/me/sites/{id}/domains
List domains for a site.

### POST /api/me/sites/{id}/domains
Add domain. Body: `{"hostname": "example.com"}`. Returns 202 + job_id.

### DELETE /api/me/sites/{id}/domains?domain_id={id}
Remove domain. Returns 202 + job_id.

### GET /api/me/domains/{id}/dns-status
Check DNS resolution status for a domain.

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

### GET /api/admin/jobs
List recent jobs. Query: `?limit=50`.

### GET /api/admin/jobs/{id}
Get job by ID.

### POST /api/admin/jobs
Enqueue job manually.
```json
{"action": "rotate_sftp_password", "input": {"tenant_linux_user": "acme"}, "tenant_id": 1}
```

### POST /api/admin/impersonation/start
Start impersonating a client user. Body: `{"target_user_id": 1}`.
Returns new csrf_token. Creates audit marker.

### POST /api/admin/impersonation/stop
End impersonation session. Clears cookie. Creates audit marker.

### GET /api/admin/audit-logs
List recent audit logs. Query: `?limit=100`.

### GET /api/admin/mailcow/status
Check mailcow integration status.

---

## Mailcow (requires `mailcow` feature toggle)

### GET /api/me/mailcow/domains
List mailcow domains for current tenant.

### POST /api/me/mailcow/domains
Add domain to mailcow.
```json
{"domain_name": "example.com", "max_mailboxes": 10, "quota_mb": 1024}
```
Returns 202 with domain and job_id. Enqueues `mailcow_add_domain` agent action.

### DELETE /api/me/mailcow/domains?domain_id={id}
Remove domain from mailcow. Returns 202 + job_id.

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

**Feature toggle behavior:** When `mailcow` feature is enabled for a tenant, email forwarding rule changes (via `/api/me/email-forwarding-rules`) automatically enqueue `mailcow_sync_aliases` jobs instead of `update_mail_forwarding` Postfix map writes.

---

## Tenant

### GET /api/tenants/{id}/profile
View tenant profile (admin or matching tenant only).

---

## Health

### GET /healthz
Returns `{"status": "ok", "db": "ok"}`. Returns 503 if DB is unreachable.

---

## Agent API (Internal)

Base URL: `http://localhost:8081`. Requires `X-Agent-Token` header.

### GET /healthz
Agent health check (includes clients_root writability).

### GET /actions
List allowed actions.

### POST /v1/execute
Execute an action.
```json
{"action": "create_linux_user", "job_id": 1, "payload": {"tenant_linux_user": "acme"}}
```

**Allowed actions:** `create_linux_user`, `scaffold_tenant_files`, `deploy_tenant_stack`, `rotate_sftp_password`, `set_sftp_password_auth`, `sync_authorized_keys`, `update_domain_routing`, `update_mail_forwarding`, `mailcow_add_domain`, `mailcow_delete_domain`, `mailcow_add_mailbox`, `mailcow_edit_mailbox`, `mailcow_delete_mailbox`, `mailcow_sync_aliases`.
