# Cron jobs

Open **Websites → Cron jobs** and choose a PHP or Node site. Deploy and start the site before running its jobs. A tenant-wide job uses the tenant’s only active PHP or Node site. Select a specific site when the tenant has multiple active runtimes. Administrators can review schedules and run status under **Tenants → tenant → Cron jobs**. The admin list excludes command text and output.

## Schedule and run

- Enter five fields in minute, hour, day of month, month, and day of week order. Use numbers, ranges, lists and steps, with three-letter month and weekday names where applicable. Sunday is 0. The aliases are `@hourly`, `@daily`, `@weekly` and `@monthly`.
- The time zone defaults to UTC. Use an IANA zone such as `America/New_York` for local scheduling, including daylight-saving transitions.
- Enter a single line of up to 8192 bytes. For example, `php tasks/cleanup.php` runs relative to `/srv/site`. Use the site’s environment variables for credentials. The timeout defaults to 60 seconds and accepts 1–3600.
- Enable the job to schedule it or use **Run now**. Disabling or editing a job clears its queued run. Updates and deletes are unavailable while the job is running. Deleting a site removes its explicitly linked cron jobs.
- View the latest result for the timestamp, status, exit code and up to 64 KiB of output. HostKit masks literal site environment values before saving output. Programs can transform values or print other credentials, so avoid printing secrets.

The `max_cron_jobs` plan limit defaults to 10 and includes disabled jobs. Override it per tenant in **Plan & limits**. Zero prevents creation and dispatch. One job can run at a time per tenant. Manual requests wait for the tenant’s running job. HostKit records create, update, delete, manual request and run start events in the audit log.

## Host and worker behavior

Apply the cron migration before starting the updated API and agent. Use the same persistent `HOSTKIT_SECRET_KEY` on every API process. Commands are encrypted with it, including imported commands. Existing agent signing configuration applies to cron requests.

The backend workers share a transaction-held scheduler lease in SQLite or PostgreSQL. Each minute tick computes due jobs once. After downtime, the scheduler coalesces catch-up to the latest missed occurrence and staggers requests across the current minute. A scheduled request expires at the next occurrence. If a job is already running when its next occurrence arrives, HostKit skips the overlap. An interrupted lease is marked interrupted without automatic replay because the command may already have had an effect.

The worker commits the run claim and audit entry before calling the agent. While the agent runs, the worker polls for tenant deletion and cancels the request when deletion is queued. The backend bundles a SQLite driver that releases statements when their queries are canceled. This driver update requires rebuilding the backend and has no schema or configuration changes.

The Linux agent runs a short-lived Docker Compose container from the running site's image ID. This path also supports Compose-only installs. It uses the verified tenant UID/GID, a read-only root and site webroot, a limited writable `/tmp`, dropped capabilities, and no-new-privileges. It loads site environment and joins only the site’s private database bridge. HostKit allocates CPU, memory and PIDs from the tenant’s remaining runtime budget. A run can fail to start if there is no capacity or the site is stopped. The agent serializes cron with other host operations for that tenant.

The agent passes the command through stdin and the container passes it as one argument to `/bin/sh -c`. The runtime must provide `/bin/sh` and `timeout`, as the supported PHP and Node images do. The agent force-removes the container when the run exits or reaches its deadline. The next run checks and removes an abandoned tenant cron container if an agent stopped abruptly. The container has no restart policy. The cron database stores a single latest result per job.

Use the [customer API](API-V1.md#cron-jobs), [CLI](CLI.md#cron-jobs), or [MCP tools](AGENTS.md#cron-jobs) to automate the same tenant-scoped operations. See [cPanel migration](MIGRATION-CPANEL.md) for restoring compatible crontab entries as disabled jobs.
