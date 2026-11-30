# Website hosting

## Start the edge on the website host

Use Docker Engine and Docker Compose v2.20 or later with support for `up --wait`. Run the systemd agent and the edge against the same Docker daemon on Debian or Ubuntu. Apply the control database migrations and provision tenant Unix accounts using the [isolation guide](ISOLATION.md). Use the existing single job worker for deployments.

Create the shared bridge once and start the production edge from the repository root.

```bash
docker network create hostkit-edge
docker compose --env-file .env -p hostkit-edge -f deploy/compose.edge.yml up -d
```

The root Compose stack includes the same edge for development. Start one edge per host. The production edge publishes TCP ports 80 and 443. Allow inbound traffic on both and point each approved site's A and any AAAA records at reachable addresses for this edge. Keep the agent, databases, and control plane on their intended management interfaces. In particular, firewall host/private management services from website containers and enforce any site-to-site traffic restrictions at the Docker bridge. The shared edge bridge allows network peers to connect directly to each other's listening ports unless host filtering blocks that traffic. Applications should authenticate sensitive endpoints and must not infer caller trust from Docker-network membership.

Set `HOSTKIT_ACME_EMAIL` to an operator contact. The default CA is Let's Encrypt production with HTTP-01 over port 80. For a staging run, set `HOSTKIT_ACME_CA=https://acme-staging-v02.api.letsencrypt.org/directory` and `HOSTKIT_ACME_FILE=acme-staging.json`. After testing, remove those overrides to use the production CA and production certificate store. With public 443 handled directly by Traefik, set `HOSTKIT_ACME_CHALLENGE=tlschallenge=true` to use TLS-ALPN-01. A future DNS-01 setup can set `HOSTKIT_ACME_CHALLENGE=dnschallenge.provider=PROVIDER` and add the provider's credential environment or secret-file settings to Traefik in an operator override. Consult the provider's required variables before enabling it. [Traefik ACME options](https://doc.traefik.io/traefik/reference/install-configuration/tls/certificate-resolvers/acme/)

Traefik writes `acme.json` at mode 0600 in the Compose `acme` volume. Keep the volume across container replacement and protect its backups because it contains private keys. Run a single Traefik writer per volume. Access logs go to the container log with Docker's local rotation. The dashboard is disabled.

Docker discovery selects explicitly enabled services with the `hostkit.edge=hostkit-edge` label and connects through the `hostkit-edge` bridge. Traefik reaches Docker through an allowlisted HTTP proxy on a private network. The proxy mounts the Docker socket read-only, permits only the discovery reads, and publishes no ports. Container inspection can still reveal container configuration, including environment values. A read-only socket bind alone does not stop Docker API mutations, and compromise of the socket proxy itself can grant control of the Docker host. Keep the proxy network and configuration under operator control. [Traefik Docker provider security guidance](https://doc.traefik.io/traefik/reference/install-configuration/providers/docker/)

## Deploy sites and approve domains

1. Create a site in **Sites & Domains** and choose Static, PHP 8.2/8.3/8.4, or Node.js 22. Use **Edit Runtime** to change an existing site. Existing records start as Static after migration.
2. Click **Deploy Sites** to provision the webroot and apply the tenant's runtime settings. Upload files by SFTP from the chroot at `/sites/<site-id>/public`. On the host, the path is `CLIENTS_ROOT/<system-id>/sites/<site-id>/public`. The site name and legacy API `Path` field have no effect on the filesystem. A Node deployment can fail during initial setup while the directory is empty. Upload the app and deploy again.
3. Attach a domain. Its DNS check reports reachability through DNS resolution. An administrator must independently verify ownership, for example by requesting a fresh random TXT challenge and checking it before approving the binding. Use the [verification endpoint](API.md#post-apiadmindomainsverification) to record approval or revoke it and queue reconciliation. Existing domains begin unverified.
4. Check the job status and verify HTTPS with the public hostname after DNS propagates. The agent regenerates the tenant project using current storage records. Only active, verified domains get routers. Domain changes and container-limit updates also reconcile runtime settings. A job describes Compose startup; Traefik obtains and renews certificates independently. Use the Traefik logs to diagnose issuance errors.

Switching runtimes or explicitly deploying can interrupt traffic while containers are recreated. Back up legacy site content and copy the intended files into each site's SFTP webroot during cutover. Recheck ownership and approval before opening traffic. If a job fails, inspect the agent journal and tenant project logs, fix the dependency, and deploy again. If a verification or revocation was recorded but its queue operation failed, resubmit the desired verification state and ensure the new job completes. Automatic proof of domain ownership and certificate/job status integration are outside this step.

## Runtime files and limits

All website containers run as the tenant UID and GID with a read-only root filesystem, no added capabilities, no-new-privileges, local log rotation, and memory, swap, CPU, and PID limits. Docker restarts these services after a host restart unless they were explicitly stopped. The agent generates the full manifest and the runtime configs inside the root-controlled `.hostkit` directory. Published content is mounted read-only. Keep credentials and private data out of document roots. Web services join the shared edge and the tenant project’s internal network. PHP-FPM joins only the internal network.

- **Static** serves `index.html` via Nginx. Dotfiles, symlinks, and PHP-like source extensions are denied.
- **PHP** uses Nginx and a versioned PHP-FPM image. Publish an `index.php` or direct PHP entry points. FPM limits concurrent children and request duration. PHP limits scripts to 30 seconds and uploads to 8 MiB, disables common process-execution functions, and uses ephemeral `/tmp` for uploads and sessions. Persistent writable application storage and CMS-specific rewrites or extensions require additional integration.
- **Node.js** requires `package.json`, a matching `package-lock.json`, a `start` script, and a listener on `0.0.0.0:$PORT` (8080). On startup the container copies the source into a memory-backed workspace and invokes `npm ci --omit=dev` followed by `npm start`. Allow registry access for dependencies and size the memory limit for the app, its scratch workspace (up to 256 MiB), and npm. Deploy after uploading changes. Scratch data is ephemeral; omit local `node_modules` and generated build caches from uploads.

Runtime image tags are maintained in `agent/internal/actions/site_config.go`. Use supported release tags and pull approved image updates on the host as part of maintenance. Containers without site records still use the legacy, operator-controlled tenant manifest. For disk quota enrollment on an existing tenant, include the site's content in the offline migration described in the [isolation guide](ISOLATION.md).
