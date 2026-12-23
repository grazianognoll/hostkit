# HostKit CLI

From the repository root, run `make cli` and place `bin/hostkit` on your PATH. The client builds with CGO disabled. CI builds it and `hostkit-mcp` for Linux amd64, Linux arm64 and macOS arm64.

Supply `HOSTKIT_API_URL` and `HOSTKIT_API_KEY` securely through your environment for ephemeral use. Run `hostkit login` to validate and persist those settings. Alternatively, pipe a key from a secret manager to `hostkit login --api-url https://panel.example --key-stdin`. The CLI stores its configuration in `~/.config/hostkit/config.json` or under `$XDG_CONFIG_HOME` if set. The file must be a regular file with mode `0600`. HTTPS is required except for loopback development. The CLI rejects `--api-key` and refuses to follow redirects.

```sh
hostkit whoami
hostkit sites create docs --runtime static
hostkit sites list --json
hostkit sites show 42
hostkit domains add 42 docs.example.com
hostkit domains verify 16 --wait
hostkit deploy 42 --git https://git.example.com/team/docs.git --ref main --wait
hostkit logs 42 --stream php --since 1h --grep "Fatal error"
hostkit logs 42 --deployment 91 -f
hostkit php get 42
hostkit php set 42 runtime_version=8.4 memory_limit=32M display_errors=off --wait
hostkit rollback 42 --release 2 --yes --wait
```

Use numeric resource IDs from the API. `deploy SITE` deploys existing site content. `deploy SITE --tar FILE` streams a gzip-compressed tar archive. Supply `--wait` for up to 60 seconds of inline job waiting. A queued response includes its identifier. Resume with `hostkit jobs wait JOB` using a key with `read` scope. For deployment status with a deploy-only key, use `hostkit api GET /sites/42/deployments/91`.

`logs SITE` reads recent runtime logs. `-f` polls every five seconds. Runtime logs are bounded text snapshots and may overlap between polls. Use `--stream access|error|php`, `--since` and `--until` with RFC3339 timestamps or relative durations such as `1h`, and `--grep` for literal matching. Redirect the command output to save a text file. Deployment logs use API event cursors and finish when the deployment ends.

