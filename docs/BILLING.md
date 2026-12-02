# Stripe billing

HostKit can assign hosting plans from Stripe subscriptions and suspend or restore tenant services through the existing signed agent job. The backend defaults to `BILLING_PROVIDER=none`. Existing tenants start with manual billing and retain their plans and overrides.

## Configure a test deployment

1. Use a Stripe sandbox and a disposable HostKit database. Apply all migrations before starting the API, including `0053_stripe_invoices.sql` on SQLite or `0043_stripe_invoices.sql` on PostgreSQL.
2. In the sandbox, configure the Customer Portal to allow payment-method updates, invoice history, and customer information updates for name, billing address and tax ID. HostKit uses the default portal configuration for the Stripe account and mode. To allow upgrades and downgrades, enable subscription updates and select only recurring Prices linked to HostKit plans. Keep each subscription to one fixed-price item with quantity one. Configure Stripe’s retry and final dunning actions to match your grace policy. [Stripe Customer Portal configuration](https://docs.stripe.com/customer-management/configure-portal)
3. Sign in with the Stripe CLI and start forwarding sandbox events. Keep this command running while testing. [Stripe webhook forwarding](https://docs.stripe.com/webhooks#test-webhook)

   ```sh
   stripe login
   stripe listen --events checkout.session.completed,customer.subscription.created,customer.subscription.updated,customer.subscription.deleted,invoice.created,invoice.finalized,invoice.paid,invoice.payment_failed,invoice.voided,invoice.marked_uncollectible,invoice.updated \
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
   | `STRIPE_AUTOMATIC_TAX` | Set to `1` for Stripe Tax on new Checkout subscriptions. Default `0`. |
   | `STRIPE_TAX_RATE_IDS` | Comma-separated Stripe `txr_…` IDs for manual tax on the recurring line item. Leave blank with automatic tax. |
   | `STRIPE_ALLOW_PROMOTION_CODES` | Set to `1` to let customers enter promotion codes in Checkout. Default `0`. |

5. As an administrator, create an active monthly or yearly plan. Set the amount in Stripe’s smallest unit for that currency. Enter an existing Stripe Price ID with matching currency, unit amount and interval, or choose **Sync to Stripe** to create and link a Product and recurring Price. Linked Prices identify existing subscriptions. To change commercial terms, create another plan and Price, then configure the Portal to offer it.
6. Sign in as a client and open **My Billing**. Select a plan and complete hosted Checkout with a [Stripe test payment method](https://docs.stripe.com/testing). Refresh Billing to view the confirmed subscription and plan. Use **Manage billing details and subscription** to open the portal. Test a plan switch, a failed renewal and recovery, and a cancellation with this same subscription. Standalone CLI fixtures use unrelated customers and leave HostKit tenants unchanged.

## Subscription and suspension behavior

- HostKit links a Stripe customer to the authenticated tenant when Checkout starts. An open Checkout reservation uses the same session on retry. Choosing another plan requires the open reservation to expire, which takes up to two hours. Existing subscriptions use the Customer Portal for changes.
- The signed endpoint reads the current Stripe subscription for its stored customer. An event ID commits with its state changes, audit entries, billing outbox records, and queued jobs. Delayed events therefore use current subscription state. The success redirect displays the stored state while webhook delivery completes.
- Active and trialing subscriptions assign the plan for their current item’s Price. Tenant-specific limit overrides continue to apply. A past-due subscription retains its existing entitlements during grace and shows the grace deadline on **My Billing**. The deadline starts when HostKit first sees the past-due state and survives retries and restarts.
- Unpaid, canceled, paused, and past-due subscriptions beyond grace queue a billing suspension. A minute-based reconciliation loop checks grace expiry even without new webhooks. Confirmed billing suspensions allow access to **My Billing** and its payment actions. Recovery resumes only services with a confirmed billing suspension. Administrative suspensions require administrative action.
- An administrator can assign a plan manually, including assigning the current plan with **Switch this tenant to manual billing**. This exempts the tenant from Stripe enforcement. Manage cancellation and any remaining charges separately in Stripe. Changing only limit overrides preserves the provider. Existing pending Checkout must complete or expire before manual assignment.

## Operate the integration

For deployment, register a Stripe snapshot webhook destination at the public HTTPS `/api/billing/stripe/webhook` and select the same events as in the CLI command. Configure the destination-specific signing secret and HTTPS frontend return URLs. Keep test and deployment keys, destinations, Price IDs, and HostKit databases separate. Use the same Stripe account for the API key, Prices, portal and webhook. Restart the backend after configuration changes.

The **Admin → Billing** table shows provider, subscription status and next renewal. Monitor `hostkit_stripe_webhook_failures_total` by `stage`, and inspect failed event IDs in backend logs and Stripe delivery history. After correcting a configuration or unmapped Price, resend affected events from Stripe. Check **Jobs** for failed suspension or resume jobs and use its retry action for dead-letter jobs after correcting the agent error.

HostKit continues to store daily usage and emit signed outbox events independently of Stripe. Billing changes add `billing.checkout.reserved`, `billing.customer.linked`, `billing.subscription.changed`, `billing.plan.assigned`, `billing.provider.changed`, `billing.service.queued`, and `billing.service.confirmed`. Existing `plan.changed` and `usage.daily` events still apply. Stripe issues invoices and collects payments. HostKit displays a local copy of Stripe invoice summaries. The usage ledger is available for a future Stripe Meter Events integration. Metered Prices are currently outside the checkout catalog. [HostKit outbox and usage](OPERATIONS.md#usage-and-billing-webhooks)

## Invoice history and resync

**My Billing** lists invoices for the tenant’s current Stripe customer. **Admin → Billing** lists all cached invoices or filters to one tenant. Select a tenant and choose **Resync invoices from Stripe** to backfill history or recover missed events. HostKit pages through Stripe’s customer invoice list and updates the cache in one transaction. Large histories may require a longer ingress timeout than ordinary panel requests.

The signed webhook deduplicates event IDs and reads the current Stripe invoice under the tenant lock shared with resync. This handles out-of-order snapshots, including events created within the same second. Draft invoices may have no number or links. The panel links directly to Stripe’s hosted invoice and PDF when available. Keep the database and backups private because the links grant access to invoice documents. If an old hosted link expires, use the Customer Portal. Tenant deletion purges the local invoice cache. Retrieve historical invoices for deleted tenants directly from Stripe. [Hosted Invoice Page](https://docs.stripe.com/invoicing/hosted-invoice-page)

## Tax and VAT

- **Stripe Tax** requires account tax settings, registrations, product tax codes, and a tax behavior for Prices or an account default. Set `STRIPE_AUTOMATIC_TAX=1` and leave `STRIPE_TAX_RATE_IDS` blank. Stripe calculates tax for Checkout and the subscription it creates. Stripe Tax handles applicable EU VAT reverse charge using the customer’s location and tax ID. Review tax ID verification and setup in Stripe. [Collect tax with Checkout](https://docs.stripe.com/tax/checkout) · [Stripe tax IDs](https://docs.stripe.com/tax/invoicing/tax-ids)
- **Manual rates** use `STRIPE_AUTOMATIC_TAX=0` and one or more active Stripe Tax Rate IDs. The same configured rates apply to every new Checkout recurring line item. Configure the applicable rates and inclusive or exclusive treatment in Stripe. HostKit delegates the calculation to Stripe. [Stripe Tax Rates](https://docs.stripe.com/billing/taxes/tax-rates)
- Checkout collects a billing address and offers tax ID collection for eligible customers. Clients can view tax IDs and Stripe verification status in **My Billing**. The Portal lets them view and update billing details and tax IDs when those fields are enabled. Manage tax settings for subscriptions already created in Stripe before switching tax modes. HostKit settings take effect on new Checkout sessions. [Portal configuration](https://docs.stripe.com/customer-management/configure-portal)

## Coupons and promotion codes

Open **Admin → Billing** to create, list and archive coupons and promotion codes. Coupons support percentage or fixed minor-unit discounts, once, repeating or forever duration, an optional redemption cap and an optional expiry. A promotion code references one coupon and can add its own cap and expiry. To accept customer-entered codes, enable `STRIPE_ALLOW_PROMOTION_CODES=1` before creating a Checkout session. The same Stripe account and mode must contain the linked Prices, coupons and codes.

Coupon restrictions select HostKit plan IDs. Stripe enforces the restrictions at Product level. Use dedicated Stripe Products for independently discountable Prices. HostKit rejects a selected Product when Stripe lists another active or archived Price outside the selection. Adding a Price to a restricted Product later gives that Price the same Stripe coupon eligibility. Stripe’s deletion of a coupon prevents new redemptions and leaves existing discounts in place. Archiving a promotion code deactivates that code. [Stripe coupons and promotion codes](https://docs.stripe.com/billing/subscriptions/coupons)

To apply a coupon to an existing subscription, select the tenant and confirm **Apply coupon**. HostKit checks Stripe’s subscription customer against the stored tenant binding and keeps the existing subscription discounts. New discounts apply to future invoices and appear under **Active discounts** in **My Billing**. Admin writes are audited. API clients can reuse an `Idempotency-Key` for identical Stripe mutation retries. [Stripe idempotent requests](https://docs.stripe.com/api/idempotent_requests)

### Sandbox verification

1. Configure test-mode Tax and Portal settings. With automatic tax enabled, check out as a test business using billing details and a Stripe-supported test VAT ID. Verify the tax treatment on the Stripe invoice and check the ID in **My Billing**. For manual tax, use a separate test Checkout with a sandbox Tax Rate ID.
2. Create a coupon for a test plan and a promotion code. Enter the code in a new test Checkout and verify the discount, tax and total on the invoice. On a separate test subscription, confirm a coupon application from **Admin → Billing** and check **My Billing**.
3. Resend a paid webhook from Stripe. Verify that the cache contains one invoice and HostKit queues one receipt. Choose **Resync invoices from Stripe** for the tenant and compare its history with the Stripe Dashboard. Sign into a second tenant and check that its invoice list contains only its own invoices.
4. Archive the code and coupon. Verify that a new Checkout rejects the code and that an existing redeemed discount remains. Disable Stripe billing and verify that the panel hides Stripe controls and the Stripe-specific endpoints return 404.

## Customer invoice and service emails

With Stripe and SMTP configured, the verified webhook queues a receipt for `invoice.paid` using the hosted invoice URL when present. A failed payment email links to the cached hosted invoice when available. HostKit deduplicates receipts per invoice and failure emails per payment attempt. The panel Billing page is the fallback for missing links and the destination for entry into billing grace. HostKit emails customers when the agent confirms suspension or restoration. Assign each customer a verified panel notification address. [Customer notification email](NOTIFICATIONS.md)
