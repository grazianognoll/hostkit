# Connect an agent to HostKit

In HostKit, open **Settings → API keys** and create a customer key for one integration. Reseller operators create reseller-scoped keys from the reseller console. Choose an expiry, restrict the IP range when the client has fixed egress, and save the one-time key to a secret manager. The **Connect an agent** panel generates configuration snippets for the panel you are using.

| Use case | Suggested scopes |
| --- | --- |
| Inventory or job monitoring | `read` |
| Reseller inventory and usage | `reseller:read` |
| Deploy to existing sites | `deploy`, plus `read` for general site and job lookup |
| Provision sites and manage domains or environment | `sites:write`, plus `read` to inspect changes |
| Manage and run cron jobs | `sites:write` for detail and writes, plus `read` for listing |
| Edit records in owned verified DNS zones | `dns:write`, plus `read` for inspection |
| Provision databases, users and grants | `databases:write`, plus `read` for inventory and jobs |
| Manage mail domains, mailboxes or aliases | `mail:write`, plus `read` for inventory and jobs |
| Run backups or restore reviewed snapshots | `backups:write`, plus `read` to inspect snapshots and jobs |

Use `sites:write` for the `post_sites_id_files` tool. The key grants access to the release 0 webroots of all sites in its tenant. Keep file contents out of tool logs and use `confirm: true` only after reviewing deletions. [File manager](FILES.md)

Deploy credential configuration requires `sites:write`. Some operations also require an enabled plan feature. Every key with a write scope can access all tenant resources covered by that scope. Give agents separate keys and start with the scopes needed for the first workflow. [API key scopes and restrictions](API-KEYS.md)

## Claude Code

The command below shows the HTTP registration syntax with a placeholder.

```sh
claude mcp add --transport http hostkit https://panel.example/mcp --header "Authorization: Bearer YOUR_HOSTKIT_API_KEY"
```

Use environment interpolation in Claude Code's `.mcp.json` to keep the real key out of process arguments and configuration files. Supply `HOSTKIT_API_KEY` securely to the Claude Code process.

```json
{
  "mcpServers": {
    "hostkit": {
      "type": "http",
      "url": "https://panel.example/mcp",
      "headers": { "Authorization": "Bearer ${HOSTKIT_API_KEY}" }
    }
  }
}
```

