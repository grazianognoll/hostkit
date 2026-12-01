"use client";

import { useEffect, useState } from "react";
import { AppShell } from "../../components/layout/app-shell";
import { useOperation } from "../../components/admin-operations";
import { useCsrf } from "../../hooks/use-csrf";

async function billingRequest(path = "", csrf, body) {
  const response = await fetch((process.env.NEXT_PUBLIC_API_BASE ?? "") + "/api/me/billing" + path, {
    method: path ? "POST" : "GET",
    credentials: "include",
    cache: "no-store",
    headers: path ? { "X-CSRF-Token": csrf, "Content-Type": "application/json" } : {},
    body: body && JSON.stringify(body),
  });
  const result = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(result.error || "Billing request failed");
  return result;
}

const timestamp = (seconds) => new Date(seconds * 1000).toLocaleString();

export default function BillingPage() {
  const csrf = useCsrf();
  const operation = useOperation();
  const [data, setData] = useState(null);
  const [planID, setPlanID] = useState("");
  useEffect(() => { operation.run(async () => setData(await billingRequest())); }, []);

  function open(path, body) {
    operation.run(async () => {
      const { url } = await billingRequest(path, csrf, body);
      window.location.assign(url);
    });
  }

  return <AppShell title="Billing">
    <p role="status">{operation.status}</p>
    {data && <>
      <section className="ui-card">
        <h2>{data.plan.name}</h2>
        <p>{data.billing.provider === "stripe" ? data.billing.status.replaceAll("_", " ") : "Managed by your administrator"}</p>
        {data.billing.renewal_at > 0 && <p>Next renewal {timestamp(data.billing.renewal_at)}</p>}
        {data.billing.grace_until > 0 && <p role="alert">
          {data.billing.grace_until * 1000 > Date.now()
            ? `Payment is past due. Update your payment method before ${timestamp(data.billing.grace_until)} to avoid service suspension.`
            : "Payment grace period has ended. Update your payment method to restore services suspended for billing."}
        </p>}
        {data.portal_available && <button className="ui-button" disabled={!csrf || operation.busy}
          onClick={() => open("/portal")}>Manage subscription and invoices</button>}
      </section>
      {data.checkout_available && data.plans.length > 0 && <section className="ui-card">
        <h2>Choose a subscription</h2>
        <form onSubmit={(event) => { event.preventDefault(); open("/checkout", { plan_id: Number(planID) }); }}>
          <label>Plan <select className="ui-input" value={planID} onChange={(event) => setPlanID(event.target.value)} required>
            <option value="">Select a plan</option>
            {data.plans.map((plan) => <option key={plan.id} value={plan.id}>
              {plan.name} · {plan.price_cents} {plan.currency} minor units {plan.interval}
            </option>)}
          </select></label>
          <button className="ui-button" disabled={!csrf || !planID || operation.busy}>Continue to Stripe Checkout</button>
        </form>
      </section>}
    </>}
  </AppShell>;
}
