# Install HostKit on Debian or Ubuntu

## One-line install and first-run wizard

The fastest path on a fresh Ubuntu or Debian server, including Raspberry Pi `arm64`, is:

```sh
curl -fsSL https://raw.githubusercontent.com/grazianognoll/hostkit/main/scripts/install.sh | sudo bash
```

Optional flags and environment variables:

| Flag / variable | Purpose |
| --- | --- |
| `--domain` / `HOSTKIT_DOMAIN` | Public panel hostname. Enables HTTPS with Let's Encrypt. |
| `--email` / `HOSTKIT_ACME_EMAIL` | ACME and operator contact address. |
| `--profile pi` / `HOSTKIT_PROFILE=pi` | Force the low-memory Raspberry Pi profile. The installer selects it automatically on low-RAM ARM boards. |
| `--yes` / `HOSTKIT_NONINTERACTIVE=1` | Unattended install. |
| `--dry-run` | Check OS, architecture, and profile without changing the host. |
| `--dir` / `HOSTKIT_INSTALL_DIR` | Install location. Default `/opt/hostkit`. |
| `--ref` / `HOSTKIT_REF` | Git branch, tag, or commit to install. Default `main`. Prefer a release tag or commit for production. |

The script installs Docker Engine and the Compose plugin when they are missing, verifies the Docker apt GPG key fingerprint `9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88` before trusting it, enables memory cgroups on Raspberry Pi when needed, checks loop-device support, generates `.env` secrets with mode `0600`, creates internal TLS certificates, starts the standalone stack, and runs `hostkit-doctor`. It then prints the first-run setup URL and the one-time setup token on separate lines.

Download a pinned release and verify it before running the installer. After `v1.0.0` is tagged, use that tag and the SHA-256 published in the GitHub release notes. See [RELEASE.md](RELEASE.md).

```sh
curl -fsSLO https://github.com/grazianognoll/hostkit/archive/refs/tags/vX.Y.Z.tar.gz
# Compare the archive checksum with the published release SHA-256, then:
tar -tzf vX.Y.Z.tar.gz >/dev/null
# GitHub tag archives unpack to hostkit-X.Y.Z/ (the leading v is omitted).
sudo HOSTKIT_REF=vX.Y.Z bash hostkit-X.Y.Z/scripts/install.sh --yes --domain panel.example.com --email ops@example.com
```

Open `/setup` and paste the one-time token from the installer banner. Do not put the token in the query string. The setup page also accepts `/setup#token=...` once, then strips the fragment. The token is compared in constant time, rate-limited, and permanently disabled when setup finishes. If an administrator already exists, or `HOSTKIT_ADMIN_PASSWORD` seeded one, HostKit skips the wizard.

The wizard starts with mandatory administrator 2FA off. Choose whether to require it for administrators and resellers, or enroll just your own account after setup. Change the policy later in **Platform settings → Security**. An explicit choice overrides `AUTH_REQUIRE_ADMIN_MFA`. If the wizard is skipped and the setting is absent, the environment default applies. Enabling the policy requires password-only sessions to sign in again.

For passkeys and security keys, use HTTPS with a DNS hostname and configure `WEBAUTHN_RPID` and `WEBAUTHN_ORIGIN` to match the panel. When setting up by IP, use an authenticator app instead. Its QR code is generated locally. You can also enter the setup key manually. Save recovery codes in **Account → Security**.

All five integrations can be configured later in **Platform settings → Integrations**. Testing SMTP or Cloudflare checks connectivity. Mail hostnames, Stripe and S3 tests validate the supplied settings locally. A test does not save credentials.

Customers can self-register at `/signup` when an administrator enables that option in the wizard or **Admin → Settings**. Free plans can activate immediately when SMTP is not configured. When SMTP is configured, signup requires email verification before the account can sign in. Paid plans stay in `pending_payment` until hosted checkout is verified; the browser is redirected to the checkout URL and is not given an active paid session first.

The remainder of this guide covers the manual systemd and Compose-only installs.

