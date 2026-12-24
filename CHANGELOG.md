# Changelog

All notable changes to HostKit are documented in this file.

## [v1.0.0] - unreleased

First production release of the HostKit multi-tenant hosting panel.

### Added

- Go control API, Next.js panel, and allowlisted Linux agent with SQLite and PostgreSQL control databases.
- Session authentication with Argon2id, optional TOTP and WebAuthn, admin MFA by default, API keys, and optional OIDC SSO.
- Tenant provisioning, SFTP and SSH key controls, static/PHP/Node sites, DNS ownership checks, cron, file manager, WordPress install/update/staging, and archive or Git deployments.
- Managed MySQL and PostgreSQL, Mailcow or Docker Mailserver, optional Roundcube with one-click SSO, and a Mailcow SOGo login fallback.
- Plans, usage, signed billing webhooks, optional Stripe Checkout/Portal, and an optional `payment_gateway` adapter.
- Reseller Phase 1: operator-managed allocations, scoped customer lifecycle, reseller plans, and a reservation ledger.
- Reseller Phase 2: white-label branding, reseller API keys with MCP isolation, and a commercial usage ledger.
- Optional Stripe Connect Express onboarding and connected-account Checkout for reseller customers, with offline billing remaining the default.
- Multi-server Phase 1: node registry, capacity placement, job generation fencing, and signing-key rotation.
- Multi-server tenant migration data plane: signed staging archives, authenticated node-to-node transfer, isolated restore, cutover freeze, and rollback.
- One-line Ubuntu/Debian installer, first-run `/setup` wizard, and optional customer `/signup`.
- Prometheus `/metrics` on dedicated listeners, readiness, audit, drift inventory, restic backups, cPanel import, customer API v1, MCP, and CLI.
- Compose-only standalone mode with chrooted SFTP, loop-backed ext4 quotas when the host supports them, and a Raspberry Pi 4 low-memory profile.

### Fixed

- Loop quota growth grants `SYS_RESOURCE` so online ext4 resize can finish, and retries recover a volume whose image is already larger than its filesystem.
- Agent startup and tenant reconcile reattach shared MySQL and PostgreSQL containers to existing per-site database networks after those containers are recreated.
- The panel and Traefik edge send clickjacking and content-type protections, and the Next.js `X-Powered-By` header is disabled.
- Successful account provisioning activates tenants that were still `provisioning`.
- Reseller plan creation clamps omitted default limits to the reseller allocation ceilings.
- `GET /api/admin/agents` returns an empty JSON array when no agents are registered.

### Security

- OIDC linking requires `(issuer, sub)` or a verified full email match; enrolled MFA is preserved unless a trusted `amr`/`acr` is configured.
- Paid self-signup stays `pending_payment` until hosted checkout is verified.
- Setup tokens are printed separately from `/setup` and are not placed in query strings.
- Payment-gateway webhooks require a timestamped HMAC and invoice re-fetch.
- Installer pins `--ref` / `HOSTKIT_REF` and verifies the Docker apt GPG fingerprint.
- Production agent transport uses TLS 1.3 mutual authentication and signed responses.

### Install and upgrade

Fresh Ubuntu or Debian hosts, including 64-bit Raspberry Pi:

```sh
curl -fsSL https://raw.githubusercontent.com/grazianognoll/hostkit/main/scripts/install.sh | sudo bash
```

For a pinned release, download the tag archive, verify the published SHA-256, and run the installer with `HOSTKIT_REF=v1.0.0`. See [INSTALL.md](docs/INSTALL.md) and [RELEASE.md](docs/RELEASE.md).

Existing deployments should follow [UPGRADE.md](docs/UPGRADE.md): matching backend, frontend, and agent revisions, control-database migrations, then doctor and a disposable-tenant check.

Tag `v1.0.0` only after this release commit is on `main`. Do not retag an earlier commit.
