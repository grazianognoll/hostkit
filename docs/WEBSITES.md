# Website hosting

## Start the edge on the website host

Use Docker Engine and Docker Compose v2.20 or later with support for `up --wait`. Run the systemd agent and the edge against the same Docker daemon on Debian or Ubuntu. Apply the control database migrations and provision tenant Unix accounts using the [isolation guide](ISOLATION.md). Use the existing single job worker for deployments.

Create the edge uplink bridge once and start the production edge from the repository root.

```bash
docker network create hostkit-edge
docker compose --env-file .env -p hostkit-edge -f deploy/compose.edge.yml up -d
```

The root Compose stack includes the same edge for development. Start one edge per host. The production edge publishes TCP ports 80 and 443. Allow inbound traffic on both and point each verified site's A and any AAAA records at reachable addresses for this edge. Keep the agent, databases, and control plane on their intended management interfaces. Firewall host and management addresses from website containers. Use Docker Engine’s managed bridge firewall rules. Applications should authenticate sensitive endpoints.

Set `HOSTKIT_ACME_EMAIL` to an operator contact. The default CA is Let's Encrypt production with HTTP-01 over port 80. For a staging run, set `HOSTKIT_ACME_CA=https://acme-staging-v02.api.letsencrypt.org/directory` and `HOSTKIT_ACME_FILE=acme-staging.json`. After testing, remove those overrides to use the production CA and production certificate store. With public 443 handled directly by Traefik, set `HOSTKIT_ACME_CHALLENGE=tlschallenge=true` to use TLS-ALPN-01. A future DNS-01 setup can set `HOSTKIT_ACME_CHALLENGE=dnschallenge.provider=PROVIDER` and add the provider's credential environment or secret-file settings to Traefik in an operator override. Consult the provider's required variables before enabling it. [Traefik ACME options](https://doc.traefik.io/traefik/reference/install-configuration/tls/certificate-resolvers/acme/)

Traefik writes `acme.json` at mode 0600 in the Compose `acme` volume. Keep the volume across container replacement and protect its backups because it contains private keys. Run a single Traefik writer per volume. Access logs go to the container log with Docker's local rotation. The dashboard is disabled.

