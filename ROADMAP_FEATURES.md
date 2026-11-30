# HostKit — Feature Roadmap

Prioritized backlog of all planned features, improvements, and known gaps.

---

## P0 — v1.0.0 Blockers (all complete)

| Task | Status | Details |
|------|--------|---------|
| Password reset flow | Done | Admin generates token via `POST /api/admin/password-reset`, client consumes via `POST /api/auth/reset-password`. Frontend at `/auth/reset-password`. 1-hour expiry, single-use. |
| Feature limit enforcement | Done | Site creation checks `max_sites`, domain creation checks `max_domains`, mailbox creation checks `max_mailboxes`. Returns 403 when limit exceeded. Limits set via feature toggles. |
| Client password change | Done | `POST /api/me/password` with current password verification. Frontend at `/settings/password`. Min 8 chars. |
| Tenant suspension | Done | `POST /api/admin/tenants/status` sets active/suspended/provisioning. Auth middleware returns 403 for suspended tenants on all requests. |
| TOTP recovery codes | Done | `POST /api/auth/mfa/recovery-codes` generates 8 hashed one-time codes. Login accepts `recovery_code` as MFA fallback. `GET` returns remaining count. |

---

## P1 — Release Quality Polish (all complete)

| Task | Status | Details |
|------|--------|---------|
| CSRF handling consistency | Done | Shared `useCsrf()` hook auto-reads from cookie. Manual CSRF inputs removed from all 12 pages. |
| Job completion feedback | Done | Shared `useJobStatus()` hook polls every 2s. All job-triggering pages show inline pending/running/succeeded/failed. |
| Account profile page | Done | `/settings/profile` shows username, role, tenant, MFA status, recovery codes, impersonation flag. |
| Client-facing audit log | Done | `GET /api/me/audit-logs` filtered by actor. Frontend at `/settings/audit`. |
| Loading/empty states | Done | `TableLoading`/`TableEmpty` components on all tables. |
| WebAuthn credential management | Done | `GET/DELETE /api/auth/mfa/passkeys/{id}`. Passkey page lists and revokes credentials. |

---

## P2 — Operational Readiness (all complete)

| Task | Status | Details |
|------|--------|---------|
| SSL/TLS certificate management | Done | Handled by Traefik ACME resolver — no HostKit-side code needed. |
| Resource usage tracking | Done | Agent action `collect_resource_usage` (du + docker ps). `resource_usage` table. `GET /api/me/resource-usage`. 90-day retention. |
| Automated backups | Done | Managed website, database and Maildir backups with per-tenant restic repos, retention and restore. See [Tenant backups](docs/BACKUP.md). |
| Webhook/event system | Done | `webhooks` table + CRUD via `/api/me/webhooks`. Worker fires `job.succeeded`/`job.failed` with HMAC-SHA256 signature. |
| Per-tenant API rate limiting | Done | Token bucket (100 burst, 5/s refill) in auth middleware. 429 on exceed. |
| Startup config validation | Done | Pings agent `/healthz`, validates `WEBAUTHN_RPID`, `db.Ping()` at boot. |
| Container resource limits | Done | Agent action `set_container_limits` writes compose.yml + `docker update`. `POST /api/me/container-limits` with feature toggle caps. |
| Access metrics | Done | Agent action `collect_access_stats` parses nginx logs. Returns request count, unique IPs, top paths, bandwidth. |
| Admin dashboard | Done | `GET /api/admin/dashboard` — tenant/job/health/backup summary. Frontend at `/admin/dashboard`. |
| PostgreSQL support | Done | Full Postgres store implementation alongside SQLite. Auto-detected from `DB_DSN` format. Postgres migrations in `migrations-pg/`. |
| MySQL database management | Done | Tenant-scoped DB/user/grant CRUD. Agent runs MySQL commands. Feature-toggle gated. Frontend at `/databases`. |

---

## P3 — Growth Features

