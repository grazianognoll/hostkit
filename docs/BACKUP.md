# HostKit Backup & Restore

## What to Back Up

1. **SQLite Database** (`$DB_DSN`, default `./hostkit.db`)
   - Contains all users, tenants, sessions, jobs, audit logs, feature toggles
   - Single file, easy to copy

2. **Managed Config Files** (`$CLIENTS_ROOT/<linux_user>/`)
   - `compose.yml` — Docker Compose with managed domain routing
   - `nginx/default.conf` — Nginx configuration
   - `.hostkit/` — State files (sftp_auth.json, deploy.log, stack_status, mail/)
   - `public/.ssh/authorized_keys` — SSH keys
   - `public/www/` — Web content

## Backup Procedures

### Database Backup
```bash
# Hot backup using SQLite .backup command (safe while running)
sqlite3 $DB_DSN ".backup /backups/hostkit-$(date +%Y%m%d-%H%M%S).db"
```

### Config File Backup
```bash
tar czf /backups/clients-$(date +%Y%m%d-%H%M%S).tar.gz -C $CLIENTS_ROOT .
```

### Full Backup Script
```bash
#!/bin/bash
set -euo pipefail
BACKUP_DIR="/backups/$(date +%Y%m%d-%H%M%S)"
mkdir -p "$BACKUP_DIR"
sqlite3 "${DB_DSN:-./hostkit.db}" ".backup $BACKUP_DIR/hostkit.db"
tar czf "$BACKUP_DIR/clients.tar.gz" -C "${CLIENTS_ROOT:-./tmp/clients}" .
echo "Backup complete: $BACKUP_DIR"
```

## Restore Procedures

### Database Restore
```bash
# Stop all services first
systemctl stop hostkit-api hostkit-agent

# Replace database
cp /backups/20260318-120000/hostkit.db $DB_DSN

# Restart services
systemctl start hostkit-agent hostkit-api
```

### Config File Restore
```bash
# Stop agent
systemctl stop hostkit-agent

# Restore files
tar xzf /backups/20260318-120000/clients.tar.gz -C $CLIENTS_ROOT

# Restart agent
systemctl start hostkit-agent
```

## Retention

- **Database backups:** Keep daily for 30 days, weekly for 90 days
- **Config backups:** Keep daily for 7 days, weekly for 30 days
- **Audit logs:** Auto-cleaned after 30 days by the backend service

## Verification

After restore, verify:
1. `curl http://localhost:8080/healthz` returns `{"status":"ok","db":"ok"}`
2. `curl http://localhost:8081/healthz` returns `{"status":"ok","clients_root":"ok"}`
3. Admin can log in and list tenants
4. Tenant files exist under `$CLIENTS_ROOT/<linux_user>/`
