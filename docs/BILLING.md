# Stripe billing

HostKit can assign hosting plans from Stripe subscriptions and suspend or restore tenant services through the existing signed agent job. The backend defaults to `BILLING_PROVIDER=none`. Existing tenants start with manual billing and retain their plans and overrides.

## Configure a test deployment

1. Use a Stripe sandbox and a disposable HostKit database. Apply the matching SQLite or PostgreSQL migrations before starting the API.
2. In the sandbox, configure the Customer Portal to allow payment-method updates and invoice history. To allow upgrades and downgrades, enable subscription updates and select only recurring Prices linked to HostKit plans. Keep each subscription to one fixed-price item with quantity one. Configure Stripe’s retry and final dunning actions to match your grace policy. [Stripe Customer Portal configuration](https://docs.stripe.com/customer-management/configure-portal)
3. Sign in with the Stripe CLI and start forwarding sandbox events. Keep this command running while testing. [Stripe webhook forwarding](https://docs.stripe.com/webhooks#test-webhook)

   ```sh
   stripe login
   stripe listen --events checkout.session.completed,customer.subscription.created,customer.subscription.updated,customer.subscription.deleted,invoice.paid,invoice.payment_failed \
     --forward-to http://localhost:8080/api/billing/stripe/webhook
   ```

4. Set the following in your private backend environment. With Compose, set them in the stack’s private `.env` and recreate the backend service.

   | Variable | Sandbox value |
   | --- | --- |
   | `BILLING_PROVIDER` | `stripe` |
   | `STRIPE_SECRET_KEY` | Sandbox API secret key from Stripe |
   | `STRIPE_WEBHOOK_SECRET` | Signing secret printed by `stripe listen` |
   | `STRIPE_PUBLISHABLE_KEY` | Optional sandbox publishable key. The authenticated billing API exposes this public value for frontend use. Hosted redirects work without Stripe.js. |
   | `STRIPE_SUCCESS_URL` | `http://localhost:3000/billing` |
   | `STRIPE_CANCEL_URL` | `http://localhost:3000/billing`. Also used as the portal return URL. |
   | `STRIPE_GRACE_PERIOD` | Go duration. Default `168h` (seven days). |

5. As an administrator, create an active monthly or yearly plan. Set the amount in Stripe’s smallest unit for that currency. Enter an existing Stripe Price ID with matching currency, unit amount and interval, or choose **Sync to Stripe** to create and link a Product and recurring Price. Linked Prices identify existing subscriptions. To change commercial terms, create another plan and Price, then configure the Portal to offer it.
6. Sign in as a client and open **My Billing**. Select a plan and complete hosted Checkout with a [Stripe test payment method](https://docs.stripe.com/testing). Refresh Billing to view the confirmed subscription and plan. Use **Manage subscription and invoices** to open the portal. Test a plan switch, a failed renewal and recovery, and a cancellation with this same subscription. Standalone CLI fixtures use unrelated customers and leave HostKit tenants unchanged.

## Subscription and suspension behavior

- HostKit links a Stripe customer to the authenticated tenant when Checkout starts. An open Checkout reservation uses the same session on retry. Choosing another plan requires the open reservation to expire, which takes up to two hours. Existing subscriptions use the Customer Portal for changes.
- The signed endpoint reads the current Stripe subscription for its stored customer. An event ID commits with its state changes, audit entries, billing outbox records, and queued jobs. Delayed events therefore use current subscription state. The success redirect displays the stored state while webhook delivery completes.
- Active and trialing subscriptions assign the plan for their current item’s Price. Tenant-specific limit overrides continue to apply. A past-due subscription retains its existing entitlements during grace and shows the grace deadline on **My Billing**. The deadline starts when HostKit first sees the past-due state and survives retries and restarts.
- Unpaid, canceled, paused, and past-due subscriptions beyond grace queue a billing suspension. A minute-based reconciliation loop checks grace expiry even without new webhooks. Confirmed billing suspensions allow access to **My Billing** and its payment actions. Recovery resumes only services with a confirmed billing suspension. Administrative suspensions require administrative action.
- An administrator can assign a plan manually, including assigning the current plan with **Switch this tenant to manual billing**. This exempts the tenant from Stripe enforcement. Manage cancellation and any remaining charges separately in Stripe. Changing only limit overrides preserves the provider. Existing pending Checkout must complete or expire before manual assignment.

## Operate the integration

For deployment, register a Stripe snapshot webhook destination at the public HTTPS `/api/billing/stripe/webhook` and select the same events as in the CLI command. Configure the destination-specific signing secret and HTTPS frontend return URLs. Keep test and deployment keys, destinations, Price IDs, and HostKit databases separate. Use the same Stripe account for the API key, Prices, portal and webhook. Restart the backend after configuration changes.

The **Admin → Billing** table shows provider, subscription status and next renewal. Monitor `hostkit_stripe_webhook_failures_total` by `stage`, and inspect failed event IDs in backend logs and Stripe delivery history. After correcting a configuration or unmapped Price, resend affected events from Stripe. Check **Jobs** for failed suspension or resume jobs and use its retry action for dead-letter jobs after correcting the agent error.

HostKit continues to store daily usage and emit signed outbox events independently of Stripe. Billing changes add `billing.checkout.reserved`, `billing.customer.linked`, `billing.subscription.changed`, `billing.plan.assigned`, `billing.provider.changed`, `billing.service.queued`, and `billing.service.confirmed`. Existing `plan.changed` and `usage.daily` events still apply. Stripe handles invoices and payments. The usage ledger is available for a future Stripe Meter Events integration. Metered Prices are currently outside the checkout catalog. [HostKit outbox and usage](OPERATIONS.md#usage-and-billing-webhooks)

## Customer invoice and service emails

With Stripe and SMTP configured, the verified webhook queues a receipt for `invoice.paid` using the hosted invoice URL when present. `invoice.payment_failed` and entry into billing grace link to the panel Billing page, which opens a fresh Customer Portal session. HostKit emails customers when the agent confirms suspension or restoration. Assign each customer a verified panel notification address. [Customer notification email](NOTIFICATIONS.md)