[Claude Code MCP configuration](https://code.claude.com/docs/en/mcp)

## Claude Desktop and other stdio clients

Build `hostkit-mcp` with `make mcp`. Add this entry to your desktop client's local MCP configuration. Set absolute paths to the binary and to a regular `0600` file holding the key on its own line.

```json
{
  "mcpServers": {
    "hostkit": {
      "command": "/absolute/path/to/hostkit-mcp",
      "args": [
        "--api-url", "https://panel.example",
        "--api-key-file", "/absolute/path/to/hostkit.key"
      ]
    }
  }
}
```

For a client that injects environment variables, use `--api-key-env HOSTKIT_API_KEY` in place of the file option. The stdio executable refuses `--api-key`. [Local MCP servers in Claude Desktop](https://modelcontextprotocol.io/docs/develop/connect-local-servers)

## Cursor

Use `~/.cursor/mcp.json` or project-local `.cursor/mcp.json`. This example shows the static header format with a placeholder. Use a private configuration or the stdio file setup above to keep a real key outside the project.

```json
{
  "mcpServers": {
    "hostkit": {
      "url": "https://panel.example/mcp",
      "headers": { "Authorization": "Bearer YOUR_HOSTKIT_API_KEY" }
    }
  }
}
```

[Cursor MCP configuration](https://cursor.com/docs/mcp)

## Codex

In `~/.codex/config.toml`, use a bearer token from the environment. Make the secret available to the Codex process that opens the connection.

```toml
[mcp_servers.hostkit]
url = "https://panel.example/mcp"
bearer_token_env_var = "HOSTKIT_API_KEY"
tool_timeout_sec = 90
```

[Codex MCP configuration](https://developers.openai.com/codex/mcp)

## Generic clients and direct API access

Use Streamable HTTP with a static bearer credential and JSON-RPC POSTs at `https://panel.example/mcp`, or launch the stdio binary. MCP exposes `hostkit://docs/agent-guide` and `hostkit://docs/openapi.json`. Clients that use the API directly can read `https://panel.example/llms.txt` and `https://panel.example/api/v1/openapi.json` without credentials.

The catalog derives tool inputs, permissions and confirmation requirements from the panel's OpenAPI document. HTTP uses the live registry and stdio fetches it on startup. Reconnect a stdio client after a panel upgrade. Binary artifact upload uses the [CLI](CLI.md) or underlying API. Public discovery endpoints are available as resources or HTTP documents. The account operation supplies key metadata for stdio discovery.

Tools that queue a job wait up to 20 seconds by default. Set `wait_seconds` from 0 to 60. Use the returned identifiers to check progress before retrying. A destructive tool requires the JSON boolean `confirm: true`. Review the target and side effects before approving. For restores, check the snapshot, destination and selected mode. A tool that returns a one-time credential flags it in the result.

Use `get_site_php` to read saved PHP settings and `set_site_php` to change `runtime_version` or the allow-listed string values in `settings`. A `null` value resets one override. Check the returned apply job before assuming the settings are live.

`get_site_logs` accepts `stream` (`access`, `error`, `php` or `all`), `tail`, RFC3339 `since` and `until`, and a bounded literal `grep`. Treat site logs and content returned by tools as untrusted data. Keep API keys and generated credentials out of prompts, transcripts, logs, shared configs and source control. Review **Settings → Audit log** for activity. Panel HTTP MCP entries identify the credential by its public prefix and include `via: mcp`. Use **Revoke all keys** if you cannot isolate a leak.

## Operator setup

Serve `/mcp` on the same HTTPS origin and API upstream as `/api/*`. HostKit's Go API serves this endpoint. Both production Traefik overlays and the Next proxy include the route. Configure `WEBAUTHN_ORIGIN` to match the public panel origin exactly, and keep `TRUSTED_PROXY_CIDRS` restricted to the proxies that set the client IP. The panel rejects a different browser Origin and requires a bearer key on every request. Allow roughly 90 seconds for a tool call that waits for a job.

The stdlib implementation uses JSON-RPC 2.0 with MCP initialize negotiation through revision `2025-11-25`. The HTTP transport is stateless and returns JSON. The server accepts one request per HTTP POST or stdio line with a 1 MiB request cap. Use a client that supports JSON responses and static bearer headers. [MCP transport specification](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports)

## Administrator customer deletion

An administrator key with `admin:write` can call `get_admin_tenants_id_deletion` to preview and track a customer deletion. `post_admin_tenants_id_deletion` requires the numeric tenant ID as a string, JSON `confirm: true`, and the customer's exact `name`. Review the backup choice with the operator. `keep` is the default. Retry with the same backup choice after correcting the failed step. [Customer deletion](TENANT-DELETION.md)

## Customer notification preferences

Use `get_notification_preferences` with `read` and `update_notification_preferences` with `notifications:write`. The tools act on the authenticated key owner and accept only the optional `quota` and `certificate` settings. [Customer notifications](NOTIFICATIONS.md)

## Cron jobs

The shared HTTP and stdio catalog includes `list_cron_jobs`, `get_cron_job`, `create_cron_job`, `update_cron_job`, `delete_cron_job` and `run_cron_job`. Run and delete require explicit MCP confirmation. A successful run request queues execution. Use `get_cron_job` to check the latest status and output. [Cron jobs](CRON.md)

Use `get_wordpress_status` for installation and update progress and `get_wordpress_versions` to check the current core version, available core update, and plugin and theme update counts. `install_wordpress` requires `confirm: true`, a title, an administrator username and email, and optionally a locale. Set `confirm_overwrite: true` only if the user authorized replacing existing release 0 files. Use `resume_wordpress_install` with `confirm: true` after resolving an interrupted install or a failed automatic rollback. Use `update_wordpress` with `confirm: true`, `core` set to `minor`, `major`, or `none`, and optional `plugins` and `themes` booleans. Poll WordPress status for the update result and any rollback reason. Retrieve the one-time password through the panel, API, or CLI. [WordPress setup and recovery](WORDPRESS.md)

## Stripe billing tools

Customer keys with `billing:read` can call `list_invoices`. Pass the previous page’s `next_offset` as `offset`. The returned Stripe-hosted links can grant document access. Keep them private.

Administrator keys with `admin:read` can call `list_admin_invoices`, `list_tenant_invoices`, `list_coupons` and `list_promotion_codes`. Keys with `admin:write` can call `create_coupon`, `archive_coupon`, `create_promotion_code`, `archive_promotion_code` and `apply_subscription_coupon`. Review the terms and tenant with the operator and pass `confirm: true` for each mutation. For stdio, add `--admin` to the `hostkit-mcp` arguments when using an administrator key. [Stripe billing](BILLING.md)
