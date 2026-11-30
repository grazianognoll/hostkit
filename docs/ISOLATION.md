# Tenant identity and service isolation

HostKit assigns an immutable system ID of `t` followed by 16 lowercase hexadecimal digits. It uses that ID for the Unix user and group, the directory under `CLIENTS_ROOT`, and the Docker Compose project. Managed MySQL database and account names start with the ID followed by an underscore. An account suffix can be 1–14 lowercase ASCII letters, digits or underscores. A database suffix can use up to 46 of those characters. Client names remain panel labels and initial panel login names.

New IDs use random bytes and a unique database index. Unix UID and GID are the same persisted number, allocated sequentially in the configured range. Set `TENANT_UID_MIN` and `TENANT_UID_MAX` on the API to reserve a different range for new accounts. The defaults are 20000–59999. Reserve the allocated numbers on every assigned host and keep the same range across API replicas. Changing the range affects future allocations.

## Linux host setup

1. On the Debian or Ubuntu host, install OpenSSH server, the shadow account utilities, procps, Docker Engine with the Compose plugin, and a MySQL 8 compatible command-line client. Use MySQL 8 with a service credential that can manage the `'%'` host accounts provisioned by HostKit, read `mysql.user` and the process list, and terminate tenant sessions. Configure `MYSQL_HOST`, `MYSQL_PORT` and `MYSQL_ROOT_PASSWORD` in the agent environment. For managed mail, set `MAILCOW_API_URL` to the base ending in `/api/v1` and `MAILCOW_API_KEY` to a key with permission to edit domains and mailboxes.
2. Build `agent/cmd/agent` for the host architecture and install the binary at `/usr/local/sbin/hostkit-agent`. Install `deploy/hostkit-agent.service` in `/etc/systemd/system/`. Create `/etc/hostkit/agent.env` owned by root with mode `0600`. Set the same `AGENT_SHARED_TOKEN` and `AGENT_SIGNING_KEY` as the API worker. Keep the listener on loopback when the worker runs on the same host. For a remote worker, bind to a restricted management interface and use a protected transport.
3. Keep `CLIENTS_ROOT` and its ancestors root-owned and free of group or other write permissions. The unit defaults to `/srv/clients`. Set the same absolute `CLIENTS_ROOT` on the API for displayed home paths. Keep Compose manifests and all Compose inputs under administrator control. Tenant accounts must have no Docker socket access, supplementary privileged groups, or other host control paths.
4. Run `groupadd --force --system -- hostkit-sftp`. Create the root-owned `/etc/ssh/hostkit-tenants` directory with mode `0700`. Install the repository’s `deploy/sshd/hostkit-sftp.conf` as `/etc/ssh/hostkit-sftp.conf`. Set `UsePAM yes` in the global section of `/etc/ssh/sshd_config`. After global directives and before any overlapping `Match` blocks, include these files in this order.

   ```text
   Include /etc/ssh/hostkit-tenants/*.conf
   Include /etc/ssh/hostkit-sftp.conf
   ```

   If you override `HOSTKIT_SSHD_TENANTS_DIR`, update the first include. Run `/usr/sbin/sshd -t` and reload `ssh.service`. HostKit joins tenant accounts to the SFTP group at account provisioning. Per-user policy takes precedence over the group’s password-disabled fallback. The agent checks effective per-user settings with `sshd -T`, validates configuration with `sshd -t` before each reload, and restores the prior policy on failure. Rerun `create_linux_user` on existing accounts to add the supplementary group and refresh their policy.
5. Run `systemctl daemon-reload` and `systemctl enable --now hostkit-agent.service`. Check the journal for failures using `journalctl -u hostkit-agent.service`.

The account has the `/usr/sbin/nologin` shell and uses OpenSSH internal SFTP in a chroot. Its home is root-owned mode `0755`. The tenant owns `web`, `logs` and `tmp`, each mode `0750`. OpenSSH reads `.ssh/authorized_keys` in that home. The agent controls the directory and atomically replaces its public-key file. Password authentication starts disabled. Rotation submits the password to `chpasswd` over stdin and enables password authentication. The password toggle can then disable it while keeping key access. The job worker encrypts pending password values and redacts terminal job records.

The development Compose stack remains available for panel development. Host account and SSH operations need the Linux host service described above. The development agent container does not manage the host's account database or systemd.

