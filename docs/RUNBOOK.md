# HostKit Operator Runbook

## Service Overview

HostKit consists of three services:

| Service | Default Port | Purpose |
|---------|-------------|---------|
| Backend API | `:8080` | Auth, RBAC, CRUD, job queue |
| Agent | `:8081` | Privileged infrastructure ops |
| Frontend | `:3000` | Next.js web UI |

## Starting Services

### Docker Compose (recommended)
```bash
docker compose up --build
```

### Manual
```bash
# 1. Run migrations
go run ./backend/cmd/migrate --dsn ./hostkit.db --migrations ./backend/migrations

# 2. Start agent
AGENT_SHARED_TOKEN=your-secret go run ./agent/cmd/agent

# 3. Start backend API
DB_DSN=./hostkit.db AGENT_SHARED_TOKEN=your-secret go run ./backend/cmd/api

# 4. Start frontend
NEXT_PUBLIC_API_BASE=http://localhost:8080 npm --prefix frontend run dev
```

## Environment Variables

See `CLAUDE.md` for the full list. Critical variables:
- `AGENT_SHARED_TOKEN` — must match between backend and agent
- `DB_DSN` — SQLite database file path
- `COOKIE_INSECURE=1` — required for local dev without HTTPS

## Health Checks

```bash
# Backend (includes DB connectivity check)
curl http://localhost:8080/healthz

# Agent (includes clients_root writability check)
curl http://localhost:8081/healthz
```

## Backup

### SQLite Database
```bash
sqlite3 hostkit.db ".backup backup-$(date +%Y%m%d).db"
```

### Managed Config Files
Tenant files live under `$CLIENTS_ROOT/<linux_user>/`:
```bash
tar czf clients-backup-$(date +%Y%m%d).tar.gz $CLIENTS_ROOT/
```

## Restore

```bash
# Stop services first
cp backup-20260318.db hostkit.db
tar xzf clients-backup-20260318.tar.gz -C /
# Restart services
```

## Troubleshooting

### Job stuck in "running"
Jobs that crash mid-execution may remain in `running` state.
```sql
UPDATE jobs SET status = 'pending', attempts = 0, next_run_at = CURRENT_TIMESTAMP WHERE status = 'running' AND started_at < datetime('now', '-10 minutes');
```

### Agent returns 401
Verify `AGENT_SHARED_TOKEN` matches between backend and agent.

### Login rate limited
After 5 failed attempts, accounts lock for 15 minutes. Wait or clear from DB:
```sql
-- Rate limit state is in-memory; restart the backend to clear.
```

### Audit log growth
Audit logs are auto-cleaned daily (entries older than 30 days are deleted). To manually clean:
```sql
DELETE FROM audit_logs WHERE created_at < datetime('now', '-30 day');
```

## Log Format

Both services output structured JSON logs (via `slog`). Example:
```json
{"time":"2026-03-18T10:00:00Z","level":"INFO","msg":"hostkit-api listening","addr":":8080"}
```
