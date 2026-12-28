# HostKit execution status

## Implemented

- cPanel archive inventory, upload, SSH and WHM API pulls, resumable restore, and explicit Cloudflare DNS cutover with TTL lowering and rollback. [cPanel migration](docs/MIGRATION-CPANEL.md)

- [x] Session auth, Argon2id, admin MFA, tenant identity and HMAC-signed agent actions.
- [x] Tenant and administrator API keys with scoped authentication, session-only management, limits, and audit attribution.
- [x] Tenant provisioning and suspension, SFTP policy, site runtimes and routing, disk quotas and per-tenant aggregate container limits.
- [x] Administrator customer deletion with preview, checkpoints, cron cancellation, notification cleanup, backup retention or purge, and audited tombstones. [Customer deletion](docs/TENANT-DELETION.md)
- [x] Release 0 [site file manager](docs/FILES.md) with bounded JSON transfers, webroot browsing, and file editing.
- [ ] Streamed file transfers, archive creation and extraction. **Phase 2**
- [x] [One-click WordPress installation](docs/WORDPRESS.md) with managed MySQL, PHP settings, job resume, and one-time credentials.
- [x] Read the installed WordPress core version and check for available core, plugin, and theme updates.
- [x] Managed WordPress core, plugin, and theme updates with snapshots and automatic rollback.
- [x] WordPress staging clone, scoped push with automatic rollback, and confirmed deletion.
- [x] Managed MySQL and PostgreSQL, quota enforcement, and opt-in remote MySQL.
- [x] Optional Roundcube for Docker Mailserver, Mailcow SOGo links, and webmail diagnostics.
- [x] One-click Roundcube SSO from the panel, with a documented Mailcow SOGo login fallback.
- [x] Mailcow and Docker Mailserver lifecycle, managed aliases and manual or Cloudflare DNS.
- [x] Control-plane follow-ups for tenant webhooks, credential revocation, impersonation, MFA rate limits, DNS ownership expiry and Mailcow deletion.
- [x] Tenant restic backup, asset-level restore, history and retention, database staging and resumable mailbox import.
- [x] Customer notification email, self-service account recovery, preferences and delivery history. [Configuration](docs/NOTIFICATIONS.md)
- [x] Tenant and site cron jobs, isolated PHP and Node execution, latest run output, automation surfaces and opt-in disabled cPanel restore. [Cron jobs](docs/CRON.md)
- [x] Leased jobs, audit, tenant drift, Prometheus metrics, readiness and alerts.
- [x] Plans, tenant overrides, usage summaries and signed billing webhook outbox.
- [x] Optional OIDC SSO bridge and optional payment-gateway billing adapter, with standalone local auth and native Stripe remaining the defaults. [OIDC](docs/OIDC.md) · [Billing](docs/BILLING.md)
- [x] Security hardening for OIDC account linking and MFA, paid signup payment gating, installer token handling, payment-gateway webhook verification, and related session/setup checks.
- [x] Admin plans, tenant details, billing usage and delivery retry.
- [x] Install and upgrade guides, production overlay, secret generator and doctor.
- [x] Add optional setup integrations, runtime administrator MFA policy, WebAuthn security keys and QR-based TOTP enrollment.
- [x] One-line installer, first-run setup wizard, and optional customer self-signup.
- [x] Standalone Compose mode with chrooted SFTP, loop-backed ext4 or measured quota, and a disposable provisioning and restore smoke flow.
- [x] CI formatting, vet, race tests, frontend lint/test/build, logical schema parity and disposable Compose restore workflow.
- [x] Multi-server Phase 1: node registry, capacity placement, job generation fencing and signing-key rotation. [Multi-server hosting](docs/MULTI-SERVER.md)
- [x] Multi-server Phase 2: per-node DNS/ingress/backup topology and tenant migration staging, cutover, and rollback. [Multi-server hosting](docs/MULTI-SERVER.md)
- [x] Cross-node tenant migration data plane: signed staging archives, authenticated bundle transfer, isolated target restore, write freeze, cutover, and rollback. [Multi-server hosting](docs/MULTI-SERVER.md)
- [x] Reseller tenancy Phase 1: operator backfill, scoped customer lifecycle, reseller plans and allocation ledger. See [Resellers](docs/RESELLERS.md).
- [x] Reseller Phase 2: white-label branding, reseller API keys/MCP isolation, and commercial usage ledger. See [Resellers](docs/RESELLERS.md).
- [x] Optional Stripe Connect reseller downstream billing with offline/manual fallback. See [Reseller billing](docs/RESELLER-BILLING.md).
- [x] Opt-in and on-demand recreation of missing managed resources with throttling, alerts, auditing and password resets.
- [x] Automated `v1.0.0` acceptance pass recorded in [ACCEPTANCE-v1.0.0.md](docs/ACCEPTANCE-v1.0.0.md).
- [x] Live v1.0.0 verification fixes: loop online resize, site database reattachment, panel security headers, provisioning activation, reseller plan defaults, and empty agent lists.
- [x] Portal UI declutter: simplified navigation, dashboards, progressive disclosure, same-origin job polling, and deleted-customer job filtering.
- [x] `v1.0.0` changelog and release checklist. See [CHANGELOG.md](CHANGELOG.md) and [RELEASE.md](docs/RELEASE.md).