## Upgrading existing tenants

Pause the API job worker and stop the old agent before applying both binary and schema changes. Back up the panel database, MySQL, Mailcow and tenant homes. The migrations backfill each existing system ID as `t` plus the tenant's 16-digit hexadecimal database ID, and its UID as 19999 plus its database ID. They keep the old `linux_user` and `base_path` columns for cutover inventory. The migrations reject conflicts with another tenant's known legacy namespace. Check for untracked filesystem, Docker and MySQL conflicts and verify that the UID/GID is available on the destination host.

Cut over each tenant before reopening the API and worker to clients.

1. Stop the old project and inventory its volumes. Provision the new account with a `create_linux_user` admin job targeting the tenant ID and input `{}`. Copy tenant data into its new writable directories and update ownership. Review and copy root-controlled manifests separately. Recreate the project under the new system ID, explicitly migrating persistent data and updating references to the old path or project. Retire the old project and any old login after validating the new setup.
2. Export and import each legacy MySQL database under a new name with the new prefix. Create scoped accounts with fresh credentials, apply equivalent grants to the new database names, and update application connection settings. Update the corresponding `managed_databases.db_name` and `managed_database_users.username` rows by tenant during maintenance so existing managed-grant IDs keep their associations. Verify data and retire legacy databases and accounts according to the backup plan. The new agent scopes MySQL actions to system-ID prefixes.
3. Requeue SSH key sync through the panel and rotate SFTP passwords for active tenants. For suspended tenants, do this after restoring service. Any pending legacy jobs with old resource names or old SFTP hashes should be recreated against the new identity. Mailcow domain names and mailbox addresses stay the same.
4. Reapply suspension for each tenant previously suspended by the panel. Keep old services stopped in the interim. Confirm the service-status job succeeds before opening access.

Customer PostgreSQL provisioning is outside this change. The PostgreSQL and SQLite schemas here both store HostKit's control-plane state.

## Suspending, restoring and deleting accounts

Send `POST /api/admin/tenants/status` as an administrator with `tenant_id` and `status`. A successful enqueue returns HTTP 202 and `job_id`. Track the job in the admin jobs page. The panel status changes when the agent confirms the transition. Use `suspended` to suspend and `active` to restore.

The agent records the block and service snapshots in `CLIENTS_ROOT/<system-id>/.hostkit/suspension.json`. Keep that file with the agent's persistent tenant state. The agent blocks service provisioning and updates while suspended, disables restart policies and stops the containers in the tenant's Compose project, expires and locks the Unix account, and terminates its running Unix processes. It locks tenant-prefixed MySQL accounts and kills their sessions. It disables the tenant's managed Mailcow domains and mailboxes using the ownership inventory sent by the worker. Restoration reapplies saved Docker restart policies, starts previously running containers, unlocks accounts that were unlocked before suspension, and applies the configured Mailcow active flags. Verify any pre-existing Mailcow protocol sessions according to your mail deployment.

Suspension attempts each service even if another fails. A failed restoration attempts to reapply the block. A job can still leave services partially transitioned when a dependency is unavailable. Consult the agent journal, resolve the underlying service error and submit the desired status again. Submit a fresh `suspended` request to reapply the recorded block during reconciliation. The agent fences older status jobs using the preserved job ID. Back up the tenant state together with the panel database. Out-of-band operator starts and services outside HostKit's managed namespace require operator controls.

Keep the tenant on its assigned agent during a service transition.

After stopping and decommissioning the tenant's services, an operator can enqueue `delete_linux_user` with that tenant ID and `{"archive_home":true}` via `POST /api/admin/jobs`. This removes the account, group and SSH policy and moves the home to a root-only `.archive` under `CLIENTS_ROOT`. An input of `{}` removes the home. Account deletion requires an active agent-side service state. Tenant database records, containers, MySQL and mail resources have their own lifecycle.


## Container resources

Use Docker Engine with a Compose plugin that supports `docker compose up --wait`. Once the account is provisioned, enqueue a `scaffold_tenant_files` admin job to create the default manifest if needed. Review `CLIENTS_ROOT/<system-id>/compose.yml` and enqueue `deploy_tenant_stack` through `POST /api/admin/jobs` with the tenant ID and input `{}`. Panel site creation records a site. The deploy job reads the current site IDs from storage and generates each site's manifest as `.hostkit/site-<site-id>.yml`. The files deploy together under the tenant's project with site-prefixed service names. A tenant with no site records uses `compose.yml` directly. During the first deployment with site records, Compose removes the old unprefixed services. Schedule that rollout and check the runtime and ingress configuration before switching traffic.