Docker discovery selects explicitly enabled services with the `hostkit.edge=hostkit-edge` label. The `traefik.docker.network` label selects each service’s bridge. Traefik reaches Docker through an allowlisted HTTP proxy on a private network. The proxy mounts the Docker socket read-only, permits only the discovery reads, and publishes no ports. Container inspection can still reveal container configuration, including environment values. A read-only socket bind alone does not stop Docker API mutations, and compromise of the socket proxy itself can grant control of the Docker host. Keep the proxy network and configuration under operator control. [Traefik Docker provider security guidance](https://doc.traefik.io/traefik/reference/install-configuration/providers/docker/)

## Site networks

Each site uses the following generated Compose attachments. Network names include the validated tenant system ID and numeric site ID.

| Service | Attachments |
| --- | --- |
| Static Nginx or PHP Nginx | `hostkit-<tenant>-site-<id>-edge` |
| PHP-FPM | `hostkit-<tenant>-site-<id>-db` |
| Node | Both that site’s edge and DB bridges |

The agent creates each bridge before starting the site. Size Docker’s default IPv4 address pools for one additional edge bridge per site. On a new dedicated host, use appropriately sized non-overlapping pools in Docker’s daemon configuration. The DB bridge pool is allocated separately. The edge bridge permits outbound traffic, which Node uses for npm dependencies. The agent attaches Traefik to the edge bridge when the site has a verified domain. Website services publish no host ports. The shared `hostkit-edge` bridge provides Traefik’s uplink and has no generated site containers.

The DB bridge is internal and gets a dedicated /28 from `172.30.128.0/17`. The only other members are the trusted MySQL and customer PostgreSQL services, with aliases `mysql` and `customer-postgres`. The shared `hostkit-db` bridge uses `172.30.0.0/24` for database infrastructure and agent access. Each private bridged path still requires scoped database credentials. Public site routes remain accessible through Traefik.

PHP-FPM listens on `/run/hostkit-fpm/site.sock` at mode 0600. Its matching Nginx uses the same socket directory through a read-only bind mount. The host directory is `CLIENTS_ROOT/<tenant>/.hostkit/site-<id>.socket` with mode 0700 and the tenant site UID/GID. PHP-FPM has no TCP FastCGI listener. Both containers consume a service slot in the tenant’s aggregate runtime budget. [Runtime budget allocation](ISOLATION.md#container-resources)

The default infrastructure container names are `hostkit-site-traefik`, `hostkit-site-mysql`, and `hostkit-site-postgres`. If using operator-managed containers, set `HOSTKIT_SITE_TRAEFIK_CONTAINER`, `HOSTKIT_SITE_MYSQL_CONTAINER`, and `HOSTKIT_SITE_PG_CONTAINER` in the agent environment. Container restarts retain attachments. Replacing a shared database container removes its dynamic attachments to per-site `*-db` networks. Agent startup and tenant reconcile reattach running `hostkit-site-mysql` and `hostkit-site-postgres` containers, including the `mysql` and `customer-postgres` aliases. Starting a site still repairs that site's attachments. See the [upgrade guide](UPGRADE.md#move-existing-sites-to-dedicated-bridges) for the shared bridge cutover.

Run the disposable two-tenant smoke test against a Docker daemon with the repository and temporary paths bind-mountable.

```sh
cd agent
HOSTKIT_DOCKER_NETWORK_SMOKE=1 go test ./internal/actions -run '^TestDockerSiteNetworkIsolation$' -count=1 -v
```

## Verify ownership and check DNS

Set `HOSTKIT_DNS_RESOLVERS` on the API to a comma-separated list of DNS resolver IPs. It defaults to `1.1.1.1,8.8.8.8`. Use `IP:port` or `[IPv6]:port` for a custom port. The API sends queries directly to these resolvers. Allow both UDP and TCP to each endpoint. Each lookup has a two-second timeout. Set `HOSTKIT_PUBLIC_IPS` to the edge's public IPv4 and IPv6 addresses, separated by commas.

1. Add a hostname to a site in **Sites & Domains**. Copy the displayed record and publish `_hostkit-challenge.<hostname> TXT hostkit-verify=<token>`. Some DNS providers expect the owner name relative to the zone. Enter the displayed value verbatim, including its case.
2. Click **Check Now**, or wait for a background check. HostKit requires the TXT match on every configured resolver. It checks each claim at most once per minute. Pending claims expire after seven days. Remove and re-add a failed claim to get a new token.
3. Set the site's A or AAAA records, or point a CNAME at a hostname that resolves to the edge. The separate **DNS pointing** check follows CNAMEs and requires every returned address on every resolver to be in `HOSTKIT_PUBLIC_IPS`. Pointing is advisory. Check the Traefik logs if DNS and ownership are correct and certificate issuance still fails.

Pending claims from different tenants can coexist. The first verified claim reserves the hostname. A subdomain can use its own TXT challenge or a matching TXT challenge on the same tenant’s verified registrable apex. The global hostname reservation still applies to each subdomain. An administrator can approve or revoke a particular claim through the [verification endpoint](API.md#post-apiadmindomainsverification). Revocation and deletion release a verified hostname after the agent confirms route removal. Verification applies to each claim independently. Revoke any child claims separately when transferring a domain.

Keep the TXT proof published. HostKit checks verified domains roughly every 24 hours. A missing or unconfirmed proof starts a grace period of seven days. A later successful check clears the grace period. Set `HOSTKIT_DOMAIN_PROOF_GRACE` on the API to change it, for example `72h`. At expiry HostKit blocks control-plane mail operations and queues route withdrawal. Mail delivery suspension requires separate Mailcow administration. The hostname stays reserved until the agent confirms withdrawal. Publish the TXT challenge and run **Check Now** to reclaim the hostname. A new mail domain requires a successful proof within the previous 24 hours and no subsequent failed check.

## Deploy and manage a site

Create a site and choose Static, PHP 8.2/8.3/8.4, or Node.js 22. Click **Deploy** to provision the webroot, then upload through SFTP to `/sites/<site-id>/public`. The host path is `CLIENTS_ROOT/<system-id>/sites/<site-id>/public`. An empty Node deployment can fail while still creating the directory. Upload the app and redeploy.

- **Redeploy** recreates the selected site's services using the configured runtime and verified hostnames. **Start** applies the latest settings and starts a stopped site. **Stop** takes the selected services and routes offline. **Restart site** restarts the existing containers on an active site.
- **Open Site** shows the configured runtime and live service state from `docker compose ps`. The deployment badge records the last agent-confirmed operation. An active deployment can later become unhealthy or exit. A failed or pending job does not mark a new site active.
- **Delete** stops and removes the site's containers, removes its live webroot, and releases attached domains after host confirmation. The agent archives files under `CLIENTS_ROOT/<system-id>/.hostkit/site-archive/<site-id>` by default. Archives are accessible to the operator and count against the tenant filesystem quota. Set `HOSTKIT_DELETE_SITE_FILES=1` in `/etc/hostkit/agent.env` and restart the agent to permanently remove files on future deletes.
- Use **Edit Runtime** to change the configured runtime. Deploy again to apply it. Recreating containers can briefly interrupt requests. The legacy `Path` field and site display name have no effect on filesystem paths.

Routing changes retry in the background if applying them fails. For a revoked or deleted hostname, the agent stops the old containers before replacing their routes. If the replacement fails, the site can stay offline until a successful redeploy. Check job status and the agent journal for failures. After upgrading from the previous website release, restart the edge with the current Compose file to enable per-domain HTTP settings. Existing verified routes are queued for refresh. Redeploy a legacy site to confirm its deployment state and check HTTP and HTTPS before a cutover.

## Configure redirects

**Force HTTPS** defaults to enabled for each domain. Turn it off to serve both HTTP and HTTPS on that hostname. To redirect `www` to the apex, open settings on the `www` domain and select the apex. For the reverse direction, configure the apex domain. Both hostnames must be verified on the same site. Canonical redirects send requests to HTTPS and retain the path and query string. They take precedence over custom redirects on the source hostname.

Add up to 32 exact, case-sensitive path redirects per hostname. Use a path such as `/old-page`, an absolute HTTP or HTTPS destination, and 301 or 302. HostKit uses the destination URL as entered, including its query and fragment. Nginx returns the selected status for static and PHP sites. Node uses Traefik redirect middleware for GET and an agent-generated listener on container port 8081 for other methods. Keep that port free inside Node site containers.

## Runtime files and limits

All website containers run as the tenant UID and GID with a read-only root filesystem, no added capabilities, no-new-privileges, local log rotation, and memory, swap, CPU, and PID limits. Docker restarts these services after a host restart unless they were explicitly stopped. The agent generates the full manifest and the runtime configs inside the root-controlled `.hostkit` directory. Published content is mounted read-only. Keep credentials and private data out of document roots.

- **Static** serves `index.html` via Nginx. Dotfiles, symlinks, and PHP-like source extensions are denied.
- **PHP** uses Nginx and a versioned PHP-FPM image. Publish an `index.php` or direct PHP entry points. FPM limits concurrent children and request duration. By default PHP limits scripts to 30 seconds and uploads to 8 MiB. Common process-execution functions are disabled, and uploads and sessions use ephemeral `/tmp`. Persistent writable application storage and CMS-specific rewrites require additional integration.
- **Node.js** requires `package.json`, a matching `package-lock.json`, a `start` script, and a listener on `0.0.0.0:$PORT` (8080). On startup the container copies the source into a memory-backed workspace and invokes `npm ci --omit=dev` followed by `npm start`. Allow registry access for dependencies and size the memory limit for the app, its scratch workspace (up to 256 MiB), and npm. Deploy after uploading changes. Scratch data is ephemeral; omit local `node_modules` and generated build caches from uploads.

Runtime image tags are maintained in `agent/internal/actions/site_config.go`. Use supported release tags and pull approved image updates on the host as part of maintenance. Containers without site records still use the legacy, operator-controlled tenant manifest. For disk quota enrollment on an existing tenant, include the site's content in the offline migration described in the [isolation guide](ISOLATION.md).

## PHP settings

Open the **PHP** tab on a PHP site to choose PHP 8.2, 8.3 or 8.4 and set overrides. Blank fields inherit defaults. **Display errors** defaults to off. Turning it on can expose application details to visitors. Leave it off in production and read the PHP-FPM error log.

| Setting | Values and default |
| --- | --- |
| `memory_limit` | MiB, with optional `M`. At least 8 MiB. Defaults to up to 128 MiB per worker within the available PHP budget. |
| `max_execution_time`, `max_input_time` | 1–300 seconds each. Default 30 each. FPM terminates a request at their sum. |
| `max_input_vars` | 1–10,000. Default 1,000. |
| `post_max_size`, `upload_max_filesize` | 1–256 MiB, with optional `M`. Defaults are 10 MiB and 8 MiB respectively. Upload must fit within POST, and POST must fit within the planned service memory. Nginx uses the POST limit. |
| `display_errors`, `short_open_tag` | `on` or `off`. Both default to off. |
| `error_reporting` | `production` (default), `all`, or `fatal`. Production excludes `E_STRICT` and `E_DEPRECATED`. |
| `date.timezone` | IANA name, default `UTC`. |
| `opcache.enable`, `opcache.memory_consumption` | `on` or `off` (default), with 8–256 MiB of shared cache (default 32 MiB). Enabling the cache requires selecting the `opcache` extension. |
| `session.gc_maxlifetime` | 60–86,400 seconds. Default 1,440. |
| `output_buffering` | 0–65,536 bytes. Default 0. |
| `pm.max_children`, `pm.max_requests` | 1–64 workers and 1–10,000 requests per worker. Defaults are 1–4 workers based on memory and 500 requests. |

HostKit reserves half of the FPM container memory for overhead. The remaining half must cover worker memory and the configured OPcache allocation. The FPM worker count plus the master must fit the PID budget. The API checks plan limits and the agent checks the actual deployment share, which may be smaller. When a plan reduction makes the deployed resource overrides too large, plan reconciliation uses safe defaults for worker memory and count, upload limits and OPcache enablement. Saved overrides remain available for editing. PHP-FPM runs as the tenant UID with read-only, agent-generated configuration inside the root-controlled `.hostkit` directory. Per-directory `.user.ini` is disabled. HostKit accepts only the settings and modules listed here and keeps execution restrictions in force.

Optional modules are `intl`, `gd`, `zip`, `exif`, `imagick`, `redis`, `bcmath`, `soap`, `mysqli`, `pdo_mysql`, `pdo_pgsql` and `opcache`. Core image modules include Curl, DOM, Fileinfo, Hash, Mbstring, OpenSSL, PCRE and XML. A typical WordPress module selection includes `mysqli,exif,intl,gd,zip` and optionally `imagick`. Igbinary is outside the supported module set.

Build the extended PHP images on each Docker host that runs PHP sites before enabling optional modules. Run these commands from the repository root on the node architecture (linux/amd64 or linux/arm64):

```bash
docker build -f deploy/php.Dockerfile --build-arg PHP_VERSION=8.2 -t hostkit/php:8.2-fpm .
docker build -f deploy/php.Dockerfile --build-arg PHP_VERSION=8.3 -t hostkit/php:8.3-fpm .
docker build -f deploy/php.Dockerfile --build-arg PHP_VERSION=8.4 -t hostkit/php:8.4-fpm .
```

Sites with no optional modules use the upstream FPM image. HostKit uses the local tags when optional modules are selected. Rebuild the images to pick up security updates and redeploy existing sites to use the rebuilt image. The agent checks the module list and validates the FPM pool in isolated containers before replacing a running PHP site.

Saving queues an audited apply job. Draft or stopped sites use the saved version and overrides on their next deploy or start. On a live PHP site, a failed recreation triggers restoration of the previous Compose configuration and containers. The panel and API show the saved settings, so use the job result to confirm what is live. Correct or reset rejected overrides before retrying or redeploying.

## Environment and logs

Open **Environment** in the site details to add, edit, or remove a variable. HostKit encrypts every stored value with `HOSTKIT_SECRET_KEY`. A secret entry displays its name, update time, and opaque fingerprint. Editing a secret requires entering its replacement. Each write queues a job. An active site uses the new values after container recreation, while a draft or stopped site uses them at its next deployment or start.

Names use uppercase letters, digits and underscores, starting with a letter or underscore. HostKit reserves `PATH`, `HOME`, `HOST`, `PORT`, `NODE_ENV`, `NODE_OPTIONS`, `PHPRC`, `PHP_INI_SCAN_DIR`, and the `LD_`, `HOSTKIT_`, and `DOCKER_` prefixes. A site can hold 100 entries with values up to 8 KiB each. Use single-line values without NUL. Dollar signs, quotes and backslashes are passed literally.

Install Docker Compose 2.30 or later to use the raw environment-file format. The agent creates a tenant-owned 0600 file inside the root-controlled `.hostkit` directory. Node sites and static Nginx sites get the file as container environment, and PHP sites pass the variables to PHP-FPM workers. Static files cannot read the container environment. Treat Docker inspection and the agent state directory as privileged access. An unusually large tenant-wide deployment can exceed the signed agent request budget. Publish its sites individually if the aggregate request does not fit.

Use **Restart site** on an active site to stop and start the existing containers with their current configuration. Use deployment to rebuild them. The versioned API also queues runtime changes and leaves draft or stopped sites offline.

Open **Logs** and select **Web access** (Nginx stdout), **Web errors** (web container stderr), or **PHP-FPM errors** (FPM stderr, including worker PHP errors). After updating HostKit, redeploy PHP sites to pick up the current PHP error logging and pool configuration. Node sites expose app and startup stdout/stderr through the web streams. Node’s Traefik access logs are outside the site viewer.

Choose a tail size and optional start and end times. The **Server filter** matches a case-sensitive literal substring in the redacted tail. **Search displayed logs** narrows that result in the browser. Copy or download the displayed text, or toggle line wrapping. Docker log retention and rotation determine how much history is available. Refreshing or changing server filters uses the tenant’s log read allowance.

The agent reads logs through the local Docker socket by default. Set `HOSTKIT_DOCKER_LOGS_ENDPOINT` to a trusted Docker API proxy or a Unix socket URL for log reads. If unset, log reads use `DOCKER_HOST` when configured. A proxy used for this operation must allow container listing, inspection, and log reads. HostKit verifies Compose project, working directory, and service labels before fetching output by container ID. It masks literal values from the containers’ environment. Transformed values and secrets loaded from elsewhere can still appear if an application logs them. The API bounds the log text to 1 MiB and up to 5,000 lines. Each tenant starts with four reads and regains one every five seconds per API process.

## Artifact releases

The deployment API can publish ZIP and tar.gz content as site releases. Existing SFTP content in `sites/<id>/public/` remains release 0. Upload updated artifacts through API v1 to change a numbered release. Editing the release 0 directory through SFTP affects that release only. The active webroot is the target of web backups and replacement restores. Drafts and stopped sites use the active release the next time they deploy or start. Open **Deployments** for Git deploys, lifecycle logs, release history, confirmed rollbacks, deploy credentials and push webhook setup. Git is available on opted-in systemd agents with configured public egress. [Deployment workflow](DEPLOYS.md)
