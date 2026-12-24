# Upgrade and rollback

Use matching agent, backend and frontend builds from the same revision. Deploy agent and backend during the same maintenance window because job payloads, agent actions and the migration manifest change together.

## Before maintenance

1. Record the running revision, image IDs, Compose project name, environment, host service configuration, and planned target revision. Build the target images and agent binary ahead of time when possible.
2. Check `/admin/health` for active jobs, dead letters and drift. Finish or account for active work, including backup and restore jobs. Review [tenant identity cutovers](ISOLATION.md#upgrading-existing-tenants), [database changes](DATABASES.md), and the intended revision's migration files.
3. Close the panel to client writes and stop the API worker after active jobs finish. Pause tenant service writes when a consistent recovery point across stores is needed. Stop the old agent before replacing it.
4. Take and verify a protected control database dump, customer database backups, webroot and volume backups, Mailcow backups if enabled, and a copy of agent tenant state and Compose/Traefik configuration. Keep independent copies of the encryption key, repository passwords and relevant certificates. Use a matching `pg_dump` with credentials in a password file or environment. For SQLite take an online `.backup` or copy a cleanly stopped database including any required WAL state. [Backup and recovery](BACKUP.md)

## Apply the update

With the release checkout and the production Compose configuration in place, build the updated images. Preserve the existing data volumes.

```sh
export COMPOSE_FILE=docker-compose.yml:docker-compose.prod.yml
docker compose build backend frontend
docker compose run --rm backend hostkit-migrate --migrations migrations-pg
```

For a native SQLite deployment, export its `DB_DSN` and run `go run ./backend/cmd/migrate --migrations backend/migrations` from the release checkout. Stop writes for dialect-specific data migrations and review any errors before proceeding.

Install the matching agent binary, update its service file or environment if needed, and restart the agent. Run `docker compose run --rm backend hostkit-doctor` against the upgraded database and the restarted agent. Start the matching backend and frontend and check the new deployment.

```sh
docker compose up -d --wait backend frontend traefik docker-api
```

Verify admin MFA, readiness, a test tenant's site and database access, and backup listing. If Compose recreated `hostkit-site-mysql` or `hostkit-site-postgres`, confirm those containers are attached to each active site's `*-db` network. Agent startup and **Reconcile now** reattach running shared database containers; starting a site also repairs that site. Check the agent journal and admin health during the first job runs. Resume client writes after verification.

## Move existing sites to dedicated bridges

Plan downtime for this cutover. Create the TLS files and update the host agent and Compose environment as described in the [installation guide](INSTALL.md#2-configure-the-panel-and-start-databases). Pause the worker and record which sites are running. Stop and remove the old website containers from their identified tenant Compose projects, preserving customer files and all data volumes. Check `docker network inspect hostkit-db` for leftover endpoints. Bring the old control stack down without volume removal so that Compose can recreate `hostkit-db` as `172.30.0.0/24`. Resolve any remaining attachments before recreating the bridge.

Start the updated databases and Traefik, replace the agent and backend together, and run doctor. Redeploy the recorded sites to regenerate their manifests and attach the infrastructure endpoints. Start previously stopped sites through the panel when needed so that they also receive new manifests. Check both public routing and application database access before reopening the panel. Existing `172.30.%` MySQL grants cover the new per-site pool. Preserve the control, customer DB and ACME volumes throughout the cutover.

## Roll back

Keep the old artifacts and the pre-upgrade backups until the new deployment is accepted. Schema changes are forward-only. To roll back after a migration, stop the new API and agent, recover the control database from the verified pre-upgrade copy, and restore matching tenant service data and agent state where new writes or migrations changed them. Restore the matching configuration, keys and previous images and binary. Confirm the old schema head and verify login, tenant mappings and jobs before reopening writes. Account explicitly for writes accepted after the recovery point and reconcile any external changes, such as DNS records or Mailcow state. Keep the original volumes or snapshots available while verifying the recovery.


## Roll out tenant runtime budgets

Apply the control database migrations and deploy matching API and agent builds together. Review each plan's aggregate CPU, memory and PID settings. The default aggregate limits apply to existing plans and tenants after migration. Existing containers retain the limits with which they were created until their next deployment or a container-limit job.

For tenants with deployed sites, reapply container limits in a maintenance window. Remove obsolete containers from the verified tenant project if they prevent the new allocation from fitting. Check both nginx and FPM for PHP deployments. Confirm doctor and `/readyz` with the enforced quota backend before restoring traffic. Measurement-only development installations require `HOSTKIT_ALLOW_UNQUOTAED=1` on the agent.
