# Backend

Go API service and storage foundations.

## Commands

- Run API: `go run ./cmd/api`
- Apply migrations: `go run ./cmd/migrate --dsn ./hostkit.db`
- Seed local admin with `HOSTKIT_ADMIN_PASSWORD` set: `go run ./cmd/seed --password-env HOSTKIT_ADMIN_PASSWORD`

## Environment

- `AGENT_URL` (default `http://localhost:8081`)
- `AGENT_SHARED_TOKEN` must match the token configured on the agent.
- `AGENT_SIGNING_KEY` should match on both services. When unset, each client derives the signing key from its agent token.
- `WEBAUTHN_RPID`, `WEBAUTHN_ORIGIN`, `WEBAUTHN_DISPLAY_NAME`

## Notes

- SQLite is the default database for v1.
- Repository interfaces live in `internal/storage/repository`.
- SQLite implementation scaffolding lives in `internal/storage/sqlite`.