Use a dedicated, updated Linux host with systemd, Docker Engine and Docker Compose v2.24.4 or later. The production overlay runs the panel API, Next.js, Traefik, control PostgreSQL 16, customer PostgreSQL 16 and MySQL 8.4 in Compose. Build and install the privileged agent from the same HostKit revision as a root systemd service. The source-mounted default Compose configuration is for development. Its container agent provisions test directories without adding host accounts, setting kernel quotas or configuring sshd.

## 1. Prepare the host

Install OpenSSH server, shadow account utilities, util-linux, procps, CA certificates, OpenSSL, and Docker Engine with the Compose plugin. Synchronize the host clock so signed agent requests and TOTP codes stay within their validity windows. Install Go 1.26 or later for the agent build, or build the Linux binary for the host architecture on a trusted build machine. Install the **Oracle MySQL 8.4** `mysql` and `mysqldump` clients, plus the PostgreSQL 16 versions of `pg_dump`, `pg_restore` and `psql`. Distribution-default MySQL clients may have different TLS options. For backups install the pinned restic release, verify its published checksum and install it at `/usr/local/bin/restic`. See [Backup tools and repository setup](BACKUP.md).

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

From the checkout run `scripts/gen-env.sh`. It creates a new mode-0600 `.env` with independent random values, including `MYSQL_ROOT_PASSWORD`, and refuses to replace an existing file. Compose requires that variable and does not ship a default MySQL root password. Configure these values.

- `HOSTKIT_PANEL_HOST` to the panel DNS hostname and `HOSTKIT_ACME_EMAIL` to an operator address. Point the panel's public A and any AAAA records to Traefik. Set `HOSTKIT_PUBLIC_IPS` to the public site addresses and configure `HOSTKIT_DNS_RESOLVERS` as needed.
- `TRUSTED_PROXY_CIDRS=172.31.252.2/32` for the shipped Traefik ingress. When changing ingress, list the actual trusted proxy addresses or narrow CIDRs. Keep client-supplied forwarding headers out of the trusted portion of the chain.
- `HOSTKIT_CLOUDFLARE_TOKEN` if using managed mail DNS. Restrict it to DNS editing and zone read access for the managed zones. Set `HOSTKIT_DNS_HEALTH_ZONE` to a zone to verify access to that zone. Use manual DNS instructions with other authoritative providers.
- `HOSTKIT_MAIL_HOST` on both services for email. Set `HOSTKIT_MAIL_BACKEND` consistently and install the selected mail stack separately. For Mailcow, put `MAILCOW_URL` and `MAILCOW_API_KEY` in the agent environment only. [Mail installation and DNS](EMAIL.md)
- `HOSTKIT_BACKUPS_ENABLED=1` when you have configured at least one supported target in the agent environment. Plan backups land in local or S3-compatible restic repositories. Keep off-host copies and review [restore permissions and key escrow](BACKUP.md).

| Environment variable | Applies to | Purpose |
| --- | --- | --- |
| `HOSTKIT_MAIL_BACKEND` | API, agent, doctor | Selects `mailcow` (default) or `docker-mailserver`. |
| `HOSTKIT_MAIL_HOST` | API, agent, doctor, DMS Compose | Mail server DNS hostname. Mailcow webmail uses this host and the `/SOGo` path. |
| `HOSTKIT_WEBMAIL_HOST` | API, agent, doctor, DMS Compose | Optional, unset by default. Sets the TLS hostname for the DMS Roundcube overlay and advertises the URL. |
| `HOSTKIT_WEBMAIL_SSO_SECRET` | API, DMS Compose | Required for Roundcube one-click SSO. Use the same 32+ character secret on the API and the webmail overlay. |

### Optional customer notification SMTP

