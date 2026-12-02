# Site file manager

Open **Sites and domains → Files** for a provisioned site. The manager lists directories, edits UTF-8 text, uploads and downloads files, creates folders and empty files, copies regular files, moves or renames entries, changes permissions, and deletes files and empty folders after confirmation. Select or drop several files to upload them in sequence. A failed upload stops the batch and earlier files remain in place.

## Editable files and host setup

The manager operates in `CLIENTS_ROOT/<system-id>/sites/<id>/public`, which is the release 0 webroot accessible through SFTP. Provision and deploy the site to establish this directory. If a numbered release is active, use the deployment workflow to change its content. Tenant control files, other site webroots, and other SFTP directories sit outside this manager's scope.

Run the agent on Linux 5.6 or newer with `openat2` support, procfs, and permission to set the child process's UID and GID. The kernel and container seccomp profile must allow `openat2`. The Compose standalone overlay includes `SETUID` and `SETGID`. Recreate the agent after updating that overlay. Operations that allocate disk space require an enrolled native quota or a mounted tenant loop volume. Compose measurement mode supports browsing, reading, downloading, moving, permission changes, and deleting. Check quota readiness with `make doctor`.

The agent verifies the signed tenant, expected Unix account, webroot ownership and active release. It opens the webroot before switching the worker to the tenant UID and GID. The worker resolves relative paths beneath that descriptor and rejects symlinks, mount crossings, special files and multiply linked files. Permissions are limited to `0600`, `0640`, `0644`, `0700`, `0750` and `0755`, with owner traversal required for directories.

The file transfer limit is 2 MiB per file. Uploads and downloads use buffered base64 JSON. Listings report truncation after 1,000 directory entries. Copy handles single files. Directory deletion requires an empty directory. Use SFTP for larger transfers and recursive file management. ZIP creation and extraction are pending.

## API clients

Send `POST /api/v1/sites/{id}/files` with a customer key carrying `sites:write`. The request includes `operation` and a webroot-relative `path`. Use `.` for the root listing. Move and copy take `destination`, chmod takes an octal `mode` string, and delete requires `confirm: true`. Send base64 `data` for uploads and text writes. Read and download return base64 `data`. File content can include credentials, so keep request and response bodies out of integration logs. The endpoint rejects idempotency keys to keep file bodies out of the replay store.

The generated MCP tool is `post_sites_id_files`. The MCP request limit is 1 MiB including JSON and base64 overhead. Use the HTTP API for larger transfers. [Versioned API](API-V1.md) · [CLI](CLI.md)

Managed WordPress uses release 0. Its writable media files live in the site’s separate `wordpress-uploads` directory, mounted at `wp-content/uploads` in its containers. [WordPress setup and recovery](WORDPRESS.md)
