# Agent

Privileged operation service scaffold.

## Commands

- Run: `go run ./cmd/agent`
- Test: `go test ./...`

## Notes

- Only explicit allowlisted actions are accepted.
- This service is intentionally separated from the unprivileged API process.
- Set `AGENT_SHARED_TOKEN` and use the same token in backend `AGENT_SHARED_TOKEN`.
- For development, filesystem writes default to `./tmp/clients` (override with `CLIENTS_ROOT`).
