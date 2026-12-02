# Site deployments

Customer agents can deploy a Git revision or upload a ZIP or gzip-compressed tar archive, select a build preset, inspect deployment history, and activate a retained release through API v1. Use an API key with `deploy`. Use `sites:write` to change deployment settings and `read` to follow a job link separately.

## API

Use the same HTTPS origin and bearer authentication as [API v1](API-V1.md). Paths below are relative to `/api/v1/sites/{id}`.

| Method and path | Behaviour |
| --- | --- |
| `POST /deployments` | Queue a Git release. Send `{"source":{"type":"git","url":"https://github.com/org/repo.git","ref":"refs/heads/main"}}`. Add `source.subdir` to publish from a repository subtree or top-level `build_preset` to override the preset for this deployment. |
| `GET /deploy-credential` | Read configuration and any SSH public key. Requires `deploy`. |
| `PUT /deploy-credential` | Set a credential for one repository, or replace the existing one. Requires `sites:write`. |
| `DELETE /deploy-credential` | Remove the stored credential. Requires `sites:write`. |
| `GET /deploy-webhook` | Read the configured repository, branch, provider and hook path. |
| `PUT /deploy-webhook` | Enable or rotate a GitHub or GitLab push hook. The new secret is returned once. |
| `DELETE /deploy-webhook` | Disable the hook and revoke its URL. |
| `PUT /deployments` | Stream the raw archive body using `Content-Type: application/zip` or `application/gzip`. Returns a deployment and job. |
| `GET /deployments` | List deployments for the site. |
| `GET /deployments/{dep}` | Read progress and available phase timestamps. The deployment ID is its job ID. |
| `GET /deployments/{dep}/logs?cursor=0` | Read structured lifecycle events. Send the returned `next_cursor` on the next poll, and stop when `done` is true. |
| `POST /deployments/{dep}/cancel` | Cancel a queued job or request cancellation from the agent during Git fetch, upload, extraction or build. Activation is the cancellation cutoff. A running rollback cannot be canceled. |
| `GET /releases` | List numbered releases, including retained and pruned history. |
| `POST /rollback` | Queue activation of the previously active release. Pass `{"release":0}` for the legacy webroot or another retained release number. |
| `PUT /deployment-settings` | Set `retain_releases` (1–20), optional `build_preset` (`none`, `npm`, `composer`), `working_dir` and `output_dir`. Omitted build fields reset to defaults. |

Git deploy, upload and rollback accept `?wait=30s` and the standard idempotency header. An upload retry must use the same content type and archive bytes. The API allows one queued or running deployment per site, two per tenant and ten accepted deployments per tenant per minute. A conflicting site deployment returns 409 `deploy_in_progress`. Provide only the contents you want to deploy. With `output_dir` set, HostKit publishes only that directory, relative to archive root. The working directory also resolves relative to archive root.

The log endpoint contains bounded lifecycle messages. Agent phase timestamps become available when the agent responds. Build process stdout and stderr are discarded, so source code or tool output cannot disclose values through these logs. Build-time environment variables from the site are not supplied to the build.

## Release layout and recovery

The existing `sites/<id>/public/` directory is release 0. Numbered releases publish to `sites/<id>/releases/<n>/public/`. The agent changes the site’s relative `current` link with a single rename and regenerates the webroot bind in the site manifest. Running services are recreated and checked. For a draft or stopped site the release is used at the next normal deploy or start.

If recreation fails, the agent restores the prior pointer and manifest and tries to recreate the prior services. Check the runtime and the `current` link after an agent crash, lost response, or failed recovery. If the agent and database disagree on the active release, subsequent release operations fail closed until an operator reconciles them. The agent keeps the active release, the immediately previous release, and release 0. The default is five previous numbered releases, configurable with the per-site setting. Operators can set a plan default in the panel database by upserting `site_deployment_plan_settings(plan_id, retain_releases)`. An explicit site setting takes precedence.

Web backups snapshot the active webroot under the same `public` snapshot entry used by legacy backups. Replace restores a legacy or numbered snapshot into the active webroot. It replaces that release’s files in place, so the deployment artifact digest describes the original uploaded artifact. A snapshot does not preserve release history.

## Operator setup

Apply the matching deployment migration and upgrade the API and agent together. Set `HOSTKIT_DEPLOY_SPOOL` for each API and job worker process to an absolute directory owned by the API service user with mode 0700. For multiple API processes this directory must be shared, durable and accessible with the same service UID. Size the spool volume for concurrent requests and pending uploads. Agent upload staging uses its system temporary directory. Clean up orphaned spool files from interrupted operations after checking that no pending or running job references them. Keep the production agent’s authenticated HTTPS transport and signing configuration enabled.

Set `HOSTKIT_DEPLOY_UPLOAD_BYTES` on API and agent to override the 256 MiB compressed cap, up to 1 GiB. Align proxy body limits and timeouts with the upload path. Agent extraction caps the decoded data at 1 GiB, entries and implicit directories at 20,000, and expansion at 200×. ZIP accepts single-disk ZIP32 with bounded metadata. Tar accepts a single gzip member and bounded decoded padding. Links, special files, privileged modes and archive traversal are rejected.

A build requires an enforced tenant disk quota. In systemd mode configure and enroll the tenant on the supported quota filesystem. In container mode the tenant requires a mounted loop-backed volume and the Docker daemon must see the same mount path. Install trusted, digest-pinned build images into the host daemon and set `HOSTKIT_BUILD_NODE_IMAGE` or `HOSTKIT_BUILD_COMPOSER_IMAGE` on the agent. Runtime presets use Node 22 and Composer 2 images selected by the operator. The image must include its preset tool and any necessary offline dependency cache. Builds never pull an image during a deployment.

