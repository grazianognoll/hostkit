# HostKit roadmap

## Implemented foundations

- Go control API with SQLite and PostgreSQL migrations, Next.js panel, Linux agent, scoped sessions and MFA.
- Tenant accounts, website lifecycle, private customer databases, Mailcow integration, tenant quotas and suspension.
- Restic backups and restore controls, a durable job queue, audit, drift inventory and operational alerts.
- Plan catalog, effective tenant limits, daily metering and billing delivery, with admin management views.
- Production install and upgrade guides, environment generator, operator doctor and a disposable Compose smoke job.

## Production acceptance

- Validate the runbook with a Debian or Ubuntu host, including SSH chroots and hard quotas, private management networks, public ACME, and real providers.
- Exercise panel database disaster recovery, restore from off-host copies, Mailcow send/receive and mail import, and customer PostgreSQL import in the target deployment.
- Record acceptance results before tagging a release.

See [feature roadmap](ROADMAP_FEATURES.md) for open product work and [tasks](TASKS.md) for the engineering checklist.