The input template accepts a service-to-image mapping with HostKit's managed fields. The agent re-renders the complete resource and security settings and rejects unknown directives, including custom mounts, ports, networks, build contexts, and included files. Back up and review older custom manifests before enabling automated updates. Use trusted prebuilt images that work as an arbitrary numeric UID/GID with a read-only root, all capabilities dropped, and a bounded writable `/tmp`. The scaffold uses unprivileged Nginx. Select images and arrange host ingress for your deployment. The domain extension stores routing metadata. The agent does not publish ingress or mount SFTP files into the services.

Set the tenant's enabled feature values for `max_cpu_cores`, `max_memory_mb` and `max_pids`. Defaults are 2 CPU cores, 1024 MiB, and 256 PIDs per service. The API and worker clamp CPU and memory requests against those settings. The agent persists `cpus`, `mem_limit` and `memswap_limit` at the same memory cap, and `pids_limit`. Each service runs as the tenant UID:GID with Docker's default project network, no added capabilities, no-new-privileges, and local log rotation. The sum across services can exceed any individual service cap. `POST /api/me/container-limits` applies a tenant-wide selection across its services via Compose. Feature changes return a `container_limits_job_id` and clamp existing selections. A job fails when it cannot render or start the stack. On failure, the generated files retain the intended settings so the operator can correct the runtime issue and retry.

## Disk quota setup

Configure a quota backend in `/etc/hostkit/agent.env` and restart the agent. For hard enforcement, put `CLIENTS_ROOT` on the designated filesystem and set `HOSTKIT_QUOTA_MOUNT` to its actual absolute mount point. Reserve HostKit's UID range for both Unix accounts and project IDs. Keep tenant data on this filesystem and avoid nested mounts below tenant homes.

| `HOSTKIT_QUOTA_BACKEND` | Linux setup |
| --- | --- |
| `xfs` | Install `xfsprogs` and mount XFS with enforced `prjquota`. The agent assigns the tenant UID as project ID and sets the project's hard block limit. |
| `ext4` | Install `quota` and `e2fsprogs`. Enable ext4 user quotas with `usrquota` and enable enforcement for the configured mount. For project quotas, the filesystem also needs the ext4 project and quota features, active project quota support with `prjquota`, and quota tools with `setquota -P` support. The agent sets both user and project hard limits when project quotas are enabled. |
| `none` (default) | Measures logical bytes in the tenant home and rejects panel site creation and agent scaffolding or deployment at the limit. It works without Linux quota tools. |

Enable quota support before provisioning. For command and mount-option details, see the upstream [xfs_quota manual](https://man7.org/linux/man-pages/man8/xfs_quota.8.html) and [setquota manual](https://www.man7.org/linux/man-pages/man8/setquota.8.html). To enroll an existing tenant, stop tenant activity, back up and move data out of `web`, `logs` and `tmp`, rerun enrollment with the directories empty, then restore data with new inodes and tenant ownership so project inheritance applies. Keep agent state with the filesystem. Plan updates enqueue `set_disk_quota` and return `quota_job_id`. When an enqueue or agent operation fails, fix the cause and resubmit the feature update or queue the quota action for that tenant. Account deletion clears the configured quota limit for the verified UID. Archived data keeps its on-disk ownership and project tags.

Set the enabled `max_disk_mb` feature value in MiB. The default is 10,240 MiB. The Sites & Domains page compares live home usage to this limit. Collection jobs also store usage and the limit at collection time. Home usage counts regular-file logical sizes, which can differ from filesystem block accounting for sparse files, metadata and files outside the home. MySQL, mail, and Docker data outside the quota mount or managed directories have separate storage lifecycles.

HostKit has no panel file-upload endpoint. In `none` mode OpenSSH can still accept SFTP writes, including in existing sessions. Enable a kernel quota backend to enforce SFTP writes. A Linux deployment check should test key and password access separately, SSH shell and forwarding rejection, the container limits after recreation, and a write exceeding a test tenant’s hard quota.
