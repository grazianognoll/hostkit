"use client";

import Link from "next/link";
import { useState } from "react";
import { useApi, useMutation } from "../hooks/use-api";
import { formatBytes } from "../lib/format.mjs";
import { AdminSection, Resource, Table, Updated, useOperation } from "./admin-operations";
import { FilterSelect, RelativeTime } from "./admin-fields";
import { Button } from "./ui/button";
import { Disclosure } from "./ui/data";
import { Dialog } from "./ui/dialog";
import { Field, Select } from "./ui/field";
import { Alert, StatusPill } from "./ui/feedback";

const labels = { web: "Website", mysql: "MySQL", postgres: "PostgreSQL", mail: "Mail", manifest: "Panel manifest" };

export function AdminBackupPanel({ tenant }) {
  const base = `/api/admin/backups?tenant_id=${tenant}`;
  const history = useApi(base, { interval: 5000 });
  const [target, setTarget] = useState("local");
  const snapshots = useApi(`${base}&target=${target}`);
  const mutation = useMutation(base);
  const operation = useOperation();
  const [selection, setSelection] = useState(null);
  const [job, setJob] = useState(null);
  const assets = history.data?.assets ?? [];
  const active = operation.busy || (history.data?.runs ?? []).some((run) => ["pending", "running"].includes(run.status));

  function queue(body) {
    operation.run(async () => {
      const data = await mutation.mutate(body);
      setJob(data.job_id);
      setSelection(null);
      history.refresh();
      return "Backup operation queued.";
    });
  }

  return <div className="admin-stack">
    <AdminSection title="Backup runs and restores" actions={<Button disabled={!history.data || active || Boolean(history.error)}
      disabledReason={active ? "Wait for the current backup or restore to finish." : "Load backup history before starting a backup."}
      onClick={() => queue({ action: "backup" })}>Back up now</Button>}>
      {job && <p role="status"><Link href={`/admin/jobs?job=${job}#job-${job}`}>View queued job #{job}</Link></p>}
      <Resource resource={history}>{({ runs }) => <>
        <Table columns={["Submitted", "Operation", "Status", "Duration", "Result"]} empty="No backup runs yet"
          rows={(runs ?? []).map((run) => [run.id, <RelativeTime value={run.created_at} />, run.type === "backup_run" ? "Backup" : "Restore",
            <StatusPill status={run.status} />, run.duration_seconds == null ? "—" : `${run.duration_seconds} s`,
            <div className="admin-stack">
              {run.error && <p>{run.error}</p>}{run.destination && <code>{run.destination}</code>}{run.message && <p>{run.message}</p>}
              {run.cutover && <DatabaseCutover plan={run.cutover} />}
              {run.mailboxes?.map((item) => <div key={item.address}>{item.address} · <StatusPill status={item.status} /></div>)}
              {run.targets?.map((item) => <div key={item.target}>{item.target} · {formatBytes(item.size_bytes)} · <code title={item.snapshot}>{item.snapshot?.slice(0, 12)}</code></div>)}
            </div>])} />
        <Updated resource={history} />
      </>}</Resource>
    </AdminSection>
    <AdminSection title="Snapshots" actions={<Button variant="secondary" onClick={snapshots.refresh} loading={snapshots.refreshing}>Refresh snapshots</Button>}>
      {history.data?.s3_configured && <FilterSelect label="Repository" value={target} onChange={setTarget} options={[["local", "Local"], ["s3", "S3"]]} />}
      <Resource resource={snapshots}>{({ snapshots }) => <Table columns={["Date", "Resource", "Snapshot", "Action"]} empty="No snapshots in this repository"
        rows={(snapshots ?? []).map((snapshot) => {
          const [kind, ...nameParts] = (snapshot.tags?.[0] ?? "").split(":");
          const name = nameParts.join(":");
          const asset = assets.find((item) => item.kind === kind && item.name === name);
          return [snapshot.id, <RelativeTime value={snapshot.time} />, [labels[kind], asset?.label || name].filter(Boolean).join(" "),
            <code title={snapshot.id}>{snapshot.id.slice(0, 12)}</code>,
            asset && <Button size="sm" variant="secondary" disabled={active} disabledReason="Wait for the current operation to finish."
              onClick={() => setSelection({ snapshot: snapshot.id, asset })}>Restore</Button>];
        })} />}</Resource>
    </AdminSection>
    {selection && <RestoreDialog selection={selection} assets={assets} mailboxes={history.data?.mailboxes ?? []}
      busy={active} error={mutation.error} close={() => setSelection(null)}
      submit={(restore) => queue({ action: "restore", restore: { ...restore, snapshot: selection.snapshot, target } })} />}
  </div>;
}

function RestoreDialog({ selection, assets, mailboxes, busy, error, close, submit }) {
  const { asset } = selection;
  const [mode, setMode] = useState("export");
  const [confirmed, setConfirmed] = useState(false);
  const database = asset.kind === "mysql" || asset.kind === "postgres";
  const destinations = assets.filter((item) => item.kind === asset.kind && item.resource_id !== asset.resource_id && !item.import_blocked);
  const consequence = mode === "export" ? "This copies the snapshot into a private folder in the tenant home. Live data stays in place." :
    mode === "replace" ? "This replaces the live website files with the snapshot. Changes made since this backup can be lost." :
    database ? "This imports the snapshot into the selected empty staging database. Validate it before switching live traffic." :
    "This imports messages into the chosen live mailboxes. A repeat restore skips mailboxes already completed.";
  return <Dialog open className="admin-dialog" title={`Restore ${asset.label || asset.name}`} onClose={close}>
    <form onChange={(event) => { if (event.target.name !== "confirm") setConfirmed(false); }} onSubmit={(event) => {
      event.preventDefault();
      if (busy || !confirmed) return;
      const fields = new FormData(event.currentTarget);
      submit({ kind: asset.kind, resource_id: asset.resource_id, mode, confirm: true,
        destination_id: mode === "import" && database ? Number(fields.get("destination")) : 0,
        mailbox_id: Number(fields.get("mailbox")) });
    }}>
      <Field label="Restore mode"><Select value={mode} onChange={(event) => setMode(event.target.value)}>
        <option value="export">Export to a private folder</option>
        {asset.kind === "web" ? <option value="replace">Replace live website files</option> :
          <option value="import" disabled={database && !destinations.length}>Import into {database ? "a staging database" : "live mailboxes"}</option>}
      </Select></Field>
      {database && !destinations.length && <p>Create an empty database of the same type to enable staging.</p>}
      {database && mode === "import" && <Field label="Destination database" required><Select name="destination" defaultValue="">
        <option value="">Select a staging database</option>{destinations.map((item) => <option key={item.resource_id} value={item.resource_id}>{item.label || item.name}</option>)}
      </Select></Field>}
      {asset.kind === "mail" && <Field label="Mailbox"><Select name="mailbox">
        <option value="0">Entire domain</option>{mailboxes.filter((item) => item.domain_id === asset.resource_id).map((item) =>
          <option key={item.id} value={item.id}>{item.local_part}@{asset.name}</option>)}
      </Select></Field>}
      <Alert tone={mode === "export" ? "info" : "warning"}>{consequence}</Alert>
      <Field label="I confirm this restore and its destination"><input name="confirm" type="checkbox" checked={confirmed} onChange={(event) => setConfirmed(event.target.checked)} /></Field>
      {error && <Alert tone="danger">{error.message}</Alert>}
      <div className="ui-actions"><Button data-initial-focus variant="secondary" onClick={close}>Cancel</Button>
        <Button type="submit" variant={mode === "replace" ? "danger" : "primary"} loading={busy}
          disabled={!confirmed} disabledReason="Confirm the restore and its destination first.">Queue restore</Button></div>
    </form>
  </Dialog>;
}

function DatabaseCutover({ plan }) {
  return (
    <Disclosure summary="Plan database cutover">
      <ol>
        <li>Validate application queries against <code>{plan.staging}</code>.</li>
        <li>Pause writes and back up <code>{plan.original}</code> and <code>{plan.staging}</code>.</li>
        <li>Apply the application grants and switch its connection to <code>{plan.staging}</code>.</li>
        <li>Verify reads and writes before reopening traffic. Keep <code>{plan.original}</code> for rollback.</li>
      </ol>
      <p>{plan.engine === "postgres"
        ? "To keep the original database name, ask your database administrator to exchange the names and reconcile ownership and grants before reopening traffic."
        : "MySQL has no database rename. Ask your database administrator to review a table-level swap if the application must keep the original database name."}</p>
    </Disclosure>
  );
}

