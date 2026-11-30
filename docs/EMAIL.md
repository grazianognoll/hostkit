# Email hosting

HostKit uses Mailcow on a dedicated Debian or Ubuntu host. Mailcow runs its own Docker Compose project and manages SMTP, IMAP, filtering, webmail and message storage. The HostKit agent calls the Mailcow HTTPS API. Docker Mailserver is an alternative for a future integration behind the agent's `MailBackend` interface. Cloudflare is the first managed DNS provider behind the `Provider` interface. Use manual mode with other authoritative providers.

## Install Mailcow

1. Use a Linux VM or bare-metal host with Docker Engine 24 or newer and Docker Compose v2. Plan for at least 6 GiB RAM, 1 GiB swap and 20 GiB disk before message storage. Confirm the host provider permits inbound and outbound TCP 25. Allow inbound TCP 25 (SMTP), 465 (SMTPS), 587 (submission), 993 (IMAPS), 995 (POP3S), 4190 (ManageSieve), and 80/443 for Mailcow HTTPS and its certificate setup. Enable additional ports only if required. Install the prerequisites in the [Mailcow installation guide](https://docs.mailcow.email/getstarted/install/) and check the [system requirements](https://docs.mailcow.email/getstarted/prerequisite-system/).
2. Pick a dedicated hostname such as `mail.example.net`. Point its DNS-only A record and, if supported, AAAA record to the server. Ask the IP address provider to set each public IP's PTR (reverse DNS) to that hostname and check that the hostname resolves back to those IPs.
3. On the Mailcow host, run the operator helper from a copy of this repository as a user with Docker access and write access to the destination. It pins the [Mailcow 2026-11 release](https://github.com/mailcow/mailcow-dockerized/releases/tag/2026-11) and calls Mailcow's generator with hostname, timezone and ClamAV settings. On an IPv6 host, configure Docker's IPv6 support first, or set `HOSTKIT_MAILCOW_ALLOW_DOCKER_RECONFIGURE=1` to let the upstream generator modify Docker's configuration and restart the daemon. Review the pinned release and follow upstream security updates.
   
   ```bash
   ./deploy/mailcow/bootstrap.sh mail.example.net /opt/mailcow-dockerized
   cd /opt/mailcow-dockerized
   docker compose pull
   docker compose up -d
   ```
4. Visit Mailcow over HTTPS. Change its default administrator password and enroll MFA. Under the Mailcow administrator API configuration, create a read-write API key and restrict it to the source IP the agent uses to reach Mailcow. Restrict the API path at the firewall or proxy where applicable and preserve the source IP for Mailcow's allowlist. Keep the API key in the agent's service environment only.
5. Put the following settings in the agent environment (for the systemd unit, `/etc/hostkit/agent.env`). Restart the agent after editing it. The agent requires HTTPS with a certificate trusted by its system.

   ```dotenv
   MAILCOW_URL=https://mail.example.net
   MAILCOW_API_KEY=<read-write-key>
   HOSTKIT_MAIL_HOST=mail.example.net
   ```

   Set `HOSTKIT_MAIL_HOST` to the same value on the HostKit API. Keep `AGENT_SHARED_TOKEN` and `AGENT_SIGNING_KEY` configured as usual. For assigned agents, point each mail-serving agent at the shared Mailcow service. The periodic readiness check runs from the default agent every minute. The Admin Dashboard and `GET /api/admin/mailcow/status` show the Mailcow API version, container failures and TCP reachability on 25, 587 and 993. `GET /healthz/mail` returns 503 for pending, stale or unhealthy checks. Verify production delivery with an external send/receive test.

## Enable a tenant and configure DNS

1. Enable the tenant's `mailcow` feature. The enabled integer feature limits `mailcow_mailboxes`, `mailcow_aliases`, `mailcow_quota_mb` and `mailcow_mailbox_quota_mb` default to 10, 50, 1024 MiB and 256 MiB respectively. Mailbox allocation is capped by the per-mailbox limit and remaining domain quota. Mailcow enforces domain and mailbox quota independently. In the mailbox list, **Check usage** fetches the current reported size.
2. Add the exact email domain, such as `example.com`, to **Sites & Domains** and complete its [TXT ownership check](WEBSITES.md#verify-ownership-and-check-dns). Alternatively an administrator can approve the website claim or explicitly provision a mail domain for an existing tenant using `POST /api/admin/mailcow/domains/override?tenant_id=<id>`. An override is audited. Add the domain in **Mail Domains**. It becomes active after the agent confirms Mailcow created it.
3. Open **DNS records** for an active domain. The page shows MX, SPF, Mailcow DKIM, DMARC and autoconfig/autodiscover CNAMEs. The first check generates a 2048-bit DKIM key if Mailcow has none. Use the copy buttons in manual mode. For Cloudflare, choose the exact authoritative zone named after the mail domain and use a zone-scoped token with Zone DNS Edit and permission to read the zone for name lookup (Zone Read). Set `HOSTKIT_CLOUDFLARE_TOKEN` on the API for the operator token or supply a customer token, which is encrypted under `HOSTKIT_SECRET_KEY`. Save DNS settings to rotate the customer token or switch modes. An empty Cloudflare token field uses the operator token. Use [Cloudflare's token instructions](https://developers.cloudflare.com/fundamentals/api/get-started/create-token/).
4. Click **Publish records** in Cloudflare mode. HostKit marks its records with `managed-by:hostkit`. An existing matching record can satisfy verification. Resolve conflicting unmanaged records at the provider before retrying. The MX target and client discovery records must be DNS-only. Configure certificates and virtual hosts to serve the discovery hostnames. Check the MX priority as well as its target in manual mode. Use one TXT RR for DKIM even if your DNS provider requires it to be split into multiple quoted strings.
5. Click **Check DNS** after propagation. HostKit compares configured public resolvers against the expected values. See the [resolver configuration](WEBSITES.md#verify-ownership-and-check-dns). TTLs and resolver caches can delay a successful check.

Optional settings go on the HostKit API. `HOSTKIT_MAIL_SPF` replaces the default `v=spf1 mx a:<mailhost> -all`. DMARC defaults to `p=quarantine`. Set `HOSTKIT_MAIL_DMARC_RUA` and `HOSTKIT_MAIL_TLS_RPT_RUA` to bare reporting email addresses. Set `HOSTKIT_MAIL_MTA_STS_ID` only after publishing the HTTPS policy at `https://mta-sts.<domain>/.well-known/mta-sts.txt` for each participating domain. The policy host, certificate and contents are operator-managed. If the report address is in another domain, configure the receiving domain's external reporting authorization where required.

## Operations and upgrades

- Complete domain ownership verification before a DNS settings or email cutover. Managed publishing requires a current verified website claim or an explicit admin override. Transfer mail data and remove tenant reservations before transferring a domain to another tenant.
- Before upgrading an older installation, pause the worker and reconcile panel domains and mailboxes with Mailcow. Apply the matching SQLite or PostgreSQL migration, correct ownership and quotas, and resolve or discard pending legacy mail jobs during the maintenance window. Active flags from the previous release require operator reconciliation. A failed new domain stays pending and can be retried by submitting the same hostname. Resolve a Mailcow domain-name collision in Mailcow before retrying. For an abandoned pending entry, an operator should inspect the job and Mailcow before clearing the reservation.
- Alias sync uses the IDs acknowledged by Mailcow on creation. Existing aliases require operator review. To bring one under management, remove it in Mailcow during a maintenance window and reapply the forwarding rule through HostKit. If a confirmation is lost after Mailcow writes an alias, sync treats the alias as foreign and reports a conflict. Remove mailboxes before deleting their domain. HostKit blocks domain deletion while unmanaged forwarding aliases are present. Published DNS records remain until they are removed at the DNS provider.
- Configure [Tenant backups](BACKUP.md) for per-domain Maildirs and mailbox import. Keep separate Mailcow configuration and encryption-key backups and test restoration with a representative mailbox. The [Mailcow backup guide](https://docs.mailcow.email/backup_restore/b_n_r-backup/) covers service recovery.
