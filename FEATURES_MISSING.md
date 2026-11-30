# HostKit — Missing Features & Shortcomings

Current state: ~85% to v1.0.0. Architecture, security model, and core flows are solid.

## P0 — Blockers (must-fix before v1.0.0)

- [x] **Password reset flow** — Admin generates reset token via `POST /api/admin/password-reset`, client consumes it via `POST /api/auth/reset-password`. Frontend page at `/auth/reset-password`.
- [x] **Feature limit enforcement** — Site creation checks `max_sites` toggle, domain creation checks `max_domains` toggle, mailbox creation checks `max_mailboxes` per domain. Returns 403 when limit reached.
- [x] **Client password change** — `POST /api/me/password` endpoint with current password verification. Frontend page at `/settings/password`.
- [x] **Managed service suspension** — `POST /api/admin/tenants/status` queues a change and updates panel access after agent confirmation. On a configured host it stops tenant Compose containers, locks Unix, MySQL, and configured customer PostgreSQL access, and disables managed Mailcow domains and mailboxes. See [Tenant isolation](docs/ISOLATION.md).
- [x] **TOTP recovery codes** — `POST /api/auth/mfa/recovery-codes` generates 8 one-time codes. Login accepts `recovery_code` field as MFA fallback. Codes are hashed, single-use.

## P1 — Release Quality

- [x] **CSRF handling consistency** — All 12 pages now use shared `useCsrf()` hook that auto-reads from cookie. Manual CSRF input fields removed.
- [x] **Job completion feedback** — Shared `useJobStatus()` hook polls job status every 2s (up to 30s). All pages that trigger jobs show inline "pending/running/succeeded/failed" status.
- [x] **Account profile page** — `/settings/profile` shows username, role, tenant, MFA status (TOTP, passkeys, recovery codes), links to settings.
- [x] **Client-facing audit log** — `GET /api/me/audit-logs` returns client's own actions. Frontend at `/settings/audit`.
- [x] **Loading/empty states** — All tables show "Loading..." during fetch and "No items yet" when empty. Shared `TableLoading`/`TableEmpty` components.
- [x] **WebAuthn credential management** — `GET /api/auth/mfa/passkeys` lists credentials, `DELETE /api/auth/mfa/passkeys/{id}` revokes them. Passkey page shows table with revoke buttons.

## P2 — Operational

- [x] **Mailcow operations** — Verified domains, agent-confirmed provisioning, alias ownership tracking, quota caps and live usage, DNS publishing through Cloudflare, manual DNS instructions and verification, and admin mail health. See [Email hosting](docs/EMAIL.md).
- [ ] **Mail delivery probes** — The health check covers Mailcow status and SMTP/IMAP TCP reachability. Live delivery tests are operator-run. Maildir backup and import require the Mailcow setup in [Tenant backups](docs/BACKUP.md).

