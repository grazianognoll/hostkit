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

Move a tenant from **Admin → Migrations** or the tenant detail page. The operation is journaled in `tenant_migrations` and audited.

1. **Plan** reserves capacity on the target node. The request is rejected if the target is draining, offline, or quarantined, if it lacks capacity, or if the tenant already has an active migration.
2. **Staging → syncing → verifying** enqueue allowlisted agent actions (`tenant_migration_stage`, `tenant_migration_sync`, `tenant_migration_verify`). Compose-only and fake multi-node agents accept these actions as scoped stubs so the state machine can be rehearsed safely.
3. **Cutover** is explicit after verification. HostKit updates the tenant placement, increments `placement_generation` so in-flight jobs on the source node fail closed, and publishes node-aware DNS when a provider is configured.
4. **Completion** releases the source reservation. The target reservation becomes the tenant's live placement.
5. **Rollback or cancel** before cutover releases the target reservation and leaves the tenant on the source node.

Operator APIs:

- `POST /api/admin/tenants/{id}/migrations`
- `GET /api/admin/migrations` and `GET /api/admin/migrations/{id}`
- `POST /api/admin/migrations/{id}/advance` with `{"cutover":true}` after verification
- `POST /api/admin/migrations/{id}/rollback` or `/cancel`

Keep the source copy until DNS caches expire and the destination has been checked. After destination writes reopen, roll back only with a reverse migration.

## Compatibility

Single-host and Compose-only installs need no new environment variables. Leave the agent registry empty to keep using the default local agent.