| Backend variable | Value |
| --- | --- |
| `HOSTKIT_SMTP_HOST`, `HOSTKIT_SMTP_PORT` | Mail submission host and port `587` or `465`. Empty host disables submission. |
| `HOSTKIT_SMTP_USERNAME`, `HOSTKIT_SMTP_FROM` | Dedicated system mailbox login and authorized From address. |
| `HOSTKIT_SMTP_PASSWORD`, `HOSTKIT_SMTP_PASSWORD_FILE` | Use one password source. Mount a file read-only in the backend when using the file option. |
| `HOSTKIT_PUBLIC_URL` | HTTPS origin customers use to reach the panel. |
| `HOSTKIT_NOTIFICATION_PRODUCT`, `HOSTKIT_NOTIFICATION_LOGO_URL`, `HOSTKIT_NOTIFICATION_SUPPORT` | Optional product, HTTPS logo, and support email. |
| `HOSTKIT_SECRET_KEY` | Keep the existing stable key for queued links and job secrets. |

Send a test and assign verified contact addresses before enabling emailed account setup. [Customer notification configuration](NOTIFICATIONS.md)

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

Open `https://<panel-host>`, sign in as `admin`, enroll a passkey, security key or TOTP authenticator when prompted, then sign in again. Generate recovery codes and put them in protected operator storage. The overlay forces secure cookies, defaults to mandatory MFA and sets WebAuthn's origin and relying-party ID to match the configured hostname. Traefik serves the frontend and routes `/api/*`, `/llms.txt`, and `/mcp` to the Go API on the same HTTPS origin. [Customer API v1](API-V1.md)

Allow incoming TCP 80 and 443 for Traefik and 22 for SFTP, scoped where customers and administrators permit. The selected mail backend uses its separate documented ports and firewall. Keep API, agent, Docker socket proxy, metrics and DB ports off public interfaces. Restrict traffic from the shared tenant Docker bridge to management listeners with host firewall rules, and apply forwarded-traffic controls for any intentionally published database port. Verify those restrictions from a tenant network. [Website edge and firewall considerations](WEBSITES.md)

For Prometheus, put the scrapers on management networks, use `METRICS_TOKEN` or `HOSTKIT_METRICS_TOKEN` for backend and agent, and set the listener addresses to ones the scrapers can reach. Set `BACKEND_METRICS_ADDR` for the Compose API on an interface reachable from the private scraper network. Set `METRICS_ADDR` in `agent.env` to loopback or an operator-only address and firewall it. Use the shipped scrape and alert examples, adjusting targets and secret paths. [Observability](OBSERVABILITY.md)

Escrow `HOSTKIT_SECRET_KEY`, the panel database and the per-tenant restic passwords. The production API image ships `hostkit-backup-key`. To export a password while keeping the control database private, mount a protected, operator-owned directory into a one-off container.

```sh
docker compose run --rm --user "$(id -u):$(id -g)" \
  -v /secure/escrow:/escrow backend hostkit-backup-key -tenant 123 -out /escrow/tenant-123.restic-password
```

