# Multi-server hosting

HostKit can keep serving a single local agent with no extra configuration. When you register additional hosting nodes, the panel places new tenants by remaining capacity, records a placement generation, and sends host-bound jobs to the node that owns the tenant.

## Node enrollment

Register a node from **Admin → Agents**. Each record extends the existing agent registry with:

- state: `enabled`, `draining`, or `quarantined`
- region, architecture, host mode, public IPv4/IPv6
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

## Compatibility

Single-host and Compose-only installs need no new environment variables. Leave the agent registry empty to keep using the default local agent.