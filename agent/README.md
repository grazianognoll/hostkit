# Agent

Privileged operation service scaffold.

## Commands

- Run: `go run ./cmd/agent`
- Test: `go test ./...`

## Notes

- Only explicit allowlisted actions are accepted.
- This service is intentionally separated from the unprivileged API process.
- Set a shared token of at least 32 characters in both services. Set the same, independently generated `AGENT_SIGNING_KEY` on both services to separate request signing from bearer authentication. `AGENT_ALLOW_INSECURE_DEV_TOKEN=1` permits startup with a short development token.
- For development, filesystem writes default to `./tmp/clients` (override with `CLIENTS_ROOT`).
- Build with Go 1.25 or later for tenant-rooted filesystem operations.
- Docker operations require agent-controlled tenant directories and a trusted `compose.yml`. Place site content in the tenant's public subdirectory. Deployments use the managed Compose file and an explicit project name. Uppercase names, names starting with an underscore, and names starting with `hostkit-encoded-` use an encoded project name. Existing stacks under a different project name require migration.