Both host modes run builds on Docker's isolated `none` network. The container cannot resolve or reach package registries or private services. It runs as the tenant UID, with a read-only root filesystem, a writable staged checkout, bounded tmpfs, dropped capabilities and no Docker socket. The build container uses the smaller of the per-container and tenant runtime budgets, capped at two CPUs, 2 GiB, 256 PIDs and ten minutes. Package installation needs dependencies available offline. Deploy an already-built archive when an offline build is impractical.

## Git deployment setup

Git is enabled only on a systemd-mode Linux agent with a local Docker daemon at `/var/run/docker.sock` and a shared view of the agent’s temporary directory. Container host mode refuses Git jobs. Artifact deployment remains available in both host modes.

1. Build and publish the trusted fetch image from `deploy/git-fetch.Dockerfile`, install it into the local daemon, and set `HOSTKIT_GIT_FETCH_IMAGE` to its repository and immutable `@sha256:` digest. HostKit never pulls it during a job.
2. Set `HOSTKIT_GIT_ALLOWED_HOSTS` to a space-separated list of approved public Git DNS names. Set `HOSTKIT_GIT_DENY_CIDRS` to the space-separated CIDRs for local infrastructure that may have public addresses, including panel ingress, database, Docker, VPN and any cloud/NAT front doors. The agent also excludes directly attached networks and built-in special-use ranges. Keep the list current as addresses or routing change.
3. For SSH, set `HOSTKIT_GIT_KNOWN_HOSTS` to an absolute path to an operator-controlled OpenSSH known-hosts file. Install independently verified host public keys under the original hostname. The file must be regular and writable only by its trusted owner.
4. Apply the Git deployment migration for your storage backend and upgrade the API, worker and agent together. Keep the matching `HOSTKIT_SECRET_KEY` on the API and workers and keep authenticated HTTPS enabled on the agent. Forward `POST /hooks/deploy/...` to the same public HTTPS API upstream. Exclude this path and its authentication headers from proxy access logs.

Use canonical HTTPS URLs on port 443 or SSH URLs with user `git` on port 22. SCP-style `git@host:org/repo.git` is accepted and normalized to `ssh://git@host/org/repo.git`. Prefer full branch or tag refs when the names are ambiguous. A full commit ID works when the Git server allows fetching that object. Use a full commit ID for Git repositories with SHA-256 object IDs. Public HTTPS needs no credential. For private HTTPS send `{"kind":"https","url":"https://github.com/org/repo.git","token":"..."}` with a read-only token. The fetcher uses HTTP Basic with username `oauth2`, so use a provider token compatible with that username. SSH sends `{"kind":"ssh","url":"git@github.com:org/repo.git"}` and returns the public deploy key to install on the repository with read-only access. You can also supply an unencrypted Ed25519 `private_key`. A stored credential is used only for the exact normalized repository URL. Credential replacement or deletion affects jobs that have yet to read the credential.

The agent runs Git in a short-lived, read-only Docker container with `--network none`, the tenant UID, no capabilities, no Docker socket, and a bounded tmpfs. A per-deployment Unix socket is the only route out. The host broker resolves the operator-approved Git hostname before launch and again for every connection, rejects the whole answer if any address is denied, and connects to a checked numeric IP. HTTPS certificate and SSH host-key checks still use the requested hostname. HTTPS redirects are rejected. The socket cannot select another destination or port. Tenant build containers never receive the socket or credentials and continue to run offline.

Git fetches one revision to a bare repository at depth 1. Hooks, automatic tag fetching, and submodule fetching are disabled. The fetch has four minutes, up to 512 MiB of tmpfs subject to the tenant memory budget, the normal compressed artifact cap, and a two-fetch agent limit. The exported tree goes through the same archive validator as uploads. Git credentials are encrypted in storage and passed only through the signed agent request and fetcher stdin. Git process output does not enter deployment logs. Successful Git releases record the normalized repository URL, requested ref and actual commit ID.

## Push webhooks

In the panel, open **Sites and domains**, choose a site, and open **Deployments**. Enter the canonical clone URL and branch, select GitHub or GitLab, then enable the webhook. Copy the URL and the one-time secret into the provider and subscribe to push events. In API v1 send `{"url":"https://github.com/org/repo.git","branch":"main","provider":"github"}` to `PUT /deploy-webhook`. Use the API origin plus the returned `path`. Repeating the PUT rotates both the URL and secret. This operation rejects idempotency keys so the one-time secret cannot be replayed from the API cache.

GitHub requests use `X-Hub-Signature-256` over the raw body. GitLab requests use the provider’s HTTPS secret-token mode and a constant-time comparison of `X-Gitlab-Token`. A delivery must identify the configured repository and branch and name its new head commit. The GitHub payload’s repository push time or GitLab’s webhook timestamp must be within 15 minutes in the past and 5 minutes in the future. When the provider omits that timestamp, HostKit uses the matching head commit’s timestamp. Queue older revisions manually if the provider omits the push time. The worker queues the pushed SHA, so a later branch update cannot silently change the intended revision.

The API limits request bodies to 256 KiB and rate limits incoming requests per source IP. It records both the delivery ID and payload digest for 24 hours, atomically with admitting the deployment. The normal site and tenant deployment limits also apply. Invalid, stale, replayed, disabled and busy requests return the same 404. A 202 means a job was queued. Check **Deployments** for progress. [GitHub push payload](https://docs.github.com/en/webhooks/webhook-events-and-payloads#push), [GitLab push events](https://docs.gitlab.com/user/project/integrations/webhook_events/#push-events)

The panel lists recent deployments and releases, polls lifecycle logs, provides confirmed rollbacks, and manages deploy credentials and hooks. Remote artifact URLs, internet-enabled package builds, and raw masked build process logs are pending.
