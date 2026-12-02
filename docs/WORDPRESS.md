# WordPress on HostKit

HostKit installs WordPress 7.1.5 into release 0 of a published PHP site. Use **Sites and domains → WordPress** to enter the site title, administrator username and email, and an optional locale such as `fr_FR`. Leave the locale blank for English (US). A non-empty webroot requires explicit replacement confirmation. The WordPress tab shows progress and provides a one-time **Show administrator password** button when installation succeeds.

## Operator setup

- Apply the panel migrations and keep `HOSTKIT_SECRET_KEY` stable across API and worker restarts. The install job and its one-time result use that key.
- Build the [extended PHP image](WEBSITES.md#php-settings) for the site's PHP version on its Linux Docker host. Rebuild existing images to pick up WP-CLI 2.12.0. The Dockerfile pins its official release asset and verifies its SHA-512 digest during the build.
- Publish the PHP site and point an active, verified domain at HostKit. The installer selects a verified hostname deterministically, follows any active apex or www canonical rule, and saves the HTTPS URL as WordPress's site address. Keep that hostname and routing in place during installation.
- The tenant needs room in its plan for one database, one database user, and the staged site files. The site must have its normal MySQL bridge and enough space to stage the verified release alongside existing files. The PHP allocation must allow at least 64 MiB per worker within HostKit limits. The installer adjusts the default worker count to fit and temporarily borrows the PHP-FPM allocation, so an install may interrupt PHP requests.
- The agent needs HTTPS access to `downloads.wordpress.org`. The optional `HOSTKIT_WORDPRESS_MIRROR` agent environment variable points to an operator-controlled directory with `wordpress-7.1.5.zip` for English and, for example, `fr_FR/wordpress-7.1.5.zip` for French. Mount the directory read-only if the agent runs in Compose. The agent still retrieves the published SHA-1 digest over HTTPS. It rejects redirects to other hosts, uses the Git deployment address guard and `HOSTKIT_GIT_DENY_CIDRS`, and bounds download and extraction. [Official release archive](https://wordpress.org/download/releases/)

## How installation works

The leased `wordpress_install` job checks the webroot, provisions a dedicated managed MySQL database and user, grants access, and applies the site's PHP settings with mysqli, gd, intl, zip, exif, and opcache. It checkpoints each successful phase. The agent verifies and safely extracts the release in private staging, generates salts and a tenant-owned `0640` `wp-config.php`, then runs WP-CLI as the tenant UID on the site's database network. The short-lived container uses the same image as PHP-FPM and has a read-only root, resource limits, dropped capabilities, and no Docker logs. The installer passes the generated administrator password over stdin and verifies the credentials before publishing the site.

The job uses encrypted input and redacts it on completion. The administrator password is stored as an encrypted, one-time result. A successful claim consumes it even if the client disconnects before reading the response. Use WordPress's normal administrator password recovery if needed. The managed database password remains in `wp-config.php` for WordPress to use.

PHP-FPM mounts only the site's dedicated `wordpress-uploads` directory read-write at `wp-content/uploads`. Nginx mounts that directory read-only, serves it statically, and blocks PHP-like requests under uploads. The rest of the webroot is read-only inside both containers. SFTP and the file manager expose release 0 and its uploads mountpoint, while the underlying media files live in `sites/<site-id>/wordpress-uploads`. Avoid removing or replacing the `wp-content/uploads` mountpoint. The configuration disables dashboard file editing. It sets `FS_METHOD` to `direct` and minor core auto-updates in WordPress, but the read-only runtime prevents dashboard changes to core, themes, and plugins.

## Checking available updates

On an active managed WordPress site, select **Check for updates** in the WordPress tab. HostKit runs pinned `wp core version` in a temporary read-only container with networking disabled. The agent sends the installed version to `api.wordpress.org` over HTTPS using the same DNS pinning and address restrictions as release downloads. Permit outbound HTTPS to that hostname on the agent host. A connectivity failure leaves the installed version visible and reports that the update check is unavailable.

A second read-only WP-CLI runner uses the site’s internal MySQL network to count available plugin and theme updates. A private socket relays extension metadata requests to the official WordPress.org endpoints using pinned HTTPS. The count covers updates reported by WordPress.org. A failed extension check displays an unavailable message and preserves any count already returned. The API, CLI, and MCP expose the same results.

## Recovery and limits

The worker retries interrupted steps using the same credentials and reservations. After retries are exhausted, correct the host problem and use **Resume WordPress installation** or the equivalent API, CLI, or MCP operation. If the initial empty-webroot check failed, clear the webroot or explicitly confirm replacement and start the install again. Failed installs that reached provisioning retain their managed resources for resume. If a site is deleted, the regular site archive policy applies to its files and the database and user can be removed through the panel's database management.

An explicitly replaced webroot is retained in the agent-controlled `sites/<site-id>/.wordpress-<job-id>/previous-public` directory for operator recovery. It counts against disk quota. This is file preservation during initial installation. Managed core, plugin, and theme updates, automatic rollback, staging clone, and push to live are pending. Git and archive releases are unavailable for managed WordPress sites.

See the [API](API-V1.md), [CLI](CLI.md), and [MCP tool guide](AGENTS.md) for remote operation.
