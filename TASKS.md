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
- [x] Add seed script for local dev admin account

## Milestone 1 - Auth + Roles

- [x] Implement password auth endpoints (`login`, `logout`)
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
- [x] Add job states: `pending`, `running`, `succeeded`, `failed`
- [x] Add retry strategy for safe idempotent failures
- [x] Expose job status endpoints in backend
- [x] Build Next.js job status UI
- [x] Add audit records for all job-triggering actions
- [x] Add integration tests for job lifecycle + failure reporting

## Milestone 3 - Client Self-Service Core

- [x] Implement SFTP password rotation action via agent
- [x] Implement SFTP password-auth toggle via explicit policy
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
- [x] Implement managed-section file update strategy
- [x] Implement safe redeploy job flow for client stack
- [x] Implement last-good config backup before apply
- [x] Build domain management UI
- [x] Build DNS instruction UI (non-blocking)
- [x] Implement DNS status checks (warning only)
- [x] Add integration tests for domain lifecycle + rollback path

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

- [ ] Implement admin create-tenant API
- [ ] Implement Linux user creation in `sftpusers` via agent
- [ ] Implement client directory scaffolding (`/srv/clients/$CLIENTNAME`)
- [ ] Implement baseline file templates (`compose.yml`, nginx config, ssh dir)
- [ ] Implement first deploy/start stack action
- [ ] Implement feature toggles API (PHP/Node/MySQL/email forwarding)
- [ ] Implement limits API (CPU/RAM/storage/site/domain)
- [ ] Build admin tenant provisioning UI
- [ ] Build admin feature toggles UI
- [ ] Implement admin impersonation start/stop flows
- [ ] Add explicit impersonation audit markers
- [ ] Add integration tests for end-to-end tenant provisioning

## Milestone 7 - Hardening and Release

- [ ] Add 30-day audit log retention cleanup job
- [ ] Add structured logging standard (API + agent)
- [ ] Add health checks and readiness endpoints
- [ ] Run security hardening checklist (auth, sessions, agent, file writes)
- [ ] Add backup/restore docs for DB and managed config files
- [ ] Add rollback drill procedure and test it in staging
- [ ] Finalize API documentation
- [ ] Finalize operator runbook (`docs/RUNBOOK.md`)
- [ ] Execute full acceptance test pass from `SPEC.md`
- [ ] Tag and document `v1.0.0` release

## Cross-Cutting Tasks (Do continuously)

- [ ] Keep PR size small and feature-scoped
- [ ] Require tests for all mutating endpoints
- [ ] Require human review on auth/agent/infra-config changes
- [ ] Keep migrations backward-safe and reversible where possible
- [ ] Keep `SPEC.md`, `ROADMAP.md`, and this `TASKS.md` aligned

## Suggested First Sprint (Starter Set)

- [ ] Monorepo + CI setup
- [ ] Initial migrations + repository interfaces
- [ ] Login/logout + secure session baseline
- [ ] Basic RBAC + tenant isolation middleware
- [ ] Job table + minimal job worker skeleton
