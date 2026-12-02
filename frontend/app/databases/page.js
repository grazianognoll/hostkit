"use client";

import { Table } from "../../components/ui/data";
import { useCallback, useEffect, useState } from "react";
import { AppShell } from "../../components/layout/app-shell";
import { TableEmpty } from "../../components/ui/table-status";
import { useCsrf } from "../../hooks/use-csrf";
import { CleanupPanel } from "./cleanup-panel";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";
const paths = { database: "databases", user: "database-users", grant: "database-grants" };
const engineLabel = { mysql: "MySQL", postgres: "PostgreSQL" };

function EngineSelect({ value, onChange }) {
  return (
    <label>Engine
      <select className="ui-input" value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="mysql">MySQL</option>
        <option value="postgres">PostgreSQL</option>
      </select>
    </label>
  );
}

function State({ resource }) {
  return <><span className="ui-badge">{resource.Status}</span>{resource.LastError && <p>{resource.LastError}</p>}</>;
}

export default function DatabasesPage() {
  const csrf = useCsrf();
  const [resources, setResources] = useState({ database: [], user: [], grant: [] });
  const [prefix, setPrefix] = useState("");
  const [remoteEnabled, setRemoteEnabled] = useState(false);
  const [databaseEngine, setDatabaseEngine] = useState("mysql");
  const [userEngine, setUserEngine] = useState("mysql");
  const [grantDatabase, setGrantDatabase] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [retry, setRetry] = useState(null);
  const [resetUser, setResetUser] = useState(null);
  const [remoteUser, setRemoteUser] = useState(null);

  const load = useCallback(async () => {
    try {
      const entries = await Promise.all(Object.entries(paths).map(async ([kind, path]) => {
        const res = await fetch(`${API}/api/me/${path}`, { credentials: "include" });
        const data = await res.json();
        if (!res.ok) throw new Error(data.error || "Could not load database resources");
        if (kind === "user") {
          setRemoteEnabled(data.mysql_remote_enabled);
          setPrefix(data.prefix);
        }
        const rows = data[{ database: "databases", user: "users", grant: "grants" }[kind]];
        return [kind, rows || []];
      }));
      setResources(Object.fromEntries(entries));
    } catch (err) {
      setError(err.message);
    }
  }, []);

  useEffect(() => {
    load();
    const refresh = setInterval(load, 5000);
    return () => clearInterval(refresh);
  }, [load]);

  async function mutate(kind, method, id, body) {
    setBusy(true);
    setError("");
    try {
      const query = id ? `?${kind}_id=${id}` : "";
      const res = await fetch(`${API}/api/me/${paths[kind]}${query}`, {
        method, credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
        body: body && JSON.stringify(body),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Database operation failed");
      await load();
      return true;
    } catch (err) {
      setError(err.message);
      return false;
    } finally {
      setBusy(false);
    }
  }

  async function createDatabase(e) {
    e.preventDefault();
    const form = e.currentTarget;
    const values = new FormData(form);
    if (await mutate("database", "POST", null, {
      name: values.get("name"), engine: databaseEngine, size_limit_mb: Number(values.get("limit")),
    })) form.reset();
  }

  async function createUser(e) {
    e.preventDefault();
    const form = e.currentTarget;
    const values = new FormData(form);
    if (await mutate("user", "POST", null, {
      name: values.get("name"), engine: userEngine, password: values.get("password"),
      remote_cidrs: String(values.get("remote") || "").split(/[\s,]+/).filter(Boolean),
    })) form.reset();
  }

  function createGrant(e) {
    e.preventDefault();
    const values = new FormData(e.currentTarget);
    mutate("grant", "POST", null, {
      database_id: Number(grantDatabase), user_id: Number(values.get("user")), privilege: values.get("privilege"),
    });
  }

  function actions(kind, resource, deleteLabel) {
    const pending = resource.Status === "provisioning" || resource.Status === "deleting";
    return <>
      {resource.Status === "failed" &&
        <button className="ui-button" disabled={busy} onClick={() => setRetry({ kind, ...resource })}>Retry</button>}
      <button className="ui-button ui-button--danger" disabled={busy || pending}
        onClick={() => mutate(kind, "DELETE", resource.ID)}>{deleteLabel}</button>
    </>;
  }

  const selected = resources.database.find((db) => String(db.ID) === grantDatabase);

  return (
    <AppShell title="Databases" subtitle="Manage MySQL and PostgreSQL databases, logins, and grants">
      {error && <p className="status-text" role="alert">{error}</p>}
      <div className="grid-2">
        <div className="ui-card">
          <h2>Create Database</h2>
          <p className="status-text">Name prefix <code>{prefix}</code></p>
          <form onSubmit={createDatabase}>
            <EngineSelect value={databaseEngine} onChange={setDatabaseEngine} />
            <label>Name<input className="ui-input" name="name" required /></label>
            <label>Size limit (MiB)<input className="ui-input" name="limit" type="number" min="1" max="1000000" defaultValue="256" required /></label>
            <button className="ui-button" disabled={busy || !csrf}>Create Database</button>
          </form>
        </div>
        <div className="ui-card">
          <h2>Create Database User</h2>
          <form onSubmit={createUser}>
            <EngineSelect value={userEngine} onChange={setUserEngine} />
            <label>Name<input className="ui-input" name="name" required /></label>
            <label>Password<input className="ui-input" name="password" type="password" minLength={8} required /></label>
            {remoteEnabled && userEngine === "mysql" && (
              <label>Remote IPv4 addresses or CIDRs
                <textarea className="ui-input" name="remote" placeholder="Leave empty for internal access only" />
              </label>
            )}
            <button className="ui-button" disabled={busy || !csrf}>Create User</button>
          </form>
        </div>
      </div>

      <div className="ui-card">
        <h2>Databases</h2>
        <Table label="Databases">
          <thead><tr><th>Name</th><th>Engine</th><th>Usage / limit</th><th>Status</th><th>Actions</th></tr></thead>
          <tbody>
            {resources.database.length === 0 && <TableEmpty cols={5} message="No databases" />}
            {resources.database.map((db) => <tr key={db.ID}>
              <td><code>{db.DBName}</code></td><td>{engineLabel[db.Engine]}</td>
              <td>{(db.UsageBytes / 1048576).toFixed(1)} / {db.SizeLimitMB} MiB</td>
              <td><State resource={db} /></td><td>{actions("database", db, "Drop")}</td>
            </tr>)}
          </tbody>
        </Table>
      </div>

      {resources.database.filter((db) => db.Engine === "postgres" && db.Status === "over_quota").map((db) =>
        <CleanupPanel key={db.ID} api={API} database={db} csrf={csrf} onChange={load} />
      )}

      <div className="ui-card">
        <h2>Database Users</h2>
        <Table label="Database users">
          <thead><tr><th>Username</th><th>Engine</th><th>Remote sources</th><th>Status</th><th>Actions</th></tr></thead>
          <tbody>
            {resources.user.length === 0 && <TableEmpty cols={5} message="No database users" />}
            {resources.user.map((user) => <tr key={user.ID}>
              <td><code>{user.Username}</code></td><td>{engineLabel[user.Engine]}</td>
              <td>{user.RemoteCIDRs || "Off"}</td><td><State resource={user} />
                {user.CredentialsResetRequired && <p>Password reset required</p>}</td>
              <td>
                {user.Engine === "mysql" && user.Status === "active" && (remoteEnabled || user.RemoteCIDRs) &&
                  <button className="ui-button" disabled={busy} onClick={() => setRemoteUser(user)}>Remote access</button>}
                {user.CredentialsResetRequired && user.Status === "active" && (
                  <button className="ui-button" disabled={busy || !csrf} onClick={() => setResetUser(user.ID)}>Reset password</button>
                )}
                {resetUser === user.ID && <form onSubmit={async (event) => {
                  event.preventDefault();
                  const password = new FormData(event.currentTarget).get("password");
                  if (await mutate("user", "PATCH", user.ID, { password })) setResetUser(null);
                }}>
                  <label>New password<input className="ui-input" name="password" type="password" autoComplete="new-password" minLength={8} required /></label>
                  <button className="ui-button" disabled={busy || !csrf}>Save password</button>
                </form>}
                {actions("user", user, "Drop")}
              </td>
            </tr>)}
          </tbody>
        </Table>
      </div>

      <div className="ui-card">
        <h2>Grants</h2>
        <form onSubmit={createGrant}>
          <label>Database
            <select className="ui-input" value={grantDatabase} onChange={(e) => setGrantDatabase(e.target.value)} required>
              <option value="">Select a database</option>
              {resources.database.filter((db) => ["active", "over_quota"].includes(db.Status)).map((db) =>
                <option key={db.ID} value={db.ID}>{db.DBName}</option>)}
            </select>
          </label>
          <label>User
            <select key={grantDatabase} className="ui-input" name="user" required>
              <option value="">Select a user</option>
              {resources.user.filter((user) => user.Status === "active" && user.Engine === selected?.Engine).map((user) =>
                <option key={user.ID} value={user.ID}>{user.Username}</option>)}
            </select>
          </label>
          <label>Privilege
            <select className="ui-input" name="privilege">
              {["ALL", "SELECT", "INSERT", "UPDATE", "DELETE"].map((value) => <option key={value}>{value}</option>)}
            </select>
          </label>
          <button className="ui-button" disabled={busy || !csrf}>Grant</button>
        </form>
        <Table label="Database grants">
          <thead><tr><th>Database</th><th>User</th><th>Privilege</th><th>Status</th><th>Actions</th></tr></thead>
          <tbody>
            {resources.grant.length === 0 && <TableEmpty cols={5} message="No grants" />}
            {resources.grant.map((grant) => <tr key={grant.ID}>
              <td>{resources.database.find((db) => db.ID === grant.DatabaseID)?.DBName}</td>
              <td>{resources.user.find((user) => user.ID === grant.UserID)?.Username}</td>
              <td>{grant.Privilege}</td><td><State resource={grant} /></td>
              <td>{actions("grant", grant, "Revoke")}</td>
            </tr>)}
          </tbody>
        </Table>
      </div>

      {remoteUser && <form className="ui-card" onSubmit={async (e) => {
        e.preventDefault();
        const values = new FormData(e.currentTarget);
        const remote_cidrs = String(values.get("remote") || "").split(/[\s,]+/).filter(Boolean);
        if (await mutate("user", "PUT", remoteUser.ID, { remote_cidrs, password: values.get("password") })) setRemoteUser(null);
      }}>
        <h2>Remote access for {remoteUser.Username}</h2>
        {remoteEnabled && <>
          <label>Remote IPv4 addresses or CIDRs
            <textarea className="ui-input" name="remote" defaultValue={remoteUser.RemoteCIDRs} />
          </label>
          <label>Remote password, required when the allowlist has entries
            <input className="ui-input" name="password" type="password" minLength={8} />
          </label>
        </>}
        <button className="ui-button" disabled={busy}>{remoteEnabled ? "Save remote access" : "Remove remote access"}</button>
        <button className="ui-button" type="button" onClick={() => setRemoteUser(null)}>Cancel</button>
      </form>}

      {retry && <form className="ui-card" onSubmit={async (e) => {
        e.preventDefault();
        const password = new FormData(e.currentTarget).get("password");
        if (await mutate(retry.kind, "PATCH", retry.ID, password ? { password } : {})) setRetry(null);
      }}>
        <h2>Retry failed operation</h2>
        {retry.kind === "user" && <label>Password, required when retrying account creation or enabling remote access
          <input className="ui-input" name="password" type="password" minLength={8} />
        </label>}
        <button className="ui-button" disabled={busy}>Retry</button>
        <button className="ui-button" type="button" onClick={() => setRetry(null)}>Cancel</button>
      </form>}
    </AppShell>
  );
}