- [x] **SSL/TLS certificate management** — Traefik issues and renews certificates for active, verified site domains. See [Website hosting](docs/WEBSITES.md).
- [x] **Website runtimes** — The panel deploys static, PHP-FPM, and Node.js sites from tenant SFTP webroots.
- [x] **Website domain ownership** — Per-claim DNS TXT tokens, scheduled and on-demand verification, administrator approvals, and separate public DNS pointing status.
- [x] **Website redirects and lifecycle** — Per-host HTTPS and canonical host settings, permanent and temporary path redirects, site-scoped deploy/start/stop/delete, live Compose status, and local file retention on delete.
- [ ] **Certificate reporting** — ACME issuance status in the panel is still pending.
- [x] **Tenant home isolation** — OpenSSH SFTP chroots with a group fallback, per-user password controls, and managed public keys.
- [x] **Persistent container limits** — The agent applies a hardening profile and CPU, memory and PID caps to each service in the generated per-site Compose manifests.
- [x] **Home disk quotas and usage** — XFS project and ext4 user/project backends apply hard block limits. The panel shows live usage versus limit, and usage jobs store snapshots. See [Tenant isolation](docs/ISOLATION.md).
- [ ] **File upload enforcement in measurement-only mode** — Site creation is gated by measured home usage. SFTP writes require kernel quotas for enforcement. There is no panel upload endpoint.
- [x] **Tenant backups and restore** — Per-tenant restic repos on local and S3-compatible storage cover managed webroots, MySQL and PostgreSQL dumps, Mailcow Maildirs and a manifest. The panel exposes scheduled runs, retention, integrity checks, restore and admin health. Live web restores recreate and verify active site containers, with rollback on failure. Panel database disaster recovery and container-volume backup are operator-managed. See [Tenant backups](docs/BACKUP.md).
- [x] **Webhook/event system** — `webhooks` table with CRUD via `GET/POST/DELETE /api/me/webhooks`. Worker fires `job.succeeded`/`job.failed` webhooks with HMAC-SHA256 signatures. Best-effort delivery with 10s timeout.
- [x] **Per-tenant API rate limiting** — Token bucket rate limiter (100 burst, 5 req/s refill) in auth middleware. Per-tenant key. Returns 429 when exceeded.
- [x] **Startup config validation** — Backend pings agent `/healthz` at startup (warn if unreachable). Validates `WEBAUTHN_RPID` is non-empty. `db.Ping()` verifies database at boot.

- [x] **Operations queue and audit** — Leased claims, bounded retries, dead-letter state, scoped submission keys, admin job controls, and filtered mutation audit. See [Operations core](docs/OPERATIONS.md).
- [x] **Tenant drift and atomic panel quotas** — Scheduled and on-demand inventory record drift and queue limited safe repairs. Site, domain, database, database-user, mailbox, and alias admission checks serialize with writes.
- [x] **Operational monitoring** — Separate Prometheus listeners, backend readiness, signed agent reachability, alert rules, optional signed webhook delivery, and an admin health and audit view. Live host and provider checks require deployment configuration. See [Operations core](docs/OPERATIONS.md).
- [ ] **Broader drift repair** — Missing database, mail, and routing resources require operator review. PostgreSQL inventory covers database CONNECT and public-schema ACLs. Table-by-table ACL comparison remains pending.

## P3 — Growth Features

- [ ] **Client API keys** — Currently only session-based auth. Clients who want CI/CD automation need API key auth.
- [ ] **Multi-user per tenant** — One user per tenant currently. Real hosting panels let clients add team members with sub-roles.
- [ ] **Database management** — MySQL and customer PostgreSQL 16 support agent-confirmed provisioning, tenant-scoped grants, usage reporting, and an atomic database count limit. MySQL supports opt-in TLS remote allowlists and quota enforcement. PostgreSQL enforces size limits by blocking tenant connections. Temporary customer cleanup access for blocked PostgreSQL databases, and general managed credential rotation remain pending. See [Managed customer databases](docs/DATABASES.md).
- [ ] **Web file manager** — Clients manage files via SFTP only. Web-based file manager would reduce support load.
- [ ] **Log viewer** — No way for clients to see container/nginx access logs through the panel.
- [x] **Plans and metering** — Admin plan catalog and overrides, daily usage records and period summaries, and signed billing events with durable retries. See [Operations](docs/OPERATIONS.md).
- [ ] **Payments and invoicing** — Payment processor integration, invoice generation, and subscription lifecycle remain pending.

## Architecture Limitations (known, accepted for v1)

- **SQLite single-writer** — Fine for small deployments, won't scale past ~50 concurrent tenants. Repository pattern enables future migration.
- **Horizontal scaling is deployment-managed** — Queue claims are fenced in panel storage. The default deployment runs one backend with separate agent-action and backup workers.
- **Agent assumes local filesystem** — All actions write to `$CLIENTS_ROOT` on the same machine. No multi-server support.
- **Two storage dialects** — SQLite and PostgreSQL have separate migrations and locking semantics.
