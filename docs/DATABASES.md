# Managed customer databases

HostKit provisions MySQL and PostgreSQL databases, logins, and grants with tenant-prefixed names. MySQL accounts use the internal network host pattern and a separate `localhost` account. Both entries receive the same password and grants. The agent reads the dedicated administration password from its environment and sends customer password statements to the MySQL client over standard input. The job queue encrypts customer passwords.

## Deployment

- Generated PHP-FPM and Node services connect to `mysql:3306` and `customer-postgres:5432` through a dedicated internal bridge per site. See [site network attachments](WEBSITES.md#site-networks).
- MySQL and both PostgreSQL services have no published ports in the base stack. The agent reaches MySQL through the private administration bridge and customer PostgreSQL through the infrastructure bridge. The `postgres` service holds panel state.
- Configure `HOSTKIT_CUSTOMER_PG_PASSWORD`, `HOSTKIT_CUSTOMER_PG_HOST`, and `HOSTKIT_CUSTOMER_PG_CA` in the host agent. Production PostgreSQL requires TLS through [hostssl rules](../deploy/customer-postgres/pg_hba.host.conf). The agent and PostgreSQL backup tools verify the hostname or IP against the CA. The production HBA permits the administration role from `172.30.0.1` and customer roles from the site subnets.
- Set `MYSQL_ROOT_PASSWORD` and `HOSTKIT_MYSQL_ADMIN_PASSWORD` in the deployment environment or in a protected Compose `.env` file. Generate the dedicated password with `openssl rand -hex 32`. On a fresh MySQL volume, the image initializes `hostkit_agent@172.31.250.2` for development or `hostkit_agent@172.31.250.1` for the production host agent. Both require TLS. It can manage accounts, inspect account lock state, terminate sessions, and manage grants within the customer database namespace. Keep customer databases on a dedicated MySQL server.
- Install the Oracle MySQL 8.4 client on the host. Set `MYSQL_HOST`, `MYSQL_PORT`, `HOSTKIT_MYSQL_ADMIN_USER` (default `hostkit_agent`), `HOSTKIT_MYSQL_ADMIN_PASSWORD`, and `HOSTKIT_MYSQL_ADMIN_CA`. The agent and MySQL backup tools use `VERIFY_IDENTITY`. Production MySQL requires secure transport. The default tenant account host pattern `172.30.%` covers the site bridge pool and preserves existing grants. Keep `partial_revokes` disabled for escaped database grants.

Customer applications should distribute the public database CA from `HOSTKIT_TLS_DIR/database/ca.crt` and use PostgreSQL `sslmode=verify-full` or MySQL `VERIFY_IDENTITY` with the service names above. The base development Compose agent explicitly sets `HOSTKIT_DB_ALLOW_UNVERIFIED_TLS=1`, which allows MySQL’s automatically generated certificate without identity verification and permits cleartext PostgreSQL. Production doctor checks both verified administration connections.

## Upgrade an existing MySQL volume

1. Pause database jobs and schedule maintenance for affected applications. Back up the data and take a protected inventory of MySQL account definitions and grants. Verify that affected tenants are active before changing account hosts. If a tenant is suspended, finish that state transition and resume it before migrating its accounts so the agent can restore the recorded lock states against their original host keys.
2. Create the dedicated admin account using the statements in [the initialization script](../deploy/mysql/init-agent.sh). MySQL runs entrypoint initialization on an empty data directory only. Use a privileged local connection for this step. Check for legacy root entries with network hosts and remove them after confirming local administrator access and the new agent login.
3. For each panel-managed, tenant-prefixed `username@'%'`, save `SHOW CREATE USER` and `SHOW GRANTS` over a privileged local connection. Confirm the two target host entries are available. Use `RENAME USER 'username'@'%' TO 'username'@'172.30.%'` to preserve the plugin, password hash, and grants for the network entry. Create the `localhost` entry using the authentication plugin and hash from the saved account definition with `CREATE USER ... IDENTIFIED WITH ... AS ...` when the plugin supports hash import. Carry over the account restrictions and reapply the same database grants with the new account host. Verify login from the internal network and verify both entries' grants. If an account plugin cannot import its hash, coordinate a password replacement and update the customer application secret. Treat the saved hashes as credentials.
4. Apply the new column-level `SELECT` grant on `mysql.db` from the initialization script to the existing agent account. Check for remaining legacy wildcard entries, then restart the updated agent and resume jobs. Rebuild site manifests so customer applications use the private service address. Keep the MySQL volume when replacing the Compose service.

## Remote MySQL access

The panel accepts up to 16 IPv4 addresses or canonical CIDRs per MySQL user. An empty list means internal access only. Remote accounts use separate host entries and require TLS. For an existing user, saving a nonempty list sets a password for the remote accounts while preserving the internal account password. Removing sources terminates the user's current connections so removed sources lose access immediately. Applications may reconnect using entries that still match.

Before publishing a port, configure the Debian or Ubuntu host firewall to restrict the published port to approved source networks. Apply rules to **Docker-forwarded** traffic as well as host traffic. Use the appropriate Docker firewall chain for the host's firewall backend. Use direct IPv4 forwarding that preserves the original client address, and verify it from an allowed external host and a blocked external host. Keep out TCP proxies or source NAT that collapse clients to one address. Configure a trusted MySQL server certificate and use hostname verification on remote clients.

Set `HOSTKIT_MYSQL_REMOTE_BIND` to the chosen host IPv4 address and optionally set `HOSTKIT_MYSQL_REMOTE_PORT` (default `13306`). Use the override on deployments that explicitly publish MySQL.

```sh
docker compose -f docker-compose.yml -f docker-compose.mysql-remote.yml up -d
```

The override sets `HOSTKIT_MYSQL_REMOTE_ENABLED=1` on the API and agent. Remove the override and recreate MySQL to withdraw the published port. Clear each user's remote list to remove the corresponding MySQL accounts. For a host-installed agent, match the operator's firewall and port setup and set the same opt-in flag on the agent and API.

## Provisioning and grants

The existing `mysql` tenant feature gates the database panel for both engines. The panel prefixes names with the immutable tenant system ID. Grants require the database and login to belong to the same tenant and engine. Both panel databases enforce this constraint. Before upgrading, use a backup and resolve any pre-existing grant rows that join resources belonging to different tenants. The new migrations reject such rows.

The API queues provisioning and deletion atomically with the resource status. Creates become `active` on confirmation. Deletes stay `deleting` until the agent confirms removal. Revoke a database's or user's dependent grants before dropping it. The API returns failures in `LastError`. Retry a failed operation in the panel or use `PATCH` with the corresponding `database_id`, `user_id`, or `grant_id` query parameter. For account creation and nonempty remote configuration retries, resubmit the password. The queue encrypts the password until completion and redacts it on terminal jobs. Use `PUT /api/me/database-users?user_id=ID` with `remote_cidrs` and a password for a nonempty list to edit remote access.

PostgreSQL uses an isolated, database-specific NOLOGIN owner for the database and its public schema. The panel grants customer logins CONNECT and schema USAGE plus the selected rights on existing public tables. PostgreSQL `ALL` grants SELECT, INSERT, UPDATE, DELETE and CREATE in the public schema. Future objects use standard PostgreSQL ownership and default ACL rules. Before deleting a role, drop its objects or have an administrator transfer their ownership. The agent sets tenant login roles to NOLOGIN and closes their sessions during tenant suspension.

## Usage and limits

The `max_databases` cap defaults to five per tenant, counting both engines and all stored statuses. The API enforces this cap atomically. The default size limit is 256 MiB. The worker collects MySQL table and index bytes from `information_schema.TABLES` and PostgreSQL bytes through `pg_database_size`. `HOSTKIT_DB_USAGE_INTERVAL` defaults to `5m` and accepts a Go duration. Setting it to `0` disables scheduled collection.

MySQL usage above the configured limit moves the database to `over_quota`. Reconciliation removes INSERT, UPDATE, CREATE, ALTER and other growth-enabling privileges from the database-level ACL and disconnects sessions that may have cached the old permissions. SELECT, DELETE, and any previously granted DROP remain available. InnoDB may retain allocated space after DELETE. Dropping unnecessary tables can release their allocations. New MySQL grants follow the current quota policy. Confirmed grants are restored once usage is below `HOSTKIT_DB_QUOTA_RESUME_PERCENT` of the limit (default `90`). Keep grants at the database level and managed by HostKit for the quota to cover them.

PostgreSQL databases exceeding their limit enter `over_quota`. The agent sets the database's default transactions to read-only, revokes CONNECT from tenant roles, and terminates their sessions on that database. The block applies to new panel grants and is re-applied on each reconciliation. The panel reports when the agent has not confirmed the quota change and will retry. Keep customer roles and CONNECT grants managed by HostKit and reserve the database-level `default_transaction_read_only` setting for quota enforcement.

For recovery, have a PostgreSQL administrator free enough space for measured usage to fall below `HOSTKIT_DB_QUOTA_RESUME_PERCENT`, or raise the database limit to at least its measured usage. A database administrator can connect while quota-blocked and can run `SET default_transaction_read_only = off` in their own maintenance session before cleanup. Existing limits can be adjusted by an operator in the panel control database (`managed_databases.size_limit_mb`, scoped to the verified database and tenant IDs). Reconciliation runs at the next scheduled collection and restores CONNECT to the current confirmed managed grantees and resets the read-only default. Tenant suspension independently controls LOGIN, so whichever restriction remains in force still prevents access.

Customers need operator help because their applications and cleanup clients cannot connect while the block is in effect. A panel action to temporarily allow cleanup is future work.

The PostgreSQL 16 integration smoke test is gated by `HOSTKIT_TEST_CUSTOMER_PG=1`. Run `go test ./internal/actions -run TestPostgres16Smoke` from `agent/`, with the agent PostgreSQL connection variables pointing to a disposable PostgreSQL 16 instance initialized with the `hostkit_agent` administrator. The test exercises session termination, CONNECT denial, blocked grants, and restored writes.

[Tenant backups](BACKUP.md) covers logical MySQL and PostgreSQL dumps, exports, and live imports using destination-scoped credentials.
