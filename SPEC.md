# HostKit Panel - Technical Specification (v1)

## 1. Purpose

Build a multi-tenant hosting panel integrated with the current server stack:

- Traefik reverse proxy (`deploy/compose.edge.yml`)
- Per-client Docker Compose stacks (`/srv/clients/<system-id>/compose.yml`)
- Chrooted SFTP users with a private primary group, an SFTP-only group policy, and per-user OpenSSH password controls

The panel provides self-service tools for clients and management/provisioning tools for admins.

## 2. Scope

### In Scope

- Authentication with password + optional TOTP + optional WebAuthn passkeys, plus optional OIDC SSO that links existing local accounts only by `(issuer, sub)` or a verified full email match. [OIDC SSO](docs/OIDC.md)
- Client self-service for SFTP password/auth mode, SSH keys, domains, email forwarding
- Admin provisioning of new client accounts and feature toggles
- Administrator customer deletion with typed confirmation, tenant-scoped cleanup including cron and notification data, backup retention, and audit-preserving tombstones
- Admin-managed plans and tenant overrides, daily usage snapshots and signed billing events
- Reseller accounts with operator-managed allocations, scoped customer lifecycle, reseller plans, a reservation ledger, white-label branding, reseller API keys, a commercial usage ledger, and optional Stripe Connect downstream billing. [Resellers](docs/RESELLERS.md) · [Reseller billing](docs/RESELLER-BILLING.md)
- Optional Stripe Checkout and Customer Portal with subscription plan assignment and billing-specific suspension, plus an optional payment-gateway adapter. [Billing](docs/BILLING.md)
- Tenant-scoped Stripe invoice history and admin resync, Stripe Tax or manual rates, and audited Stripe coupon and promotion-code administration. [Stripe billing](docs/BILLING.md)
- Self-hosted email forwarding management
- Audit logs with 30-day retention
- Job-based execution for infrastructure mutations
- Synchronous signed agent operations for the [release 0 file manager](docs/FILES.md), using tenant credentials and filesystem quota enforcement for new allocations
- One-line installer, three-step `/setup` wizard and optional customer `/signup`. Server defaults use 1 GB = 1,024 MiB. Integration checks can accept draft values without saving them. Only selected services are submitted on save. [Install](docs/INSTALL.md)
- Prometheus metrics on dedicated listeners. [Observability](docs/OBSERVABILITY.md)
- One-click Roundcube webmail SSO and a documented Mailcow SOGo login fallback. [Email hosting](docs/EMAIL.md)
- Multi-server Phase 1 node registry, capacity placement, job generation fencing and signing-key rotation, plus Phase 2 per-node topology and tenant migration with a signed cross-node data-plane transfer. [Multi-server hosting](docs/MULTI-SERVER.md)

### Out of Scope (v1)

- Customer self-service account deletion
- Automatic multi-server failover. Reseller Connect billing, branding, keys, the usage ledger, and multi-server topology plus tenant migration are implemented. See [Reseller billing](docs/RESELLER-BILLING.md), [Multi-server hosting](docs/MULTI-SERVER.md) and the [reseller and multi-server design](docs/design/RESELLERS-MULTISERVER.md).
- HostKit-generated invoices and metered payments
- Blocking domain activation solely because public DNS pointing diagnostics fail. Ownership still requires DNS TXT proof or an administrator override before proxy routes and ACME requests.
- Multi-user client accounts (exactly one panel user per client in v1)
- Streamed file transfers, archive creation and extraction
- Multi-server failover

## 3. Roles and Access Model

- `client`
  - Access only own account and own sites/domains/settings
- `admin`
  - Access all tenants
  - Can impersonate any client user
  - Can run all provisioning and management actions
- `reseller`
  - Manage customers, plans and allocation for the reseller resolved from membership storage
  - MFA is required on the same terms as administrator sign-in

Tenant isolation is mandatory in every API query and mutation.

## 4. Technology Requirements

- Backend: Go
- Frontend: Next.js
- Database: SQLite or PostgreSQL for the control plane
  - Must use a repository/data-access abstraction so both dialects stay in logical schema parity
  - SQL migrations required from day one

