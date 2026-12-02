# Artifact deployments

Customer agents can upload a ZIP or gzip-compressed tar archive, select a build preset, inspect deployment history, and activate a retained release through API v1. Use an API key with `deploy`. Use `sites:write` to change deployment settings and `read` to follow a job link separately.

## API

Use the same HTTPS origin and bearer authentication as [API v1](API-V1.md). Paths below are relative to `/api/v1/sites/{id}`.

| Method and path | Behaviour |
| --- | --- |
| `PUT /deployments` | Stream the raw archive body using `Content-Type: application/zip` or `application/gzip`. Returns a deployment and job. |
| `GET /deployments` | List deployments for the site. |
| `GET /deployments/{dep}` | Read progress and available phase timestamps. The deployment ID is its job ID. |
| `GET /deployments/{dep}/logs?cursor=0` | Read structured lifecycle events. Send the returned `next_cursor` on the next poll, and stop when `done` is true. |
| `POST /deployments/{dep}/cancel` | Cancel a queued job or request cancellation from the agent during upload, extraction or build. Activation is the cancellation cutoff. A running rollback cannot be canceled. |
| `GET /releases` | List numbered releases, including retained and pruned history. |
| `POST /rollback` | Queue activation of the previously active release. Pass `{"release":0}` for the legacy webroot or another retained release number. |
| `PUT /deployment-settings` | Set `retain_releases` (1–20), optional `build_preset` (`none`, `npm`, `composer`), `working_dir` and `output_dir`. Omitted build fields reset to defaults. |

Upload and rollback accept `?wait=30s` and the standard idempotency header. An upload retry must use the same content type and archive bytes. The API allows one queued or running deployment per site, two per tenant and ten accepted deployments per tenant per minute. A conflicting site deployment returns 409 `deploy_in_progress`. Provide only the contents you want to deploy. With `output_dir` set, HostKit publishes only that directory, relative to archive root. The working directory also resolves relative to archive root.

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

Git sources, remote artifact URLs, Git credentials, signed deployment webhooks, and panel controls are outside the artifact API. Internet-enabled builds with private-range egress filtering and raw masked build logs are pending.
