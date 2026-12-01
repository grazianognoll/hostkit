# Install HostKit on Debian or Ubuntu

Use a dedicated, updated Linux host with systemd, Docker Engine and Docker Compose v2.24.4 or later. The production overlay runs the panel API, Next.js, Traefik, control PostgreSQL 16, customer PostgreSQL 16 and MySQL 8.4 in Compose. Build and install the privileged agent from the same HostKit revision as a root systemd service. The source-mounted default Compose configuration is for development. Its container agent provisions test directories without adding host accounts, setting kernel quotas or configuring sshd.

## 1. Prepare the host

Install OpenSSH server, shadow account utilities, util-linux, procps, CA certificates, OpenSSL, and Docker Engine with the Compose plugin. Synchronize the host clock so signed agent requests and TOTP codes stay within their validity windows. Install Go 1.25 or later for the agent build, or build the Linux binary for the host architecture on a trusted build machine. Install the **Oracle MySQL 8.4** `mysql` and `mysqldump` clients, plus the PostgreSQL 16 versions of `pg_dump`, `pg_restore` and `psql`. Distribution-default MySQL clients may have different TLS options. For backups install the pinned restic release, verify its published checksum and install it at `/usr/local/bin/restic`. See [Backup tools and repository setup](BACKUP.md).

Put `/srv/clients` on a filesystem intended for tenant data and keep its ancestors root-owned and non-writable by tenants. For XFS, install `xfsprogs` and add `prjquota` to that filesystem's mount options in `/etc/fstab`. For ext4, install `quota` and `e2fsprogs`, enable `usrquota` and turn on quota enforcement. Using project quotas on ext4 additionally requires supported filesystem features, the `prjquota` option and compatible quota tools. Set `HOSTKIT_QUOTA_BACKEND=xfs` or `ext4` and `HOSTKIT_QUOTA_MOUNT` to the actual mountpoint in the agent environment. Doctor and the panel API’s `/readyz` require an enforced quota backend. To run a disposable development stack in measurement-only mode, set `HOSTKIT_ALLOW_UNQUOTAED=1` in the agent environment. That mode leaves SFTP writes unbounded by HostKit. See [Tenant filesystem and quota setup](ISOLATION.md#disk-quota-setup).

Create the SFTP group and install the shipped policy.

```sh
sudo groupadd --force --system -- hostkit-sftp
sudo install -d -m 0700 /etc/ssh/hostkit-tenants
sudo install -m 0644 deploy/sshd/hostkit-sftp.conf /etc/ssh/hostkit-sftp.conf
```

With `UsePAM yes` in the global section of `sshd_config`, include the per-tenant drop-ins first, followed by the group fallback, before other matching `Match` blocks. Keep the SFTP policy includes at the end of the global configuration.

```text
Include /etc/ssh/hostkit-tenants/*.conf
Include /etc/ssh/hostkit-sftp.conf
```

Validate with `sudo /usr/sbin/sshd -t`, then reload `ssh.service`. Check key-based SFTP, password controls, shell rejection and quota enforcement using a disposable account before onboarding customers. [OpenSSH configuration and account setup](ISOLATION.md)

## 2. Configure the panel and start databases

From the checkout run `scripts/gen-env.sh`. It creates a new mode-0600 `.env` with independent random values and refuses to replace an existing file. Configure these values.

