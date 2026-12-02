"use client";

import { Table } from "../../components/ui/data";
import { useCallback, useEffect, useState } from "react";

export function CleanupPanel({ api, database, csrf, onChange }) {
  const endpoint = `${api}/api/me/databases/cleanup`;
  const query = `?database_id=${database.ID}`;
  const [state, setState] = useState(null);
  const [tables, setTables] = useState(null);
  const [now, setNow] = useState(0);
  const [operation, setOperation] = useState(null);
  const [confirmation, setConfirmation] = useState("");
  const [cascade, setCascade] = useState(false);
  const [full, setFull] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const remainingSeconds = Math.max(0, Math.ceil((Date.parse(state?.window?.expires_at) - now) / 1000));
  const open = Boolean(state?.window && remainingSeconds > 0);
  const windowKey = open ? state.window.opened_at : null;

  const request = useCallback(async (method, path = "", body) => {
    const res = await fetch(endpoint + path + query, {
      method, credentials: "include",
      headers: method === "GET" ? undefined : { "Content-Type": "application/json", "X-CSRF-Token": csrf },
      body: body && JSON.stringify(body),
    });
    const data = await res.json();
    if (!res.ok) throw new Error(data.error || "Cleanup request failed");
    return data;
  }, [csrf, endpoint, query]);

  const load = useCallback(async () => {
    try {
      setState(await request("GET"));
    } catch (err) {
      setError(err.message);
    }
  }, [request]);

  useEffect(() => {
    setNow(Date.now());
    load();
    const clock = setInterval(() => setNow(Date.now()), 1000);
    const refresh = setInterval(load, 10000);
    return () => {
      clearInterval(clock);
      clearInterval(refresh);
    };
  }, [load]);

  useEffect(() => {
    setTables(null);
    setOperation(null);
    if (!windowKey || !csrf) return;
    let current = true;
    request("POST", "/operations", { operation: "list" })
      .then((data) => { if (current) setTables(data.tables); })
      .catch((err) => { if (current) setError(err.message); });
    return () => { current = false; };
  }, [csrf, request, windowKey]);

  async function changeWindow(method) {
    setBusy(true);
    setError("");
    try {
      setState(await request(method));
      setTables(null);
      setOperation(null);
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
      await onChange();
    }
  }

  function select(action, table) {
    setOperation({ action, table });
    setConfirmation("");
    setCascade(false);
    setFull(false);
  }

  async function run(action, table) {
    setBusy(true);
    setError("");
    try {
      const payload = { operation: action, schema: table?.schema, table: table?.name };
      if (action === "truncate") payload.cascade = cascade;
      if (action === "vacuum") payload.full = full;
      const result = await request("POST", "/operations", payload);
      if (action === "list") {
        setTables(result.tables);
      } else {
        setOperation(null);
        setTables(null);
        const current = await request("GET");
        setState(current);
        if (current.window) {
          const list = await request("POST", "/operations", { operation: "list" });
          setTables(list.tables);
        }
      }
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
      await onChange();
    }
  }

  const destructive = operation?.action === "drop" || operation?.action === "truncate";
  const timeLeft = `${Math.floor(remainingSeconds / 60)}:${String(remainingSeconds % 60).padStart(2, "0")}`;

  return (
    <section className="ui-card">
      <h3>Cleanup mode · {database.DBName}</h3>
      <p>Database connections are blocked by the size limit. Use cleanup mode to free space.</p>
      {error && <p role="alert">{error}</p>}
      {!open && state && <>
        <button className="ui-button" disabled={busy || !csrf || state.remaining_opens === 0}
          onClick={() => changeWindow("POST")}>Open cleanup window</button>
        <p>{state.remaining_opens} customer opens remaining</p>
      </>}
      {open && <>
        <p>Time remaining {timeLeft}</p>
        <button className="ui-button" disabled={busy || !csrf} onClick={() => changeWindow("DELETE")}>Close window</button>
        <button className="ui-button" disabled={busy || !csrf} onClick={() => run("list")}>{tables ? "Refresh tables" : "Load tables"}</button>
        <button className="ui-button" disabled={busy || !csrf} onClick={() => select("vacuum")}>Vacuum database</button>
        {tables && <Table label="Database table cleanup">
          <thead><tr><th>Schema</th><th>Table</th><th>Size</th><th>Estimated rows</th><th>Actions</th></tr></thead>
          <tbody>
            {tables.length === 0 && <tr><td colSpan={5}>No managed tables</td></tr>}
            {tables.map((table) => <tr key={JSON.stringify([table.schema, table.name])}>
              <td>{table.schema}</td><td>{table.name}</td>
              <td>{table.total_bytes.toLocaleString()} bytes</td><td>{table.estimated_rows.toLocaleString()}</td>
              <td>{["truncate", "drop", "vacuum"].map((action) =>
                <button type="button" className="ui-button" key={action} disabled={busy || !csrf}
                  onClick={() => select(action, table)}>{action[0].toUpperCase() + action.slice(1)}</button>
              )}</td>
            </tr>)}
          </tbody>
        </Table>}
        {operation && <form onSubmit={(event) => {
          event.preventDefault();
          if (!destructive || confirmation === operation.table.name) run(operation.action, operation.table);
        }}>
          <p><strong>{operation.action.toUpperCase()}</strong> {operation.table
            ? <code>{operation.table.schema}.{operation.table.name}</code> : "all managed tables"}</p>
          {destructive && <label>Type the table name to confirm
            <input className="ui-input" value={confirmation} onChange={(event) => setConfirmation(event.target.value)} required />
          </label>}
          {operation.action === "truncate" && <label>
            <input type="checkbox" checked={cascade} onChange={(event) => setCascade(event.target.checked)} />
            CASCADE permanently deletes rows in tables that reference this table, recursively.
          </label>}
          {operation.action === "vacuum" && <label>
            <input type="checkbox" checked={full} onChange={(event) => setFull(event.target.checked)} />
            FULL rewrites tables and requires temporary free disk space.
          </label>}
          <button className={destructive ? "ui-button ui-button--danger" : "ui-button"}
            disabled={busy || !csrf || (destructive && confirmation !== operation.table.name)}>Confirm</button>
          <button className="ui-button" type="button" disabled={busy} onClick={() => setOperation(null)}>Cancel</button>
        </form>}
      </>}
    </section>
  );
}
