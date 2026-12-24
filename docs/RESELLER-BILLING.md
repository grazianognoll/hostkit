# Reseller commercial billing

Reseller downstream billing stays offline and manual until Stripe Connect is configured. Operator-to-reseller wholesale settings from Phase 2 remain independent of customer checkout.

When Connect is enabled, a reseller can onboard a Stripe Express account. Customer plan checkout and the billing portal then run on that connected account. HostKit takes the platform fee from `application_fee_bps` on the reseller billing settings. Paid reseller customer self-signup stays `pending_payment` until a verified Connect webhook activates the tenant.

## Configuration

Platform Stripe must already be enabled with `BILLING_PROVIDER=stripe` or `HOSTKIT_BILLING_PROVIDER=stripe`. Connect stays off until the dedicated webhook secret is set.

| Variable | Purpose |
| --- | --- |
| `STRIPE_SECRET_KEY` | Platform secret key used to create Express accounts and connected-account Checkout sessions. |
| `STRIPE_WEBHOOK_SECRET` | Existing platform webhook secret for operator-owned tenants. |
| `HOSTKIT_STRIPE_CONNECT_WEBHOOK_SECRET` | Signing secret for `POST /api/billing/stripe/connect/webhook`. Leave unset to keep reseller billing offline. |
| `STRIPE_SUCCESS_URL` / `STRIPE_CANCEL_URL` | Customer Checkout return URLs. Connect onboarding returns to `/reseller`. |

Register a Connect webhook destination for connected-account events:

- `account.updated`
- `checkout.session.completed`
- `invoice.paid`
- `invoice.payment_failed`
- `customer.subscription.created`
- `customer.subscription.updated`
- `customer.subscription.deleted`

HostKit verifies the timestamped `Stripe-Signature` header, binds `event.account` to the stored reseller `stripe_account_id`, and deduplicates by connected account plus event ID. Unknown or mismatched accounts are ignored or rejected. Replay of a processed event is acknowledged and ignored.

## Operator and reseller setup

1. Enable platform Stripe and set `HOSTKIT_STRIPE_CONNECT_WEBHOOK_SECRET`. Restart the API.
2. Open **Admin → Resellers**, set the platform fee in basis points, and start Connect onboarding for the reseller. Resellers can also start onboarding from the reseller console.
3. After Stripe reports `charges_enabled`, sync each paid reseller plan to the connected account or store the connected-account Price ID.
4. Customers of that reseller check out through `/api/me/billing/checkout`. Payments settle to the reseller Express account. HostKit records the platform application fee on the subscription.
5. Use **Manage payouts** to open the Express Dashboard login link.

If Connect is not configured, or the reseller has not finished onboarding, reseller customer hosted checkout stays unavailable and billing remains offline/manual.

## APIs

- Reseller: `GET /api/reseller/connect`, `POST /api/reseller/connect/onboard`, `POST /api/reseller/connect/login`, `GET /api/reseller/connect/ledger`, `POST /api/reseller/plans/{id}/stripe-sync`
- Operator: `GET /api/admin/resellers/{id}/connect`, `POST /api/admin/resellers/{id}/connect/onboard`, `POST /api/admin/resellers/{id}/connect/login`, `GET /api/admin/resellers/{id}/connect/ledger`
- Webhook: `POST /api/billing/stripe/connect/webhook`

Foreign reseller IDs return `404`. API responses never include Stripe secret keys, webhook secrets, or account tokens.

## Security

- Cross-reseller Connect reads and writes are isolated.
- Connect webhooks require the Connect signing secret, a fresh timestamp, and a stored connected-account match.
- Paid reseller signup does not create a usable customer session before payment verification.
- Operator tenant Stripe Checkout continues to use the platform account and `/api/billing/stripe/webhook`.
