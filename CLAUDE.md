# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Build, Test, and Dev Commands

```bash
# Full suite
make lint                    # gofmt + go vet (backend & agent) + frontend lint
make test                    # unit tests across all workspaces
make test-integration        # integration tests (requires -tags=integration for Go)

# Per-workspace
cd backend && go test ./...                      # backend unit tests
cd backend && go test -tags=integration ./...    # backend integration tests
cd backend && go test ./internal/auth/...        # single package
cd agent && go test ./...                        # agent unit tests
npm --prefix frontend run test                   # frontend tests (Node test runner)
npm --prefix frontend run test:integration       # frontend integration tests

# Local development (without Docker)
go run ./backend/cmd/migrate --dsn ./hostkit.db --migrations ./backend/migrations
go run ./backend/cmd/api                         # API on :8080
go run ./agent/cmd/agent                         # Agent on :8081
npm --prefix frontend run dev                    # Next.js on :3000

# Docker (full stack)
docker compose up --build                        # agent :8081, backend :8080, frontend :3000
```

## Architecture

HostKit is a multi-tenant hosting panel with three services:

**Backend** (`backend/`) — Unprivileged Go API. Handles auth, sessions, RBAC, CRUD, and job queuing. Uses SQLite via a repository-pattern interface (`internal/storage/repository/` for interfaces, `internal/storage/sqlite/` for implementation). All infrastructure mutations are queued as async jobs rather than executed directly.

**Agent** (`agent/`) — Privileged Go service with a strict action allowlist (no generic shell). Executes infrastructure operations: Linux user creation, tenant stack deployment, SFTP password rotation, SSH key sync, domain routing, mailcow management. Authenticated via `X-Agent-Token` header with a shared secret.

**Frontend** (`frontend/`) — Next.js 15 (App Router) with React 19. Plain CSS, no framework. Pages under `app/`, reusable components in `components/ui/`.

### Key data flow
1. Client/admin makes API request → backend validates auth + RBAC
2. Mutations create a **job** record (+ audit log entry) → return job ID
3. **Job worker** (goroutine, 2s poll) picks up pending jobs → calls agent `/v1/execute`
4. Agent executes the allowlisted action → worker updates job status

### API route scoping
- `/api/me/*` — client-scoped endpoints (tenant isolation enforced)
- `/api/admin/*` — admin-only endpoints

### Auth model
- Password required (Argon2id; verified legacy hashes upgrade during sign-in)
- TOTP and WebAuthn/passkeys are optional MFA for clients and required by default for admins
- Optional OIDC SSO can be enabled without disabling local password login
- Sessions use HttpOnly/Secure/SameSite cookies with CSRF token header (`X-CSRF-Token`)
- Login rate limiting with lockout (5 failures → 15 min window)

### Go workspace
Root `go.work` links `./backend` and `./agent` as a Go multi-module workspace. Both modules are built and tested independently but share the workspace for local development.

## Coding Conventions

- Go: `gofmt` formatting enforced in CI, `go vet` required. Exported types in CamelCase.
- Go tests alongside code (`*_test.go`). Integration tests use build tag `integration`.
- Frontend tests use Node's built-in test runner (`*.test.mjs`).
- Keep frontend components small; reusable pieces go in `components/ui/`.
- SQL migrations are sequential files in `backend/migrations/` (prefix `0001_`, `0002_`, etc.).
- Update `TASKS.md` and `SPEC.md` when behavior changes.

## Environment Variables

| Variable | Service | Purpose |
|---|---|---|
| `DB_DSN` | backend | SQLite database path |
| `API_ADDR` | backend | Listen address (default `:8080`) |
| `AGENT_URL` | backend | Agent base URL |
| `AGENT_SHARED_TOKEN` | both | Shared auth token for API→agent |
| `AGENT_ADDR` | agent | Listen address (default `:8081`) |
| `CLIENTS_ROOT` | agent | Base path for tenant file trees |
| `COOKIE_INSECURE` | backend | Set `1` for local dev (no HTTPS) |
| `WEBAUTHN_RPID` | backend | WebAuthn relying party ID |
| `WEBAUTHN_ORIGIN` | backend | WebAuthn expected origin |
| `NEXT_PUBLIC_API_BASE` | frontend | Backend API URL for browser requests |
| `MAILCOW_API_URL` | agent | mailcow API base URL (optional) |
| `MAILCOW_API_KEY` | agent | mailcow read-write API key (optional) |
| `MYSQL_HOST` | agent | MySQL host for managed databases (default `mysql`) |
| `MYSQL_PORT` | agent | MySQL port (default `3306`) |
| `MYSQL_ROOT_PASSWORD` | Compose MySQL | Required MySQL root password from `.env`; Compose has no default |
| `METRICS_ADDR` / `HOSTKIT_METRICS_ADDR` | backend, agent | Metrics listener, default loopback |
| `METRICS_TOKEN` / `HOSTKIT_METRICS_TOKEN` | backend, agent | Optional bearer token for `/metrics` |
| `HOSTKIT_BACKUPS_ENABLED` | backend | Set to `1` to enable tenant backup jobs |
| `BACKUP_ROOT` | agent | Optional absolute local restic repository parent. See [Tenant backups](docs/BACKUP.md) for S3 and restore settings. |

## Key References

- `SPEC.md` — Full technical specification (data model, API surface, acceptance criteria)
- `ROADMAP.md` — 7-milestone delivery plan; `TASKS.md` tracks execution status
- `docs/adr/` — Architecture Decision Records (ADR-001: API/agent boundary, ADR-002: security baseline)
