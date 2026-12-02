# Customer notification emails

HostKit can submit customer email through a dedicated system mailbox on Mailcow or Docker Mailserver. The panel API submits email independently of the agent and customer mailbox provisioning.

## Configure SMTP

1. Create a mailbox such as `notifications@example.com` on the mail server. Allow it to send as the configured From address. Publish the sender domain's SPF, DKIM and DMARC records and verify they align with the actual mail server. See [Mail DNS](EMAIL.md).
2. Set the following values in the backend environment. The base Compose file forwards them from `.env`. Keep the deployment environment file private. For a password file, mount it read-only into the backend container where its runtime UID can read it. Use the path inside the container for `HOSTKIT_SMTP_PASSWORD_FILE`.
3. Run the normal HostKit migrations, then restart the API. In **Admin → Notifications**, send a test to an address you control. Check for `sent`, then verify receipt and authentication results in the destination mailbox.

| Backend variable | Value |
| --- | --- |
| `HOSTKIT_SMTP_HOST` | Mail server DNS name matching its TLS certificate. Leave empty to disable submission. |
| `HOSTKIT_SMTP_PORT` | `587` (default, requires STARTTLS) or `465` (implicit TLS). |
| `HOSTKIT_SMTP_USERNAME` | System mailbox SMTP login. |
| `HOSTKIT_SMTP_PASSWORD` / `HOSTKIT_SMTP_PASSWORD_FILE` | Exactly one password source. A file may end in a newline. |
| `HOSTKIT_SMTP_FROM` | Authorized sender address, for example `notifications@example.com`. |
| `HOSTKIT_PUBLIC_URL` | Public HTTPS panel origin, for example `https://panel.example.com`. Use the same origin as `WEBAUTHN_ORIGIN`. |
| `HOSTKIT_NOTIFICATION_PRODUCT` | Display name, default `HostKit`. |
| `HOSTKIT_NOTIFICATION_LOGO_URL` | Optional HTTPS logo URL. |
| `HOSTKIT_NOTIFICATION_SUPPORT` | Optional support email address. |
| `HOSTKIT_SECRET_KEY` | Existing stable HostKit encryption key. Required with SMTP enabled. Keep it available for pending deliveries after a restart. |

SMTP submission uses the backend's trusted CA store, validates the peer hostname and requires TLS 1.2 or newer. Each transaction has a 20-second deadline and each message is limited to 64 KiB. Mail content uses UTF-8 text and HTML alternatives.

## Set account addresses and preferences

- New tenants can receive welcome emails when an administrator supplies a notification email in **Admin → Tenants → Create tenant**. **Email a password setup link** creates an account with a random internal password and emails a 30-minute setup link.
- For existing client or admin accounts, use **Admin → Notifications → Account notification address**. Verify ownership through a trusted channel before assigning an address. The assigned mailbox can receive password reset links. Changing or clearing the address invalidates unredeemed tokens. Assign panel recovery addresses separately for seeded administrators and imported cPanel accounts.
- Customers use **Settings → Notifications** to opt out of quota or certificate email. Welcome, password reset, billing and service status notices are always eligible. Administrators can see the 100 most recent delivery records.
- The sign-in page accepts the exact account username for **Forgot password** and returns the same acknowledgement for all submissions. Request admission is rate-limited per IP on each API instance and uses a bounded in-memory queue. Token issuance is limited to once per account per five minutes across instances. After issuance, the outbox is durable. Password resets revoke existing sessions and preserve enabled MFA and admin MFA enrollment requirements. Reset tokens are single-use, expire after 30 minutes and are hashed in the credential store. Links place the token in a URL fragment and are encrypted in the outbox.

## Delivery and recovery

- Stripe notices require Stripe billing. Receipts and failed payment notices link to the cached Stripe hosted invoice URL when available. Receipts are deduplicated per invoice and failed payment notices per payment attempt. Grace notices and messages without a hosted URL link to the panel Billing page. Suspension and restoration notices are emitted after the agent confirms the service status change.
- The tenant monitor checks disk, managed databases, Mailcow-compatible mailbox and mail-domain usage, and verified active domains. Quota thresholds are 80% and 100%. A resource can repeat each threshold after 24 hours while still above it. A measured drop below a threshold rearms it. Certificates within 14 days of expiry, including expired certificates, can trigger one notice per domain every 24 hours. Missing observations leave the prior state in place.
- An absent or disabled SMTP transport, a missing recipient, or an opt-out records a skipped delivery. Skipped deliveries stay skipped after reconfiguration. The worker rechecks the assigned address and preferences before each submission.
- The outbox deduplicates event keys and limits each recipient to one submission attempt per ten seconds. Definite transient failures retry with exponential backoff starting at 30 seconds, with up to six attempts. Permanent and exhausted failures are marked `dead`. Pending password links expire with their token. Other event emails expire after seven days and test emails after one hour.
- SMTP has a gap between relay acceptance and recording the result in the database. When the result is uncertain, including a crash during submission, HostKit records a dead letter without replaying the message. Use the relay logs to resolve the result and generate a fresh reset or test if needed. `sent` means the relay accepted the message. Terminal rows retain delivery metadata and the deduplication key. Template parameters, including encrypted links, are cleared when a row reaches a terminal state.

## API and automation

- `GET /api/v1/notifications/preferences` uses `read`. `PATCH /api/v1/notifications/preferences` uses `notifications:write` and accepts either or both Boolean fields `quota` and `certificate`. Both operations act on the API key owner.
- MCP exposes `get_notification_preferences` and `update_notification_preferences` with the same scopes.
- CLI examples are `hostkit notifications get` and `hostkit notifications set --quota=false --certificate=true`.
- `GET /api/admin/notifications` lists deliveries. `POST /api/admin/notifications` accepts `{"recipient":"operator@example.com"}` to queue a test. `PUT /api/admin/notifications/contact` accepts `{"username":"account","address":"owner@example.com"}`. An empty address clears the contact. These endpoints require a direct admin session and CSRF protection for writes.