Target: Competitive hosting panel.

### P3.1 Client API Keys
- **Problem**: Only session-based auth. Clients who want CI/CD automation can't use the API programmatically.
- **Approach**: New `api_keys` table (user_id, key_hash, label, scopes, expires_at, last_used_at). Auth middleware checks `Authorization: Bearer <key>` alongside cookies. Scoped keys: read-only, deploy-only, full-access.
- **Scope**: API key CRUD endpoints, auth middleware extension, key management UI.
- **Complexity**: Medium.

### P3.2 Multi-User Per Tenant
- **Problem**: One user per tenant. Real hosting panels let clients invite team members.
- **Approach**: Add `tenant_role` to users (owner, member, readonly). Owner invites/removes members. Members inherit tenant access, can't change billing/ownership.
- **Scope**: Invitation flow, user management UI, RBAC extension.
- **Complexity**: High — touches auth, RBAC, all tenant-scoped queries.

### P3.3 Web File Manager
- **Problem**: Clients manage files only via SFTP. Browser-based file management reduces support load.
- **Approach**: Backend proxy endpoints (`GET/PUT/DELETE /api/me/files/{path}`). Agent reads/writes within `$CLIENTS_ROOT/{user}/public/`. Path traversal protection critical. Frontend: tree view, text editor, upload.
- **Scope**: File CRUD API, agent actions, frontend file browser.
- **Complexity**: High — security-sensitive, UX-heavy.

### P3.4 Log Viewer
- **Problem**: Clients can't see container or nginx logs through the panel.
- **Approach**: Agent action to tail last N lines from tenant log files. Streaming via SSE or polling. Docker log integration via `docker compose logs --tail`.
- **Scope**: Log read agent action, API endpoint, frontend log viewer with auto-scroll.
- **Complexity**: Medium.

### P3.5 Billing & Metering
- **Problem**: No subscription management, usage tracking, or payment integration.
- **Approach**: Plans table (starter/pro/enterprise), Stripe webhook receiver, monthly usage aggregation, invoice PDFs, auto-suspend on failed payment.
- **Scope**: Plans/subscriptions tables, Stripe integration, invoice generation, admin billing dashboard.
- **Complexity**: Very high — external API, financial accuracy requirements.

---

## P4 — Client Experience Features

Target: Feature parity with established hosting panels.

### P4.1 Cron Job Management
- **Problem**: Clients must SSH in to manage cron tasks. No panel visibility into scheduled jobs.
- **Approach**:
  - New `cron_jobs` table: tenant_id, schedule (cron syntax), command, enabled, last_run_at, last_status
  - Agent action `sync_cron_jobs` writes to tenant's crontab file or uses a per-tenant cron container
  - Backend validates cron syntax before saving
  - Frontend: list crons, add/edit/delete with schedule builder (dropdown for common intervals)
  - Show last run status and output
- **Scope**: CRUD API, agent crontab writer, frontend page with schedule picker.
- **Complexity**: Medium.

### P4.2 PHP/Node.js Version Selection
- **Problem**: No way to choose runtime versions per site. Tenants are stuck with whatever the default image provides.
- **Approach**:
  - Per-site `runtime` field: `php-8.1`, `php-8.2`, `php-8.3`, `node-18`, `node-20`, `node-22`
  - Agent modifies compose.yml to use the correct base image (e.g., `php:8.3-fpm-alpine`, `node:22-alpine`)
  - Scaffold action writes appropriate config (php.ini, .nvmrc)
  - Admin configures available runtimes via feature toggles
- **Scope**: Site model extension, agent compose rewriter, frontend runtime picker dropdown.
- **Complexity**: Medium — main challenge is testing all image variants.

