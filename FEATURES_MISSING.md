# HostKit feature status

## Implemented

- Administrator customer deletion with preview, resumable cleanup including cron and notifications, and backup retention or purge. [Customer deletion](docs/TENANT-DELETION.md)

- Bearer-only customer API v1 for sites, domains, databases, mail, backups, jobs, audit, account, and usage. OpenAPI discovery, job waits, mutation idempotency, destructive confirmations, and creation previews. [Customer API v1](docs/API-V1.md)

- Session authentication with Argon2id, admin MFA by default, optional client MFA, TOTP and passkeys, recovery codes, atomic password resets with credential revocation, recent sign-in for factor changes, access audit and tenant-scoped client APIs.
- Tenant provisioning and suspension, SFTP keys and password controls, static/PHP/Node site lifecycle, renewable DNS ownership checks, DNS pointing diagnostics and per-domain redirects.
- API artifact deployment with ZIP and tar.gz uploads, offline build presets, numbered releases, rollback and structured lifecycle logs. [Artifact deployments](docs/DEPLOYS.md)
- Tenant and site cron jobs with a read-only PHP or Node runtime, timeout, latest run output, cancellation on tenant deletion, and opt-in disabled cPanel cron restore. [Cron jobs](docs/CRON.md)
- Per-site PHP versions and allow-listed settings and modules, with a leased apply job. The viewer splits web access, web errors and PHP-FPM errors and supports time and literal text filters and text download. [Website operations](docs/WEBSITES.md#php-settings)
- Per-site environment variables with write-only secrets, queued runtime changes and restart, bounded site logs, and verified-zone DNS records through the customer API. [Site operations](docs/WEBSITES.md#environment-and-logs) · [Customer DNS records](docs/DNS-API.md)
- Private customer MySQL and PostgreSQL with agent-confirmed lifecycle, scoped users and grants, usage collection and size-limit enforcement. MySQL remote allowlists require a separate TLS-enabled deployment.
- Optional Roundcube webmail for Docker Mailserver with one-click SSO, and Mailcow SOGo login links. Customer vanity webmail hostnames remain future work.
- Mailcow and Docker Mailserver ownership-checked domain deletion and mailbox lifecycle, alias sync, quotas and health, manual DNS instructions and Cloudflare mail DNS publishing and verification.
- Admin cPanel backup upload, SSH or WHM API pull, saved dry-run plans, resumable restores, and confirmed Cloudflare DNS cutover with managed-record rollback. [cPanel migration](docs/MIGRATION-CPANEL.md)
- Restic backup runs, retention, history and restore for managed webroots, customer database dumps and Maildir. Web replacement automatically recreates and verifies active site containers and rolls back on failure. Database imports stage into a fresh managed database. Mail import records per-mailbox completion and reports partial results.
- Job leases, retries, dead letters, idempotency for supported operations, tenant drift inventory and limited repairs, including PostgreSQL table, sequence and default-privilege grants, audit, monitoring, plans, tenant overrides, daily usage summaries and signed billing webhook delivery and public HTTPS tenant job webhooks. Admin views cover global health, tenant details, plans and billing delivery.
- SMTP customer email with a leased outbox, self-service password reset, notification preferences and admin delivery history. [Notification setup](docs/NOTIFICATIONS.md)
- Optional Stripe subscriptions with hosted Checkout and Customer Portal, linked plan prices, and billing-specific grace, suspension and recovery.
- Opt-in recreation for missing managed databases, logins, grants, mail resources and routes on running sites. Manual recreation uses the same tenant safeguards. Recovery creates empty databases and mailboxes, and affected users must set a new password.
- Production installation and upgrade instructions, secret generation, doctor, SQLite/PostgreSQL migration parity and a disposable Compose smoke workflow.
- One-line Ubuntu/Debian installer, first-run web setup wizard, and optional customer self-signup.

- Compose-only panel, database, agent and OpenSSH SFTP stack with loop-backed ext4 disk limits when the host supports them. The standalone smoke flow exercises SFTP, quota enforcement or panel fallback, and restic recovery.
- Native Linux arm64 standalone image builds and an opt-in database memory overlay for Raspberry Pi 4 (8 GB). Compose-only loop quotas, cron binds, archive deployments, WordPress health probes and concurrent site status were exercised on physical Pi 4 hardware; remaining live rechecks are listed in [ACCEPTANCE-v1.0.0.md](docs/ACCEPTANCE-v1.0.0.md). [Raspberry Pi installation](docs/INSTALL.md#raspberry-pi--low-memory)

- Customer MCP over the panel HTTPS endpoint or stdio, a scriptable Go CLI, and copyable agent configurations in API key settings. Binary deployment upload uses the CLI or API. [Agent setup](docs/AGENTS.md) · [CLI](docs/CLI.md)

## Requires operator setup and verification

- Systemd installs require the host agent, SSH policy and configured quota filesystem. Compose-only hard limits require loop devices, shared mount propagation and agent mount capabilities. Measurement mode leaves SFTP writes to the filesystem.
- Traefik ingress with public DNS and ACME, deployment-specific firewall rules, and private CA provisioning and rotation. Generated sites use dedicated bridges and per-site PHP-FPM sockets. Replacing shared infrastructure containers requires redeploying affected sites to restore their bridge attachments. Plans bound the combined CPU, memory and PIDs of each tenant’s site services.
- Production mail deployment, notification mailbox setup and external delivery verification, Cloudflare credentials if using managed DNS, and Prometheus targets and alert recipients.
- Off-host repository storage, backup key escrow, panel database and arbitrary container-volume recovery. Database staging needs scoped credentials and an operator-approved cutover. Mail import needs Dovecot staging. Interrupted mailbox appends can require operator review. Encrypted Mailcow archives also require the corresponding encryption keys.
- Stripe sandbox and deployment acceptance, Customer Portal configuration, webhook delivery and dunning settings. [Stripe setup](docs/BILLING.md)
- Agent-mediated PostgreSQL cleanup windows should be verified on a live customer PostgreSQL instance.
- Production acceptance checks for SFTP, quota enforcement, public TLS, mail delivery, live customer PostgreSQL and remote MySQL. The fresh-install test exercises local restic recovery in a disposable Linux container stack.

## Still missing

- Reseller branding, reseller billing, reseller keys/MCP, and multi-server failover. Reseller Phase 1 and multi-server Phase 1 placement plus Phase 2 topology and tenant migration are implemented. See [Resellers](docs/RESELLERS.md), [Multi-server hosting](docs/MULTI-SERVER.md) and the [design](docs/design/RESELLERS-MULTISERVER.md).

- Automatic cPanel application configuration rewrites, PostgreSQL restore, and archive downloads using only a cPanel account token. Direct DNS mutation requires a configured Cloudflare zone and applies to HostKit-managed changes. Other providers and conflicting unmanaged records require operator action. [cPanel migration](docs/MIGRATION-CPANEL.md)

- Online shrink of Compose-only loop-backed filesystems and automatic migration from measured homes. The standalone agent uses the raw Docker socket.

- Automated end-to-end inbox delivery probes, a general DNS records editor in the panel, and certificate issuance.
- Stripe metered billing and HostKit-generated invoices remain outside scope. HostKit displays Stripe-issued invoices in My Billing and Admin Billing, supports Stripe Tax or manual rates, and manages coupons and promotion codes through Stripe. Tenant deletion clears the local invoice cache. Historical invoices remain available through Stripe. [Stripe billing](docs/BILLING.md)
- An automated database rename or swap after a staged restore, and a general managed database credential-rotation workflow.
- Automatic recovery of quota-blocked databases and remaining unmanaged drift, managed multi-node failover, and shared rate-limit or WebAuthn challenge state. Agent registration and assignment exist.
- Customer self-service deletion.
- Tenant team roles and searchable archival access logs. [WordPress installation, managed updates, and staging with automatic push rollback](docs/WORDPRESS.md) are available.
- Streamed file transfers, recursive file operations, ZIP creation and ZIP or tar.gz extraction. [File manager](docs/FILES.md)

- Git deployments in container host mode, internet-enabled package builds, remote artifact URLs, and raw masked build process logs. The systemd Git path, repository-bound credentials, push webhooks, and panel deployment controls are implemented. Production Git and webhook acceptance still requires a quota-enabled Linux test host. [Deployment limits](docs/DEPLOYS.md)
