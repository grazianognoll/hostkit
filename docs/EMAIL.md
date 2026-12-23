# Email hosting

Set `HOSTKIT_MAIL_BACKEND=mailcow` (the default) or `HOSTKIT_MAIL_BACKEND=docker-mailserver` on the API, agent and doctor. Use the same `HOSTKIT_MAIL_HOST` for the API and agent. Both backends support mailbox and forwarding management, DKIM, and manual or Cloudflare DNS. Mailcow supplies webmail and an HTTPS management API. Docker Mailserver (DMS) supplies Postfix, Dovecot and Rspamd. HostKit manages DMS on the same Linux host as its privileged agent.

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

## Install Docker Mailserver

1. Use a Debian or Ubuntu host with Docker Engine and Compose v2. Run the DMS Compose project on the same host and Docker daemon as the default agent. Assign mail tenants to that agent, or to agents with access to the same local daemon and trusted config and data mounts. Set the mail hostname A record, optional AAAA record and matching PTR. Keep those records DNS-only. Confirm inbound and outbound TCP 25 and allow inbound TCP 587 and 993. For optional TCP 465 and ManageSieve on 4190, include `-f deploy/docker-mailserver/compose.optional-ports.yml` after the base file in each Compose command. Run only one mail stack on those ports.
2. Set these values in the Compose environment file and set the first two on the API and doctor. Set the backend, hostname, container name and exact config and data bind paths in `/etc/hostkit/agent.env` for the systemd agent. Keep that file root-owned and mode `0600`.

   ```dotenv
   HOSTKIT_MAIL_BACKEND=docker-mailserver
   HOSTKIT_MAIL_HOST=mail.example.net
   HOSTKIT_DMS_POSTMASTER=postmaster@example.net
   HOSTKIT_DMS_CONTAINER=hostkit-dms
   HOSTKIT_DMS_CONFIG=/srv/hostkit-dms/config
   HOSTKIT_DMS_DATA=/srv/hostkit-dms/mail
   HOSTKIT_DMS_SSL_TYPE=manual
   ```

