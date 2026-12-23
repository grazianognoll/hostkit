# HostKit

HostKit is a multi-tenant hosting panel with a Go API, a Next.js frontend, and a Linux agent for allowlisted, authenticated infrastructure operations. The control database supports SQLite and PostgreSQL.

## Features

- Tenant provisioning, service suspension, scoped admin and client tools, and default-required admin MFA. Optional OIDC SSO can be enabled without disabling local password and MFA login. [OIDC SSO](docs/OIDC.md)
- Administrator customer deletion supports a preview, typed confirmation, and resumable cleanup of tenant resources. Operators can keep backups for their retention window or purge the configured repositories. Finalization clears the local Stripe invoice cache. Historical invoices remain available in Stripe. [Customer deletion](docs/TENANT-DELETION.md)
- Customer email for account setup, password recovery, Stripe billing, service status, quota and TLS expiry. [Notification setup](docs/NOTIFICATIONS.md)
- Versioned customer API with OpenAPI discovery, replay-safe mutations, quota previews and bounded job waits. [Customer API v1](docs/API-V1.md)
- Tenant-scoped API keys for automation with expiration, IP restrictions, rate limits, and audit attribution. [API keys](docs/API-KEYS.md)
- [Site file manager](docs/FILES.md) for the SFTP webroot with UTF-8 editing, bounded transfers, and file operations.
- SFTP chroots and hard filesystem limits in systemd and Compose-only deployments, and static, PHP and Node.js hosting with tenant-wide runtime budgets and per-service caps.
- API uploads of ZIP and tar.gz site releases, isolated offline builds, rollback and deployment lifecycle events. [Artifact deployments](docs/DEPLOYS.md)
- Recurring DNS ownership verification, website lifecycle and redirects, and Traefik routing and ACME on a configured edge. [Website hosting](docs/WEBSITES.md)
- Stripe invoice history for clients and administrators, tax IDs and VAT through Stripe Tax or manual rates, and audited coupons and promotion codes. [Stripe billing](docs/BILLING.md)
- Tenant and site cron jobs for PHP and Node with isolated execution, plan limits, and API, CLI and MCP controls. [Cron jobs](docs/CRON.md)
- Per-site PHP versions, resource settings and optional modules, plus bounded access, web error and PHP-FPM log views with time and text filters. [Website operations](docs/WEBSITES.md)
- Site environment secrets and restart in the panel and API, plus verified-zone record editing through the API. [Customer DNS records](docs/DNS-API.md)
- Credential revocation on password reset, recent sign-in for factor changes, and guarded tenant job webhooks. [Security upgrade](docs/RUNBOOK.md#credential-and-webhook-security-upgrade)
- Managed MySQL and PostgreSQL databases, users, grants, usage, size limit enforcement, and agent-mediated PostgreSQL quota cleanup. [Databases](docs/DATABASES.md)
- Mailcow or Docker Mailserver domains, mailboxes, aliases, quotas and DNS publishing with Cloudflare or a manual DNS workflow. Optional Roundcube webmail with one-click SSO for Docker Mailserver, and a Mailcow SOGo login fallback. [Mail](docs/EMAIL.md)
- Admin cPanel backup upload, SSH or WHM API pull, resumable draft website import, optional MySQL, mail, and TLS restore, and opt-in Cloudflare DNS cutover. [cPanel migration](docs/MIGRATION-CPANEL.md)
- Tenant restic snapshots and restores for managed webroots, database dumps and Maildir. [Backup and key escrow](docs/BACKUP.md)
- Numbered site releases from archives or Git, deploy credentials, push webhooks and rollback. Git fetches require an opted-in systemd agent. [Site deployments](docs/DEPLOYS.md)
- Admin health, jobs, audit, tenant drift with opt-in recreation of missing resources, a plan catalog and tenant overrides, daily usage summaries, and a retryable billing webhook outbox. [Operations](docs/OPERATIONS.md)
- Optional Stripe Checkout and Customer Portal, subscription-based plan assignment, and billing-specific suspension and recovery. An optional payment-gateway adapter can replace Stripe while standalone installs keep native billing defaults. [Billing](docs/BILLING.md)

See [feature status](FEATURES_MISSING.md) for operator prerequisites and remaining work. The `v1.0.0` acceptance record is [docs/ACCEPTANCE-v1.0.0.md](docs/ACCEPTANCE-v1.0.0.md). Release tagging and checksum steps are in [docs/RELEASE.md](docs/RELEASE.md). Changes are listed in [CHANGELOG.md](CHANGELOG.md).

## Agent and command-line access

Create a scoped customer key in **Settings → API keys**. Connect over the panel's `/mcp` endpoint or build a local stdio client with `make mcp`. Build the customer CLI with `make cli`. [Agent setup](docs/AGENTS.md) · [CLI](docs/CLI.md)

## Install on a fresh server

On a new Ubuntu or Debian machine, including 64-bit Raspberry Pi, run:

```sh
curl -fsSL https://raw.githubusercontent.com/grazianognoll/hostkit/main/scripts/install.sh | sudo bash
```

The installer detects the OS and architecture, installs Docker if needed, writes secrets, starts the stack, and prints `https://panel.example.com/setup` plus the one-time setup token on a separate line. Open `/setup`, paste the token, and create the administrator, set the panel hostname, and optionally connect mail, DNS, Stripe, backups, and customer signup. Re-running the installer keeps existing secrets and data. For production, download a release tag, verify the published SHA-256, and install with `HOSTKIT_REF=v1.0.0`. [Release checklist](docs/RELEASE.md)

For unattended installs, pass `--yes`, `--domain`, `--email`, and `--profile pi` or set `HOSTKIT_NONINTERACTIVE=1`. Headless deployments that already seed an administrator from `HOSTKIT_ADMIN_PASSWORD` skip the wizard.

## Run locally

From the repository root, run `scripts/gen-env.sh`, set `HOSTKIT_ACME_EMAIL` and `HOSTKIT_ALLOW_UNQUOTAED=1` in the development `.env`, and create the shared network once with `docker network create hostkit-edge`. Then run `docker compose up -d --build --wait`. Open `http://localhost:3000` and sign in as `admin` with `HOSTKIT_ADMIN_PASSWORD`. Enroll TOTP and sign in again. The development stack explicitly enables cleartext agent HTTP and unverified database transport. The development agent provisions test directories and skips host account, quota and sshd changes.

Use `make lint`, `make test`, `make test-integration` and `make dev`. Run `make doctor` with the API environment exported, or `docker compose exec backend go run ./backend/cmd/doctor` in the development stack.

## Hosting features in v1.0.0

Reseller Phase 1 provides operator-managed allocations, scoped customer lifecycle, reseller plans and a reservation ledger. Reseller Phase 2 adds white-label branding, reseller API keys with MCP isolation, and a commercial usage ledger. Multi-server Phase 1 provides a node registry, capacity placement, job generation fencing and signing-key rotation. Multi-server Phase 2 adds per-node topology and tenant migration. Reseller billing and failover remain later work. [Resellers](docs/RESELLERS.md) · [Multi-server hosting](docs/MULTI-SERVER.md)

## Production

Use the [Debian/Ubuntu installation guide](docs/INSTALL.md) to set up the root systemd agent, production Compose overlay, ingress, data stores and monitoring. The production agent channel uses TLS 1.3 mutual authentication and signed responses. The agent verifies customer MySQL and PostgreSQL server identities. Follow the [upgrade and rollback guide](docs/UPGRADE.md) for version changes.

For a Docker-only installation with a dedicated SFTP service, use the [Compose-only install](docs/INSTALL.md#compose-only-install). Generate standalone configuration with `scripts/gen-env.sh --standalone`, set `HOSTKIT_ACME_EMAIL` in `.env`, and start the stack with `make compose-standalone`. Run `make doctor` to confirm SFTP health and whether loop limits or measurement are active.

For a Raspberry Pi 4 with 8 GB RAM and a 64-bit OS, enable `HOSTKIT_PROFILE=pi` in `.env` to use the smaller database settings. [Raspberry Pi installation](docs/INSTALL.md#raspberry-pi--low-memory)

[Install, update, and stage WordPress on a published PHP site with automatic rollback for updates and staging pushes](docs/WORDPRESS.md)
