# ADR-001: API and Privileged Agent Boundaries

- Status: Accepted
- Date: 2026-02-04

## Context

HostKit needs to manage host-level resources (users, files, service reloads, stack deploys) while serving a web panel.  
Running privileged operations directly inside the web API increases blast radius and risk.

## Decision

- The web API runs as an unprivileged service.
- A separate local privileged agent handles infrastructure mutations.
- API communicates with the agent through a restricted, authenticated channel.
- The agent exposes an explicit allowlist of actions and does not expose a generic shell endpoint.
- Privileged tenant mutations go through the job queue. The API records authenticated mutations in its audit log.

## Consequences

- Better privilege separation and easier security review.
- Slightly higher implementation complexity (job orchestration + inter-service contract).
- Easier to test and reason about safety-critical operations.