- `HOSTKIT_PANEL_HOST` to the panel DNS hostname and `HOSTKIT_ACME_EMAIL` to an operator address. Point the panel's public A and any AAAA records to Traefik. Set `HOSTKIT_PUBLIC_IPS` to the public site addresses and configure `HOSTKIT_DNS_RESOLVERS` as needed.
- `TRUSTED_PROXY_CIDRS=172.31.252.2/32` for the shipped Traefik ingress. When changing ingress, list the actual trusted proxy addresses or narrow CIDRs. Keep client-supplied forwarding headers out of the trusted portion of the chain.
- `HOSTKIT_CLOUDFLARE_TOKEN` if using managed mail DNS. Restrict it to DNS editing and zone read access for the managed zones. Set `HOSTKIT_DNS_HEALTH_ZONE` to a zone to verify access to that zone. Use manual DNS instructions with other authoritative providers.
- `HOSTKIT_MAIL_HOST` on both services for email. Set `HOSTKIT_MAIL_BACKEND` consistently and install the selected mail stack separately. For Mailcow, put `MAILCOW_URL` and `MAILCOW_API_KEY` in the agent environment only. [Mail installation and DNS](EMAIL.md)
- `HOSTKIT_BACKUPS_ENABLED=1` when you have configured at least one supported target in the agent environment. Plan backups land in local or S3-compatible restic repositories. Keep off-host copies and review [restore permissions and key escrow](BACKUP.md).

The overlay uses `172.30.0.0/24` for database infrastructure, `172.30.128.0/17` for site database bridges, `172.31.250.0/24`, `172.31.251.0/24`, and `172.31.252.0/24`. Check them against Docker, LAN and VPN networks before boot. If you change subnets, update the service endpoints, MySQL source and tenant host patterns, PostgreSQL HBA, agent bind address, and proxy allowlist together. The database services have no published ports. The agent connects from the host to the two dedicated customer database addresses on the Docker bridges.

```sh
sudo install -d -m 0700 /etc/hostkit
sudo deploy/agent-tls/gen.sh /etc/hostkit/tls
sudo chown 65532:65532 /etc/hostkit/tls/agent/client.key
sudo chown 999:999 /etc/hostkit/tls/database/mysql.key /etc/hostkit/tls/database/postgres.key
export HOSTKIT_TLS_DIR=/etc/hostkit/tls
export COMPOSE_FILE=docker-compose.yml:docker-compose.prod.yml
docker network create hostkit-edge  # once per host
docker compose up -d --wait postgres mysql customer-postgres
docker compose build backend frontend
docker compose run --rm backend hostkit-migrate --migrations migrations-pg
```

Put `HOSTKIT_TLS_DIR=/etc/hostkit/tls` in `.env` for future Compose runs. The generator creates separate private CAs for agent transport and database servers, with leaf certificates valid for one year. Keep the CA private keys offline after generation and record the leaf expiry dates. The UID/GID values above match the shipped image users. If using different images or user namespace remapping, set leaf key ownership for the effective users. For other endpoints, issue certificates whose SANs cover the configured DNS names or IPs. Deploy new certificates before expiry and restart both agent transport peers or the affected DB service.

## 3. Install and start the host agent

```sh
go build -trimpath -o /tmp/hostkit-agent ./agent/cmd/agent
sudo install -o root -g root -m 0755 /tmp/hostkit-agent /usr/local/sbin/hostkit-agent
sudo install -o root -g root -m 0644 deploy/hostkit-agent.service /etc/systemd/system/
sudo install -d -m 0700 /etc/hostkit
sudoedit /etc/hostkit/agent.env
sudo chmod 0600 /etc/hostkit/agent.env
```

Set these host-side values and copy the corresponding secrets from the panel secret store. The control bridge must exist before the agent can bind.

```dotenv
AGENT_ADDR=172.31.251.1:8081
CLIENTS_ROOT=/srv/clients
AGENT_SHARED_TOKEN=<same value as panel>
AGENT_SIGNING_KEY=<same value as panel>
MYSQL_HOST=172.31.250.3
MYSQL_PORT=3306
HOSTKIT_MYSQL_ADMIN_USER=hostkit_agent
HOSTKIT_MYSQL_ADMIN_PASSWORD=<same value as .env>
HOSTKIT_CUSTOMER_PG_HOST=172.30.0.3
HOSTKIT_CUSTOMER_PG_PASSWORD=<same value as .env>
```

