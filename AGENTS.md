# Repository Guidelines

## Project Structure & Module Organization
- `backend/` — Go API, migrations, storage repositories, auth, jobs.
- `agent/` — privileged operations service (allowlisted actions only).
- `frontend/` — Next.js app, UI components, pages.
- `docs/` — ADRs, AI workflow, project documentation.
- Root: `docker-compose.yml`, `Makefile`, `SPEC.md`, `ROADMAP.md`, `TASKS.md`, `CHANGELOG.md`.

## Build, Test, and Development Commands
- `make lint` — Go format/vet + frontend lint.
- `make test` — unit tests across backend/agent/frontend.
- `make test-integration` — integration tests (API, jobs, agent).
- `make dev` — prints local run commands.
- `go run ./backend/cmd/migrate --dsn ./hostkit.db` — apply migrations.
- `go run ./backend/cmd/api` — start API.
- `go run ./agent/cmd/agent` — start agent.
- `npm --prefix frontend run dev` — start frontend.
- `docker compose up --build` — start local stack.

## Coding Style & Naming Conventions
- Go: `gofmt` formatting, `go vet` in CI, exported types in `CamelCase`.
- JS/Next: standard modern JS; keep components small and reusable in `frontend/components/`.
- API routes: `/api/me/*` for client scope, `/api/admin/*` for admin scope.

## Testing Guidelines
- Go tests live alongside code (e.g., `*_test.go`).
- Frontend tests use Node’s test runner (`node --test`).
- Integration tests rely on local HTTP servers; run with `make test-integration`.
- Naming: `TestXxx` in Go, `*.test.mjs` in frontend.

## Commit & Pull Request Guidelines
- Commit history is minimal (only “Initial commit”), so no enforced convention yet.
- PRs should be small and focused; update `TASKS.md` and `SPEC.md` if behavior changes.
- Include: summary, test results, and any relevant screenshots for UI changes.

## Security & Configuration Tips
- Privileged actions must go through the agent; no direct shell access from API.
- Use `AGENT_SHARED_TOKEN` to authenticate API→agent requests.
- WebAuthn requires `WEBAUTHN_RPID` and `WEBAUTHN_ORIGIN` to match the frontend URL.
- Managed WordPress updates require signed, tenant-scoped agent phases, a quota-backed private snapshot, and guarded WordPress.org egress. See [WordPress operations](docs/WORDPRESS.md#managed-updates-and-automatic-rollback).
- WordPress staging consumes normal site, domain, database, user, and disk limits. Stage routes require verified tenant DNS ownership. Clone and push actions must verify both sites and schemas within the signed tenant scope. See [WordPress staging](docs/WORDPRESS.md#wordpress-staging).
