"use client";

import { useState } from "react";
import { StripeDetails, StripeInvoices } from "../../components/stripe-invoices";
import { useSession } from "../../hooks/use-session";
import { AppShell } from "../../components/layout/app-shell";
import { Query, Section, useCustomerOperation } from "../../components/customer-ui";
import { Button } from "../../components/ui/button";
import { Field, Select } from "../../components/ui/field";
import { Alert, StatusPill } from "../../components/ui/feedback";
import { useApi } from "../../hooks/use-api";
import { formatDate, formatMoney } from "../../lib/format.mjs";

const endpoint = "/api/me/billing";
export default function BillingPage() {
  const request = useApi(endpoint);
  const { impersonating } = useSession();
  const operation = useCustomerOperation();
  const [planID, setPlanID] = useState("");
  const data = request.data;
  const hosted = data?.stripe_enabled || data?.payment_gateway_enabled;
  const providerName = data?.payment_gateway_enabled ? "the payment gateway" : "Stripe";
  async function open(path, body) {
    const result = await operation.run(endpoint + path, { body, message: "Opening " + providerName });
    if (result?.url) window.location.assign(result.url);
  }

  return <AppShell title="Billing" subtitle="View your hosting plan and manage your subscription.">
    {operation.feedback}
    <Query request={request}>{data && <>
      <Section title={data.plan.name} description="Current hosting plan">
        {hosted && (data.billing.provider === "stripe" || data.billing.provider === "payment_gateway") ? <StatusPill status={data.billing.status} /> : <p>Managed by your hosting provider</p>}
        {hosted && data.billing.renewal_at > 0 && <p>Next renewal {formatDate(data.billing.renewal_at * 1000)} (local time)</p>}
        {hosted && data.billing.grace_until > 0 && <Alert tone="warning">
          {data.billing.grace_until * 1000 > Date.now()
            ? `Payment is past due. Update your payment method before ${formatDate(data.billing.grace_until * 1000)} (local time) to avoid service suspension.`
            : "Your payment grace period has ended. Update your payment method to restore suspended services."}
        </Alert>}
        {data.portal_available && !impersonating && <div><Button loading={operation.busy} onClick={() => open("/portal")}>{data.payment_gateway_enabled ? "Open payment gateway billing" : "Manage billing details and subscription"}</Button></div>}
      </Section>
      {data.checkout_available && !impersonating && data.plans.length > 0 && <Section title="Choose a subscription">
        <form onSubmit={(event) => { event.preventDefault(); void open("/checkout", { plan_id: Number(planID) }); }}>
          <Field label="Plan" required><Select value={planID} onChange={(event) => setPlanID(event.target.value)}>
            <option value="">Select a plan</option>
            {data.plans.map((plan) => <option key={plan.id} value={plan.id}>
              {plan.name} · {formatMoney(plan.price_cents, plan.currency)}{plan.interval === "monthly" ? " per month" : plan.interval === "yearly" ? " per year" : ""}
            </option>)}
          </Select></Field>
          <Button type="submit" loading={operation.busy} disabled={!planID} disabledReason="Choose a plan to continue.">Continue to checkout</Button>
        </form>
      </Section>}
      {hosted && <StripeInvoices path={endpoint + "/invoices"} />}
      {data.stripe_enabled && !impersonating && <StripeDetails />}
    </>}</Query>
  </AppShell>;
}