## 5. High-Level Architecture

- **Panel API (Go, unprivileged)**:
  - Auth/session handling
  - Authorization + tenant checks
  - Business logic
  - Job orchestration
- **Privileged Agent (local service, root-owned)**:
  - Executes a strict allowlist of infrastructure operations
  - No generic shell endpoint
  - Receives signed/authorized requests from panel API
  - Default systemd host mode, or Compose-only container mode with a dedicated SFTP service
  - Optional additional nodes registered for Phase 1 capacity placement
- **Web UI (Next.js)**:
  - Client, reseller and admin dashboard flows, plus public `/setup` and `/signup`
  - Simplified navigation: admin Home/Customers/Plans & billing/System/Settings; reseller Home/Customers/Plans/Branding/Billing & payouts/API keys; customer Overview/Websites/Databases/Email/Backups/Billing/Account. Demoted routes remain reachable by URL.
- **Database (SQLite or PostgreSQL)**:
  - Persistent state, credentials metadata, jobs, audit logs, feature toggles

All mutating infrastructure actions must execute as async jobs through the agent.

## 6. Functional Requirements

### 6.1 Authentication and Sessions

- Login with username and password using Argon2id. Upgrade verified legacy password hashes during sign-in.
- Optional OIDC SSO. Link existing local accounts only by `(issuer, sub)` or a verified full email match. Enrolled local MFA still applies unless a configured trusted `amr` or `acr` is present. [OIDC SSO](docs/OIDC.md)
- First-run `/setup` creates the administrator when none exists. The one-time setup token is compared in constant time, rate-limited, and disabled after completion.
- Optional `/signup` when an administrator enables it. Paid plans stay `pending_payment` until hosted checkout is verified.
- The first-run wizard offers an explicit administrator MFA policy, initially off. Platform settings → Security can change it at runtime. An explicit `require_admin_mfa` boolean overrides `AUTH_REQUIRE_ADMIN_MFA` for administrators and resellers. If unset, the environment default applies (required unless disabled). Enabling it immediately blocks password-only sessions. Users without a factor receive a short-lived enrollment session restricted to registration and logout, then sign in again. Enrolled users still verify a factor when mandatory enrollment is off.
- Passkeys are a second factor after password or pending OIDC sign-in. A one-use, five-minute ticket binds the challenge to the account, password version and client IP. OIDC also requires its original pending session and CSRF token. WebAuthn checks the RP, origin, signature and presence, with user verification preferred for compatibility with touch-only security keys. There is no local passwordless flow.
- Support both MFA methods. Enrollment is optional for clients:
  - TOTP (Google Authenticator compatible)
  - WebAuthn passkeys
- Logout and session invalidation
- Password reset flow for panel account
- Admin impersonation flow with explicit audit trail

### 6.2 Client Self-Service

- Update panel password and revoke other sessions. Password reset revokes every session. Both invalidate pending MFA challenges. Session and reset tokens are stored as digests.
- Rotate SFTP password (for system SFTP user)
- Toggle SFTP password auth mode:
  - Enabled: password and key auth allowed (per policy)
  - Disabled: key-only mode
- Manage SSH keys:
  - Add/remove/list keys in `/srv/clients/%u/public/.ssh/authorized_keys`
- Manage domains per site:
  - Add/remove hostname bindings
  - Trigger compose/Traefik label update and safe redeploy
  - Show DNS instructions and current verification checks
  - Verify ownership using DNS TXT or an administrator override. Only verified, active bindings receive proxy routes and ACME certificate requests.
  - Check public DNS pointing separately and configure HTTPS, canonical hostname, and path redirects.