Preserve the agent's root-controlled tenant state, service environments, and Traefik's ACME volume. Test recovery from independent copies before accepting customer data. [Disaster recovery and key export](BACKUP.md#key-escrow-and-panel-disaster-recovery)

## Fresh-install smoke on macOS

Docker Desktop's virtiofs host bind mounts can return `EIO` when restic reads the tenant filesystem. Run `scripts/smoke-dind.sh` from the checkout to run the CI fresh-install flow in a disposable privileged `docker:dind` container. The script streams the checkout into the container, generates fresh secrets, and runs Compose, doctor and `scripts/smoke.py` against its inner Docker daemon. Tenant files and restic repositories stay on the Linux side. The script removes its containers and volumes on exit. It requires a running Docker daemon with privileged containers enabled.

## Compose-only install

Use Docker Engine **28.0 or later** and Docker Compose **2.24.4 or later** on a dedicated Debian or Ubuntu Docker host. The Engine baseline includes the fix for localhost-published ports being reachable from the same network segment. The standalone overlay builds the panel, API, agent and SFTP images, migrates the control PostgreSQL database, and seeds the initial administrator. It also starts the customer PostgreSQL and MySQL services. The agent includes restic and uses a persistent local repository volume by default. This deployment runs without systemd, host Unix tenant users, host sshd configuration or host user/project quotas. [Docker loopback publishing](https://docs.docker.com/engine/network/port-publishing/#publishing-ports) · [Compose file overrides](https://docs.docker.com/reference/compose-file/merge/#replace-value)

Run these commands from the checkout.

```sh
scripts/gen-env.sh --standalone
# Set HOSTKIT_ACME_EMAIL in .env and set other options before first boot.
make compose-standalone
make doctor
```

The helper creates the external `hostkit-edge` network, attempts shared-mount setup and starts the stack. The base file already includes Traefik and its read-only Docker API proxy. The local panel listens on `http://localhost:3000` and the API on `127.0.0.1:8080`. Sign in as `admin` using `HOSTKIT_ADMIN_PASSWORD` once, then enroll MFA. Restarting the API preserves an existing administrator password and status. SFTP listens on TCP `2222` by default. Change the published port with `HOSTKIT_SFTP_PORT`. Connect with `sftp -P 2222 <tenant-system-id>@<host>` using the password or public key configured in the panel.

To start without mount privileges, set `HOSTKIT_QUOTA_BACKEND=measure` in `.env` and use the helper, or run the two-file configuration directly.

```sh
docker network inspect hostkit-edge >/dev/null 2>&1 || docker network create hostkit-edge
docker compose -f docker-compose.yml -f docker-compose.standalone.yml up -d --build --wait
docker compose -f docker-compose.yml -f docker-compose.standalone.yml exec -T backend hostkit-doctor
```

### Raspberry Pi / low-memory

Use a Raspberry Pi 4 with **8 GB RAM**, **64-bit Raspberry Pi OS or Debian**, Docker Engine 28+ and Docker Compose 2.24.4+. Check that `uname -m` reports `aarch64`. A USB 3 SSD is strongly recommended. Put Docker's data root (including named database and restic volumes), tenant files, loop images and mail storage on SSD-backed filesystems. Avoid running MySQL, PostgreSQL, mail, restic or swap on an SD card.

Follow the Compose-only setup above, then put `HOSTKIT_PROFILE=pi` in `.env` and run `make compose-standalone`. The helper applies `docker-compose.pi.yml` and requires a native Linux arm64 Docker Engine. Remove the setting to return to the regular Compose defaults.

| Service | Container memory limit | Database settings |
| --- | ---: | --- |
| Control PostgreSQL | 512 MiB | `shared_buffers=128MB`, `work_mem=2MB`, `max_connections=40` |
| Customer PostgreSQL | 1 GiB | `shared_buffers=256MB`, `work_mem=2MB`, `max_connections=60` |
| MySQL | 1.5 GiB | 384 MiB InnoDB buffer pool, 16 MiB log buffer, 60 connections, 16 MiB per internal TempTable table, 64 MiB TempTable RAM pool, Performance Schema off |

The database ceilings total 3 GiB. Budget the remaining memory for Linux and Docker, the API, frontend, agent (including restic), SFTP, Traefik and its HAProxy proxy, tenant containers and optional mail. The base stack starts Traefik and HAProxy for tenant ingress. Public panel TLS is enabled separately. Build images before adding workloads and stagger backups, restores and other memory-heavy jobs. Check `docker stats` during peak use. PostgreSQL can allocate `work_mem` multiple times per query, and busy tenants can exhaust connection limits or trigger container OOM kills.

For mail on the Pi, use the separately deployed [Docker Mailserver](EMAIL.md#install-docker-mailserver) and allow extra memory for Postfix, Dovecot and Rspamd. Keep memory-heavy optional scanners disabled unless capacity has been measured. Mailcow is a poor fit alongside HostKit on an 8 GB Pi. It supports arm64 upstream, but its default stack alone calls for 6 GiB RAM plus swap. For HostKit's Mailcow integration, use a separate adequately sized host. [Mailcow system requirements](https://docs.mailcow.email/getstarted/prerequisite-system/)

Compose builds the local images natively on the Pi. To pull the registry services and build the local images explicitly, use the same Compose files and `.env` as the standalone stack.

```bash
export DOCKER_DEFAULT_PLATFORM=linux/arm64
export COMPOSE_FILE=docker-compose.yml:docker-compose.standalone.yml:docker-compose.pi.yml
docker compose pull --ignore-buildable
docker compose build backend agent frontend sftp mysql
```

The helper also selects loop, mail and public panel overlays as configured. If using public panel TLS, include its overlay when building the frontend so the public API origin is compiled in. For a direct build check from another arm64 Docker host, use `docker buildx build --platform linux/arm64 -f deploy/agent-standalone.Dockerfile .`. For the separate Docker Mailserver project, unset `COMPOSE_FILE` and keep `DOCKER_DEFAULT_PLATFORM=linux/arm64` before following the mail guide.

The audited image manifests include Linux arm64 and amd64 for `postgres:16`, `mysql:8.4`, `traefik:v3.6`, `haproxy:3.2-alpine`, `docker:cli`, `restic/restic:0.20.0`, `golang:1.26` and its Trixie variant, `node:22` and its Bookworm Slim variant, Debian Trixie Slim (including the SFTP digest), and Docker Mailserver 17.0.0. The nginx, PHP and Node images in the shipped tenant templates also publish both architectures. Use native arm64 images for any additional workloads.

Loop devices are usually available on 64-bit Raspberry Pi OS. Hard tenant disk limits require `SYS_ADMIN`, `SYS_RESOURCE`, `/dev/loop-control`, mapped loop devices and shared mount propagation as described below. After boot, run `make doctor` to check the active quota mode and SFTP health.

### Loop disk limits

`loop` is the default for container mode. Use a dedicated root-owned `HOSTKIT_CLIENTS_ROOT` directory (default `/srv/clients`) on the Docker Engine host. Export the path if calling the mount helper directly. The helper runs `scripts/prepare-standalone-mount.sh` on the Linux Docker host, via root or non-interactive sudo. It creates a bind mount if needed and marks it recursively shared. To prepare it yourself, run `sudo env CLIENTS_ROOT=/srv/clients scripts/prepare-standalone-mount.sh`. Reestablish shared propagation after a host reboot before starting the stack. A dedicated filesystem already mounted at that path can also be made recursively shared.

When the host exposes the required nodes, the helper adds `deploy/compose.standalone-loop.yml` and a generated overlay mapping the available devices from `/dev/loop0` through `/dev/loop15`. The agent gets `SYS_ADMIN`, `SYS_RESOURCE`, `/dev/loop-control` and that device range. `SYS_RESOURCE` is required for online `resize2fs` inside the container. The supplied loop overlay relaxes seccomp and AppArmor for the agent so it can mount and resize ext4. Those privileges stay confined to `deploy/compose.standalone-loop.yml` and are never added to the default standalone Compose file. Operators can replace those settings with local profiles that permit the needed mount and loop operations. SFTP never gets these capabilities or a Docker socket. The agent uses an `rshared` bind and SFTP and loop-backed site binds consume it with `rslave`.

The agent preallocates one ext4 image per tenant with `fallocate` in `HOSTKIT_VOLUME_ROOT` (default `/var/lib/hostkit/volumes` inside the agent, backed by the `tenant-volumes` Docker volume), then attaches and mounts it at the tenant home. Set `HOSTKIT_VOLUME_STORAGE` to an absolute host path to keep images on a dedicated filesystem. Leave room for ext4 metadata and the initially provisioned capacity of every tenant. Loop limits range from 16 MiB to 1 TiB. Increases grow the image, refresh the loop device with `losetup --set-capacity`, and grow the mounted ext4 filesystem. If a previous grow enlarged the image but left the filesystem smaller, the next quota job, quota check, agent restart, or drift reconcile finishes the resize. Reductions and migration of a nonempty measured home require a maintenance window, backup and restore into a newly sized filesystem. Set `HOSTKIT_LOOP_SPARSE=1` only in disposable development, since sparse backing files can exhaust host storage before they reach their advertised limits. Docker's driver-specific on-disk `size` support depends on the storage driver and backing filesystem, such as overlay on XFS with `pquota`. The ext4 image makes the limit independent of Docker's volume sizing support.

Doctor reports `loop` or `measure`, shared propagation and SFTP readiness. When the loop probe fails, new tenants use the measurement policy. It blocks panel site creation and agent deployments at the tenant limit. SFTP and application writes can still use available disk space. Existing loop data stays on the image and requests for it fail until the image is mounted. If loop devices are exhausted during provisioning, free a device, extend the controlled mapping, or move the tenant before retrying. Keep images and the SFTP state and host-key volumes across container replacement. Account deletion revokes SFTP and removes its credentials while retaining tenant storage for the operator. Stop affected site and SFTP containers and unmount retained homes before removing their backing images or destroying the stack with `down -v`.

Docker Desktop runs the daemon in a Linux VM. Use a daemon-native data directory for testing so chroot ownership and site bind paths agree. If `/srv/clients` is unavailable, this is one way to locate a named volume inside the VM for a disposable measurement-mode run.

```sh
docker volume create hostkit-clients-dev
export HOSTKIT_CLIENTS_ROOT="$(docker volume inspect hostkit-clients-dev --format '{{.Mountpoint}}')"
export HOSTKIT_QUOTA_BACKEND=measure
make compose-standalone
```

Bind propagation and loop devices vary by Desktop version and mount location. Use a Linux Docker Engine host for production hard limits. [Docker bind mounts and propagation](https://docs.docker.com/engine/storage/bind-mounts/#configure-bind-propagation)

### Public edge, backups and mail

Set `HOSTKIT_PANEL_HOST=panel.example.com` and `HOSTKIT_ACME_EMAIL` in `.env`, then launch with `HOSTKIT_STANDALONE_EDGE=1 make compose-standalone`. The file list is `docker-compose.yml`, `docker-compose.standalone.yml`, the optional loop/device overlays, then `deploy/compose.standalone-edge.yml`. The last overlay connects the panel to Traefik, enables secure cookies and removes the direct API and frontend port bindings. Configure hostname DNS, firewall ports 80/443 and the selected SFTP port, and verify the Let's Encrypt certificate externally. Keep the agent and database ports private. The standalone defaults use signed agent HTTP over a private bridge and customer database connections without verified server identity. Use the systemd deployment when you require the shipped agent mTLS and verified database TLS setup. The agent has read-write access to the raw Docker socket for scoped site deployment, network management and operations such as DMS. Treat the agent as host-trusted. Traefik retains its filtered proxy, and SFTP and the frontend have no socket access.

For off-host restic backups configure `BACKUP_S3_*` and escrow the keys as described in the backup guide. Verify an actual off-host restore. Public DNS, ACME, SMTP delivery and PTR, Cloudflare permissions, S3 and firewall rules require deployment-specific verification. [Backup operations](BACKUP.md)

For external Mailcow set `HOSTKIT_MAIL_BACKEND=mailcow`, `HOSTKIT_MAIL_HOST`, `MAILCOW_URL` and `MAILCOW_API_KEY`. For Docker Mailserver, set `HOSTKIT_MAIL_BACKEND=docker-mailserver`, `HOSTKIT_MAIL_HOST`, `HOSTKIT_DMS_POSTMASTER` and the TLS and storage options. Start the mail project separately and run the standalone helper again. The helper adds `deploy/compose.standalone-mail.yml`, which shares the config, mail data and import paths with the agent.

```sh
docker compose --env-file .env -p hostkit-mail -f deploy/docker-mailserver/compose.yml up -d --build
make compose-standalone
```

For Roundcube in Compose-only mode, follow the [webmail setup](EMAIL.md#webmail) and use `.env` with the same `-p hostkit-mail` arguments. Start or update the standalone panel project before applying the DMS webmail overlay. The shared Traefik ingress also serves Roundcube with the standalone public edge overlay and with the Pi profile. The pinned Roundcube image runs natively on Linux arm64. Allow RAM and storage for DMS and Roundcube in addition to the panel databases on an 8 GB Pi.

Docker Mailserver publishes SMTP 25, submission 587 and IMAPS 993 by default. Persist its mail data, state and config and provide the certificates through its TLS volume. Configure MX, SPF, DKIM, DMARC, PTR and provider SMTP rules on the real host. [Mail setup and verification](EMAIL.md)
