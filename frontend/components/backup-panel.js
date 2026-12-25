"use client";

import { useState } from "react";
import { CustomerStatus, Identifier, Query, Rows, Section, Updated, useCustomerOperation } from "./customer-ui";
import { Button } from "./ui/button";
import { Disclosure, EmptyState } from "./ui/data";
import { Dialog, useConfirm } from "./ui/dialog";
import { Field, Select } from "./ui/field";
import { useApi } from "../hooks/use-api";
import { api } from "../lib/api";
import { groupSnapshots } from "../lib/customer-backups.mjs";
import { formatBytes, formatDate } from "../lib/format.mjs";

const labels = { web: "Websites", mysql: "MySQL databases", postgres: "PostgreSQL databases", mail: "Mail", manifest: "Account settings", other: "Other snapshots" };
export const backupDate = formatDate;
export const backupBytes = formatBytes;

export function backupRequest(path, options = {}) {
  const { body, ...request } = options;
  return api(path, { ...request, ...(body !== undefined && { body: typeof body === "string" ? JSON.parse(body) : body }) });
}

function RestoreForm({ asset, assets, mailboxes, busy, submit, cancel, errorFeedback }) {
  const [mode, setMode] = useState("export");
  const [destination, setDestination] = useState(0);
  const [mailbox, setMailbox] = useState(0);
  const confirm = useConfirm();
  const database = asset.kind === "mysql" || asset.kind === "postgres";
  const destinations = assets.filter((item) => item.kind === asset.kind && item.resource_id !== asset.resource_id && !item.import_blocked);
  const consequences = {
    export: "Copies the snapshot into a private restored folder alongside your existing files.",
    replace: "Replaces the current public website files with this snapshot. Files changed since this snapshot may be permanently lost.",
    import: database ? "Imports the snapshot into the empty database you select. Your original database stays in service until you switch your application."
      : "Imports backed-up messages into the selected mailbox or domain. Repeating the same restore skips mailboxes already completed.",
  };
  return <Dialog open title={`Restore ${asset.label || asset.name}`} onClose={cancel}>
    <form className="customer-form" onSubmit={async (event) => {
      event.preventDefault();
      if (!await confirm({ title: "Restore this snapshot?", body: consequences[mode], confirmLabel: "Restore snapshot", danger: mode === "replace" })) return;
      await submit({ kind: asset.kind, resource_id: asset.resource_id, mode, confirm: true,
        destination_id: mode === "import" && database ? destination : 0, mailbox_id: mailbox });
    }}>
      <Field label="Restore mode" hint={consequences[mode]}>
        <Select value={mode} onChange={(event) => setMode(event.target.value)}>
          <option value="export">Restore alongside existing files</option>
          {asset.kind === "web" ? <option value="replace">Replace live website files</option>
            : <option value="import" disabled={database && !destinations.length}>{database ? "Import into an empty database" : "Import messages"}</option>}
        </Select>
      </Field>
      {database && !destinations.length && <p>Create an empty database of the same type to enable import.</p>}
      {database && mode === "import" && <Field label="Destination database" required>
        <Select value={destination || ""} onChange={(event) => setDestination(Number(event.target.value))}>
          <option value="">Choose an empty database</option>
          {destinations.map((item) => <option key={item.resource_id} value={item.resource_id}>{item.name}</option>)}
        </Select>
      </Field>}
      {asset.kind === "mail" && <Field label="Mailbox">
        <Select value={mailbox} onChange={(event) => setMailbox(Number(event.target.value))}>
          <option value={0}>Entire domain</option>
          {mailboxes.filter((item) => item.domain_id === asset.resource_id).map((item) =>
            <option key={item.id} value={item.id}>{item.local_part}@{asset.name}</option>)}
        </Select>
      </Field>}
      {errorFeedback}
      <Button type="submit" loading={busy} disabled={database && mode === "import" && !destination}
        disabledReason="Choose a destination database.">Review restore</Button>
    </form>
  </Dialog>;
}
function DatabaseCutover({ plan }) {
  return (
    <details>
      <summary>Plan database cutover</summary>
      <ol>
        <li>Validate application queries against <code>{plan.staging}</code>.</li>
        <li>Pause writes and back up <code>{plan.original}</code> and <code>{plan.staging}</code>.</li>
        <li>Apply the application grants and switch its connection to <code>{plan.staging}</code>.</li>
        <li>Verify reads and writes before reopening traffic. Keep <code>{plan.original}</code> for rollback.</li>
      </ol>
      <p>{plan.engine === "postgres"
        ? "To keep the original database name, ask your database administrator to exchange the names and reconcile ownership and grants before reopening traffic."
        : "MySQL has no database rename. Ask your database administrator to review a table-level swap if the application must keep the original database name."}</p>
    </details>
  );
}