### P4.3 One-Click App Installs
- **Problem**: Setting up WordPress, Ghost, or Laravel requires manual compose + config. Tedious for non-technical clients.
- **Approach**:
  - App template registry: predefined compose.yml + scaffold files per app
  - Templates stored in `agent/templates/` (wordpress.yml, ghost.yml, laravel.yml, etc.)
  - New endpoint `POST /api/me/sites/{id}/install-app` with `app_name` field
  - Agent clones template into tenant dir, substitutes variables (domain, DB name, passwords)
  - Auto-provisions MySQL database + user for apps that need it
- **Scope**: Template system, app installer agent action, frontend app gallery.
- **Complexity**: Medium-high — each template needs testing, variable substitution, DB wiring.

### P4.4 DNS Zone Management
- **Problem**: Panel only shows DNS guidance text. Clients must manually configure DNS at their registrar.
- **Approach**:
  - Integrate with DNS providers (Cloudflare, Route53, DigitalOcean) via their APIs
  - New `dns_records` table: domain_id, type (A/AAAA/CNAME/MX/TXT/SRV), name, value, ttl
  - Agent action to push records to the configured DNS provider
  - Auto-create A record pointing to server IP when domain is added
  - Frontend: full DNS record editor with type picker
- **Scope**: DNS provider abstraction, record CRUD API, provider-specific adapters, frontend DNS editor.
- **Complexity**: High — each DNS provider has a different API.

### P4.5 Uptime Monitoring
- **Problem**: No visibility into whether tenant sites are actually up and responding.
- **Approach**:
  - Background goroutine pings each active domain's HTTP endpoint every 60 seconds
  - Store results in `uptime_checks` table: domain_id, status_code, response_time_ms, checked_at
  - Calculate uptime percentage over 24h/7d/30d
  - Alert via webhook when site goes down (integrates with existing webhook system)
  - Frontend: uptime badge per domain, response time graph
- **Scope**: Checker goroutine, uptime table, alert logic, frontend uptime display.
- **Complexity**: Medium.

### P4.6 Notification Center
- **Problem**: Users have no in-panel notifications. Job results, DNS changes, and billing events are invisible unless you actively look.
- **Approach**:
  - New `notifications` table: user_id, type, title, body, read, created_at
  - Backend creates notifications on key events (job complete, domain DNS configured, suspension warning)
  - Frontend: notification bell icon in nav with unread count, dropdown with recent items, mark-as-read
  - Optional: email notification delivery for critical events
- **Scope**: Notification model, event hooks throughout backend, frontend bell component.
- **Complexity**: Medium.

---

## P5 — Business & Enterprise Features

Target: Commercial hosting product.

### P5.1 White-Label / Reseller Support
- **Problem**: Hosting resellers need custom branding per customer set.
- **Approach**:
  - `reseller` role between admin and client
  - Per-reseller: custom logo, brand name, colors, support URL
  - Resellers manage their own tenants, can't see other resellers' clients
  - Frontend loads branding from `/api/branding` endpoint based on domain
- **Scope**: Reseller model, branding config, frontend theme system, domain-based routing.
- **Complexity**: High.

### P5.2 Support Ticket System
- **Problem**: No in-panel helpdesk. Clients must email or use external tools.
- **Approach**:
  - Built-in ticket system: `tickets` + `ticket_replies` tables
  - Client creates ticket, admin responds, status tracking (open/pending/resolved/closed)
  - File attachments via agent storage
  - Alternative: integration with Freshdesk/Zendesk via API (simpler but external dependency)
- **Scope**: Ticket CRUD API, frontend ticket view + reply form, admin ticket queue.
- **Complexity**: Medium (built-in) or Low (external integration).

### P5.3 Migration Tools
- **Problem**: Importing tenants from cPanel, Plesk, or other panels requires manual work.
- **Approach**:
  - Import cPanel backup archives (tar.gz with standard structure)
  - Parse account metadata, recreate tenant + user + sites + databases
  - Import files to `$CLIENTS_ROOT/{user}/public/`
  - Import MySQL databases from dump files
- **Scope**: cPanel backup parser, import agent action, progress tracking.
- **Complexity**: High — cPanel backup format is complex and underdocumented.

