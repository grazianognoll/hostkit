# Customer deletion

Use **Admin → Tenants → customer → Overview → Delete customer**. Preview the resources and backup choice, then type the customer name exactly as displayed. A panel mutation requires CSRF protection and an administrator session created less than 10 minutes ago. Customer self-service deletion is out of scope.

Automation uses an administrator key with `admin:write`. Replace `42` and `Example Studio` with the tenant ID and exact name from the preview.

```sh
hostkit tenants preview 42
hostkit tenants delete 42 --confirm 'Example Studio'
hostkit tenants preview 42
```

The CLI also accepts `hostkit tenants delete --confirm NAME` to select by exact name. Use the ID when retrying a previously reviewed deletion. Add `--purge-backups` only when immediate removal from the configured restic repositories is intended. The API uses GET and POST on `/api/v1/admin/tenants/{id}/deletion`. POST accepts `{"confirm":true,"name":"Example Studio","backups":"keep"}`. Poll GET for status and completed steps. The matching MCP tools are `get_admin_tenants_id_deletion` and `post_admin_tenants_id_deletion`.

## What happens

Accepting deletion disables panel sign-in, removes tenant sessions and revokes API keys in the same transaction that queues the job. The deletion worker uses its own queue lane and waits for older tenant work before the worker suspends hosting. It then removes cron schedules and cleans up customer email before handling backups, managed DNS, Mailcow, registered databases and database users, Stripe, cPanel import artifacts, and the assigned host. The worker adds a checkpoint and audit entry after each step. It removes panel inventory and secrets in the transaction that marks the tenant deleted. Audit records, a tombstone, and the reserved system identity are retained.

Cron scheduling and manual runs are blocked as soon as deletion is queued. The worker cancels active requests and agent suspension interrupts running cron commands and stops any remaining tenant containers. The preview lists cron job IDs and the notification records affected. Email queued for the tenant’s users is purged along with preferences and contact addresses. SMTP submissions already admitted can finish or time out. Delivery history retains status and attempts with the recipient and message parameters removed. HostKit does not send a final deletion email.

DNS deletion requires a current verified zone claim and Cloudflare credentials. It checks the existing HostKit management marker on each record. Records covered by another tenant's claim and unmanaged records are excluded. Avoid making independent provider edits during cleanup. Manual DNS records are local publishing instructions. Remove any externally published copies separately. Mail cleanup verifies the Mailcow ownership marker and refuses to delete domains with unmanaged mailboxes, aliases, or alias domains.

Host cleanup validates the tenant system identity and suspension marker. It removes tenant containers, owned networks, the Linux or container SFTP account, quotas, tenant files, and imported TLS material. It refuses unexpected mounts or untrusted paths. Keep the assigned agent and its storage available during cleanup and backup expiry. cPanel import artifacts under `HOSTKIT_CPANEL_IMPORT_ROOT` are removed with their import records. Shared source credentials and archives still at the original provider are independently managed.

If a step fails, the tenant remains unavailable in `deletion_failed`. Read the failed step in the panel or preview endpoint, and look up the tenant ID and job ID in API worker and agent logs. Fix the underlying problem and submit the same exact name and backup option again. The retry reuses the job and its checkpoints. HostKit does not offer an undo after deletion starts.

## Backup retention and recovery

`keep` is the default. At finalization HostKit records an expiry from the longest effective plan retention count, measured from deletion. Daily, weekly, and monthly settings count as 1, 7, and 31 days per interval respectively. Normal restic rotation runs on new backups. Because this tenant stops taking backups, a leased expiry job forgets and prunes the remaining snapshots after that date and then removes the encrypted repository password. A provider failure leaves the credential available for retry. Expiry retries daily.

An operator with panel database and secret-key access can recover kept data during the window using the tombstone's numeric tenant ID and original system ID. Use `backend/cmd/backup-key` to export the restic password to a new private file, then use the existing off-host recovery procedure. Recover to a separate destination and remove the temporary password file. The panel's normal resource restore requires live resource records. [Backup recovery](BACKUP.md)

`purge` forgets and prunes snapshots on the original agent's configured local and S3 repositories before deleting the credential. Keep all historical target configuration available until deletion and expiry finish. Restic purge does not erase copies in storage replication, provider version history, immutable storage, or independently held exports. Review those copies and audit retention with your legal or compliance owner before accepting an erasure request. Resolve legal holds outside the deletion workflow before queueing deletion.

## Stripe invoices

The preview lists cached Stripe invoice IDs for the customer. Finalization removes the local cache, including hosted invoice and PDF links. Stripe retains the original invoices for accounting under the operator’s Stripe retention arrangements. Retrieve them from Stripe after deletion. Apply `0053_stripe_invoices.sql` on SQLite or `0043_stripe_invoices.sql` on PostgreSQL before running this version.

## Configuration

| API environment setting | Default | Effect |
| --- | --- | --- |
| `TENANT_DELETION_NAME_COOLDOWN` | `720h` | Positive Go duration for reserving the customer name after finalization. Reuse allocates a new system identity and leaves the tombstone available by ID. |
| `TENANT_DELETION_STRIPE_CANCEL` | `immediate` | Set `period_end` to schedule Stripe cancellation at the end of the billing period. A tenant with a linked subscription or pending Stripe Checkout requires working Stripe credentials. Other tenants can be deleted while billing is disabled. |

Deploy the backend, frontend, and agent together after applying SQLite migration `0051_tenant_deletion.sql` or PostgreSQL migration `0041_tenant_deletion.sql`. New tenant-owned resource types should register a named cleanup step before host cleanup, add their inventory to preview, and participate in panel finalization.
