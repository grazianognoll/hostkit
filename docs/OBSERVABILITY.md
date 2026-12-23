# Observability

HostKit exposes Prometheus metrics on dedicated listeners so production scrapers can chart request health, process state, and hosting outcomes without putting `/metrics` on the public API.

See [Operations core](OPERATIONS.md#metrics-and-alerts) for the surrounding job, health, and alert workflow.

## Scrape endpoints

| Process | Default listener | Path |
| --- | --- | --- |
| Backend API | `127.0.0.1:9090` | `GET /metrics` |
| Agent | `127.0.0.1:9091` | `GET /metrics` |

The public API and agent listeners return 404 for `/metrics`. Compose leaves the metrics ports unpublished.

Set `METRICS_ADDR` independently for each process. `HOSTKIT_METRICS_ADDR` overrides `METRICS_ADDR` when both are present. Compose still maps `BACKEND_METRICS_ADDR` and `AGENT_METRICS_ADDR` onto each container.

## Security

Keep each metrics listener on loopback or a protected monitoring network. Do not publish these ports on a public interface.

Set `METRICS_TOKEN` or `HOSTKIT_METRICS_TOKEN` to require `Authorization: Bearer <token>`. `HOSTKIT_METRICS_TOKEN` wins when both are set. `scripts/gen-env.sh` writes a random `METRICS_TOKEN` into `.env`. Use TLS termination if scrapes cross an untrusted network.

Unauthenticated scrapes are accepted only when the token is empty. That default is for loopback development. Production scrapers should set a token and keep the listener private.

## Metric catalog

Backend HTTP instrumentation uses registered route patterns. Unknown paths collapse to `route="unmatched"`. Job actions, tenant statuses, site deployment statuses, and drift kinds use fixed label sets so a tenant ID, hostname, or raw URL cannot create unbounded series.

| Metric | Type | What it shows |
| --- | --- | --- |
| `hostkit_http_requests_total{route,code}` | counter | Request count by route pattern and status code. |
| `hostkit_http_errors_total{route,class}` | counter | `class="client"` for 4xx and `class="server"` for 5xx. Error rate is this counter divided by request count. |
| `hostkit_http_request_duration_seconds{route}` | histogram | Request latency by route pattern. |
| `go_*`, `process_*` | mixed | Go runtime and process health from the standard collectors. |
| `hostkit_tenants{status}` | gauge | Current tenants by bounded status. |
| `hostkit_sites{status}` | gauge | Current sites by bounded deployment status. |
| `hostkit_job_queue_depth{state,action}` | gauge | Queued, running, and dead jobs. |
| `hostkit_job_terminal_last_hour{state,action}` | gauge | Succeeded, failed, and dead jobs in the trailing hour, including `deploy_release`, `site_deploy`, `backup_run`, and quota actions. |
| `hostkit_backup_last_success_timestamp_seconds{tenant}` | gauge | Last successful backup, or zero if none succeeded. |
| `hostkit_backup_failures_last_day{tenant}` | gauge | Failed backup jobs in the preceding 24 hours. |
| `hostkit_tenants_over_quota{kind}` | gauge | Tenants observed over disk, database, or mail quota. |
| `hostkit_agent_*` | mixed | Agent action counts, durations, errors, and rejected signatures or scopes. |

Queue, drift, and default-agent observations refresh every 30 seconds. Tenant, backup, certificate, and quota observations refresh every five minutes.

## Recommended dashboards

Build one overview dashboard and keep tenant-specific backup panels on a second board.

1. **API health.** Request rate `sum(rate(hostkit_http_requests_total[5m]))`, server error rate `sum(rate(hostkit_http_errors_total{class="server"}[5m])) / sum(rate(hostkit_http_requests_total[5m]))`, and p95 latency `histogram_quantile(0.95, sum by (le) (rate(hostkit_http_request_duration_seconds_bucket[5m])))`.
2. **Process health.** `go_goroutines`, `process_resident_memory_bytes`, and `rate(process_cpu_seconds_total[5m])` for backend and agent.
3. **Hosting inventory.** `hostkit_tenants{status="active"}`, `hostkit_sites{status="active"}`, and `hostkit_tenants_over_quota`.
4. **Jobs and deploys.** `sum(hostkit_job_queue_depth{state="pending"})`, `hostkit_job_oldest_queued_seconds`, and `hostkit_job_terminal_last_hour` filtered to `deploy_release`, `site_deploy`, `backup_run`, and quota actions.
5. **Agent.** `rate(hostkit_agent_actions_total[5m])`, `rate(hostkit_agent_action_errors_total[5m])`, and `hostkit_agent_reachable`.

## Recommended alerts

Use [the Prometheus example](../deploy/prometheus/prometheus.yml) with [alert rules](../deploy/prometheus/alerts.yml). Adjust scrape targets and configure Alertmanager for external routing.

Keep the shipped alerts for agent reachability, stale monitoring, queue backlog, oldest queued job, job failure rate, dead letters, missing or failed backups, certificate expiry, quota overage, mail health, open drift, and disk pressure.

Also alert when the API server error rate stays above 5 percent for 10 minutes, when either process disappears from Prometheus, and when `hostkit_http_request_duration_seconds` p95 stays above the latency budget for the panel.

```yaml
- alert: HostKitHTTPErrorRate
  expr: (sum(rate(hostkit_http_errors_total{class="server"}[5m])) / sum(rate(hostkit_http_requests_total[5m]))) > 0.05
  for: 10m
  annotations:
    summary: HostKit API server error rate is above 5 percent
```