export function BackupPanel({ tenantID }) {
  const base = tenantID ? `/api/admin/backups?tenant_id=${tenantID}` : "/api/me/backups";
  const separator = tenantID ? "&" : "?";
  const [target, setTarget] = useState("local");
  const [selection, setSelection] = useState(null);
  const request = useApi(base, { interval: 5000 });
  const snapshotRequest = useApi(`${base}${separator}target=${target}`);
  const operation = useCustomerOperation(() => { request.refresh(); snapshotRequest.refresh(); }, tenantID ? "admin" : "me");
  const { runs, assets, mailboxes } = { ...request.data };
  const history = runs || [];
  const groups = groupSnapshots(snapshotRequest.data?.snapshots || []);
  const active = history.some((run) => ["pending", "running", "queued"].includes(run.status));
  const backup = <Button loading={operation.busy} disabled={active} disabledReason="Wait for the current backup or restore to finish."
    onClick={() => operation.run(base, { body: { action: "backup" }, message: "Backup finished" })}>Back up now</Button>;
  return <>
    {operation.feedback}
    <Section title="Backup and restore history" description="Review recent runs, their sizes, and the results of restores.">
      <Query request={request}>{history.length ? <>
        <div>{backup}</div>
        <Rows label="Backup and restore history" columns={["Started", "Operation", "Status", "Duration", "Result"]}
          rows={history.map((run) => [run.id, <time dateTime={run.created_at} title={formatDate(run.created_at) + " (local time)"}>
            {formatDate(run.created_at, { relative: true })}</time>, run.type === "backup_run" ? "Backup" : "Restore",
            <CustomerStatus status={run.status} />, run.duration_seconds == null ? "—" : `${run.duration_seconds} s`,
            <div className="customer-stack">
              {run.error && <Disclosure summary="Error details">{run.error}</Disclosure>}
              {run.destination && <code>{run.destination}</code>}{run.message && <p>{run.message}</p>}
              {run.cutover && <DatabaseCutover plan={run.cutover} />}
              {run.mailboxes?.map((item) => <div key={item.address}>{item.address} <CustomerStatus status={item.status} /></div>)}
              {run.targets?.map((item) => <div key={item.target}>{item.target === "s3" ? "Cloud" : "Local"} · {formatBytes(item.size_bytes)}</div>)}
              {!run.error && !run.destination && !run.message && !run.cutover && !run.mailboxes?.length && !run.targets?.length && "—"}
            </div>])} />
        <Updated request={request} />
      </> : <EmptyState title="No backup runs yet" text="Start a backup to save a point you can restore from later." action={backup} />}</Query>
    </Section>
    <Section title="Snapshots" description="Choose a saved copy to restore website files, a database, or mail.">
      {request.data?.s3_configured && <Field label="Backup location"><Select value={target} onChange={(event) => { setTarget(event.target.value); setSelection(null); }}>
        <option value="local">Local storage</option><option value="s3">Cloud storage (S3)</option>
      </Select></Field>}
      <Query request={snapshotRequest}>{groups.size ? <>
        <div><Button variant="secondary" loading={snapshotRequest.refreshing} onClick={snapshotRequest.refresh}>Refresh snapshots</Button></div>
        {[...groups].map(([kind, snapshots]) => <div key={kind} className="customer-stack">
          <h3>{labels[kind] || labels.other}</h3>
          <Rows label={labels[kind] || labels.other} columns={["Saved", "Resource", "Snapshot", "Actions"]}
            rows={snapshots.map((snapshot) => {
              const asset = (assets || []).find((item) => item.kind === kind && item.name === snapshot.name);
              return [snapshot.id, <time dateTime={snapshot.time} title={formatDate(snapshot.time) + " (local time)"}>{formatDate(snapshot.time, { relative: true })}</time>,
                asset?.label || snapshot.name || "—", <Disclosure summary="Details"><Identifier value={snapshot.id} label="Copy snapshot ID" /></Disclosure>,
                asset ? <Button variant="secondary" size="sm" disabled={active} disabledReason="Wait for the current run to finish."
                  onClick={() => setSelection({ asset, snapshot: snapshot.id })}>Restore</Button> : "—"];
            })} />
        </div>)}
      </> : <EmptyState title="No snapshots in this location" text="Snapshots appear here after a successful backup to this location."
        action={<Button onClick={snapshotRequest.refresh}>Refresh snapshots</Button>} />}</Query>
    </Section>
    {selection && <RestoreForm asset={selection.asset} assets={assets || []} mailboxes={mailboxes || []}
      busy={operation.busy || active} cancel={() => setSelection(null)} errorFeedback={operation.errorFeedback}
      submit={async (restore) => {
        if (await operation.run(base, { body: { action: "restore", restore: { ...restore, snapshot: selection.snapshot, target } }, message: "Restore finished" })) {
          setSelection(null);
        }
      }} />}
  </>;
}
