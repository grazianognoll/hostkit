# HostKit Operator Runbook

## Service Overview

HostKit consists of three services:

| Service | Default Port | Purpose |
|---------|-------------|---------|
| Backend API | `:8080` | Auth, RBAC, CRUD, job queue |
| Agent | `:8081` | Privileged infrastructure ops |
| Frontend | `:3000` | Next.js web UI |

## Starting Services

### Production

Follow [Install HostKit](INSTALL.md) for the production Compose overlay and Linux systemd agent. Follow [Upgrade and rollback](UPGRADE.md) when changing versions. Existing database volumes keep their original account passwords.

### Local development

Run `scripts/gen-env.sh`, set `HOSTKIT_ACME_EMAIL` in `.env`, and create the `hostkit-edge` Docker network once. The generator writes a unique `MYSQL_ROOT_PASSWORD` and the other Compose secrets; `docker-compose.yml` refuses to start MySQL without that variable. Start the stack with `docker compose up -d --build --wait` and open `http://localhost:3000`. Sign in using the generated admin password and enroll TOTP.

### Health checks

```sh
# Development API liveness and dependency readiness
curl --fail http://localhost:8080/healthz
curl --fail http://localhost:8080/readyz

# Run the operator check in the API container
docker compose exec backend go run ./backend/cmd/doctor
```

Agent `GET /healthz` reports process liveness. The API uses a signed ping for agent readiness. In production inspect internal probe results through the Compose health status or from a management host. [Operations monitoring](OPERATIONS.md)

## Backup and restore

See [Tenant backups](BACKUP.md) for restic targets, restore workflows, key escrow, and consistent panel database backups.

## Troubleshooting

### Job stuck in "running"
Workers reclaim jobs after their five-minute lease expires. Healthy workers renew every minute. An interrupted restore ends in `failed` and requires destination verification. See [Operations core](OPERATIONS.md).

### Agent returns 401
Verify the bearer token and signing key match between services. Check that both clocks are synchronized within the 60-second signature window. Deploy compatible backend and agent versions together.

### Queued Mailcow deletions or existing MySQL grants

Mailcow jobs require live domain markers that match panel reservations. Review legacy descriptions, unconfirmed mailboxes, and pending deletions before upgrading. [Mailcow operations](EMAIL.md) Existing MySQL grants with unescaped underscores remain unchanged in MySQL. Review and replace them with grants for literal database names.

### Login rate limited
The default limit is five failed attempts per username and IP in a 15-minute window. Wait for the in-memory limit to clear.

### Audit log growth
The backend purges expired audit records daily. Set `HOSTKIT_AUDIT_RETENTION_DAYS` to control retention. The default is 365 days.

## Log Format

Both services output structured JSON logs (via `slog`). Example:
```json
{"time":"2026-03-18T10:00:00Z","level":"INFO","msg":"hostkit-api listening","addr":":8080"}
```

## Credential and webhook security upgrade

Apply the migrations with the old API and job workers stopped, then deploy the API and agent together. The credential migration invalidates existing sessions and outstanding password reset links in SQLite and PostgreSQL. Ask users to sign in again and issue fresh reset links as needed. Follow the normal control database backup procedure and retain those backups as credentials-bearing data.

A password reset revokes every session and invalidates pending MFA login and enrollment challenges. A self-service password change keeps the requesting session and revokes the others. Sign in again before managing factors or recovery codes if the session is ten minutes old. Login failure and authentication request limits are process-local.

Tenant job webhooks require a public HTTPS destination. Delivery ignores redirect responses and uses the same guarded DNS dialer as alerting. For local development only, set `HOSTKIT_DEV_UNSAFE_TENANT_WEBHOOKS=1` to permit HTTP and private addresses. The development setting never permits URL userinfo. Keep the flag disabled in production and restrict webhook egress to public networks while allowing the API’s separately configured dependencies. Delivery diagnostics expose webhook ID, HTTP status when available, and a fixed error class.

The agent’s management listener allows five seconds for request headers and 15 seconds for the complete request, with a 60-second idle timeout. Execution deadlines remain action-specific. Restrict agent listener access to the controller over the management network.
