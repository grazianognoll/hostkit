"use client";

import Link from "next/link";
import { useState } from "react";
import { useApi, useMutation } from "../hooks/use-api";
import { canRequestRecreation, recreationLabel } from "./drift-recreation.mjs";
import { RelativeTime } from "./admin-fields";
import { Table, Resource, AdminSection, useOperation } from "./admin-operations";
import { Button } from "./ui/button";
import { Disclosure, KeyValue } from "./ui/data";
import { useConfirm } from "./ui/dialog";
import { Field } from "./ui/field";
import { Input } from "./ui/input";
import { words } from "../lib/admin-data.mjs";

export function ReconcileButton({ tenant, drift, disabled, onQueued }) {
  const mutation = useMutation(`/api/admin/tenants/${tenant}/reconcile${drift ? `?drift_id=${drift.id}` : ""}`);
  const operation = useOperation();
  const confirm = useConfirm();
  return <Button size={drift ? "sm" : "md"} variant="secondary" loading={operation.busy} disabled={disabled}
    disabledReason="Wait for the current operation to finish or activate services first."
    onClick={async () => {
      if (drift && !(await confirm({ title: "Recreate this resource?", confirmLabel: "Recreate resource",
        body: "The server will attempt to recreate the missing resource. A recreated resource does not recover its previous data." }))) return;
      operation.run(async () => {
        const result = await mutation.mutate(undefined, drift ? undefined : { headers: { "Idempotency-Key": crypto.randomUUID() } });
        onQueued(result?.job_id);
        return drift ? "Recreation queued." : "Automatic fix queued.";
      });
    }}>{drift ? "Recreate resource" : "Fix automatically"}</Button>;
}

export function DriftTable({ items = [], showResolved, disabled, onQueued }) {
  return <Table empty="No drift records" columns={["Tenant", "Kind", "Resource", "Expected", "Observed", "Detected",
    ...(showResolved ? ["Resolved"] : []), "Recreation", "Actions"]} rows={items.map((item) => [
    item.id, <Link href={`/admin/tenants/${item.tenant_id}`}>#{item.tenant_id}</Link>, words(item.kind), item.resource, item.expected, item.actual,
    <RelativeTime value={item.detected_at} />, ...(showResolved ? [item.resolved_at ? <RelativeTime value={item.resolved_at} /> : "Open"] : []),
    recreationLabel(item), canRequestRecreation(item) && <ReconcileButton tenant={item.tenant_id} drift={item} disabled={disabled} onQueued={onQueued} />,
  ])} />;
}

const filters = [
  ["tenant_id", "Tenant ID", "number"], ["actor_id", "Actor ID", "number"],
  ["action", "Action", "text"], ["since", "From (local time)", "datetime-local"], ["until", "To (local time)", "datetime-local"],
];

export function AuditViewer({ resource, tenant }) {
  const [query, setQuery] = useState("");
  const [before, setBefore] = useState(null);
  const logs = useApi(tenant ? null : `/api/admin/audit-logs?${query}${before ? `${query ? "&" : ""}before_id=${before}` : ""}`);
  const audit = resource ?? logs;
  return <AdminSection title={tenant ? "Recent tenant audit" : "Audit log"}>
    {!tenant && <form onSubmit={(event) => {
      event.preventDefault();
      const params = new URLSearchParams();
      for (const [key, value] of new FormData(event.currentTarget)) {
        if (value) params.set(key, key === "since" || key === "until" ? new Date(value).toISOString() : value);
      }
      if (!before && query === params.toString()) audit.refresh();
      setBefore(null);
      setQuery(params.toString());
    }}>
      <div className="admin-filters">{filters.map(([key, label, type]) =>
        <Field label={label} key={key}><Input name={key} type={type} min={key === "actor_id" ? 0 : key === "tenant_id" ? 1 : undefined} /></Field>)}</div>
      <div><Button type="submit" loading={audit.refreshing}>Apply filters</Button></div>
    </form>}
    <Resource resource={audit}>{({ audit_logs: entries }) => <>
      <Table columns={["Time", "Actor", ...(!tenant ? ["Tenant"] : []), "Action", "Target", "Result", "Details"]} empty="No matching audit records"
        rows={(entries ?? []).slice(0, tenant ? 15 : undefined).map((entry) => [
          entry.ID, <RelativeTime value={entry.CreatedAt} />, entry.ActorRole === "reconciler" ? "Reconciler" : entry.ActorID,
          ...(!tenant ? [entry.TenantID] : []), entry.Action, entry.Target, words(entry.Result),
          <Disclosure summary="View details"><KeyValue items={[["Request ID", entry.RequestID || "—"], ["Peer IP", entry.IP || "—"],
            ["User agent", entry.UserAgent || "—"], ["Metadata", entry.Metadata || "—"]]} /></Disclosure>,
        ])} />
      {!tenant && <div className="ui-actions">
        {before && <Button variant="secondary" onClick={() => setBefore(null)}>Newest records</Button>}
        {entries?.length === 100 && <Button variant="secondary" onClick={() => setBefore(entries.at(-1).ID)}>Older records</Button>}
      </div>}
    </>}</Resource>
  </AdminSection>;
}
