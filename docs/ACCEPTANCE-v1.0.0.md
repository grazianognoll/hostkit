# HostKit v1.0.0 acceptance record

This document records the `v1.0.0` acceptance pass against [SPEC.md](../SPEC.md) on `main` at `1a47b66` (includes PRs #62–#69). Automated commands were run on 23 December 2026 on an amd64 Linux host with Go 1.26.0, Node 22.24.0, PostgreSQL 16.16, and ShellCheck 0.9.0. Live Raspberry Pi 4 Compose-only evidence comes from merged hardware fixes. External-credential checks still require an operator.

No database migrations were added in this pass.

## Summary

| Area | Result |
| --- | --- |
| Automated unit, race, integration, lint, frontend, installer, and schema-parity checks | Passed |
| SPEC.md §13 acceptance criteria 1–10 | Covered by automated tests; live host confirmation remains for operator hardware |
| Raspberry Pi 4 Compose-only mode | Previously verified on live hardware; this pass did not re-run the physical Pi |
| Public domain, IdP, SMTP, Stripe, mail, DNS, WHM, and off-host backup checks | Require operator credentials |

## Automated verification

All commands below exited 0.

| Command | Working directory | Result |
| --- | --- | --- |
| `gofmt -l .` | `backend/`, `agent/` | No files listed |
| `go vet ./...` | `backend/` | Pass |
| `go vet ./...` | `agent/` | Pass |
| `go test ./...` | `backend/` | Pass (22 packages with tests) |
| `go test ./...` | `agent/` | Pass (8 packages) |
| `go test -race ./...` | `backend/` | Pass |
| `go test -race ./...` | `agent/` | Pass |
| `go test -tags=integration ./...` | `backend/` | Pass |
| `go test -tags=integration ./...` | `agent/` | Pass |
| `HOSTKIT_TEST_PARITY_POSTGRES_DSN=postgres://postgres:parity-ci@127.0.0.1:5432/parity?sslmode=disable HOSTKIT_TEST_MONITOR_POSTGRES_DSN=… go test . -run 'Test(MigrationParity\|OperationsStorage)$' -count=1` | `backend/` | `TestMigrationParity` PASS; `TestOperationsStorage` PASS on SQLite and PostgreSQL |
| `HOSTKIT_TEST_PG_DSN=… go test ./internal/api -run '^Test(CommercialOperationsStorage\|APIKeyManagementAndStorage\|CPanelImportAdminFlow)$' -count=1` | `backend/` | Pass |
| `npm test` | `frontend/` | 42 passed |
| `npm run lint` | `frontend/` | `frontend lint passed` |
| `npm audit --omit=dev --audit-level=moderate` | `frontend/` | `found 0 vulnerabilities` |
| `npm run build` | `frontend/` | Pass; includes `/setup`, `/signup`, `/admin/resellers`, `/reseller` |
| `npm run test:e2e` | `frontend/` | 323 passed, 1 skipped (desktop skip of the mobile-only drawer test) |
| `npm run test:integration` | `frontend/` | 1 passed |
| `shellcheck scripts/*.sh` | repository root | Pass |
| `scripts/test-install.sh` | repository root | Pass |
| `scripts/check-compose-secrets.sh` | repository root | Pass |
| `scripts/test-compose-pi.sh` | repository root | Pass |
| `make lint` | repository root | Pass |

GitHub Actions on the release pull request is expected to run the 12 CI jobs: `go` (backend), `go` (agent), three `client-binaries` targets, `installer`, `frontend`, `frontend-e2e`, `migration-parity`, `fresh-install`, `standalone-arm64`, and `standalone`.

## SPEC.md §13 acceptance criteria

| # | Criterion | Automated evidence | Live / operator status |
| --- | --- | --- | --- |
| 1 | Admin can create a client and the full client directory + user + stack is provisioned via one workflow. | Backend API, job, and agent provisioning tests; Playwright admin tenant flows; Compose smoke in CI `fresh-install` / `standalone`. | Confirm on the target Linux host after install. |
| 2 | Client can log in and enable either/both TOTP and passkey MFA. | Auth, TOTP, WebAuthn, and MFA rate-limit tests; Playwright security and MFA routes. | Passkeys need a matching `WEBAUTHN_RPID` / `WEBAUTHN_ORIGIN` on the public panel origin. |
| 3 | Client can rotate SFTP password and toggle password auth without breaking key-based SFTP access. | Agent SFTP policy tests; standalone smoke covers SFTP isolation. | Confirm password and key login on the deployment SFTP port. |
| 4 | Client can add/remove SSH keys and changes are reflected in SFTP auth behavior. | SSH key API and agent `sync_authorized_keys` tests. | Confirm with a disposable key on the live SFTP service. |
| 5 | Client can add/remove domains and panel updates routing config + redeploys successfully. | Domain, claim, and site deploy tests; Playwright sites/domains routes. | Public Traefik/ACME needs a real hostname. |
| 6 | DNS misconfiguration displays warnings but does not block domain activation. | DNS status and pointing-diagnostic tests. Current routing still requires DNS TXT ownership or an administrator override before proxy routes and ACME requests. Public pointing warnings remain separate from that ownership proof. | Confirm warning text against the operator DNS provider. |
| 7 | Client can manage self-hosted email forwarding rules and mail service reloads safely. | Email-forwarding and mail lifecycle tests. | Live Mailcow or Docker Mailserver reload needs the operator mail stack. |
| 8 | Admin can impersonate a client and actions are clearly audit-logged. | Impersonation and audit tests. | Spot-check the audit log on the live panel. |
| 9 | All mutating actions create both job records and audit log entries. | Job queue, API mutation, and audit tests. | Spot-check jobs and audit after a live mutation. |
| 10 | Tenant isolation prevents cross-tenant read/write access. | Tenant-scoped API, reseller 404 isolation, file, mail, and database tests. | Confirm with two disposable tenants on the live host. |

## Broader SPEC.md coverage

These shipped requirements sit outside the original ten-item list. Automated coverage is from the same command set above unless noted.

| SPEC area | Status |
| --- | --- |
| Password + optional TOTP/WebAuthn, Argon2id, admin MFA, session revocation | Automated tests passed |
| Optional OIDC SSO with `(issuer, sub)` or verified full-email linking, browser-bound state, and local MFA | Unit/integration tests passed. Live IdP login needs operator credentials. |
| First-run `/setup` wizard and optional `/signup` | API tests and Playwright routes passed. Paid signup stays `pending_payment` until a verified webhook. |
| One-line installer | `scripts/test-install.sh` and ShellCheck passed. A full privileged install on a fresh public host is an operator step. |
| Client SFTP, SSH keys, sites, domains, cron, PHP settings, files, WordPress, deployments | Automated tests and Playwright passed |
| Admin provisioning, suspension, feature toggles, plans, customer deletion | Automated tests passed |
| Reseller Phase 1 ownership, allocation ledger, `/api/reseller/*` | Automated tests and Playwright passed |
| Multi-server Phase 1 placement, fencing, key rotation | Automated tests passed. Two-node live placement is an operator check. |
| Jobs, leases, audit retention, drift, `/metrics` on dedicated listeners | Automated tests passed. Prometheus scrape and alert delivery need operator monitoring. |
| Mailcow / Docker Mailserver, Roundcube SSO, SOGo fallback | Automated tests and Playwright webmail specs passed. Live mailbox login needs mail credentials. |
| Stripe Checkout/Portal and optional `payment_gateway` adapter | Automated billing tests passed. Live checkout needs Stripe or gateway credentials. |
| Tenant restic backups and restore | Automated tests passed. Off-host restore needs operator storage. |
| SQLite and PostgreSQL control databases | `TestMigrationParity` passed from empty to head |
| Security baseline: cookies, CSRF, RBAC, agent allowlist, HMAC, TLS agent transport | Automated tests passed |
| Compose-only loop quotas and Pi profile | Script checks passed. Hardware notes are in the next section. |

## Live hardware: Raspberry Pi 4 Compose-only mode

HostKit has been exercised on a physical Raspberry Pi 4 in Compose-only mode. Merged fixes from that hardware include:

| Change | Hardware finding |
| --- | --- |
| [#57](https://github.com/grazianognoll/hostkit/pull/57) | `/dev/loopN` must be detected as block devices or the Pi silently falls back to measured quotas. |
| [#58](https://github.com/grazianognoll/hostkit/pull/58) | Loop-backed cron binds use `rslave` propagation; cron failed until that was accepted. |
| [#59](https://github.com/grazianognoll/hostkit/pull/59) | Archive deployments on the Pi Compose-only install needed a private `HOSTKIT_DEPLOY_SPOOL`. |
| [#60](https://github.com/grazianognoll/hostkit/pull/60) | WordPress health probes failed on the Pi because BusyBox `nc` closed before the response. |
| [#61](https://github.com/grazianognoll/hostkit/pull/61) | Parallel site-status requests on `Pattaya-raspi-4` returned 502 until read-only tenant actions shared a lock. Verified: four parallel status requests returned 200 and the Sites page smoke had zero 502s. |
| [#64](https://github.com/grazianognoll/hostkit/pull/64) | Loop quota growth on Pi standalone mode could enlarge the image without growing ext4; resize is now idempotent. |

This acceptance pass re-ran `scripts/test-compose-pi.sh` and the rest of the automated suite on amd64 Linux. It did not boot the physical Pi. After tagging `v1.0.0`, re-run Compose-only bring-up, `make doctor`, SFTP, loop quota, and a disposable tenant on the Pi if that host is the production target.

## External-credential live checks

These checks need an operator public domain and provider credentials. They are outside this automated pass.

1. Point a public panel hostname at the host, complete `/setup`, and confirm HTTPS with the operator ACME email.
2. Enable OIDC against the real IdP (`HOSTKIT_OIDC_*`). Confirm SSO login, verified-email linking, MFA challenge, and that local password login still works.
3. Configure SMTP (`HOSTKIT` notification settings). Confirm account mail, password reset, and that signup requires verification when SMTP is set.
4. Configure Stripe or `HOSTKIT_BILLING_PROVIDER=payment_gateway`. Confirm Checkout, webhook signature verification, paid-signup activation, portal access, and billing suspension/recovery.
5. Publish mail DNS (manual or Cloudflare token), create a disposable mailbox, send and receive a message, and open Roundcube SSO or the Mailcow SOGo fallback.
6. Confirm public DNS pointing warnings, certificate issuance, and a disposable site on the public hostname.
7. If using systemd production mode: host firewall, chrooted SFTP, hard quotas, and the TLS 1.3 agent channel.
8. If using cPanel import: a real WHM/UAPI source, restricted SSH, and a Cloudflare cutover/rollback on a test zone.
9. If backups are enabled: off-host restic repository, key escrow, and restore onto a disposable tenant.
10. Optional: Prometheus scrape of loopback `/metrics` with `METRICS_TOKEN`, and a two-node placement check if extra agents are registered.

## Remaining follow-up

Record any live-host failure as a new GitHub issue. Do not tag `v1.0.0` until the operator has reviewed this record and completed the credentialed checks required for the target deployment. Tagging steps are in [RELEASE.md](RELEASE.md).
