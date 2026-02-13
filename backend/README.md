# Backend

Go API service and storage foundations.

## Commands

- Run API: `go run ./cmd/api`
- Apply migrations: `go run ./cmd/migrate --dsn ./hostkit.db`
- Seed local admin (dev helper): `./scripts/seed_admin.sh ./hostkit.db admin admin123`

## Environment

- `AGENT_URL` (default `http://localhost:8081`)
- `AGENT_SHARED_TOKEN` (default `dev-agent-token`)
- `WEBAUTHN_RPID`, `WEBAUTHN_ORIGIN`, `WEBAUTHN_DISPLAY_NAME`

## Notes

- SQLite is the default database for v1.
- Repository interfaces live in `internal/storage/repository`.
- SQLite implementation scaffolding lives in `internal/storage/sqlite`.
