# HostKit

HostKit is a multi-tenant hosting panel with:

- Go backend API
- Next.js frontend
- Local privileged agent for infrastructure operations

## Repository Layout

- `backend/` - panel API, migrations, storage interfaces, seed and migration commands
- `frontend/` - Next.js web app scaffold
- `agent/` - privileged agent scaffold with explicit action allowlist
- `docs/` - ADRs and process documentation

## Quick Commands

- `make lint` - lint all workspaces
- `make test` - run unit tests
- `make test-integration` - run integration test suite
- `make dev` - print local development entrypoints