- Schedule tenant-wide and per-site cron jobs using leased worker ticks, plan quotas, and signed agent dispatch to a bounded nonroot PHP or Node runtime. The panel, API v1, CLI and MCP manage schedules and report the latest result. [Cron jobs](docs/CRON.md)
- Deploy site archives and Git revisions through API v1 with tenant scope, isolated offline build presets, atomic release selection and rollback. The Deployments tab manages Git releases, repository credentials, and push webhook setup. Git requires an opted-in systemd agent. [Site deployments](docs/DEPLOYS.md)
- Manage per-site PHP version, allow-listed limits and extensions. The agent checks the deployed service budget, validates generated PHP/FPM configuration and restores the previous deployment configuration after a failed live recreation. Logs expose bounded web access, web errors and PHP-FPM errors with time and literal text filters. [Website operations](docs/WEBSITES.md#php-settings)
- Deploy, start, stop, and delete tenant-owned static Nginx, PHP-FPM, or Node.js 22 sites. Confirm panel deployment state from agent operations and show live container status.
- Manage email forwarding rules for owned domains
- Customer hostnames use ASCII DNS labels, including Punycode, with at least two labels and a maximum length of 253 bytes. The API normalizes case and rejects wildcards and trailing dots. Website claims must also leave enough space for the DNS challenge label.

### 6.3 Admin Features

- Create new client account end-to-end:
  - Create a Unix user and group named by the tenant’s immutable system ID
  - Create a root-owned `/srv/clients/<system-id>` home with tenant-owned `web`, `logs` and `tmp` directories
  - Generate baseline files:
    - `compose.yml`
    - `nginx/default.conf`
    - `public/www`
    - `.ssh/authorized_keys` (written by key sync)
  - Queue a separate deployment job to deploy/update the client stack
- Queue tenant suspension or restoration and update panel status only after the host agent confirms. See [Tenant isolation](docs/ISOLATION.md).
- Clamp site container CPU, memory, and PID limits from tenant features and apply them through a hardened per-site Compose manifest within the tenant project.
- Apply tenant home disk limits through XFS project or ext4 user quotas, with ext4 project quotas on supported mounts. Display live home usage and gate panel site creation in measurement-only mode. Systemd doctor and API readiness require hard quotas unless the agent explicitly opts into measurement-only mode. Compose-only uses ext4 loop volumes when available and reports measurement fallback otherwise. Loop quota increases grow the image, refresh loop device capacity, and grow the mounted ext4 filesystem; retries and reconcile repair a volume whose image is already larger than its filesystem. Compose loop overlays grant `SYS_ADMIN` and `SYS_RESOURCE` so online `resize2fs` can run. Plan-level runtime budgets cap aggregate site CPU, memory and PIDs.
- Configure per-client feature toggles:
  - Runtime options: PHP, Node.js, MySQL, email forwarding
  - Limits: CPU, RAM, storage, site/domain count
- Perform all client actions from admin context

## 7. Infrastructure Integration Requirements

- Client compose updates must preserve valid YAML and only modify managed sections
- Traefik routing labels must be generated deterministically from hostnames validated by the API and revalidated by the agent
- The agent allowlists MySQL database and account names and sends statements to the MySQL client on stdin
- Customer MySQL and PostgreSQL use a private Docker network, separate administration credentials, and tenant-prefixed identities. The tenant database count cap spans both engines and is enforced atomically. Provisioning status follows agent confirmation. MySQL supports opt-in TLS remote allowlists and usage-based privilege restrictions. PostgreSQL enforces size limits by revoking tenant CONNECT, disconnecting existing tenant sessions, and setting the database read-only by default until recovery. An admin or the owning customer can open an audited cleanup window for agent-mediated table listing, truncation, dropping, and vacuuming while customer connections remain blocked.
- Expose public process liveness and sanitized backend readiness. Serve Prometheus metrics on separate listeners (`/metrics` is not published on the public API). Protect the operations console with admin authentication and MFA. [Observability](docs/OBSERVABILITY.md)
- Operations must be idempotent (safe to retry)
- Failed operations must return structured errors and avoid partial silent failure
- Every mutating action creates:
  - job record
  - audit log record

## 8. Email Forwarding & Mail Management

- Mailcow and Docker Mailserver run as separate Compose projects. Mailcow remains the default. The DMS driver uses the local container, watched FILE accounts and aliases, and a private ownership journal. Signed tenant-scoped agent actions use its HTTPS API for domain and mailbox management, alias reconciliation, DKIM and usage.
- Mail domain activation requires confirmed mail provisioning and a website hostname claim proved within 24 hours. Verified claims are rechecked daily, and expired proofs withdraw routes and block mail operations.
- Docker Mailserver supports opt-in Roundcube on an operator-owned HTTPS hostname with verified IMAPS and STARTTLS submission. Roundcube uses separate SQLite and session-key volumes. Customers can open an owned mailbox from the panel with a short-lived, single-use SSO token redeemed by Roundcube. Mailcow uses its bundled SOGo and a documented login fallback because Mailcow has no mailbox SSO API. The panel, customer API, MCP and CLI expose the configured webmail URL and the mailbox launch operation.
- Mailcow mutations require the matching tenant and reservation marker. Ordinary domain deletion refuses unmanaged mailboxes and aliases. An audited admin force operation still requires the marker. Alias reconciliation mutates only aliases whose Mailcow ID and source are recorded for that domain. Quotas are capped by tenant feature limits and enforced by Mailcow for domains and mailboxes and by Dovecot for DMS mailboxes.
- Manual DNS and Cloudflare publishing share the expected mail records and resolver checks. Customer Cloudflare tokens are stored encrypted. The agent polls the selected backend version, container status and SMTP/IMAP TCP ports on request from the API's periodic monitor.
- Deployment, configuration and upgrade steps are in [Email hosting](docs/EMAIL.md).

## 9. Security Requirements

- Password hashing: Argon2id (bcrypt acceptable fallback)
- Cookies: `HttpOnly`, `Secure`, `SameSite`
- CSRF protection for state-changing requests
- Login rate limiting + lockout/backoff
- Strict RBAC and tenant scoping on every endpoint
- Tenant API keys with explicit method and route scopes, password-confirmed creation, configurable expiry, CIDR restrictions, revocation, and audit attribution. Separate administrator keys can read the tenant, job, health, and plan listings. [API key requirements](docs/API-KEYS.md)
- Privileged actions only via agent allowlist, with tenant identity from the queued job, HMAC request signing, and replay protection
- Agent filesystem operations are confined to the tenant root. MySQL names must match the client prefix and mail addresses must match an asserted tenant domain.
- Local Compose requires operator-supplied database, agent and seed-admin credentials.
- SFTP password toggle must use explicit account/auth policy (not "empty password" behavior)

## 10. Data Model (Minimum)

- `users` (id, tenant_id nullable for admin, role, username, password_hash, status, timestamps)
- `tenants` (id, client_name, linux_user, base_path, status, timestamps)
- `auth_factors` (user_id, type: totp|webauthn, secret/public_key metadata, enabled)
- `sessions` (user_id, token metadata, expiry, ip/ua)
- `sftp_settings` (tenant_id, password_auth_enabled, last_password_rotation_at)
- `ssh_keys` (tenant_id, label, key_body, fingerprint, created_at)
- `sites` (tenant_id, name, path/config metadata)
- `domains` (site_id, hostname, dns_status, active)
- `feature_toggles` (tenant_id, feature_name, enabled, limit_value optional)
- `email_forward_rules` (tenant_id/domain_id, source, destination, enabled)
- `jobs` (type, actor, tenant_id, payload, status, attempts, retry timing, worker lease, idempotency key, error)
- `audit_logs` (actor_id, actor_role, tenant_id, action, target, result, redacted metadata, created_at, IP, user agent, request ID)
- `tenant_drift` (tenant_id, kind, resource, expected, actual, detected_at, resolved_at)

## 11. API Requirements (Minimum Surface)

- Auth:
  - `POST /api/auth/login`
  - `POST /api/auth/login/passkey/finish`
  - `POST /api/auth/logout`
  - `POST /api/auth/mfa/totp/enroll|verify`
  - `POST /api/auth/mfa/passkey/register/begin|finish`
- Client account:
  - `GET /api/me`
  - `POST /api/me/password`
  - `POST /api/me/sftp/password`
  - `POST /api/me/sftp/password-auth-toggle`
  - `GET|POST /api/me/ssh-keys`
  - `DELETE /api/me/ssh-keys/:keyId`
- Sites/domains:
  - `GET|POST /api/me/sites`
  - `GET|POST|DELETE /api/me/sites/:siteId/domains`
  - `GET /api/me/domains/:domainId/dns-status`
- Email forwarding:
  - `GET|POST|PATCH|DELETE /api/me/email-forwarding-rules`
- Admin:
  - `POST /api/admin/tenants`
  - `GET|PATCH /api/admin/tenants/:tenantId/features`
  - `POST /api/admin/impersonation/start`
  - `POST /api/admin/impersonation/stop`
  - `GET|POST /api/admin/jobs`
  - `GET /api/admin/jobs/:jobId`
  - `GET /api/admin/audit-logs`

## 12. Job and Audit Requirements

- All infrastructure mutations must be queued as jobs
- Job states: `pending`, `running`, `succeeded`, `failed`
- UI must display job status and actionable errors
- Audit retention policy: 30 days minimum, daily cleanup task

## 13. Acceptance Criteria (v1)

1. Admin can create a client and the full client directory + user + stack is provisioned via one workflow.
2. Client can log in and enable either/both TOTP and passkey MFA.
3. Client can rotate SFTP password and toggle password auth without breaking key-based SFTP access.
4. Client can add/remove SSH keys and changes are reflected in SFTP auth behavior.
5. Client can add/remove domains and panel updates routing config + redeploys successfully.
6. DNS misconfiguration displays warnings but does not block domain activation.
7. Client can manage self-hosted email forwarding rules and mail service reloads safely.
8. Admin can impersonate a client and actions are clearly audit-logged.
9. All mutating actions create both job records and audit log entries.
10. Tenant isolation prevents cross-tenant read/write access.

## 14. Operational Notes

- Use deterministic file rendering/templates for generated config files
- Keep a backup of previous managed config before apply/reload for fast rollback
- Use structured logs (JSON) for API and agent
- Prefer small, explicit agent commands over general-purpose script execution

Job credentials are encrypted using `HOSTKIT_SECRET_KEY` before they are queued.
Configure the same 32-byte hex or base64 key across API instances. Explicit
`HOSTKIT_DEV_MODE=1` allows an ephemeral key for local runs. Pending credentials
encrypted with that key cannot be recovered after restart. Stop older API and
worker instances before upgrading so startup can encrypt legacy queued secrets
and scrub historical terminal rows. Job responses redact sensitive payload fields,
and terminal transitions scrub them from the stored payload.


## Tenant backups

A dedicated worker schedules tenant-scoped restic jobs with plan-defined timing and retention. The Linux agent resolves local and S3-compatible repositories by immutable tenant ID. Live web replacement recreates and verifies only the active site’s services. On failure, the agent rolls back the webroot and attempts to recreate the original site. Database imports require a separate empty staging destination. Mail imports record and report per-mailbox completion. Encrypted per-tenant credentials, confirmed restores, run history and admin health are documented in [Tenant backups](docs/BACKUP.md).


## Admin operations and installation

MFA-authenticated administrators can manage plan catalog entries and tenant overrides, view tenant status, usage, drift, backup history and audit, and request reconciliation or suspension. Billing summarizes stored daily usage for a selected tenant and UTC date range. Outbox reads omit delivery payloads. Retrying a failed pending event preserves its identity and marks it eligible for the existing worker.

The production Compose overlay uses the matching Linux systemd agent on a private management bridge. The operator doctor verifies the installed schema, signed agent reachability and configured dependencies. The disposable Compose CI flow tests normal administrator TOTP enrollment, tenant provisioning and local restic restore.

Fresh Ubuntu or Debian hosts can use the one-line installer, then complete `/setup`. Existing headless installs that seed `HOSTKIT_ADMIN_PASSWORD` skip the wizard. Pin production installs to a release tag and verify the published archive checksum. [Install](docs/INSTALL.md) · [Release](docs/RELEASE.md)

## v1.0.0 acceptance

Record automated results, Raspberry Pi 4 Compose-only hardware notes, and remaining credentialed live checks in [ACCEPTANCE-v1.0.0.md](docs/ACCEPTANCE-v1.0.0.md).

### Managed site networking and agent transport

Generated websites use dedicated site edge and internal DB bridges. Only matching Nginx and PHP-FPM services share the site FastCGI socket. The production API and agent use TLS 1.3 with client authentication, scoped signed requests, and responses signed over the request ID, status and body. Production customer database administration verifies server certificates and endpoint identities.

### Missing resource recreation

Recreation is off by default and supports report-only and per-class automatic enrollment. An administrator can request recreation of a selected drift item. The worker verifies fresh absence against current tenant reservations and enforces an hourly per-tenant limit and a missing-entry circuit breaker. Successful confirmation resolves the drift with reason `recreated`. Recreated databases and mailboxes are empty, database logins are locked, and affected credentials require a customer reset. See [operations](docs/OPERATIONS.md#recreate-missing-resources).

`HOSTKIT_HOST_MODE=container` selects the standalone Compose agent and OpenSSH SFTP service. It stores managed accounts in a shared volume and uses the same tenant identity and signed job scope. The default remains `systemd`.

### cPanel import

Administrators can upload or pull cPanel full backups, review saved plans, and confirm a lease-tracked job that provisions a new tenant and copies website files into draft sites. Confirmation can also restore managed MySQL databases and users, scoped mail resources and Maildir messages, and archived TLS pairs for verified routes. Stored WHM and per-account cPanel API sources encrypt their credentials. WHM pulls use a leased job, backup-session checkpoints and a short-lived, command-restricted SSH key. Per-account cPanel sources can request and list backups. After restore, a tenant-bound verified zone has a read-only DNS diff and can opt into Cloudflare publication, pre-cutover TTL lowering and managed-record rollback. Reads and writes require an admin session and state changes require CSRF. Archive upload and pull, source credential operations and DNS mutations require recent sign-in. The importer uses a tenant-bound delivery on the agent and leaves production deployment and cutover to the operator. See [cPanel migration](docs/MIGRATION-CPANEL.md).

## Customer automation API

Customer API keys authorize explicitly scoped resource operations under `/api/v1/`. The router and OpenAPI document share the same operation metadata. Mutations support idempotency, selected creation previews and explicit confirmation for destructive operations. Queue-backed operations expose tenant-scoped job status. See [Customer API v1](docs/API-V1.md) for the contract and operator setup. The API queues site configuration and restart operations, bounds Docker logs, writes verified-zone DNS records, manages mail aliases and password resets, and previews restore destinations. Site variables are stored in tenant- and site-bound encrypted envelopes.

The panel exposes a stateless bearer-authenticated MCP endpoint at `/mcp`. It derives tools from the same OpenAPI document as API v1 and enforces the credential's effective scopes before executing the registered operation. MCP requires confirmation for destructive tools, records HTTP calls in the audit log, and supports bounded inline waits. The Go stdio bridge and customer CLI use the HTTPS v1 API. See [Agent setup](docs/AGENTS.md) and [CLI](docs/CLI.md).

## Customer notification email

The panel sends multipart notification email through authenticated TLS SMTP. An idempotent, leased outbox stores templates and parameters and encrypts sensitive links before persistence. Clients manage quota and certificate email preferences. An administrator assigns trusted account email addresses and monitors delivery. A public, rate-limited reset request queues a one-time password link without revealing account existence. Redemption atomically revokes sessions and maintains MFA policy. [Notification behavior and configuration](docs/NOTIFICATIONS.md)

The panel supports [one-click WordPress installation](docs/WORDPRESS.md) on a published PHP site with a verified domain and active release 0. Installation uses a leased job, a managed MySQL database and user, a confined WP-CLI runner, and one-time delivery of the generated administrator password. A read-only update check runs pinned WP-CLI in short-lived containers for the installed core version, the latest WordPress.org core version, and available plugin and theme update counts. The agent confines metadata requests to WordPress.org using pinned HTTPS. An audited, leased update job checkpoints the private release 0 and MySQL snapshot, guarded WP-CLI update, and site health check. If update or health fails, the worker restores the files and database and records the rollback reason on the install. A managed staging link connects the live install to a plan-counted PHP clone under a verified tenant domain. The clone has its own MySQL schema and credentials, noindex routing, and optional TLS-only basic authentication. A confirmed push snapshots live and applies a files, database, or combined transfer with health checks and automatic restore on failure. Staging jobs use leased tenant-scoped checkpoints. Confirmed deletion removes the clone and its link.
