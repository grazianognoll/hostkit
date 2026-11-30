# HostKit Panel - Execution Tasks

This backlog maps directly to `ROADMAP.md` and `SPEC.md`.

Status legend:
- [ ] Not started
- [~] In progress
- [x] Done

## Milestone 0 - Foundation

- [x] Create monorepo layout: `backend/`, `frontend/`, `agent/`, `docs/`
- [x] Add root task runner (`Makefile` or `justfile`) with `lint`, `test`, `dev`
- [x] Configure CI pipeline (lint + unit tests + integration test job)
- [x] Add contribution guide for AI-assisted development (`docs/AI_WORKFLOW.md`)
- [x] Define ADR-001 architecture boundaries (API vs privileged agent)
- [x] Define ADR-002 security baseline (auth/session/logging)
- [x] Set up SQLite migrations framework
- [x] Create initial DB schema migration (users, tenants, sessions, jobs, audit_logs, etc.)
- [x] Implement repository interfaces to keep DB swappable
- [x] Seed the local admin from operator-supplied credentials and require Compose secrets
- [x] Authenticate, sign and scope agent execute requests to job tenants

## Milestone 1 - Auth + Roles

- [x] Implement password auth endpoints (`login`, `logout`)
- [x] Use Argon2id for passwords and upgrade verified legacy hashes
- [x] Require admin MFA by default, with restricted sessions for initial enrollment
- [x] Implement secure session cookie handling
- [x] Add CSRF protection for mutating routes
- [x] Implement RBAC middleware (`admin`, `client`)
- [x] Implement tenant scope middleware/helpers
- [x] Build TOTP enrollment + verification backend
- [x] Build WebAuthn registration + verification backend
- [x] Build Next.js login + MFA UI flows
- [x] Add auth rate limiting and lockout/backoff
- [x] Add audit events for auth actions
- [x] Add integration tests for auth and tenant isolation

## Milestone 2 - Privileged Agent + Jobs

- [x] Create privileged agent service scaffold
- [x] Define agent allowlist action contract (no generic shell)
- [x] Implement API->agent authenticated request channel
- [x] Implement async job queue model and worker
- [x] Add job states: `pending`, `running`, `succeeded`, `failed`, `dead`, `canceled`
- [x] Add retry strategy for safe idempotent failures
- [x] Expose job status endpoints in backend
- [x] Build Next.js job status UI
- [x] Add audit records for all job-triggering actions
- [x] Add integration tests for job lifecycle + failure reporting

## Milestone 3 - Client Self-Service Core

- [x] Implement SFTP password rotation action via agent
- [x] Apply the OpenSSH password-auth toggle and synchronize the tenant’s authorized keys
- [x] Queue managed service suspension and restoration with agent confirmation
- [x] Implement SSH keys CRUD API
- [x] Implement authorized_keys file sync and validation
- [x] Build client settings pages (SFTP + SSH keys)
- [x] Add safeguards for key-only mode transitions
- [x] Add audit log coverage for SFTP/SSH actions
- [x] Add integration tests for SFTP auth mode correctness

## Milestone 4 - Sites and Domains

- [x] Implement `sites` CRUD (tenant-scoped)
- [x] Implement domain add/remove API per site
- [x] Implement deterministic compose + Traefik label rendering
- [x] Render root-controlled per-site manifests and mount tenant webroots read-only
- [x] Implement safe redeploy job flow for client stack
- [x] Ship Traefik ACME edge and allowlisted Docker discovery proxy
- [x] Add runtime selection and deployment for static, PHP and Node.js sites
- [x] Require verified domain ownership before routing, with an administrator override
- [x] Verify ownership automatically with DNS TXT and track whether DNS points at the public edge
- [x] Apply per-domain HTTPS, canonical host, and path redirects
- [x] Deploy, stop, start, and delete sites through the agent and report container state
- [x] Build domain management UI
- [x] Build DNS instruction UI (non-blocking)
- [x] Implement DNS status checks (warning only)
- [x] Test domain lifecycle, tenant scoping and generated runtime manifests

## Milestone 5 - Self-Hosted Email Forwarding

- [x] Choose local mail integration target (Postfix maps format + reload command)
- [x] Implement forwarding rules schema + CRUD API
- [x] Implement agent writer for forwarding map files
- [x] Implement config syntax validation before reload
- [x] Implement safe mail service reload action
- [x] Build email forwarding UI
- [x] Add DNS guidance blocks for MX/SPF/DKIM/DMARC
- [x] Add job + audit coverage for forwarding changes
- [x] Add integration tests for invalid config handling and recovery

## Milestone 6 - Admin Provisioning + Feature Toggles