`php set SITE key=value ...` updates the listed overrides. Leave the value empty to reset an override, for example `hostkit php set 42 memory_limit=`. Use `extensions=intl,gd,zip` to set the optional module list and `extensions=` to clear it. `--wait` can return a pending job if application takes longer than the wait window. Check the job before assuming a live site has changed. [PHP settings](WEBSITES.md#php-settings)

| Area | Commands |
| --- | --- |
| Sites | `sites list`, `sites create NAME`, `sites show SITE`, `sites delete SITE --yes` |
| Environment | `env list SITE`, `env set SITE NAME`, `env unset SITE NAME --yes` |
| Databases | `db list`, `db create NAME --engine mysql`, `db user NAME --engine mysql`, `db grant DATABASE USER --privilege SELECT` |
| Mail | `mail domains` (includes webmail URL when configured), `mail domain HOSTNAME`, `mail mailbox DOMAIN LOCAL_PART`, `mail alias SOURCE DESTINATION`, `mail webmail MAILBOX` |
| Domains | `domains add SITE HOSTNAME`, `domains verify DOMAIN` |
| Backups | `backups run`, `backups list`, `backups list --target local`, `backups restore KIND RESOURCE TARGET SNAPSHOT MODE --yes` |
| Cron | `cron list`, `cron show ID`, `cron create SCHEDULE`, `cron update ID`, `cron run ID`, `cron delete ID --yes` |
| Jobs | `jobs wait JOB --timeout 60s` |
| Raw API | `api METHOD PATH [--data JSON|@FILE|-]` |

Pipe database, mailbox and environment values on stdin. `env set` replaces an existing variable. Use `--create` to add a variable and `--public` if the value may be read back. Backups use `--destination ID` or `--mailbox ID` when required by the [restore mode](BACKUP.md). Review the release or snapshot before confirming a rollback or restore.

The raw API command accepts v1-relative paths beginning with `/`, full `/api/v1/…` paths, and `/llms.txt`. For a request body containing secrets, use `--data -` for stdin or `--data @FILE` with a private file. Raw mutations and destructive commands need `--yes` in scripts. On destructive raw routes also supply the API's own `confirm` query or JSON argument. Writes receive a fresh idempotency key where supported. Before rerunning an interrupted write, check the resource or job first. A new invocation gets a new replay key.

Human mode shows tables or log text. Pass `--json` for compact API envelopes on stdout and JSON errors on stderr. Log follow mode emits one JSON object per response. One-time credentials in API results require secure handling.

## Cron jobs

`cron create` reads one command line from stdin. Use a private file or a secret manager for commands containing sensitive values. `cron update` reads a new command only when given `--command-stdin`.

```sh
printf '%s\n' 'php tasks/cleanup.php' | hostkit cron create '*/15 * * * *' --site 42 --timezone UTC --timeout-seconds 90
hostkit cron update 12 --schedule '@daily' --enabled true
hostkit cron run 12
hostkit cron show 12 --json
hostkit cron delete 12 --yes
```

Omit `--site` on create for a tenant-wide job, or pass `--tenant-wide` on update to clear the binding. `cron list` uses `read` and supports `--limit` and `--cursor`. Other cron subcommands use `sites:write`. A run request queues execution. Use `cron show` to read its latest status and output. [Cron jobs](CRON.md)

## Exit status

| Exit | Meaning |
| --- | --- |
| 0 | Successful response or queued without waiting |
| 1 | API, transport, or terminal job error |
| 2 | Invalid usage or missing confirmation |
| 3 | Missing or rejected credential, scope, or permission |
| 4 | Resource unavailable to this account |
| 5 | Rate or quota limit |
| 6 | The job was still running when the wait ended |

Use `hostkit --help` for flags. Enable completion with `source <(hostkit completion bash)` in Bash or `source <(hostkit completion zsh)` in Zsh. [Customer API](API-V1.md)

### Customer deletion

Use an administrator key with `admin:write`. Run `hostkit tenants preview TENANT_ID` to review the inventory or check progress. Run `hostkit tenants delete TENANT_ID --confirm NAME` with the exact customer name. The ID is optional when selecting by exact name. Use the ID to pin a previously reviewed customer on retry. Backups are kept for the retention window by default. Add `--purge-backups` to forget and prune them during deletion. Retry with the same name and backup choice after resolving a failed step. [Customer deletion](TENANT-DELETION.md)

## Site files

Use the generic API command with a key that has `sites:write`. This example lists the release 0 webroot for site 42.

```sh
hostkit api POST /sites/42/files --data '{"operation":"list","path":"."}' --yes
```

Supply bodies with file content through `--data -` or `--data @path` to keep them out of command arguments. The generic CLI limits file and stdin JSON to 1 MiB. [File operations and limits](FILES.md)

## Notification preferences

```sh
hostkit notifications get
hostkit notifications set --quota=false --certificate=true
```

Use a customer key with `read` for retrieval and `notifications:write` for updates. Supply at least one flag to `set`. [Customer notifications](NOTIFICATIONS.md)

### WordPress

```sh
hostkit wordpress install 42 "My blog" site-admin operator@example.com --locale fr_FR --yes
hostkit wordpress status 42
hostkit wordpress versions 42
hostkit wordpress update 42 --yes
hostkit wordpress update 42 --major --plugins --themes --wait --yes
hostkit wordpress password 42 --yes
hostkit wordpress resume 42 --yes
hostkit wordpress staging create 42 staging.example.com --basic-auth --wait --yes
hostkit wordpress staging status 42
hostkit wordpress staging password 42 --yes
hostkit wordpress staging push 42 both "My blog" --wait --yes
hostkit wordpress staging resume 42 --yes
hostkit wordpress staging delete 42 --wait --yes
```

Staging commands target the live site ID. For push, pass `files`, `database`, or `both` followed by the exact live site name. Use `staging status` for job progress and `staging resume` after correcting a host failure. With `--basic-auth`, retrieve the generated HTTP password once after clone completion.

The update command defaults to minor core releases. `--major` allows a major core upgrade, and `--plugins` and `--themes` add WordPress.org extension updates. Use `wordpress status` for the outcome and rollback reason. After correcting a failed automatic restore, use `wordpress resume` to retry that restore.

The `versions` command reports available core, plugin, and theme updates from WordPress.org. Pass `--confirm-overwrite` when intentionally replacing a non-empty webroot. Use `password` only when ready to save the credential, since it consumes the saved result. [WordPress setup and recovery](WORDPRESS.md)

## Stripe billing

`hostkit billing invoices` uses a customer key with `billing:read`. Pass `--offset` with the preceding response’s `next_offset` for more history. Values in each invoice use the indicated currency’s minor units.

Use `hostkit login --admin` and `hostkit whoami --admin` with an administrator key. Listing coupons requires `admin:read`. Creating or archiving requires `admin:write`.

```sh
hostkit admin coupons list
hostkit admin coupons create once --percent-off 12.5 --name "Launch offer" --plan-ids 2,3
hostkit admin coupons create repeating --amount-off 500 --currency usd --months 3
hostkit admin coupons archive COUPON_ID --yes
```

List pagination uses `--starting-after` with the last item ID when `has_more` is true. Create also accepts `--max-redemptions` and `--expires-at` as Unix seconds. [Stripe billing setup](BILLING.md)
