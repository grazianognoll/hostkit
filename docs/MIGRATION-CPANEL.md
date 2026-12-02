# Migrate a cPanel account

HostKit can stage and inventory a cPanel full backup, create a fresh tenant and draft sites, and copy the selected website files to tenant-owned webroots. The importer records the source account and suggested database and mailbox names. MySQL and mail restoration, production DNS changes, and archived TLS installation require operator work.

## Prepare storage and the source

Apply the panel migrations and deploy matching API, worker, agent, and frontend versions. Use a local filesystem visible to the API and worker. The privileged agent reads a separate delivery subtree on the same filesystem. For a containerized backend running as UID and GID 65532, prepare the directories on the host:

```sh
sudo install -d -o root -g root -m 0755 /var/lib/hostkit
sudo install -d -o 65532 -g 65532 -m 0700 /var/lib/hostkit/cpanel-imports
sudo install -d -o 65532 -g 65532 -m 0700 /var/lib/hostkit/cpanel-imports/deliveries
```

Mount `/var/lib/hostkit/cpanel-imports` read-write into the backend at that path. Set `HOSTKIT_CPANEL_IMPORT_ROOT` on the API and worker if using a different absolute path. The spool is owned by the API service UID because the backend runs unprivileged. Keep its ancestors trusted and free of symlinks. Reserve the service UID outside the tenant UID range. The archive and extracted crontab files have mode 0600, and staging directories have mode 0700. For a custom backend user, use that UID and GID in the commands.

Set `HOSTKIT_CPANEL_DELIVERY_ROOT` on the default agent to the host path of the `deliveries` directory. In a containerized agent, mount **only** the delivery subtree read-only and set the variable to the container path. Set `HOSTKIT_CPANEL_DELIVERY_UID` to the UID as seen by the agent, which defaults to 65532. The agent verifies directory and file ownership before it copies. Its destination staging uses the agent's own 0700 directories. Keep the import tenant on this agent while the copy runs.

| API and worker variable | Default |
| --- | --- |
| `HOSTKIT_CPANEL_IMPORT_ROOT` | `/var/lib/hostkit/cpanel-imports` |
| `HOSTKIT_CPANEL_IMPORT_MAX_BYTES` | 32 GiB of uploaded archive bytes, across all parts |
| `HOSTKIT_CPANEL_IMPORT_MAX_UNCOMPRESSED_BYTES` | 128 GiB of decoded tar bytes, including headers and padding |
| `HOSTKIT_CPANEL_IMPORT_MAX_ENTRIES` | 500,000 tar entries |
| `HOSTKIT_CPANEL_SSH_SOURCE` | Unset. OpenSSH config alias for API pulls |

Set ingress request-body and connection timeouts for the upload size. Upload and pull requests can run for up to two hours. The worker also needs disk space for the expanded website delivery. The tenant's service plan limits the copied file bytes and the number of draft sites and domains.

Obtain a **full account backup** through cPanel Backup or Backup Wizard, or use the cpmove file generated for a WHM Transfer. On the source host, an authorized source administrator can run `/usr/local/cpanel/scripts/pkgacct USER DEST`, where `DEST` is a private directory. Use the generated archive. For a split backup, keep all parts in original sequence. An operator can also download an already generated cpmove from a trusted URL before uploading it. WHM token-based generation and downloading are not implemented.

For automatic SSH pulls, configure a dedicated OpenSSH host alias under the backend service account's home. On the provided production image that home is `/srv/hostkit`. Provide a pinned `known_hosts` file and a mode-0600 SSH key owned by the service UID, or use a trusted SSH agent socket. The source SSH account must be authorized to run pkgacct with root privileges, create private directories in `/var/tmp`, and read the resulting archive. The current pull runs as the configured remote account and does not invoke sudo. The source administrator can instead generate the backup separately if direct root SSH is prohibited. The importer creates a one-use remote directory, streams the resulting cpmove, and attempts to remove its own remote directory after the transfer. Check the source for leftovers after an interrupted connection.

## Plan and copy

1. In **Admin → cPanel imports**, upload a full backup or all split parts. Review the displayed filename order before submitting. If necessary, sign in again first. Use **Pull from cPanel over SSH** when the backend has a configured SSH source.
2. Review domains, document roots, service inventory, unsupported items, DNS records, and conflicts. The scan creates a saved plan without provisioning a tenant or contacting production customer services. HostKit checks existing website and mail domain reservations and detects collisions in suggested database and user names.
3. Choose **Import draft websites** and optionally enter a HostKit service plan ID. Confirmation creates a tenant, a HostKit customer login for normal reset or impersonation, draft sites, pending domain claims, and a tracked job. HostKit discards the randomly generated initial password and does not use the cPanel panel password hash. Open the new tenant in **Admin → Tenants** to impersonate the customer after provisioning or generate a standard password reset through the admin API.
4. Watch the checkpoints in the import page or the overall job in **Admin → Jobs**. Pending jobs may be canceled. A running copy can finish before another action is accepted. If automatic attempts are exhausted, resolve the issue and use **Resume import**. Successful site copies are skipped. The agent also recognizes a copy it completed before a lost response. It refuses to overwrite an existing unmanaged webroot.
5. If the archive contains `cron/USER`, the website staging step saves it as `IMPORT_ROOT/IMPORT_ID/crontab` for the operator. Inspect it privately. It can contain credentials and is never installed or shown in the panel. Any scheduled work must be configured separately.

The CLI uses the same control database and spool. Run it with the API service filesystem and `DB_DSN` environment. Results are JSON.