- [x] Implement admin create-tenant API
- [x] Provision a Unix user and private group using the tenant’s immutable system ID
- [x] Implement client directory scaffolding (`/srv/clients/$CLIENTNAME`)
- [x] Implement baseline file templates (`compose.yml`, nginx config, ssh dir)
- [x] Implement first deploy/start stack action
- [x] Implement feature toggles API (PHP/Node/MySQL/email forwarding)
- [x] Implement limits API (CPU/RAM/storage/site/domain)
- [x] Build admin tenant provisioning UI
- [x] Build admin feature toggles UI
- [x] Implement admin impersonation start/stop flows
- [x] Add explicit impersonation audit markers
- [x] Add integration tests for end-to-end tenant provisioning

## Milestone 7 - Hardening and Release

- [x] Add configurable audit retention with a 365-day default
- [x] Add structured logging standard (API + agent)
- [x] Add health checks and readiness endpoints
- [x] Run security hardening checklist (auth, sessions, agent, file writes)
- [x] Add managed tenant restic backups, restore, admin health, and [recovery instructions](docs/BACKUP.md)
- [x] Recreate active site containers after live web restore and roll back on failure
- [x] Add rollback drill procedure and test it in staging
- [x] Finalize API documentation
- [x] Finalize operator runbook (`docs/RUNBOOK.md`)
- [ ] Execute full acceptance test pass from `SPEC.md`
- [ ] Tag and document `v1.0.0` release

## Mailcow Integration

- [x] Require verified mail domain ownership or admin override and confirm domain activation in Mailcow.
- [x] Track Mailcow alias IDs and protect foreign aliases. Clamp mailbox and domain quota and expose live mailbox usage.
- [x] Report Mailcow API and TCP health. Show and verify expected mail DNS, with optional Cloudflare publishing.
- [ ] Exercise delivery, DNS cutover and recovery on a live Mailcow deployment.

- [x] Implement mailcow HTTP client (`agent/internal/mailcow/client.go`)
- [x] Add mailcow client unit tests against mock server
- [x] Add 6 mailcow agent actions (add/delete domain, add/edit/delete mailbox, sync aliases)
- [x] Add mailcow_domains and mailcow_mailboxes tables + repository layer
- [x] Add mailcow domain and mailbox CRUD API endpoints (feature-toggle gated)
- [x] Add forwarding rule branch: mailcow_sync_aliases when feature enabled
- [x] Add tenant feature toggle check helper (`tenantHasFeature`, `getTenantLimit`)
- [x] Build mailcow domains frontend page
- [x] Build mailcow mailboxes frontend page
- [x] Add integration tests for mailcow feature gate, CRUD, and forwarding branch
- [x] Update SPEC.md, API.md, CLAUDE.md with mailcow documentation

## Cross-Cutting Tasks (Do continuously)

- [ ] Keep PR size small and feature-scoped
- [ ] Require tests for all mutating endpoints
- [ ] Require human review on auth/agent/infra-config changes
- [ ] Keep migrations backward-safe and reversible where possible
- [ ] Keep `SPEC.md`, `ROADMAP.md`, and this `TASKS.md` aligned

## Security Hardening

- [x] Validate MySQL identifiers, escape passwords, and pass credentials outside CLI arguments
- [x] Use an internal MySQL network, restricted account hosts, and a dedicated agent credential
- [x] Enforce the per-tenant database count cap atomically across customer engines
- [x] Add customer PostgreSQL 16, confirmed database operations, and usage collection
- [x] Add TLS MySQL remote allowlists and quota reconciliation
- [x] Enforce PostgreSQL size limits with a tenant connection block and automatic recovery
- [ ] Add temporary customer cleanup access for blocked PostgreSQL databases
- [x] Validate customer hostnames at API and agent boundaries and marshal managed Compose settings as YAML
- [x] Encrypt queued job credentials, redact job responses, and scrub terminal job payloads.

## Suggested First Sprint (Starter Set)

- [ ] Monorepo + CI setup
- [ ] Initial migrations + repository interfaces
- [ ] Login/logout + secure session baseline
- [ ] Basic RBAC + tenant isolation middleware
- [ ] Job table + minimal job worker skeleton


## Tenant resource isolation

- [x] Install an SFTP-only group policy and verify per-user configuration before reloading OpenSSH.
- [x] Persist hardened per-site Compose resource limits and recreate services through Compose.
- [x] Apply XFS and ext4 disk quotas and show home usage versus the tenant's limit in the panel.
- [ ] Verify SFTP, Compose recreation, and disk quota enforcement on a configured Linux host.

### Operations core

- [x] Add worker leases, backoff, dead-letter state, job keys, and admin job controls.
- [x] Add tenant inventory, drift history, and corrective jobs for validated repair classes.
- [x] Serialize site, domain, database and mail admission checks with panel writes.
- [x] Audit mutation requests and job outcomes, with filters and append-only record enforcement.
- [x] Add metrics, readiness, alert rules and webhook notifications, and an admin health and audit page.
- [ ] Verify monitoring against the production agent, Mailcow, DNS provider, and webhook destination.
- [ ] Verify privileged inventory probes and corrective jobs on a configured Linux host.
- [x] Add plan limits, tenant overrides, usage summaries, and a durable billing outbox.
- [x] Add trusted-proxy client IP resolution and database-backed alert cooldowns.
