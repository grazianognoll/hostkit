"use client";

import { useEffect, useId, useRef, useState } from "react";
import { Identifier, Query, Rows, Section } from "../../components/customer-ui";
import { Button } from "../../components/ui/button";
import { Dialog, useConfirm } from "../../components/ui/dialog";
import { Alert, Skeleton, useToast } from "../../components/ui/feedback";
import { useApi, useMutation } from "../../hooks/use-api";
import { formatBytes } from "../../lib/format.mjs";

export function CleanupPanel({ database, onChange }) {
  const query = `?database_id=${database.ID}`;
  const endpoint = "/api/me/databases/cleanup";
  const request = useApi(endpoint + query, { interval: 10000 });
  const windowMutation = useMutation(endpoint + query);
  const tableMutation = useMutation(endpoint + "/operations" + query);
  const tableCall = useRef(tableMutation.mutate);
  tableCall.current = tableMutation.mutate;
  const [now, setNow] = useState(0);
  const [vacuum, setVacuum] = useState(null);
  const [full, setFull] = useState(false);
  const [cascade, setCascade] = useState(false);
  const confirm = useConfirm();
  const notify = useToast();
  const checkId = useId();
  const state = request.data;
  const seconds = Math.max(0, Math.ceil((Date.parse(state?.window?.expires_at) - now) / 1000));
  const windowKey = now && seconds > 0 ? state?.window?.opened_at : null;
  const busy = windowMutation.loading || tableMutation.loading;
  const tables = tableMutation.data?.tables;

  useEffect(() => {
    function tick() { if (!document.hidden) setNow(Date.now()); }
    tick();
    const timer = setInterval(tick, 1000);
    document.addEventListener("visibilitychange", tick);
    return () => { clearInterval(timer); document.removeEventListener("visibilitychange", tick); };
  }, []);

  useEffect(() => {
    if (windowKey) void tableCall.current({ operation: "list" }).catch(() => {});
  }, [windowKey]);

  async function changeWindow(method) {
    try {
      await windowMutation.mutate(undefined, { method });
      notify(method === "POST" ? "Cleanup window opened" : "Cleanup window closed");
    } catch { /* The mutation shows the error. */ }
    finally { request.refresh(); onChange(); }
  }

  async function run(operation, table, options) {
    try {
      await tableMutation.mutate({ operation, schema: table?.schema, table: table?.name, ...options });
      if (operation !== "list") {
        notify("Cleanup operation completed");
        await tableMutation.mutate({ operation: "list" });
      }
    } catch { /* The mutation shows the error. */ }
    finally { request.refresh(); onChange(); }
  }

  async function remove(operation, table) {
    setCascade(false);
    const label = operation === "drop" ? "Delete table" : "Empty table";
    if (operation === "truncate") {
      setVacuum({ operation, table });
      return;
    }
    if (await confirm({ title: label + "?", body: "This permanently deletes the table and all its rows.",
      typeToConfirm: table.name, confirmLabel: label, danger: true })) await run(operation, table);
  }

  return <Section title={`Free up space in ${database.DBName}`}
    description="This database is over its storage limit. A temporary cleanup window lets you clear data while application connections are blocked.">
    <Query request={request}>{state && <>
      <p>{state.remaining_opens} cleanup {state.remaining_opens === 1 ? "window" : "windows"} remaining.</p>
      {windowMutation.error && <Alert tone="danger">{windowMutation.error.message} <Button variant="secondary" size="sm" onClick={request.refresh}>Refresh state</Button></Alert>}
      {windowKey ? <>
        <p>Time left in this window <strong>{Math.floor(seconds / 60)}:{String(seconds % 60).padStart(2, "0")}</strong></p>
        <div className="ui-actions">
          <Button loading={busy} variant="secondary" onClick={() => changeWindow("DELETE")}>Close window</Button>
          <Button loading={busy} variant="secondary" onClick={() => run("list")}>Refresh tables</Button>
          <Button loading={busy} variant="secondary" onClick={() => { setFull(false); setVacuum({ operation: "vacuum" }); }}>Reclaim space</Button>
        </div>
        {tableMutation.error && <Alert tone="danger">{tableMutation.error.message}</Alert>}
        {tableMutation.loading && <Skeleton label="Working on cleanup" />}
        {tables?.length ? <Rows label="Tables available for cleanup" columns={["Table", "Size", "Estimated rows", "Actions"]}
          rows={tables.map((table) => [JSON.stringify([table.schema, table.name]), <Identifier value={`${table.schema}.${table.name}`} />,
            formatBytes(table.total_bytes), table.estimated_rows.toLocaleString(), <div className="ui-actions">
              <Button size="sm" variant="danger" loading={busy} onClick={() => remove("truncate", table)}>Empty table</Button>
              <Button size="sm" variant="danger" loading={busy} onClick={() => remove("drop", table)}>Delete table</Button>
              <Button size="sm" variant="secondary" loading={busy} onClick={() => { setFull(false); setVacuum({ operation: "vacuum", table }); }}>Reclaim space</Button>
            </div>])} /> : tables && <p>No tables are available for cleanup.</p>}
      </> : <div><Button loading={busy} disabled={state.remaining_opens === 0} disabledReason="No cleanup windows remain. Contact your host for help."
        onClick={() => changeWindow("POST")}>Open cleanup window</Button></div>}
    </>}</Query>
    {vacuum && <Dialog open title={vacuum.operation === "truncate" ? "Empty table" : "Reclaim disk space"} onClose={() => setVacuum(null)}>
      <div className="customer-stack">
        <p>{vacuum.operation === "truncate" ? "This permanently deletes every row in the table." : "PostgreSQL can reuse space left by deleted rows. A full rewrite can return that space to the disk."}</p>
        <div className="check-field"><input id={checkId} type="checkbox" checked={vacuum.operation === "truncate" ? cascade : full}
          onChange={(event) => (vacuum.operation === "truncate" ? setCascade : setFull)(event.target.checked)} />
          <label htmlFor={checkId}>{vacuum.operation === "truncate" ? "Also permanently empty tables that reference this table" : "Rewrite tables (requires temporary free disk space)"}</label></div>
        <div><Button variant={vacuum.operation === "truncate" ? "danger" : "primary"} onClick={async () => {
          if (vacuum.operation === "truncate" && !await confirm({ title: "Permanently empty table?",
            body: cascade ? "Rows in this table and tables that reference it will be permanently deleted." : "All rows in the selected table will be permanently deleted.",
            typeToConfirm: vacuum.table.name, confirmLabel: "Empty table", danger: true })) return;
          setVacuum(null);
          await run(vacuum.operation, vacuum.table, vacuum.operation === "truncate" ? { cascade } : { full });
        }}>{vacuum.operation === "truncate" ? "Continue" : "Reclaim space"}</Button></div>
      </div>
    </Dialog>}
  </Section>;
}
