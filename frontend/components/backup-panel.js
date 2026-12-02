"use client";

import { Table } from "./ui/data";
import { useCallback, useEffect, useState } from "react";
import { useCsrf } from "../hooks/use-csrf";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";
const labels = { web: "Website", mysql: "MySQL", postgres: "PostgreSQL", mail: "Mail", manifest: "Panel manifest" };

export function backupDate(value) {
  return value ? new Date(value).toLocaleString() : "—";
}

export function backupBytes(value) {
  if (value == null) return "—";
  return value >= 1048576 ? `${(value / 1048576).toLocaleString(undefined, { maximumFractionDigits: 1 })} MiB` : `${value.toLocaleString()} B`;
}

export async function backupRequest(path, options = {}) {
  const res = await fetch(`${API}${path}`, { credentials: "include", ...options });
  const data = await res.json();
  if (!res.ok) throw new Error(data.error || "Backup request failed");
  return data;
}

function RestoreForm({ asset, assets, mailboxes, busy, submit, cancel }) {
  const [mode, setMode] = useState("export");
  const destinations = assets.filter((item) => item.kind === asset.kind && item.resource_id !== asset.resource_id && !item.import_blocked);
  const [destination, setDestination] = useState(0);
  const [mailbox, setMailbox] = useState(0);
  const [confirmed, setConfirmed] = useState(false);
  const database = asset.kind === "mysql" || asset.kind === "postgres";
  const live = mode !== "export";
  return (
    <form className="card" onSubmit={(event) => {
      event.preventDefault();
      submit({
        kind: asset.kind, resource_id: asset.resource_id, mode, confirm: confirmed,
        destination_id: mode === "import" && database ? destination : 0,
        mailbox_id: mailbox,
      });
    }}>
      <h3>Restore {asset.label || asset.name}</h3>
      <label>Restore mode
        <select className="ui-input" value={mode} onChange={(e) => { setMode(e.target.value); setConfirmed(false); }}>
          <option value="export">Export to a restored folder</option>
          {asset.kind === "web" ? <option value="replace">Replace live web files</option> :
            <option value="import" disabled={database && !destinations.length}>Import into {database ? "a fresh staging database" : "the mail server"}</option>}
        </select>
      </label>
      {database && !destinations.length && <p>Create an empty database in Databases to enable staging.</p>}
      {database && mode === "import" && (
        <label>Destination database
          <select required className="ui-input" value={destination || ""} onChange={(e) => { setDestination(Number(e.target.value)); setConfirmed(false); }}>
            <option value="">Select a newly provisioned database</option>
            {destinations.map((item) =>
              <option key={item.resource_id} value={item.resource_id}>{item.name}</option>)}
          </select>
        </label>
      )}
      {asset.kind === "mail" && (
        <label>Mailbox
          <select className="ui-input" value={mailbox} onChange={(e) => { setMailbox(Number(e.target.value)); setConfirmed(false); }}>
            <option value={0}>Entire domain</option>
            {mailboxes.filter((item) => item.domain_id === asset.resource_id).map((item) =>
              <option key={item.id} value={item.id}>{item.local_part}@{asset.name}</option>)}
          </select>
        </label>
      )}
      <p>{live ? (asset.kind === "mail" ? "Restoring this snapshot again skips mailboxes already completed." : "Use an empty staging database. After validation, arrange a separate cutover to the restored data.") : "The restored data will be copied into a private folder in the tenant home."}</p>
      <label><input type="checkbox" required checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} /> I confirm this restore and its destination.</label>
      <div>
        <button type="submit" className="ui-button" disabled={!confirmed || busy || (database && mode === "import" && !destination)}>Queue restore</button>{" "}
        <button type="button" className="ui-button" onClick={cancel}>Cancel</button>
      </div>
    </form>
  );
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
  const csrf = useCsrf();
  const base = tenantID ? `/api/admin/backups?tenant_id=${tenantID}` : "/api/me/backups";
  const separator = tenantID ? "&" : "?";
  const [history, setHistory] = useState({ runs: [], assets: [], mailboxes: [] });
  const [target, setTarget] = useState("local");
  const [snapshots, setSnapshots] = useState([]);
  const [selection, setSelection] = useState(null);
  const [historyError, setHistoryError] = useState("");
  const [snapshotError, setSnapshotError] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);

  const loadHistory = useCallback(async () => {
    try {
      setHistory(await backupRequest(base));
      setHistoryError("");
    } catch (err) {
      setHistoryError(err.message);
    }
  }, [base]);

  const loadSnapshots = useCallback(async () => {
    try {
      const data = await backupRequest(`${base}${separator}target=${target}`);
      setSnapshots(data.snapshots || []);
      setSnapshotError("");
    } catch (err) {
      setSnapshots([]);
      setSnapshotError(err.message);
    }
  }, [base, separator, target]);

  useEffect(() => {
    loadHistory();
    const interval = setInterval(loadHistory, 5000);
    return () => clearInterval(interval);
  }, [loadHistory]);

  useEffect(() => {
    let active = true;
    backupRequest(`${base}${separator}target=${target}`).then((data) => {
      if (active) { setSnapshots(data.snapshots || []); setSnapshotError(""); }
    }).catch((err) => {
      if (active) { setSnapshots([]); setSnapshotError(err.message); }
    });
    return () => { active = false; };
  }, [base, separator, target]);

  async function queue(body) {
    setBusy(true);
    setMessage("");
    try {
      const data = await backupRequest(base, {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
        body: JSON.stringify(body),
      });
      setMessage(`Job #${data.job_id} queued.`);
      setSelection(null);
      await loadHistory();
    } catch (err) {
      setMessage(err.message);
    } finally {
      setBusy(false);
    }
  }

  const activeRun = history.runs.some((run) => run.status === "pending" || run.status === "running");
  return (
    <>
      <section className="card">
        <h2>Backup runs and restores</h2>
        {historyError && <p role="alert">{historyError}</p>}
        <button className="ui-button" disabled={busy || activeRun || Boolean(historyError)} onClick={() => queue({ action: "backup" })}>Back up now</button>
        {message && <p role="status">{message}</p>}
        <Table label="Backup history">
          <thead><tr><th>Submitted</th><th>Operation</th><th>Status</th><th>Duration</th><th>Result</th></tr></thead>
          <tbody>
            {history.runs.map((run) => (
              <tr key={run.id}>
                <td>{backupDate(run.created_at)}</td>
                <td>{run.type === "backup_run" ? "Backup" : "Restore"}</td>
                <td>{run.status}</td>
                <td>{run.duration_seconds == null ? "—" : `${run.duration_seconds} s`}</td>
                <td>{run.error && <p>{run.error}</p>}{run.destination && <code>{run.destination}</code>}{run.message && <p>{run.message}</p>}
                  {run.cutover && <DatabaseCutover plan={run.cutover} />}
                  {run.mailboxes?.map((item) => <div key={item.address}>{item.address} · {item.status}</div>)}
                  {run.targets?.map((item) => <div key={item.target}>{item.target} · {backupBytes(item.size_bytes)} · <code title={item.snapshot}>{item.snapshot.slice(0, 12)}</code></div>)}
                </td>
              </tr>
            ))}
          </tbody>
        </Table>
        {!history.runs.length && !historyError && <p>No backup runs yet.</p>}
      </section>
      <section className="card">
        <h2>Snapshots</h2>
        <label>Repository
          <select className="ui-input" value={target} onChange={(e) => {
            setTarget(e.target.value); setSelection(null); setSnapshots([]); setSnapshotError("");
          }}>
            <option value="local">Local</option><option value="s3">S3</option>
          </select>
        </label>{" "}
        <button className="ui-button" onClick={loadSnapshots}>Refresh snapshots</button>
        {snapshotError && <p role="alert">{snapshotError}</p>}
        {selection && <RestoreForm key={selection.snapshot} asset={selection.asset} assets={history.assets}
          mailboxes={history.mailboxes} busy={busy || activeRun} cancel={() => setSelection(null)}
          submit={(restore) => queue({ action: "restore", restore: { ...restore, snapshot: selection.snapshot, target } })} />}
        <Table label="Backup snapshots">
          <thead><tr><th>Date</th><th>Resource</th><th>Snapshot</th><th>Action</th></tr></thead>
          <tbody>
            {snapshots.map((snapshot) => {
              const [kind, name] = snapshot.tags[0].split(":");
              const asset = history.assets.find((item) => item.kind === kind && item.name === name);
              return (
                <tr key={snapshot.id}>
                  <td>{backupDate(snapshot.time)}</td><td>{labels[kind]} {asset?.label || name}</td>
                  <td><code title={snapshot.id}>{snapshot.id.slice(0, 12)}</code></td>
                  <td>{asset && <button className="ui-button" disabled={activeRun} onClick={() => setSelection({ asset, snapshot: snapshot.id })}>Restore</button>}</td>
                </tr>
              );
            })}
          </tbody>
        </Table>
        {!snapshots.length && !snapshotError && <p>No snapshots in this repository.</p>}
      </section>
    </>
  );
}
