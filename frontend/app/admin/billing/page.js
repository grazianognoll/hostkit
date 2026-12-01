"use client";

import { useEffect, useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { adminRequest, limitLabel, Table, TenantSelect, useOperation } from "../../../components/admin-operations";
import { useCsrf } from "../../../hooks/use-csrf";

const day = (date) => date.toISOString().slice(0, 10);
const timestamp = (seconds) => seconds ? new Date(seconds * 1000).toLocaleString() : "—";

export default function BillingPage() {
  const operation = useOperation();
  const [tenants, setTenants] = useState([]);
  const [subscriptions, setSubscriptions] = useState([]);
  const [tenant, setTenant] = useState("");
  const [authorized, setAuthorized] = useState(false);
  useEffect(() => {
    operation.run(async () => {
      const [clients, billing] = await Promise.all([adminRequest("/tenants"), adminRequest("/billing/subscriptions")]);
      setTenants(clients.tenants || []);
      setSubscriptions(billing.subscriptions);
      setAuthorized(true);
    });
  }, []);
  return <AppShell title="Billing usage and delivery">
    <p role="status">{operation.status}</p>
    {authorized && <>
      <section className="ui-card">
        <h2>Subscriptions</h2>
        <Table columns={["Tenant", "Provider", "Status", "Next renewal"]} rows={subscriptions.map((item) => [
          item.tenant_id, item.name, item.provider, item.status || "—", timestamp(item.renewal_at),
        ])} />
      </section>
      <TenantSelect tenants={tenants} value={tenant} onChange={setTenant} />
      <TenantBilling key={tenant} tenant={tenant} />
    </>}
  </AppShell>;
}

function TenantBilling({ tenant }) {
  const csrf = useCsrf();
  const operation = useOperation();
  const [usage, setUsage] = useState(null);
  const [outbox, setOutbox] = useState(null);
  const [offset, setOffset] = useState(0);
  const path = tenant ? `/tenants/${tenant}/billing` : "/billing";

  async function loadOutbox(next) {
    setOutbox(await adminRequest(`${path}/outbox?offset=${next}`));
    setOffset(next);
  }
  useEffect(() => { operation.run(() => loadOutbox(0)); }, [tenant]);

  function summarize(event) {
    event.preventDefault();
    const range = new URLSearchParams(new FormData(event.currentTarget));
    operation.run(async () => setUsage(await adminRequest(`${path}/usage?${range}`)));
  }

  function retry(event) {
    operation.run(async () => {
      await adminRequest(`/tenants/${event.tenant_id}/billing/outbox`, { method: "POST", csrf, body: { event_id: event.id } });
      await loadOutbox(offset);
      return "Delivery made eligible for retry";
    });
  }

  return <>
    <p role="status">{operation.status}</p>
    {tenant && <section className="ui-card">
      <h2>Daily usage summary</h2>
      <form onSubmit={summarize}>
        <label>From (UTC) <input className="ui-input" type="date" name="from" defaultValue={day(new Date(Date.now() - 30 * 86400000))} required /></label>
        <label>To (UTC, exclusive) <input className="ui-input" type="date" name="to" defaultValue={day(new Date(Date.now() + 86400000))} required /></label>
        <button className="ui-button" disabled={operation.busy}>Load usage</button>
      </form>
      {usage && <><p>{usage.from} to {usage.to} (exclusive), {usage.days} sampled days</p>
        <Table columns={["Metric", "Samples", "Peak", "Average"]} rows={Object.entries(usage.summary).map(([key, metric]) =>
          [key, limitLabel(key), metric.samples, metric.peak.toLocaleString(), metric.average.toLocaleString()])} /></>}
    </section>}
    <section className="ui-card">
      <h2>Webhook outbox</h2>
      {outbox && !outbox.delivery_enabled && <p>Webhook delivery is disabled.</p>}
      <button className="ui-button" disabled={operation.busy} onClick={() => operation.run(() => loadOutbox(offset))}>Refresh deliveries</button>
      {outbox && <Table columns={["Event", "Tenant", "State", "Attempts", "Next attempt", "Delivered", "Last error", "Action"]} rows={outbox.events.map((event) => [
        event.id, event.type, event.tenant_id, event.status === "pending" && event.last_error ? "Failed, awaiting retry" : event.status,
        event.attempts, event.status === "pending" ? timestamp(event.next_attempt_at) : "—", timestamp(event.delivered_at), event.last_error,
        outbox.delivery_enabled && event.status === "pending" && event.last_error &&
          <button className="ui-button" disabled={!csrf || operation.busy} onClick={() => retry(event)}>Retry</button>,
      ])} />}
      {offset > 0 && <button className="ui-button" disabled={operation.busy} onClick={() => operation.run(() => loadOutbox(offset - 50))}>Newer</button>}
      {outbox?.events.length === 50 && <button className="ui-button" disabled={operation.busy} onClick={() => operation.run(() => loadOutbox(offset + 50))}>Older</button>}
    </section>
  </>;
}