## Operator acceptance

These items need the target host and provider credentials. They are not automated in CI.

- [ ] Exercise customer deletion with a disposable tenant on the Linux deployment, including the configured DNS, mail, billing, and backup providers.
- [ ] Verify the cPanel workflow on a real WHM and UAPI source, including restricted SSH authorization and revocation, Debian or Ubuntu staging mounts, and a live test Cloudflare cutover and rollback.
- [ ] Run the production guide with the systemd agent on Debian or Ubuntu and validate host firewall, SFTP, quotas and public HTTPS.
- [ ] Reconfirm Raspberry Pi 4 Compose-only bring-up, doctor, SFTP, and loop quotas on the physical host after tagging.
- [ ] Validate monitoring, real mail delivery, DNS changes, backup escrow and off-host restore.
- [ ] Validate panel disaster recovery, customer PostgreSQL import and remote MySQL policy.
- [ ] Complete the credentialed live checks in [ACCEPTANCE-v1.0.0.md](docs/ACCEPTANCE-v1.0.0.md).
- [ ] Tag and publish `v1.0.0` after this release commit is on `main`. Follow [RELEASE.md](docs/RELEASE.md). Do not tag from a release-prep branch.

## Completed security follow-ups

- [x] Isolate generated site bridges and FastCGI, authenticate agent transport, and enforce verified production customer database administration.

## Open engineering work (Phase 2+)

- [x] Reseller Phase 2: white-label branding, reseller API keys/MCP isolation, and commercial usage ledger. See [Resellers](docs/RESELLERS.md).
- [x] Optional Stripe Connect reseller downstream billing with offline/manual fallback. See [Reseller billing](docs/RESELLER-BILLING.md).
- [x] Agent-mediated PostgreSQL cleanup windows for hard-blocked databases.
- [ ] General database credential rotation and table-level PostgreSQL ACL drift.
- [ ] Certificate status and automated SMTP delivery probes.
- [x] Stripe Checkout, Customer Portal, subscription lifecycle and billing enforcement.
- [x] Cached Stripe invoice history and admin resync, tax ID display, Stripe Tax or manual rates, and audited coupons and promotion codes. [Stripe billing](docs/BILLING.md)
- [ ] Stripe metered usage and HostKit-generated invoices.
- [ ] Tenant automation credentials, team roles and richer client self-service. [Feature roadmap](ROADMAP_FEATURES.md)
- [x] Versioned customer automation API, OpenAPI discovery, idempotency, confirmation, dry-run and job waiting. See [Customer API v1](docs/API-V1.md).
- [x] Customer MCP over HTTP and stdio, a scriptable CLI, and copyable agent setup on the API keys page. See [Agent setup](docs/AGENTS.md) and [CLI](docs/CLI.md).
- [x] Per-site PHP version, settings and optional modules with validated job application and rollback. Split access, web errors and PHP-FPM logs with time and text filters. [Website operations](docs/WEBSITES.md#php-settings)
- [x] Customer site environment, restart, runtime apply and logs, verified DNS zone records, managed aliases and mailbox resets, and backup run details and restore previews.

## Artifact deployment follow-up

- [ ] Verify archive deployments and offline build presets on a quota-enabled Linux host with real containers and PostgreSQL.
- [x] Add Git source isolation and credentials, authenticated deployment webhooks and panel controls.
- [ ] Verify HTTPS and SSH Git fetches and GitHub and GitLab deliveries on a configured systemd Linux host.
