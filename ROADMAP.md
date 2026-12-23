# HostKit roadmap

## Implemented in v1.0.0

- Go control API with SQLite and PostgreSQL migrations, Next.js panel, Linux agent, scoped sessions, MFA, and optional OIDC SSO.
- Tenant accounts, website lifecycle, private customer databases, Mailcow or Docker Mailserver, Roundcube SSO, tenant quotas, and suspension.
- Restic backups and restore controls, a durable job queue, audit, drift inventory, Prometheus metrics, and operational alerts.
- Plan catalog, effective tenant limits, daily metering, Stripe or optional payment-gateway billing, and admin management views.
- One-line installer, first-run `/setup`, optional `/signup`, production install and upgrade guides, environment generator, operator doctor, and disposable Compose smoke jobs.
- Reseller Phase 1 ownership and allocation, and multi-server Phase 1 node placement with job fencing.

## Production acceptance

- Review [ACCEPTANCE-v1.0.0.md](docs/ACCEPTANCE-v1.0.0.md) and complete the operator live checks for the target host: systemd or Compose-only, public HTTPS, mail, DNS, backups, and billing credentials.
- Validate the runbook on Debian, Ubuntu, or Raspberry Pi 4 Compose-only hardware, including SFTP, quotas, and restore.
- Tag `v1.0.0` only after that review. Follow [RELEASE.md](docs/RELEASE.md).

## Phase 2 and later

These items are outside the v1.0.0 release:

- Reseller branding, reseller billing, reseller API keys/MCP, and managed tenant migration.
- Multi-server failover, tenant moves, and remaining topology work.
- Stripe metered usage and HostKit-generated invoices.
- Streamed file transfers, archive create/extract, tenant team roles, and customer self-service deletion.
- Certificate expiry reporting and automated SMTP delivery probes.

See [feature roadmap](ROADMAP_FEATURES.md) for open product work and [tasks](TASKS.md) for the engineering checklist.