The fresh MySQL initialization creates the agent account for the host bridge gateway. An existing MySQL volume requires a controlled account migration before switching to the host agent. The systemd unit defaults to the generated server certificate and CAs in `/etc/hostkit/tls`. To use a custom directory, set `AGENT_TLS_CERT`, `AGENT_TLS_KEY`, `AGENT_TLS_CA`, `HOSTKIT_MYSQL_ADMIN_CA`, and `HOSTKIT_CUSTOMER_PG_CA` in the service environment. The backend uses its client certificate over TLS 1.3 and verifies the agent IP SAN. Both processes continue to require the shared token and signed requests. The backend also verifies signed responses. [Managed database credentials and migration](DATABASES.md)

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now hostkit-agent.service
sudo journalctl -u hostkit-agent.service -n 30
docker compose run --rm backend hostkit-doctor
```

Doctor uses the running environment. It checks the database and migration head, mutual TLS and signed agent access, verified customer database connections, Docker and Compose, backup tools, quota configuration, and configured Cloudflare and mail services. On native installs export the API environment and use `make doctor` from the checkout. Any FAIL returns a nonzero exit status. Optional disabled services and explicitly enabled measurement-only quota can produce warnings.

## 4. Seed the first administrator and start HTTPS

Seed once, with the password in the environment. The seed command updates the password if run again for an existing administrator.

```sh
export HOSTKIT_ADMIN_PASSWORD="$(sed -n 's/^HOSTKIT_ADMIN_PASSWORD=//p' .env)"
docker compose run --rm -e HOSTKIT_ADMIN_PASSWORD backend hostkit-seed --username admin --password-env HOSTKIT_ADMIN_PASSWORD
unset HOSTKIT_ADMIN_PASSWORD
docker compose up -d --wait backend frontend traefik docker-api
```

Open `https://<panel-host>`, sign in as `admin`, enroll a TOTP authenticator, then sign in again with a current code. Generate recovery codes and put them in protected operator storage. The overlay forces secure cookies and MFA and sets WebAuthn's origin and relying-party ID to match the configured hostname. Traefik routes `/api/*` and the frontend at the same HTTPS origin.

Allow incoming TCP 80 and 443 for Traefik and 22 for SFTP, scoped where customers and administrators permit. The selected mail backend uses its separate documented ports and firewall. Keep API, agent, Docker socket proxy, metrics and DB ports off public interfaces. Restrict traffic from the shared tenant Docker bridge to management listeners with host firewall rules, and apply forwarded-traffic controls for any intentionally published database port. Verify those restrictions from a tenant network. [Website edge and firewall considerations](WEBSITES.md)

For Prometheus, put the scrapers on management networks, use `METRICS_TOKEN` for backend and agent, and set the listener addresses to ones the scrapers can reach. Set `BACKEND_METRICS_ADDR` for the Compose API on an interface reachable from the private scraper network. Set `METRICS_ADDR` in `agent.env` to loopback or an operator-only address and firewall it. Use the shipped scrape and alert examples, adjusting targets and secret paths. [Metrics and alerting](OPERATIONS.md)

Escrow `HOSTKIT_SECRET_KEY`, the panel database and the per-tenant restic passwords. The production API image ships `hostkit-backup-key`. To export a password while keeping the control database private, mount a protected, operator-owned directory into a one-off container.

```sh
docker compose run --rm --user "$(id -u):$(id -g)" \
  -v /secure/escrow:/escrow backend hostkit-backup-key -tenant 123 -out /escrow/tenant-123.restic-password
```

Preserve the agent's root-controlled tenant state, service environments, and Traefik's ACME volume. Test recovery from independent copies before accepting customer data. [Disaster recovery and key export](BACKUP.md#key-escrow-and-panel-disaster-recovery)

## Fresh-install smoke on macOS

Docker Desktop's virtiofs host bind mounts can return `EIO` when restic reads the tenant filesystem. Run `scripts/smoke-dind.sh` from the checkout to run the CI fresh-install flow in a disposable privileged `docker:dind` container. The script streams the checkout into the container, generates fresh secrets, and runs Compose, doctor and `scripts/smoke.py` against its inner Docker daemon. Tenant files and restic repositories stay on the Linux side. The script removes its containers and volumes on exit. It requires a running Docker daemon with privileged containers enabled.