3. Create the bind mount directories before starting Compose. Keep their parents and the configuration directory root-controlled and unwritable by tenants. Use root-owned `/srv/hostkit-dms/tls` and `/srv/hostkit-dms/letsencrypt` directories with mode `0700`. For manual TLS, install `fullchain.pem` and the mode-`0600` `privkey.pem` in the TLS directory, or set `HOSTKIT_DMS_TLS` to the dedicated directory holding them. Supply a certificate valid for the mail hostname and restart DMS after replacing the files. For Traefik ACME, set `HOSTKIT_DMS_SSL_TYPE=letsencrypt` and `HOSTKIT_DMS_LETSENCRYPT` to a dedicated writable directory containing a private `acme.json` entry for the mail hostname. DMS extracts and renews its local copy under `live/`. Use mail-specific ACME storage or a filtered copy in that directory to avoid exposing unrelated certificate keys. A Certbot directory with the standard `live/` and `archive/` layout also works in letsencrypt mode. [DMS TLS documentation](https://docker-mailserver.github.io/docker-mailserver/latest/config/security/ssl/)
4. Build the compose image from the pinned [DMS 17.0.0 release](https://github.com/docker-mailserver/docker-mailserver/releases/tag/v17.0.0). The HostKit build limits submission to the authenticated mailbox address, prevents authentication as a forwarding alias, matches quota rows by exact address, and uses exact domains for DKIM signing. The agent checks the build label and bind mounts before changes. Start with an operator-owned bootstrap mailbox in a domain reserved for the operator, outside tenant provisioning. DMS requires at least one mailbox at startup. Generate its hash interactively, then use a private editor to add one line of the form `postmaster@example.net|{BLF-CRYPT}<hash>` to `postfix-accounts.cf` in the config directory. Preserve the scheme prefix returned by `doveadm` and set the file mode to `0600`.

   ```bash
   docker compose --env-file /etc/hostkit/dms.env -f deploy/docker-mailserver/compose.yml build
   docker compose --env-file /etc/hostkit/dms.env -f deploy/docker-mailserver/compose.yml run --rm --no-deps --entrypoint doveadm mailserver pw -s BLF-CRYPT
   # Add the bootstrap mailbox hash before starting:
   docker compose --env-file /etc/hostkit/dms.env -f deploy/docker-mailserver/compose.yml up -d --no-build
   ```

5. Restart the API and HostKit agent after configuring them. Check `/healthz/mail`, `/readyz` and `hostkit-doctor`. Verify submission, IMAP and external delivery. The DMS probe checks the running container, expected binds, setup CLI, Postfix and Dovecot supervisor status, and TCP 25/587/993. This deployment uses the native Linux agent. The root development Compose agent needs the same absolute DMS binds mounted into it to use the driver.

## Enable a tenant and configure DNS

1. Enable the tenant's `mailcow` feature. The enabled integer feature limits `mailcow_mailboxes`, `mailcow_aliases`, `mailcow_quota_mb` and `mailcow_mailbox_quota_mb` default to 10, 50, 1024 MiB and 256 MiB respectively. Mailbox allocation is capped by the per-mailbox limit and remaining domain quota. Mailcow enforces domain and mailbox quota independently. DMS enforces mailbox quotas in Dovecot. HostKit caps the sum of mailbox allocations at the domain limit and manages domain mailbox and alias limits in the panel. In the mailbox list, **Check usage** fetches the current reported size.
2. Add the exact email domain, such as `example.com`, to **Sites & Domains** and complete its [TXT ownership check](WEBSITES.md#verify-ownership-and-check-dns). Complete a successful check within 24 hours of adding the domain in **Mail Domains**. Administrators can provision for a tenant via `POST /api/admin/mailcow/domains/override?tenant_id=<id>`, with the same DNS proof requirement and audit attribution. It becomes active after the agent confirms the backend reservation.
3. Open **DNS records** for an active domain. The page shows MX, SPF, DKIM, DMARC and autoconfig/autodiscover CNAMEs. The first check generates a 2048-bit DKIM key if the selected backend has none. DMS uses the `mail` selector and Rspamd’s generated public key. Use the copy buttons in manual mode. For Cloudflare, choose the exact authoritative zone named after the mail domain and use a zone-scoped token with Zone DNS Edit and permission to read the zone for name lookup (Zone Read). Set `HOSTKIT_CLOUDFLARE_TOKEN` on the API for the operator token or supply a customer token, which is encrypted under `HOSTKIT_SECRET_KEY`. Save DNS settings to rotate the customer token or switch modes. An empty Cloudflare token field uses the operator token. Use [Cloudflare's token instructions](https://developers.cloudflare.com/fundamentals/api/get-started/create-token/).
4. Click **Publish records** in Cloudflare mode. HostKit marks its records with `managed-by:hostkit`. An existing matching record can satisfy verification. Resolve conflicting unmanaged records at the provider before retrying. The MX target and client discovery records must be DNS-only. Configure certificates and virtual hosts to serve the discovery hostnames. Check the MX priority as well as its target in manual mode. Use one TXT RR for DKIM even if your DNS provider requires it to be split into multiple quoted strings.
5. Click **Check DNS** after propagation. HostKit compares configured public resolvers against the expected values. See the [resolver configuration](WEBSITES.md#verify-ownership-and-check-dns). TTLs and resolver caches can delay a successful check.

Optional settings go on the HostKit API. `HOSTKIT_MAIL_SPF` replaces the default `v=spf1 mx a:<mailhost> -all`. DMARC defaults to `p=quarantine`. Set `HOSTKIT_MAIL_DMARC_RUA` and `HOSTKIT_MAIL_TLS_RPT_RUA` to bare reporting email addresses. Set `HOSTKIT_MAIL_MTA_STS_ID` only after publishing the HTTPS policy at `https://mta-sts.<domain>/.well-known/mta-sts.txt` for each participating domain. The policy host, certificate and contents are operator-managed. If the report address is in another domain, configure the receiving domain's external reporting authorization where required.

## Operations and upgrades

- Complete domain ownership verification before a DNS settings or email cutover. Mail control-plane operations require an active verified website claim. Restoring an expired proof restores access after verification. Transfer mail data and remove tenant reservations before transferring a domain to another tenant.
- Before upgrading, pause the worker and reconcile panel domains and mailboxes with Mailcow. Compare each Mailcow domain description with `HostKit tenant <system_id> domain <domain_id>`. For a legacy description or an existing Mailcow domain, an operator must verify the reservation and inventory before applying the exact marker in Mailcow. Retry pending mail jobs with current reservations. For mailbox rows predating the confirmation migration, remove the mailboxes explicitly before ordinary domain deletion or use the audited force operation after reconciliation.
- Ordinary domain deletion inventories live mailboxes, aliases, and alias domains before deleting anything. It removes only confirmed HostKit mailboxes and refuses domains with unmanaged resources. Review and back up the live inventory before choosing `DELETE /api/admin/mailcow/domains?domain_id=<id>&force=true`. This audited admin action permits removal of unmanaged resources under the exact ownership marker. Mailcow may refuse removal of additional resources that its mailbox API does not list. If deletion stops partway, review the job and remaining inventory before retrying. Coordinate any external Mailcow changes separately while deletion runs. [Mailcow domain deletion implementation](https://github.com/mailcow/mailcow-dockerized/blob/master/data/web/inc/functions.mailbox.inc.php#L5350-L5404)
- Alias sync uses the IDs acknowledged by Mailcow on creation. Existing aliases require operator review. To bring one under management, remove it in Mailcow during a maintenance window and reapply the forwarding rule through HostKit. If a confirmation is lost after Mailcow writes an alias, sync treats the alias as foreign and reports a conflict. Published DNS records remain until they are removed at the DNS provider.
- Configure [Tenant backups](BACKUP.md) for per-domain Maildirs and mailbox import. Keep separate Mailcow configuration and encryption-key backups and test restoration with a representative mailbox. The [Mailcow backup guide](https://docs.mailcow.email/backup_restore/b_n_r-backup/) covers service recovery.


## Operate Docker Mailserver

- DMS learns served domains from accounts and alias sources. HostKit can reserve an empty domain before it accepts SMTP recipients. Mailbox passwords use BLF-CRYPT and are limited to 72 bytes. The agent writes account hashes and managed alias entries atomically to the watched DMS files, calls `setup quota set|del` for mailbox quotas and generates public DKIM records through `setup config dkim`. The DMS change detector takes a few seconds to apply updates. Display names are stored in HostKit.
- Domain ownership and managed mailbox and alias markers are recorded in private `.hostkit-domain-*.json` files in the DMS config volume. This state includes password hashes and a write journal. Back it up privately along with the rest of the DMS config, especially DKIM keys. Keep a single owner for this config. Pause HostKit workers before making operator changes to the watched files. Account or alias contents edited outside HostKit cause the affected action to fail closed. DMS force deletion also requires ownership and leaves unmanaged entries alone.
- Suspension disables mailbox authentication, kicks IMAP sessions and stops managed forwarding. Existing mailbox data and inbound delivery to managed mailboxes are retained. Resumption restores configured mailbox and alias states. Mailbox deletion removes authentication, delivery registration and quota, and retains its Maildir. Archive or remove the retained data in a maintenance window before reusing the address or reassigning the domain. HostKit blocks provisioning on a retained data path.
- With `HOSTKIT_DMS_DATA` on the agent, HostKit backs up only the managed `<domain>/<local>` Maildirs. Set `BACKUP_MAIL_IMPORT_ROOT` on both the agent and Compose project for live imports. See [Tenant backups](BACKUP.md). Back up the DMS state volume separately if you need to recover queues.
- A provider switch is a planned migration. Pause workers and back up control-plane and mail data. Export or transfer messages with an IMAP migration tool or a compatible Maildir import, provision fresh HostKit-owned target accounts and aliases, and plan password resets where necessary. Existing Mailcow markers, alias IDs and credentials are provider-specific. Start with an empty target and reconcile or recreate the panel reservations during the cutover. Test with a separate domain first, lower DNS TTLs ahead of the cutover, and update MX and DKIM to the target values. Keep the source available for rollback until deliveries and representative mailbox restores have been verified.
- Run the local container test with `cd agent && HOSTKIT_DMS_LIVE_TEST=1 go test -v ./internal/actions -run '^TestDMSLive$' -count=1`. It uses temporary bind mounts, a test TLS certificate, and randomly assigned loopback ports.

## Webmail

Mailcow deployments use the bundled SOGo service at `https://${HOSTKIT_MAIL_HOST}/SOGo`. Keep SOGo and its HTTPS endpoint enabled in Mailcow.

Docker Mailserver deployments can opt into Roundcube. The upstream `roundcube/roundcubemail` Apache image is pinned by version and manifest digest and provides native Linux amd64 and arm64 builds. Roundcube supports IMAP, SMTP and local SQLite, so this deployment runs without a second database service. [Roundcube Docker image](https://hub.docker.com/r/roundcube/roundcubemail)

1. Choose an operator-owned DNS hostname such as `webmail.example.net`, distinct from the mail and panel names and outside customer control. Check for existing site routes and DNS entries before enabling it. Point a DNS-only A record and any working AAAA record to HostKit's Traefik. Allow public TCP 80/443 for the web entry points and HTTP ACME challenge. Use a trusted certificate for `HOSTKIT_MAIL_HOST` on DMS, with a full chain and a matching DNS SAN.
2. Generate `HOSTKIT_WEBMAIL_SSO_SECRET` with `openssl rand -hex 32`. Set `HOSTKIT_WEBMAIL_HOST=webmail.example.net` and the same SSO secret in the DMS Compose environment file, the panel's Compose environment, and the API environment. Set `HOSTKIT_PANEL_HOST` in the Compose environment as well when the panel has a public hostname. Roundcube redeems tokens at `https://${HOSTKIT_PANEL_HOST}/api/internal/webmail/sso/redeem` unless `HOSTKIT_WEBMAIL_REDEEM_URL` is set. Use lowercase DNS names without schemes, paths, or port overrides. Start or update the HostKit panel project first so its Traefik creates `hostkit-webmail-ingress`.
3. Add the webmail overlay to the **existing DMS Compose project**, using its existing environment file and project name. Keep any optional mail-port overlay you already use. The command below uses the project name `hostkit-mail`. The overlay writes a Dovecot master account used only by Roundcube SSO and starts the Roundcube container with the redeem URL.

   ```sh
   docker compose --env-file /etc/hostkit/dms.env -p hostkit-mail \
     -f deploy/docker-mailserver/compose.yml \
     -f deploy/docker-mailserver/compose.webmail.yml --profile webmail up -d --wait
   ```

4. Restart the API and agent with the updated environment, then run `hostkit-doctor`. It checks the Roundcube container, the DMS master account, the SSO secret, and the public TLS certificate. Open **Open Webmail** on a mailbox. For Docker Mailserver this signs the customer into Roundcube without asking for the mailbox password. Test reading and sending mail with a disposable mailbox. For Mailcow, check SOGo's HTTP and container status on the Mailcow host and confirm the fallback login page opens.
5. To disable Roundcube, stop and remove only the `webmail` service with the same project and overlay arguments, then clear `HOSTKIT_WEBMAIL_HOST` and `HOSTKIT_WEBMAIL_SSO_SECRET` on the API, agent, and doctor. Keep the state volumes if you plan to re-enable it.

### One-click sign-in

On **Mailboxes**, **Open Webmail** asks the API for a launch. The API checks that the mailbox belongs to the caller's tenant, that the mail domain is active, and that website ownership is still verified. Administrators use the same tenant-scoped mail APIs, including impersonation. A customer cannot launch another tenant's mailbox.

For Docker Mailserver, HostKit issues a cryptographically signed token that expires after 60 seconds and can be redeemed once. The panel opens Roundcube in a new tab and POSTs the token to `/hostkit-sso.php`. Roundcube then redeems the token with the panel over HTTPS using the `X-HostKit-Webmail-SSO` header and `HOSTKIT_WEBMAIL_SSO_SECRET`. The redeem response contains only the mailbox address. Roundcube signs in with a Dovecot master account whose password is derived from the SSO secret. Mailbox passwords are never stored for SSO, never placed in URLs or query strings, and never written to the audit log. The audit entry records the mailbox ID and whether SSO was used.

If the SSO secret is missing, HostKit falls back to the Roundcube login page with the mailbox address prefilled. Direct Roundcube sign-in with the mailbox password still works.

Mailcow's supported API can issue a short-lived SSO token for a **domain administrator**, not for a mailbox. Mailbox SOGo login from the Mailcow UI uses an internal session and `sogo-auth.php`, which HostKit does not call. SOGo also does not accept a username in the login URL. **Open Webmail** therefore opens `https://${HOSTKIT_MAIL_HOST}/SOGo` and shows the mailbox address so the customer can sign in with that address and the mailbox password. Do not put mailbox passwords in panel links.

`POST /api/me/mailcow/webmail`, `POST /api/v1/mailboxes/{id}/webmail`, the matching MCP tool, and `hostkit mail webmail MAILBOX` use the same ownership checks. API keys need `mail:write`. Treat a returned SSO token as a one-time credential.

### Roundcube runtime

Roundcube publishes no host ports. Traefik terminates HTTPS, redirects HTTP, applies browser security headers and limits requests per source IP to an average of 20 per second with a burst of 60. The limit is shared by users behind the same source address. With an upstream proxy, check Traefik's trusted forwarded-header and rate-limit source settings before exposing the service. The HTML interface uses inline scripts and styles, which the CSP permits. Roundcube sets Secure, HttpOnly, SameSite=Lax session cookies. The installer is disabled. PHP caps each upload and the entire POST body at 10 MiB, so usable attachment size is lower. DMS message size limits still apply. Roundcube reaches DMS by its certificate hostname on a private bridge, over IMAPS on 993 and required STARTTLS submission on 587. Both connections verify the server certificate. HostKit links contain no mailbox credentials. Keep the Roundcube image current with reviewed upstream security releases.

### Troubleshooting webmail SSO

- **Open Webmail asks for a password.** Confirm `HOSTKIT_WEBMAIL_SSO_SECRET` is identical on the API and the Roundcube container, then recreate the webmail profile so `dovecot-masters.cf` contains `hostkit-webmail`. `hostkit-doctor` reports the master account and secret checks.
- **The new tab shows an invalid or expired sign-in.** Tokens last 60 seconds and work once. Return to the panel and click **Open Webmail** again. A reused or copied token is rejected.
- **Roundcube cannot redeem the token.** The Roundcube container must reach the panel HTTPS redeem URL. Set `HOSTKIT_PANEL_HOST` or `HOSTKIT_WEBMAIL_REDEEM_URL`, and confirm DNS and the certificate from inside the container network.
- **SSO succeeds but sending fails.** Master-account login uses `mailbox*hostkit-webmail`. Confirm DMS loaded `dovecot-masters.cf` and that submission on 587 still requires STARTTLS.
- **Mailcow still asks for a password.** That is expected. Use the mailbox address shown in the panel and the mailbox password.

Back up the `webmail-db` and `webmail-keys` Compose volumes together using protected operator storage. Stop Roundcube before taking a filesystem-level copy of SQLite and preserve ownership and modes on restore. First startup generates the session encryption key in `webmail-keys`. Restrict access to the backups because they contain private account metadata and session material. Continue to back up DMS Maildirs, configuration and state separately.

Per-customer aliases such as `webmail.customer.example` are future work. They require a verified hostname, a certificate and routing lifecycle, and safe creation and removal of a HostKit-managed Cloudflare CNAME.

## Panel customer notifications

Use a dedicated system mailbox on either supported mail stack and configure its SMTP submission host in the panel API. Publish SPF, DKIM, and DMARC for that sender domain and verify delivery with an external test inbox. [System mailbox and SMTP setup](NOTIFICATIONS.md)