### P5.4 Email Templates
- **Problem**: No customizable email notifications (welcome, password reset, suspension warning).
- **Approach**:
  - Template system with variable substitution (`{{tenant_name}}`, `{{reset_url}}`, etc.)
  - Admin edits templates in panel
  - Backend sends emails via SMTP or mailcow relay
  - Triggered on: tenant creation, password reset, suspension, billing events
- **Scope**: Template storage, SMTP sender, event hooks, admin template editor.
- **Complexity**: Medium.

### P5.5 Git Deploy
- **Problem**: Deploying code requires SFTP upload or SSH. No CI/CD integration.
- **Approach**:
  - Tenant connects a Git repo (GitHub/GitLab) via OAuth or deploy key
  - Webhook receiver: on push to configured branch, pull + rebuild + redeploy
  - Build log stored and displayed in panel
  - Rollback: redeploy previous commit
- **Scope**: Git integration, webhook receiver, build runner, deploy pipeline, frontend deploy log.
- **Complexity**: High — build environments, secret management, webhook verification.

### P5.6 Staging Environments
- **Problem**: No way to test changes before going live. Clients deploy directly to production.
- **Approach**:
  - Clone a site to `staging-{site_name}.{tenant_domain}`
  - Separate compose project with same config but different domain
  - One-click promote: swap staging → production compose
  - Auto-cleanup: staging environments expire after 7 days
- **Scope**: Site cloning agent action, staging domain routing, promote/cleanup logic.
- **Complexity**: Medium-high.

---

## P6 — Security & Compliance

Target: Enterprise-grade security posture.

### P6.1 IP Whitelisting
- **Problem**: No per-tenant IP restrictions for panel access.
- **Approach**: New `ip_whitelist` table (tenant_id, cidr). Auth middleware checks client IP against whitelist. Empty whitelist = allow all. Admin can set global whitelist too.
- **Complexity**: Low.

### P6.2 Two-Factor for SFTP
- **Problem**: SFTP auth is password or key only. No MFA layer.
- **Approach**: Integrate with PAM or use a custom SFTP auth hook that checks TOTP. Requires sshd config change + PAM module.
- **Complexity**: High — depends on OS-level SSH configuration.

### P6.3 Fail2ban Integration
- **Problem**: No auto-blocking of IPs after repeated SSH/SFTP failures.
- **Approach**: Agent action to manage fail2ban jail configs per tenant. Parse auth logs, block offending IPs. Frontend shows blocked IPs with unblock button.
- **Complexity**: Medium.

### P6.4 Security Audit Report
- **Problem**: No visibility into tenant security posture.
- **Approach**: Per-tenant security score based on: MFA enabled? Key-only SFTP? Strong passwords? Recent password rotation? Recovery codes generated? Score displayed on admin dashboard and client profile.
- **Complexity**: Low — just aggregation of existing data.

### P6.5 GDPR Tools
- **Problem**: No data export or account deletion with full cleanup.
- **Approach**: `POST /api/me/data-export` generates a ZIP of all tenant data (DB records + files). `DELETE /api/admin/tenants/{id}/purge` deletes tenant + user + all files + all mailcow data + all databases. Audit trail preserved separately.
- **Complexity**: Medium.

---

## Architecture Limitations (known, accepted for v1)

| Limitation | Impact | Migration Path |
|-----------|--------|----------------|
| ~~SQLite single-writer~~ | ~~Won't scale past ~50 tenants~~ | **Resolved**: PostgreSQL support added, selectable via `DB_DSN` |
| No horizontal scaling | Single backend, single agent, sequential job processing | Add job worker pool, agent load balancing, shared DB |
| Agent assumes local filesystem | All actions write to `$CLIENTS_ROOT` on same machine | Abstract agent into remote-capable service, use SSH/API |
| No multi-region | Single-machine deployment | Requires distributed architecture redesign |
