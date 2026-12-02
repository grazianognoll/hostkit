"use client";

import { Table } from "../../../components/ui/data";
import { canRequestRecreation, recreationLabel } from "../../../components/drift-recreation.mjs";
import { useEffect, useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { useCsrf } from "../../../hooks/use-csrf";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

async function request(path, options) {
  const response = await fetch(API + path, { credentials: "include", ...options });
  if (response.status === 204) return null;
  const data = await response.json();
  if (!response.ok) throw new Error(data.error || `HTTP ${response.status}`);
  return data;
}

function date(value) {
  return value ? new Date(value).toLocaleString() : "—";
}

function Section({ title, children }) {
  return <section className="ui-card" style={{ marginBottom: "1rem", overflowX: "auto" }}><h2>{title}</h2>{children}</section>;
}

function DataTable({ columns, rows, empty }) {
  if (!rows.length) return <p>{empty}</p>;
  return (
    <Table label="Service health">
      <thead><tr>{columns.map((column) => <th key={column} scope="col">{column}</th>)}</tr></thead>
      <tbody>{rows.map(([key, ...cells]) => <tr key={key}>{cells.map((cell, i) => <td key={columns[i]}>{cell}</td>)}</tr>)}</tbody>
    </Table>
  );
}

export default function HealthPage() {
  const csrf = useCsrf();
  const [health, setHealth] = useState(null);
  const [status, setStatus] = useState("");
  const [busy, setBusy] = useState(false);
  const [cursors, setCursors] = useState({});
  const [tenant, setTenant] = useState("");

  async function load(next = {}) {
    const data = await request(`/api/admin/health?${new URLSearchParams(next)}`);
    setHealth(data);
    setCursors(next);
  }

  useEffect(() => {
    load().catch((error) => setStatus(error.message));
  }, []);

  async function run(task) {
    setBusy(true);
    setStatus("");
    try { await task(); }
    catch (error) { setStatus(error.message); }
    finally { setBusy(false); }
  }

  function mutate(path, message) {
    return run(async () => {
      const headers = { "X-CSRF-Token": csrf };
      if (path.endsWith("/reconcile")) headers["Idempotency-Key"] = crypto.randomUUID();
      await request(path, { method: "POST", headers });
      await load(cursors);
      setStatus(message);
    });
  }

  function reconcile(id) {
    return mutate(`/api/admin/tenants/${id}/reconcile`, "Reconciliation queued");
  }

  return (
    <AppShell title="Operations health">
      <p role="status">{status}</p>
      <button className="ui-button" disabled={busy} onClick={() => run(() => load())}>Refresh</button>
      {health && <>
        <Section title="Readiness">
          <dl>{Object.entries(health.readiness.checks).map(([name, value]) => <div key={name}><dt>{name}</dt><dd>{value}</dd></div>)}</dl>
        </Section>
        <Section title="Job queue">
          {health.sampled_at && <p>Sampled {date(health.sampled_at)}. Oldest queued job {Math.floor(health.oldest_queued_seconds)}s.</p>}
          <DataTable columns={["State", "Action", "Count"]} empty={health.sampled_at ? "Queue empty" : "Collecting queue statistics"} rows={(health.queue || [])
            .slice().sort((a, b) => a.state.localeCompare(b.state) || a.action.localeCompare(b.action))
            .map((job) => [`${job.state}/${job.action}`, job.state, job.action, job.count])} />
        </Section>
        <Section title="Dead letters">
          <DataTable columns={["Job", "Tenant", "Action", "Attempts", "Recovery"]} empty="No dead letters" rows={health.dead_letters.map((job) => [
            job.id, job.id, job.tenant_id ?? "—", job.action, job.attempts,
            job.retryable ? <button className="ui-button" disabled={busy || !csrf} onClick={() => mutate(`/api/admin/jobs/${job.id}/retry`, "Job queued for retry")}>Retry</button> : "Use resource workflow",
          ])} />
          {health.next_dead > 0 && <button className="ui-button" disabled={busy} onClick={() => run(() => load({ ...cursors, dead_before: health.next_dead }))}>Older dead letters</button>}
        </Section>
        <Section title="Open drift">
          <form onSubmit={(event) => { event.preventDefault(); reconcile(tenant); }}>
            <label>Tenant ID <input className="ui-input" type="number" min="1" required value={tenant} onChange={(event) => setTenant(event.target.value)} /></label>
            <button className="ui-button" disabled={busy || !csrf}>Reconcile now</button>
          </form>
          <DataTable columns={["Tenant", "Kind", "Resource", "Expected", "Observed", "Detected", "Recreation", "Action"]} empty="No open drift" rows={health.drift.map((item) => [
            item.id, item.tenant_id, item.kind, item.resource, item.expected, item.actual, date(item.detected_at), recreationLabel(item),
            canRequestRecreation(item) && <button className="ui-button" disabled={busy || !csrf}
              onClick={() => mutate(`/api/admin/tenants/${item.tenant_id}/reconcile?drift_id=${item.id}`, "Recreation queued")}>Recreate now</button>,
          ])} />
          {health.next_drift > 0 && <button className="ui-button" disabled={busy} onClick={() => run(() => load({ ...cursors, drift_before: health.next_drift }))}>Older drift</button>}
        </Section>
        <Section title="Recent alerts">
          <DataTable columns={["Time", "Condition", "Resource", "Delivery"]} empty="No recent alerts" rows={health.alerts.map((event) => [
            `${event.at}/${event.name}/${event.resource || ""}`, date(event.at), event.name, event.resource || "—", event.delivery,
          ])} />
        </Section>
        <AuditViewer />
      </>}
    </AppShell>
  );
}

const filters = [
  ["tenant_id", "Tenant ID", "number"], ["actor_id", "Actor ID", "number"],
  ["action", "Action", "text"], ["since", "From", "datetime-local"], ["until", "To", "datetime-local"],
];

function AuditViewer() {
  const [logs, setLogs] = useState([]);
  const [query, setQuery] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [loaded, setLoaded] = useState(false);

  async function load(filter, before) {
    setBusy(true);
    setError("");
    try {
      const params = new URLSearchParams(filter);
      if (before) params.set("before_id", before);
      const result = await request(`/api/admin/audit-logs?${params}`);
      setLogs(result.audit_logs || []);
      setQuery(filter);
      setLoaded(true);
    } catch (err) { setError(err.message); }
    finally { setBusy(false); }
  }

  useEffect(() => { load(""); }, []);

  function apply(event) {
    event.preventDefault();
    const params = new URLSearchParams();
    for (const [key, value] of new FormData(event.currentTarget)) {
      if (value) params.set(key, key === "since" || key === "until" ? new Date(value).toISOString() : value);
    }
    load(params.toString());
  }

  return (
    <Section title="Audit log">
      <form onSubmit={apply}>
        {filters.map(([key, label, type]) => <label key={key}>{label} <input className="ui-input" name={key} type={type} min={key === "actor_id" ? 0 : key === "tenant_id" ? 1 : undefined} /></label>)}
        <button className="ui-button" disabled={busy}>Apply filters</button>
      </form>
      <p role="status">{error}</p>
      <DataTable columns={["Time", "Actor", "Tenant", "Action", "Target", "Result", "Details"]} empty={loaded ? "No matching audit records" : "Loading audit records"} rows={logs.map((entry) => [
        entry.ID, date(entry.CreatedAt), entry.ActorID, entry.TenantID ?? "—", entry.Action, entry.Target, entry.Result,
        <details><summary>View details</summary><dl>
          <dt>Request ID</dt><dd>{entry.RequestID || "—"}</dd><dt>Peer IP</dt><dd>{entry.IP || "—"}</dd>
          <dt>User agent</dt><dd>{entry.UserAgent || "—"}</dd><dt>Metadata</dt><dd>{entry.Metadata || "—"}</dd>
        </dl></details>,
      ])} />
      {logs.length === 100 && <button className="ui-button" disabled={busy} onClick={() => load(query, logs.at(-1).ID)}>Older records</button>}
    </Section>
  );
}
