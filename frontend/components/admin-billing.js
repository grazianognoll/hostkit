"use client";

import { useState } from "react";
import { useApi, useMutation } from "../hooks/use-api";
import { AdminSection, Resource, Table, limitLabel, useOperation } from "./admin-operations";
import { RelativeTime } from "./admin-fields";
import { Button } from "./ui/button";
import { Alert, StatusPill } from "./ui/feedback";
import { Field } from "./ui/field";
import { Input } from "./ui/input";

const day = (date) => date.toISOString().slice(0, 10);
export function BillingTime({ value }) {
  return value ? <RelativeTime value={value * 1000} /> : "—";
}

export function AdminBilling({ tenant }) {
  const path = tenant ? `/api/admin/tenants/${tenant}/billing` : "/api/admin/billing";
  const [offset, setOffset] = useState(0);
  const [range, setRange] = useState("");
  const outbox = useApi(`${path}/outbox?offset=${offset}`);
  const usage = useApi(range && tenant ? `${path}/usage?${range}` : null);
  return <div className="admin-stack">
    {tenant && <AdminSection title="Daily usage summary">
      <form onSubmit={(event) => {
        event.preventDefault();
        const next = new URLSearchParams(new FormData(event.currentTarget)).toString();
        if (next === range) usage.refresh();
        else setRange(next);
      }}>
        <div className="admin-filters">
          <Field label="From (UTC)" required><Input type="date" name="from" defaultValue={day(new Date(Date.now() - 30 * 86400000))} /></Field>
          <Field label="To (UTC, exclusive)" required><Input type="date" name="to" defaultValue={day(new Date(Date.now() + 86400000))} /></Field>
        </div>
        <div><Button type="submit" loading={usage.loading || usage.refreshing}>Load usage</Button></div>
      </form>
      <Resource resource={usage}>{(data) => <>
        <p>{data.from} to {data.to} (exclusive), {data.days} sampled days.</p>
        <Table columns={["Metric", "Samples", "Peak", "Average"]} empty="No usage measurements in this range"
          rows={Object.entries(data.summary ?? {}).map(([key, metric]) =>
            [key, limitLabel(key), metric.samples, metric.peak?.toLocaleString(), metric.average?.toLocaleString()])} />
      </>}</Resource>
    </AdminSection>}
    <AdminSection title="Webhook deliveries" actions={<Button variant="secondary" loading={outbox.refreshing} onClick={outbox.refresh}>Refresh deliveries</Button>}>
      <Resource resource={outbox}>{({ events, delivery_enabled: enabled }) => <>
        {!enabled && <Alert>Webhook delivery is disabled.</Alert>}
        <Table columns={["Event", "Tenant", "Status", "Attempts", "Next attempt", "Delivered", "Last error", "Actions"]} empty="No webhook deliveries"
          rows={(events ?? []).map((event) => {
            const failed = event.status === "pending" && Boolean(event.last_error);
            return [event.id, event.type, event.tenant_id, <><StatusPill status={failed ? "failed" : event.status} />{failed && " Awaiting retry"}</>,
              event.attempts, event.status === "pending" && <BillingTime value={event.next_attempt_at} />, <BillingTime value={event.delivered_at} />, event.last_error,
              enabled && failed && <RetryDelivery event={event} refresh={outbox.refresh} />];
          })} />
        <div className="ui-actions">
          {offset > 0 && <Button variant="secondary" onClick={() => setOffset(offset - 50)}>Newer deliveries</Button>}
          {events?.length === 50 && <Button variant="secondary" onClick={() => setOffset(offset + 50)}>Older deliveries</Button>}
        </div>
      </>}</Resource>
    </AdminSection>
  </div>;
}

function RetryDelivery({ event, refresh }) {
  const mutation = useMutation(`/api/admin/tenants/${event.tenant_id}/billing/outbox`);
  const operation = useOperation();
  return <Button size="sm" variant="secondary" loading={operation.busy} onClick={() => operation.run(async () => {
    await mutation.mutate({ event_id: event.id });
    refresh();
    return "Delivery is eligible for retry.";
  })}>Retry delivery</Button>;
}

