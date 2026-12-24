# Multi-server hosting

HostKit can keep serving a single local agent with no extra configuration. When you register additional hosting nodes, the panel places new tenants by remaining capacity, records a placement generation, and sends host-bound jobs to the node that owns the tenant.

## Node enrollment

Register a node from **Admin → Agents**. Each record extends the existing agent registry with:

- state: `enabled`, `draining`, or `quarantined`
- region, architecture, host mode, public IPv4/IPv6, ingress endpoint, and backup target status
- reported capabilities, build, and protocol version
- configured capacity and current reservations
- TLS SAN and optional SPKI pins
- signing key IDs used during rotation

The default Compose or systemd install continues to use `AGENT_URL` and `AGENT_SHARED_TOKEN` as the `local` agent. Existing tenants without a placement row keep the previous assignment rules.

## Capacity placement

New tenants reserve CPU, RAM, disk, and tenant slots on a compatible enabled node. Placement:

1. keeps only enabled nodes with a fresh heartbeat, matching host mode, capabilities, and optional region or architecture
2. applies `HOSTKIT_NODE_HEADROOM_PCT` (default 10) to configured capacity
3. ranks remaining nodes by available capacity, then by node ID
4. reserves capacity and writes `tenant_placements` in one transaction

A pinned node must pass the same checks. Draining nodes keep serving current tenants and reject new placements. If no nodes are registered, placement falls back to the local agent.

Set capacity on a node with `PATCH /api/admin/agents/{id}/capacity`. Zero capacity is treated as unlimited so a newly enrolled node can accept work before the operator records limits.

## Draining and quarantine

- **Drain** stops new placements and assignments. Existing tenants continue to run.
- **Quarantine** blocks dispatch. Jobs aimed at a quarantined node fail closed.

Change state with `POST /api/admin/agents/{id}/state`.

## Job affinity and generation fencing

Host-bound jobs store `node_id` and `placement_generation` when they are queued. Before decrypting or dispatching a job, the worker checks that the tenant still owns the resource, the node is not quarantined, and the job generation matches the current placement. A stale generation fails with an actionable error instead of running on the wrong node.

Synchronous agent calls such as logs, runtime status, files, and probes use the same placement resolver.

The worker also applies `HOSTKIT_NODE_JOB_CONCURRENCY` (default 4) in addition to per-tenant serialization.

## Key rotation

Rotate a node signing key without downtime:

1. **Stage** a new token and key ID. The panel stores the token encrypted and never returns it.
2. Configure the agent with `AGENT_SECONDARY_SHARED_TOKEN` and `AGENT_SECONDARY_KEY_ID` so both keys are accepted.
3. **Promote** the staged key on the panel so new requests use it.
4. **Retire** the previous key on the panel and remove the secondary token from the agent.

If `AGENT_NODE_ID` is set, the agent rejects requests whose signed node audience does not match.

## Service topology

Each node can publish its own public addresses and ingress:

- `public_ipv4` / `public_ipv6` become the A/AAAA targets for tenants placed on that node
- `ingress_endpoint` records the node Traefik or proxy URL or hostname
- `backup_target` stores a local path or S3-compatible bucket and prefix

Update topology with `PUT /api/admin/agents/{id}/topology`. API responses never include backup access keys or secrets. They expose `backup_target_configured` and `access_key_configured` / `secret_key_configured` flags instead.

Inspect the DNS targets HostKit would publish for a tenant with `GET /api/admin/tenants/{id}/dns-targets`. Record generation, Cloudflare cutover preview, and DNS pointing checks use the placed node's addresses first. If the node has no public IPs, HostKit falls back to `HOSTKIT_PUBLIC_IPS`, so single-host and Compose-only installs keep working with no extra configuration.

Mail stays on the designated mail service. A web move updates owned A/AAAA records only.

## Tenant migration

Move a tenant from **Admin → Migrations** or the tenant detail page. The operation is journaled in `tenant_migrations` and audited. The control plane never exposes transfer tokens, database credentials, or raw bundle secrets in API responses, audit metadata, or the UI.

### Data-plane architecture

1. **Plan** reserves capacity on the target node. The request is rejected if the target is draining, offline, or quarantined, if it lacks capacity, or if the tenant already has an active migration.
2. **Stage** runs on the source node. The agent packages tenant files, site configs, a cron snapshot from the panel, and MySQL/PostgreSQL logical dumps when those databases are present. The archive is deterministic, rejects symlinks and path traversal, stays inside the tenant Linux identity, and is capped by `HOSTKIT_MIGRATION_MAX_BYTES` and `HOSTKIT_MIGRATION_MAX_FILES`. The agent writes a SHA-256 manifest and HMAC signature beside the bundle.
3. **Sync** is mediated by the panel over the existing TLS 1.3 mTLS agent channel. The worker issues short-lived HMAC transfer tokens bound to the migration, tenant, node pair, direction, and expiry, streams the bundle from source to target, and checks the SHA-256 digest. Agents never fetch operator-supplied URLs.
4. **Verify** restores the bundle into an isolated target staging directory, rechecks every manifest checksum, and confirms database dumps when they were included. The live source tenant stays writable until cutover.
5. **Cutover** is explicit after verification. The source agent freezes tenant writes, the target promotes the staged tree, HostKit updates placement, increments `placement_generation` so in-flight source jobs fail closed, and publishes node-aware DNS when a provider is configured.
6. **Completion** releases the source reservation, keeps the fenced source copy for cache expiry, and removes staging artifacts. The target reservation becomes the tenant's live placement.
7. **Rollback or cancel** before destination writes reopen unfreezes the source, deletes target staging artifacts, and releases the target reservation. If cutover fails after placement flips, HostKit restores the source assignment and fences the failed generation.

Expired or abandoned staging directories are removed after `HOSTKIT_MIGRATION_STAGING_TTL`. Transfer tokens expire after `HOSTKIT_MIGRATION_TOKEN_TTL` and cannot be replayed.

### Configuration

| Variable | Default | Purpose |
| --- | --- | --- |
| `HOSTKIT_MIGRATION_MAX_BYTES` | `8589934592` | Maximum staged or transferred bundle size |
| `HOSTKIT_MIGRATION_MAX_FILES` | `200000` | Maximum files accepted in one tenant export |
| `HOSTKIT_MIGRATION_TOKEN_TTL` | `15m` | Lifetime of export and import transfer tokens |
| `HOSTKIT_MIGRATION_STAGING_TTL` | `24h` | Age after which abandoned staging artifacts are deleted |

Single-host and Compose-only installs need no new variables. When a tenant tree is absent, staging writes an empty signed bundle so the journal can still be rehearsed.

### Operator runbook

1. Confirm both nodes are enabled, heartbeats are fresh, and the target has spare capacity.
2. Start the migration and wait until status is `verifying`. Inspect `bundle_sha256` on `GET /api/admin/migrations/{id}`.
3. Check the destination privately, then cut over. DNS caches can extend the visible window beyond the freeze.
4. Keep the source copy until caches expire and the destination has accepted writes. After destination writes reopen, roll back only with a reverse migration.
5. If verification or transfer fails, roll back, correct the node or capacity problem, and start a new migration.

Operator APIs:

- `POST /api/admin/tenants/{id}/migrations`
- `GET /api/admin/migrations` and `GET /api/admin/migrations/{id}`
- `POST /api/admin/migrations/{id}/advance` with `{"cutover":true}` after verification
- `POST /api/admin/migrations/{id}/rollback` or `/cancel`

## Compatibility

Single-host and Compose-only installs need no new environment variables. Leave the agent registry empty to keep using the default local agent.