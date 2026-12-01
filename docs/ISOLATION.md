# Tenant identity and service isolation

HostKit assigns an immutable system ID of `t` followed by 16 lowercase hexadecimal digits. It uses that ID for the Unix user and group, the directory under `CLIENTS_ROOT`, and the Docker Compose project. Managed MySQL database and account names start with the ID followed by an underscore. An account suffix can be 1–14 lowercase ASCII letters, digits or underscores. A database suffix can use up to 46 of those characters. Client names remain panel labels and initial panel login names.

New IDs use random bytes and a unique database index. Unix UID and GID are the same persisted number, allocated sequentially in the configured range. Set `TENANT_UID_MIN` and `TENANT_UID_MAX` on the API to reserve a different range for new accounts. The defaults are 20000–59999. Reserve the allocated numbers on every assigned host and keep the same range across API replicas. Changing the range affects future allocations.

## Linux host setup

1. On the Debian or Ubuntu host, install OpenSSH server, the shadow account utilities, procps, Docker Engine with the Compose plugin, and a MySQL 8 compatible command-line client. Configure the dedicated database service credential and account hosts as described in [Managed MySQL databases](DATABASES.md). For managed mail, set `MAILCOW_API_URL` to the base ending in `/api/v1` and `MAILCOW_API_KEY` to a key with permission to edit domains and mailboxes.
2. Build `agent/cmd/agent` for the host architecture and install the binary at `/usr/local/sbin/hostkit-agent`. Install `deploy/hostkit-agent.service` in `/etc/systemd/system/`. Create `/etc/hostkit/agent.env` owned by root with mode `0600`. Set the same `AGENT_SHARED_TOKEN` and `AGENT_SIGNING_KEY` as the API worker. Keep the listener on loopback when the worker runs on the same host. Use TLS 1.3 with a trusted client certificate and keep remote listeners on a restricted management interface. The systemd unit and production overlay use the certificates described in the [installation guide](INSTALL.md#2-configure-the-panel-and-start-databases).
3. Keep `CLIENTS_ROOT` and its ancestors root-owned and free of group or other write permissions. The unit defaults to `/srv/clients`. Set the same absolute `CLIENTS_ROOT` on the API for displayed home paths. Keep Compose manifests and all Compose inputs under administrator control. Tenant accounts must have no Docker socket access, supplementary privileged groups, or other host control paths.
4. Run `groupadd --force --system -- hostkit-sftp`. Create the root-owned `/etc/ssh/hostkit-tenants` directory with mode `0700`. Install the repository’s `deploy/sshd/hostkit-sftp.conf` as `/etc/ssh/hostkit-sftp.conf`. Set `UsePAM yes` in the global section of `/etc/ssh/sshd_config`. After global directives and before any overlapping `Match` blocks, include these files in this order.

   ```text
   Include /etc/ssh/hostkit-tenants/*.conf
   Include /etc/ssh/hostkit-sftp.conf
   ```

   If you override `HOSTKIT_SSHD_TENANTS_DIR`, update the first include. Run `/usr/sbin/sshd -t` and reload `ssh.service`. HostKit joins tenant accounts to the SFTP group at account provisioning. Per-user policy takes precedence over the group’s password-disabled fallback. The agent checks effective per-user settings with `sshd -T`, validates configuration with `sshd -t` before each reload, and restores the prior policy on failure. Rerun `create_linux_user` on existing accounts to add the supplementary group and refresh their policy.
5. Run `systemctl daemon-reload` and `systemctl enable --now hostkit-agent.service`. Check the journal for failures using `journalctl -u hostkit-agent.service`.

The account has the `/usr/sbin/nologin` shell and uses OpenSSH internal SFTP in a chroot. Its home is root-owned mode `0755`. The tenant owns `web`, `logs` and `tmp`, each mode `0750`. OpenSSH reads `.ssh/authorized_keys` in that home. The agent controls the directory and atomically replaces its public-key file. Password authentication starts disabled. Rotation submits the password to `chpasswd` over stdin and enables password authentication. The password toggle can then disable it while keeping key access. The job worker encrypts pending password values and redacts terminal job records.

The systemd configuration above applies to host-managed accounts. In Compose-only mode the agent publishes a root-controlled account journal, NSS tables, public keys and sshd drop-ins to a private shared volume. The SFTP watcher validates and reloads those settings, and revokes active sessions for locked or removed tenants. Tenant homes retain the same ownership layout. The Docker-only setup and its loop-backed quotas are described in the [Compose-only install](INSTALL.md#compose-only-install). The source-mounted development Compose stack still uses simulated host accounts.

## Upgrading existing tenants

Pause the API job worker and stop the old agent before applying both binary and schema changes. Back up the panel database, MySQL, Mailcow and tenant homes. The migrations backfill each existing system ID as `t` plus the tenant's 16-digit hexadecimal database ID, and its UID as 19999 plus its database ID. They keep the old `linux_user` and `base_path` columns for cutover inventory. The migrations reject conflicts with another tenant's known legacy namespace. Check for untracked filesystem, Docker and MySQL conflicts and verify that the UID/GID is available on the destination host.

Cut over each tenant before reopening the API and worker to clients.

1. Stop the old project and inventory its volumes. Provision the new account with a `create_linux_user` admin job targeting the tenant ID and input `{}`. Copy tenant data into its new writable directories and update ownership. Review and copy root-controlled manifests separately. Recreate the project under the new system ID, explicitly migrating persistent data and updating references to the old path or project. Retire the old project and any old login after validating the new setup.
2. Export and import each legacy MySQL database under a new name with the new prefix. Create scoped accounts with fresh credentials, apply equivalent grants to the new database names, and update application connection settings. Update the corresponding `managed_databases.db_name` and `managed_database_users.username` rows by tenant during maintenance so existing managed-grant IDs keep their associations. Verify data and retire legacy databases and accounts according to the backup plan. The new agent scopes MySQL actions to system-ID prefixes.
3. Requeue SSH key sync through the panel and rotate SFTP passwords for active tenants. For suspended tenants, do this after restoring service. Any pending legacy jobs with old resource names or old SFTP hashes should be recreated against the new identity. Mailcow domain names and mailbox addresses stay the same.
4. Reapply suspension for each tenant previously suspended by the panel. Keep old services stopped in the interim. Confirm the service-status job succeeds before opening access.

Customer PostgreSQL uses a separate service from the panel control database. See [Managed customer databases](DATABASES.md).

## Suspending, restoring and deleting accounts

Send `POST /api/admin/tenants/status` as an administrator with `tenant_id` and `status`. A successful enqueue returns HTTP 202 and `job_id`. Track the job in the admin jobs page. The panel status changes when the agent confirms the transition. Use `suspended` to suspend and `active` to restore.

The agent records the block and service snapshots in `CLIENTS_ROOT/<system-id>/.hostkit/suspension.json`. Keep that file with the agent's persistent tenant state. The agent blocks service provisioning and updates while suspended, disables restart policies and stops the containers in the tenant's Compose project, expires and locks the Unix account, and terminates its running Unix processes. It locks tenant-prefixed MySQL accounts and kills their sessions. It disables the tenant's managed Mailcow domains and mailboxes using the ownership inventory sent by the worker. Restoration reapplies saved Docker restart policies, starts previously running containers, unlocks accounts that were unlocked before suspension, and applies the configured Mailcow active flags. Verify any pre-existing Mailcow protocol sessions according to your mail deployment.

Suspension attempts each service even if another fails. A failed restoration attempts to reapply the block. A job can still leave services partially transitioned when a dependency is unavailable. Consult the agent journal, resolve the underlying service error and submit the desired status again. Submit a fresh `suspended` request to reapply the recorded block during reconciliation. The agent fences older status jobs using the preserved job ID. Back up the tenant state together with the panel database. Out-of-band operator starts and services outside HostKit's managed namespace require operator controls.

Keep the tenant on its assigned agent during a service transition.

After stopping and decommissioning the tenant's services, an operator can enqueue `delete_linux_user` with that tenant ID and `{"archive_home":true}` via `POST /api/admin/jobs`. This removes the account, group and SSH policy and moves the home to a root-only `.archive` under `CLIENTS_ROOT`. An input of `{}` removes the home. Account deletion requires an active agent-side service state. Tenant database records, containers, MySQL and mail resources have their own lifecycle.


## Container resources

Use Docker Engine with a Compose plugin that supports `docker compose up --wait`. Once the account is provisioned, create a site in the panel and follow the [website hosting guide](WEBSITES.md). Deployment reads site IDs, runtimes and approved domains from storage. The agent writes `.hostkit/site-<site-id>.yml`, provisions each tenant-owned `/sites/<site-id>/public` directory, and deploys the sites together under the tenant project. The home, `sites` directory and numeric site directories are root-controlled so an SFTP user cannot replace a Docker bind source with a symlink.

Tenants without site records can still use an agent-controlled `compose.yml` created by `scaffold_tenant_files`. The legacy input accepts a service-to-image mapping with managed fields. The agent rejects custom mounts, networks, ports, build contexts and included files. Before switching a legacy project to managed sites, schedule downtime, migrate its content and remove the legacy containers after verifying the tenant project and working directory.

Plans and tenant overrides specify `total_cpu_cores`, `total_memory_mb` and `total_pids`. Defaults are 8 cores, 5,120 MiB and 1,280 PIDs. Static and Node sites reserve one service each. PHP reserves two for nginx and FPM. Draft and stopped sites reserve their configured service slots. Site creation and runtime changes that increase the service count are rejected if the plan cannot provide 0.01 cores, 16 MiB and 16 PIDs per service. Those floors enforce admission and may be too small for a particular app.

The agent divides the total equally across twice the plan's site allowance or the number of existing reservations, whichever is higher, capped by the number of slots the three minimums can support. This reserves room for later PHP deployments. CPU rounds down to 0.01 cores and memory and PIDs round down to whole units. Each share is further capped by `max_cpu_cores`, `max_memory_mb` and `max_pids` (defaults 2 cores, 1,024 MiB and 256 PIDs). Legacy Compose projects divide the budget across their declared services. Docker CPU, memory, swap and PID settings persist in the generated manifest.

Before deployment the agent subtracts the actual limits of other containers in the verified tenant project, including stopped containers. It reduces the new shares or rejects deployment when the balance cannot cover the minimums. If a replacement could exceed the budget during the transition, the agent stops the containers it is about to replace. Budget changes enqueue `set_container_limits`. For an existing project over its new budget, schedule a maintenance window to reapply limits and, if necessary, remove stopped or obsolete containers. Tenant CPU and memory budgets cover the tenant's site containers. Shared SQL, ingress and mail services have independent host capacity requirements.

## Disk quota setup

Configure a quota backend in `/etc/hostkit/agent.env` and restart the agent. For hard enforcement, put `CLIENTS_ROOT` on the designated filesystem and set `HOSTKIT_QUOTA_MOUNT` to its actual absolute mount point. Reserve HostKit's UID range for both Unix accounts and project IDs. Keep tenant data on this filesystem and avoid nested mounts below tenant homes.

| `HOSTKIT_QUOTA_BACKEND` | Linux setup |
| --- | --- |
| `xfs` | Install `xfsprogs` and mount XFS with enforced `prjquota`. The agent assigns the tenant UID as project ID and sets the project's hard block limit. |
| `ext4` | Install `quota` and `e2fsprogs`. Enable ext4 user quotas with `usrquota` and enable enforcement for the configured mount. For project quotas, the filesystem also needs the ext4 project and quota features, active project quota support with `prjquota`, and quota tools with `setquota -P` support. The agent sets both user and project hard limits when project quotas are enabled. |
| `none` (default) | Measures logical bytes in the tenant home and rejects panel site creation and agent scaffolding or deployment at the limit. Doctor and `/readyz` require `HOSTKIT_ALLOW_UNQUOTAED=1` on the agent to accept this mode. |

Enable quota support before provisioning. For command and mount-option details, see the upstream [xfs_quota manual](https://man7.org/linux/man-pages/man8/xfs_quota.8.html) and [setquota manual](https://www.man7.org/linux/man-pages/man8/setquota.8.html). To enroll an existing tenant, stop tenant activity, back up and move data out of `web`, `logs` and `tmp`, then rerun enrollment with those three directories empty. For project quotas, move out any pre-existing `sites` tree as well so restored site files inherit the new project ID. Recreate the site directories by deploying through the agent, then restore data with new inodes and tenant ownership so project inheritance applies. Keep agent state with the filesystem. Plan updates enqueue `set_disk_quota` and return `quota_job_id`. When an enqueue or agent operation fails, fix the cause and resubmit the feature update or queue the quota action for that tenant. Account deletion clears the configured quota limit for the verified UID. Archived data keeps its on-disk ownership and project tags.

Set the enabled `max_disk_mb` feature value in MiB. The default is 10,240 MiB. The Sites & Domains page compares live home usage to this limit. Collection jobs also store usage and the limit at collection time. Home usage counts regular-file logical sizes, which can differ from filesystem block accounting for sparse files, metadata and files outside the home. MySQL, mail, and Docker data outside the quota mount or managed directories have separate storage lifecycles.

HostKit has no panel file-upload endpoint. In `none` mode OpenSSH can still accept SFTP writes, including in existing sessions. Enable a kernel quota backend to enforce SFTP writes. A Linux deployment check should test key and password access separately, SSH shell and forwarding rejection, the container limits after recreation, and a write exceeding a test tenant’s hard quota.