```sh
hostkit-import-cpanel --dry-run --archive /secure/cpmove-example.tar.gz
hostkit-import-cpanel --dry-run --archive /secure/cpmove-example.tar.gz.aa --archive /secure/cpmove-example.tar.gz.ab
hostkit-import-cpanel --dry-run --ssh-source source-cpanel --cpanel-user example
hostkit-import-cpanel --execute --import-id IMPORT_ID --admin admin --plan-id 1
```

The admin API exposes `GET /api/admin/cpanel-imports` and `GET /api/admin/cpanel-imports/{id}` for history and progress. `POST /api/admin/cpanel-imports` accepts one or more multipart `archive` file parts in request order. `POST /api/admin/cpanel-imports/pull` takes `{"account":"example"}`. Mutations require CSRF. Upload and SSH pull also require a session created in the last ten minutes. The remaining POST endpoints below `/{id}` are `/confirm` with `{"confirm_web_only":true,"plan_id":1}`, `/resume`, and `/cancel`. Omit `plan_id` to use the default HostKit service plan.

Canceling a plan before confirmation removes its raw archive. Canceling an already queued job retains its data for operator review. Completed or failed jobs retain the archive and delivery for inspection or recovery. Reclaim their disk space according to your retention policy after confirming the data is no longer needed. Never remove the directories of a running or resumable import.

## Archive variations and support

- Recognized input is gzip-compressed or plain tar. Typical wrapper directories are `cpmove-USER`, `backup-DATE_USER`, and `USER`. Flat accounts with standard top-level members are accepted. A split backup is a concatenation of parts in order. Zstd is unsupported.
- The planner reads account settings, a numeric archive version and quota, and domain data from userdata and common addon, parked, and subdomain members. Archive versions newer than the documented 102 baseline are accepted with a warning. An absent home or mail tree is reported. An absent document root prevents copying that site. Supported PHP-FPM versions are 8.2, 8.3, and 8.4. Unknown runtime selections default to 8.4, and recognizable cPanel PHP versions map to the closest supported version.
- The scanner rejects parent traversal, absolute paths or links, special nodes, special permission bits, and sparse extensions. Relative links that pass validation are inventoried as skipped. Files copy with normalized ownership and permissions. If the source contains rejected archive entries, generate a reviewed replacement archive with those entries removed. Files in private top-level account directories such as `mail`, `etc`, and `ssl` are excluded as website document roots.
- MySQL dumps, recognizable GRANT and CREATE USER statements, and recognizable source hash schemes are inventoried. HostKit provides suggested names under the generated tenant prefix after confirmation. Automated dump restore, account/grant import, source password hashes, and application configuration rewrites are not implemented. PostgreSQL dumps are listed for separate migration.
- Mailboxes, recognizable password schemes, Maildir presence, forwarders with literal destinations, and suggested scoped local parts are inventoried. Creating mail resources in DMS or Mailcow, preserving hashes, and loading Maildir data are manual. Catch-alls, Exim filters, and mail domain aliases need separate review.
- Supported BIND records are shown for manual reconciliation. The importer never publishes records. Certificate/key locations are listed without exposing PEM. Use the existing domain verification, Traefik, and ACME path for new certificates. Archived cert/key installation is not automated.
- DKIM, Mailman, CCS calendars, WebDisk credentials, reseller ACLs, and cron installation require separate handling. Review Apache `.htaccess` rules, CGI, and Node, Ruby, or Python applications before launch. The copy does not apply their source hosting configuration.

## Cutover runbook

1. Export and record the current DNS answers and original source state. Lower relevant web and mail TTLs ahead of the move and wait at least the previous TTL. Keep the original cPanel account and data available during verification and rollback.
2. Plan and run an initial website copy. Check each draft site against the plan and test it through an approved test hostname. Provision empty managed databases and scoped credentials in HostKit. Inspect dumps for cross-schema references, administrative statements, definers, and source-specific features before restoring with a restricted destination account. Recreate only reviewed grants. Update application connection settings, including `wp-config.php`, to the new endpoint, database, user and password. Retain a secure copy of the previous configuration.
3. Provision mail domains, mailboxes and aliases in the configured mail backend. Set fresh credentials and confirm the expected destination address mapping. Transfer historical messages using the supported mail server migration tooling, then check representative folders, quotas, and sends and receives. Review SPF, DKIM and DMARC for the new mail service.
4. Schedule the final sync window. Freeze writes on the source before the final database export. Run a reviewed incremental sync of the source docroots to the matching tenant-owned webroots and a final delta of Maildir via your mail backend's import tooling. Verify both directions of any temporary mail routing and account for delayed mail at the old MX. Review `rsync` changes before copying and avoid destructive synchronization options. Keep the generated HostKit configuration and ownership intact.
5. Publish the reviewed DNS changes, complete HostKit domain ownership verification, deploy the sites, and let the configured ACME resolver issue new certificates once DNS points to HostKit. Verify public HTTPS, redirects, application reads and writes, database access, incoming and outgoing mail, and expected delivery at both sources. Raise TTLs after acceptance.
6. If cutover fails, pause destination writes, restore the recorded web and mail DNS to cPanel, and account for any new database or mail writes on HostKit before reopening the source. Keep both copies until reconciliation is complete. DNS changes can remain cached until TTL expiry.

Before migrating production traffic, verify the flow with an actual cPanel account and its archive variants. The repository fixtures exercise ingestion and the website workflow with a fake agent. They do not verify source SSH permissions, deployed Dovecot behavior, production DNS, or public certificate issuance.
