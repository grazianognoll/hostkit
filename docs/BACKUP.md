# Tenant backups and recovery

HostKit keeps a separate encrypted restic repository for each immutable tenant system ID on every configured target. The assigned Linux agent backs up the tenant's deployed site webroots, managed MySQL and customer PostgreSQL databases, active mail domains, and a JSON inventory of panel resources and their snapshot IDs. A local target and an S3-compatible target can run independently in the same job. Each target reads the original sources, so snapshot IDs and capture times can differ. A target failure marks the run failed and preserves results for a successful target.

The repositories have one snapshot stream per site, database or mail domain, plus one for the manifest. Website backups exclude `.cache` and `.next/cache` directories. MySQL uses a transactional logical dump with routines and triggers. PostgreSQL uses a custom-format logical dump. Mail is read directly from the domain's Maildir tree. The manifest contains tenant, site, domain, database, active mailbox and plan inventory. The manifest supports recovery and operator inspection. Full control-plane state, named container volumes, legacy `public/www` trees, database point-in-time recovery, Mailcow configuration and mail encryption keys require separate backups. Source writers can continue during backups. Websites, Maildir data and different databases have independent capture times. Use InnoDB for transactionally consistent MySQL tables and avoid schema changes during dumps.

## Upgrade and configure

1. Take a consistent copy of the panel database and retain existing archives. Stop the old API worker and agent during deployment. Apply SQLite migration `0023_tenant_backups.sql` or PostgreSQL migration `0013_tenant_backups.sql` with the normal migrator and deploy both updated binaries. The previous `BACKUP_DIR` file-copy task is retired. Keep its historical archives for as long as needed. Validate any legacy SQLite copies before depending on them.
2. Install **restic 0.20.0** from the upstream release for your Linux architecture. Verify the published digest or signed checksum, decompress the binary and install it as root-owned executable `/usr/local/bin/restic`. The agent checks this version on startup when a backup target is configured. Install Oracle MySQL 8.4 `mysql` and `mysqldump`, and `pg_dump` and `pg_restore` compatible with the customer PostgreSQL server. [restic 0.20.0 release and checksums](https://github.com/restic/restic/releases/tag/v0.20.0)
3. Set a persistent `HOSTKIT_SECRET_KEY` and `HOSTKIT_BACKUPS_ENABLED=1` in the API service environment. Configure at least one target on each assigned agent. Keep agent traffic on a trusted loopback or TLS-protected management transport because the signed requests carry the repository password.
4. Restart both services and queue **Back up now** in the panel. Verify each configured target has a successful run, a visible snapshot and a successful test restore. Rehearse the service-specific imports below before enabling customer recovery.

### Agent environment

| Variable | Setting |
| --- | --- |
| `BACKUP_ROOT` | Optional absolute path to a pre-created local repository parent, for example `/srv/hostkit-backups`. Create it with `install -d -o root -g root -m 0700 -- /srv/hostkit-backups`. Ancestors must be root-controlled and free of symlinks and group or other write access. Use a separate filesystem sized for retention where possible. |
| `BACKUP_S3_ENDPOINT` | Optional HTTPS origin of the S3-compatible service, including a port if needed. Install the service's CA in Linux's system trust store. |
| `BACKUP_S3_BUCKET`, `BACKUP_S3_REGION` | Existing bucket and signing region. |
| `BACKUP_S3_ACCESS_KEY`, `BACKUP_S3_SECRET_KEY` | Agent-only object storage credentials. Grant list, read, write and delete for the configured namespace so repository locks, snapshots and prune work. |
| `BACKUP_S3_PREFIX` | Optional slash-separated namespace, for example `production/host01`. The repository location is `s3:https://endpoint/bucket/prefix/<tenant-system-id>`. |
| `HOSTKIT_DMS_DATA` | Docker Mailserver mail bind mount. The agent backs up managed mailbox directories under `<domain>/<local-part>`. |
| `BACKUP_MAIL_ROOT` | Absolute agent-readable Mailcow vmail volume path. The parent path must be root-controlled. Prefer a read-only bind mount of the volume on the agent host. Mailcow can continue using its original writable mount. |
| `BACKUP_DB_IMPORT_CREDENTIALS` | Optional root-controlled directory of per-destination database login files for live imports. |
| `BACKUP_MAIL_IMPORT_ROOT`, `BACKUP_MAIL_DOVECOT_CONTAINER` | Optional staging directory and exact trusted Mailcow Dovecot container name for live mail imports. |
| `BACKUP_MAILDIR_SUB` | Optional Mailcow `MAILDIR_SUB` value as a single safe directory name, for example `Maildir`. Leave empty when the mailbox directory is the Maildir root. |

Keep the environment file root-owned and mode `0600`. For logical dumps, the agent reuses the MySQL and customer PostgreSQL endpoints and administrative credentials documented in [Managed customer databases](DATABASES.md). Give the MySQL dump account access to the definitions of tenant routines (on MySQL 8.4 this may require `SHOW_ROUTINE`) and the PostgreSQL agent account read access to tenant tables, sequences and large objects. Verify both with a test run. Start the Mailcow backup only after reconciling panel domain ownership and volume paths. A domain with no active mailboxes can omit its Maildir snapshot if the directory has never been created. The layout is `<vmail>/<domain>/<local-part>/<MAILDIR_SUB>`. Retire or move old mail before reassigning a domain.

### Schedule and retention

The scheduler checks every minute and queues backups for active and suspended tenants. It schedules once per UTC calendar day by default, between 02:00 and 05:00 UTC, with a stable tenant-specific minute within the window. Jobs can start later while the assigned worker or tenant is busy. Manual backups count toward the current schedule and are limited to one request per tenant per hour. Each tenant can have one pending or running backup or restore at a time. A dedicated worker gives a run up to two hours. The worker records a failed, interrupted restore for operator verification if its lease expires.

Set the following enabled integer feature limits on the tenant's plan via the admin Features API or UI.

| Limit | Default | Range |
| --- | --- | --- |
| `backup_interval_days` | 1 | 1–30 |
| `backup_start_minute_utc` | 120 | 0–1439 |
| `backup_window_minutes` | 180 | 1–1440, ending no later than UTC midnight |
| `backup_keep_daily` | 7 | 1–365 |
| `backup_keep_weekly` | 4 | 0–365 |
| `backup_keep_monthly` | 6 | 0–365 |

Restic groups retention by tenant and asset tag, then runs `forget --prune`. Each completed target is also checked with a random 5% data subset. The manifest references the snapshots present when the run was taken. Individual retention streams can later prune some of those IDs. Review old streams and repos when permanently deleting an asset or tenant. Admin Dashboard flags a failed latest run or a missing or stale successful backup. **Tenant Backups** shows run records and estimated deduplicated restic data bytes by target. Object storage billing also includes metadata, versions and other provider overhead.

## Restore

Select the local or S3 repository and an asset snapshot in **Backups**. Administrators select the tenant first in **Tenant Backups**. The panel requires explicit confirmation. The worker reloads ownership before sending a signed request, and the agent verifies the snapshot ID and asset tag in that tenant's repository. Resources deleted from the panel require operator recovery with the escrowed key. Run a fresh backup and pause application writes before a live replacement or database import.

- **Web.** Export into a private `restored-*` folder inside the tenant's SFTP root, or exchange the verified staged webroot with `sites/<site-id>/public` atomically on Linux. The exchange requires filesystem support for `RENAME_EXCHANGE`. Export removes symlinks and special files. Live replacement requires a snapshot without symlinks and strips special files, set-ID bits and extended attributes. Files are owned by the tenant's verified UID/GID. For an active site, the agent recreates only that site's services in the tenant's Compose project and verifies that each container is running. If recreation or verification fails, the agent exchanges the original webroot back into place, attempts to recreate the original site, and reports the outcome in the panel. If the exchange back or the recovery restart fails, the agent keeps the staging directory and reports its path for operator recovery. Stopped and suspension-blocked sites remain stopped and load the restored files on their next start. Check a live site over HTTPS after the restore.

  By default, the agent removes the previous tree after a successful replacement. Set `HOSTKIT_RESTORE_KEEP_PREVIOUS=1` in the agent environment to retain it under the root-only `sites/<site-id>/restored-previous-*/data/public` path. Remove retained copies when they are no longer needed.
- **Databases.** Export a MySQL SQL or PostgreSQL custom dump into a private tenant folder. To import, select the original database or first provision a new tenant database in the ordinary Databases workflow and select it as the destination. An over-quota database can be backed up and exported. Resolve its quota status before selecting it as an import destination. The agent requires a dedicated, tenant-prefixed login with authority scoped to the exact destination. Store its username and password in a root-owned `0600` file named `mysql-<managed-db-name>.json` or `postgres-<managed-db-name>.json` in `BACKUP_DB_IMPORT_CREDENTIALS`. The JSON fields are `user` and `password`. Use a database-specific role with object creation, ownership and cleanup privileges for the restore. For MySQL create the import login for the source address the agent uses through `MYSQL_HOST`, grant privileges on the literal destination database only and omit global, FILE, grant-option and definer-impersonation privileges. For PostgreSQL restrict the login via privileges and `pg_hba.conf` to that database. Omit cluster-wide privileges and memberships. PostgreSQL restores without ownership or grants changes from the archive and wraps the restore in one transaction. MySQL DDL can commit before an error. Dumps with incompatible MySQL definers, PostgreSQL extensions requiring privileged installation, or unsupported versions can require operator preparation or an export and review. Recheck application grants after import.
- **Mail.** Export the domain's Maildir data or a current mailbox. Live import stages only selected active mailboxes and uses Mailcow's `doveadm import` with the original destination addresses. Use a dedicated root-owned staging directory with group `5000` and mode `0710`. Mount it read-write in the trusted Dovecot container at `/run/hostkit-mail-import` and set `BACKUP_MAIL_IMPORT_ROOT` to that host path. Only the import staging directory needs write access. The source Mailcow vmail bind mount can stay read-only. For Docker Mailserver, use the same `BACKUP_MAIL_IMPORT_ROOT` in the agent environment and the DMS Compose project. The DMS driver verifies the destination's domain reservation and active mailbox marker and uses its selected container and standard Maildir layout. Back up the DMS config volume and private ownership journals separately. The Mailcow instance must have the encryption keys for the archived messages. Import appends messages, can create duplicates, and can stop after some mailboxes succeed. Check quotas, folder counts and representative messages before retrying. [Mailcow volume configuration](https://github.com/mailcow/mailcow-dockerized/blob/2026-11/data/Dockerfiles/dovecot/docker-entrypoint.sh) · [Dovecot import behavior](https://doc.dovecot.org/2.3/admin_manual/importing_mailboxes/)

## Key escrow and panel disaster recovery

Each tenant repository password has 256 random bits and is sealed in `tenant_backup_credentials` with the API's `HOSTKIT_SECRET_KEY`. Keep a disaster-recovery copy of that key and of the panel database, in separate protected storage. Losing the panel encryption key or password records makes intact restic repositories inaccessible unless you have already escrowed the per-tenant password. Escrow before deleting a tenant, because deletion removes its encrypted record.

To export one password, run this on a trusted operator host with `DB_DSN` and `HOSTKIT_SECRET_KEY` supplied from their existing secret store. The output path must be new and in a private directory.

```bash
go run ./backend/cmd/backup-key -tenant 123 -out /secure/escrow/tenant-123.restic-password
```

Store the file in encrypted escrow along with the tenant system ID, repository locations, and any S3 access recovery procedure. Use `RESTIC_PASSWORD_FILE` when opening the repo with restic. For SQLite, use the online `sqlite3 .backup` command against the panel database. For PostgreSQL, use `pg_dump` with the panel credential from a private password file or secret store. Back up operator-managed host and Mailcow configuration, keys, and persistent volumes independently. Restore panel database and service configuration while the API and agent are stopped. Validate both services and their tenant mappings before allowing scheduled work to resume.

Run the real restic round-trip test with `cd agent && HOSTKIT_TEST_RESTIC=1 go test ./internal/actions -run TestResticRoundTrip` when the pinned binary is on `PATH`.
