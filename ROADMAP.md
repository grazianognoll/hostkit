# HostKit Panel - AI-First Roadmap

## 1. Delivery Strategy

This project is built mainly with AI pair-programming, with human review at every security- or infra-critical checkpoint.

Principles:
- Ship in small vertical slices
- Keep prompts/specs explicit and test-driven
- Require human approval before privileged/production-impacting steps
- Prioritize deterministic templates and idempotent operations

## 2. Milestones

### Milestone 0 - Foundation (Week 1)

Goals:
- Initialize monorepo structure (`backend`, `frontend`, `agent`)
- Set up CI (lint + tests)
- Add baseline coding standards and prompt conventions
- Create SQLite schema + migration system + repository interfaces

Deliverables:
- Project skeleton with build/test commands
- First migrations committed
- ADRs for architecture and security boundaries

Exit Criteria:
- `make test` (or equivalent) runs green in CI
- Repo has clear contribution workflow for AI-assisted changes

### Milestone 1 - Auth + Roles (Week 2)

Goals:
- Implement login/logout/session handling
- Implement roles (`admin`, `client`) and tenant scoping
- Add MFA (TOTP first, then WebAuthn)
- Add audit logging foundation

Deliverables:
- Auth endpoints + UI login flow
- MFA enrollment/verification screens
- RBAC middleware and tenant-guarded query patterns

Exit Criteria:
- Client cannot access cross-tenant data
- Admin can access global views
- Auth and MFA flows covered by integration tests

### Milestone 2 - Privileged Agent + Jobs (Week 3)

Goals:
- Implement local privileged agent with strict allowlist
- Implement async job system (`pending/running/succeeded/failed`)
- Connect API mutations to job runner

Deliverables:
- Agent API contract + auth between panel and agent
- Job UI status views
- Structured error reporting and retry behavior

Exit Criteria:
- No direct privileged shell operations from web API
- Every mutating action creates job + audit records

### Milestone 3 - Client Self-Service Core (Week 4)

Goals:
- SFTP password rotation
- SFTP password auth toggle (explicit policy, not empty-password trick)
- SSH key CRUD with filesystem sync

Deliverables:
- Client settings pages for SFTP/SSH
- Backend handlers + agent actions
- Tests for safe auth mode transitions

Exit Criteria:
- Key-based access stays valid during password mode toggles
- File updates are idempotent and permission-safe

### Milestone 4 - Sites and Domains (Week 5)

Goals:
- Multi-site support per tenant
- Domain add/remove with compose + Traefik label updates
- DNS instructions + non-blocking verification checks

Deliverables:
- Domain management UI
- Deterministic config rendering
- Safe deploy/redeploy pipeline with rollback behavior

Exit Criteria:
- Domain activation never blocked by DNS check status
- Failed deploy reports clear job errors and preserves last-good config

### Milestone 5 - Self-Hosted Email Forwarding (Week 6)

Goals:
- Forwarding rule CRUD
- Integration with local mail stack (e.g., Postfix maps)
- Validate and reload safely through agent

Deliverables:
- Email forwarding management UI
- DNS guidance (MX/SPF/DKIM/DMARC)
- Reload and syntax-check job flow

Exit Criteria:
- Rule changes are auditable and reversible
- Invalid configs do not break mail service reload path

### Milestone 6 - Admin Provisioning + Feature Toggles (Week 7)

Goals:
- One-click tenant provisioning workflow
- Feature toggles/limits management (manual, no billing)
- Admin impersonation flow

Deliverables:
- Admin tenant creation UI/API
- Feature toggle controls
- Impersonation with explicit session markers and audit logs

Exit Criteria:
- New tenant can be provisioned end-to-end from panel
- Impersonation actions are clearly attributed in audit trail

### Milestone 7 - Hardening and Release (Week 8)

Goals:
- Security hardening and penetration checklist
- Observability and retention tasks (30-day audit cleanup)
- Backup/restore and rollback drills
- Documentation and runbooks

Deliverables:
- Production readiness checklist
- Incident/runbook docs
- Tagged v1 release

Exit Criteria:
- All acceptance criteria in `SPEC.md` validated
- Staging sign-off completed

## 3. AI-First Execution Workflow

For each feature:
1. Human writes/updates mini-spec (inputs, outputs, constraints, tests).
2. AI generates implementation + tests in one PR-sized unit.
3. Human reviews security/infra-sensitive logic.
4. AI addresses review, updates docs, and finalizes.

Rules:
- Keep PRs small (<500 lines preferred).
- Require tests for all mutation paths.
- Never allow AI-generated privileged commands without explicit review.
- Use code owners for `agent`, auth, and infra config renderers.

## 4. Quality Gates (Per Milestone)

- Lint/type/test green
- Integration tests for changed APIs
- Audit log events verified for mutating flows
- Security checklist completed for auth/agent/domain/mail changes
- Docs updated (`SPEC.md`, API docs, runbook snippets)

## 5. Risks and Mitigations

- **Risk:** AI introduces insecure command execution.
  - **Mitigation:** strict agent allowlist + human review on privileged code.
- **Risk:** Config drift/broken deploys from template edits.
  - **Mitigation:** deterministic templates + last-good backup + rollback.
- **Risk:** AI-generated tests miss edge cases.
  - **Mitigation:** add contract tests and negative-path test checklist.
- **Risk:** SQLite-specific assumptions leak into architecture.
  - **Mitigation:** repository abstraction + portable SQL patterns.

## 6. Suggested Team Cadence

- Weekly planning: choose one milestone slice
- Daily: AI-assisted build/review loop
- Twice weekly: security/ops review checkpoint
- End of week: staging demo + retro + roadmap adjustment

