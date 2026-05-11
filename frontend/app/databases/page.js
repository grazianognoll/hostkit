"use client";

import { useState, useEffect } from "react";
import { AppShell } from "../../components/layout/app-shell";
import { TableEmpty, TableLoading } from "../../components/ui/table-status";
import { useCsrf } from "../../hooks/use-csrf";
import { useJobStatus } from "../../hooks/use-job-status";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function DatabasesPage() {
  const csrfToken = useCsrf();
  const job = useJobStatus();
  const [databases, setDatabases] = useState([]);
  const [dbUsers, setDbUsers] = useState([]);
  const [dbLoading, setDbLoading] = useState(false);
  const [prefix, setPrefix] = useState("");
  const [dbName, setDbName] = useState("");
  const [userName, setUserName] = useState("");
  const [userPassword, setUserPassword] = useState("");
  const [grantDbId, setGrantDbId] = useState("");
  const [grantUserId, setGrantUserId] = useState("");
  const [grantPriv, setGrantPriv] = useState("ALL");
  const [status, setStatus] = useState("");

  useEffect(() => { loadDatabases(); loadUsers(); }, []);

  async function loadDatabases() {
    setDbLoading(true);
    try {
      const res = await fetch(`${API}/api/me/databases`, { credentials: "include" });
      if (!res.ok) {
        if (res.status === 403) setStatus("MySQL not enabled for this tenant");
        return;
      }
      const data = await res.json();
      setDatabases(data.databases || []);
      setPrefix(data.prefix || "");
      setStatus("");
    } catch (err) { setStatus(`Error: ${err.message}`); }
    finally { setDbLoading(false); }
  }

  async function loadUsers() {
    try {
      const res = await fetch(`${API}/api/me/database-users`, { credentials: "include" });
      if (!res.ok) return;
      const data = await res.json();
      setDbUsers(data.users || []);
    } catch { /* ignore */ }
  }

  async function createDB(e) {
    e.preventDefault(); setStatus("");
    const res = await fetch(`${API}/api/me/databases`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ name: dbName }),
    });
    const data = await res.json();
    if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
    job.trackJob(data.job_id); setDbName(""); loadDatabases();
  }

  async function deleteDB(id) {
    const res = await fetch(`${API}/api/me/databases?database_id=${id}`, {
      method: "DELETE", credentials: "include", headers: { "X-CSRF-Token": csrfToken },
    });
    const data = await res.json();
    if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
    job.trackJob(data.job_id); loadDatabases();
  }

  async function createUser(e) {
    e.preventDefault(); setStatus("");
    const res = await fetch(`${API}/api/me/database-users`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ name: userName, password: userPassword }),
    });
    const data = await res.json();
    if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
    job.trackJob(data.job_id); setUserName(""); setUserPassword(""); loadUsers();
  }

  async function deleteUser(id) {
    const res = await fetch(`${API}/api/me/database-users?user_id=${id}`, {
      method: "DELETE", credentials: "include", headers: { "X-CSRF-Token": csrfToken },
    });
    const data = await res.json();
    if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
    job.trackJob(data.job_id); loadUsers();
  }

  async function createGrant(e) {
    e.preventDefault(); setStatus("");
    const res = await fetch(`${API}/api/me/database-grants`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ database_id: parseInt(grantDbId), user_id: parseInt(grantUserId), privilege: grantPriv }),
    });
    const data = await res.json();
    if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
    job.trackJob(data.job_id);
  }

  return (
    <AppShell title="Databases" subtitle="Manage MySQL databases and users">
      {status && <p className="status-text">{status}</p>}
      {job.jobLabel() && <p className="status-text">{job.jobLabel()}</p>}

      <div className="grid-2">
        <div className="ui-card">
          <h2>Create Database</h2>
          <p className="status-text">Prefix: <code>{prefix}</code></p>
          <form onSubmit={createDB}>
            <label>Name<input className="ui-input" value={dbName} onChange={(e) => setDbName(e.target.value)} placeholder="myapp" required /></label>
            <button type="submit" className="ui-button">Create Database</button>
          </form>
        </div>
        <div className="ui-card">
          <h2>Create Database User</h2>
          <form onSubmit={createUser}>
            <label>Name<input className="ui-input" value={userName} onChange={(e) => setUserName(e.target.value)} placeholder="appuser" required /></label>
            <label>Password<input className="ui-input" type="password" value={userPassword} onChange={(e) => setUserPassword(e.target.value)} required minLength={8} /></label>
            <button type="submit" className="ui-button">Create User</button>
          </form>
        </div>
      </div>

      <div className="grid-2">
        <div className="ui-card">
          <h2>Databases</h2>
          <table className="table">
            <thead><tr><th>Name</th><th>Limit</th><th>Status</th><th /></tr></thead>
            <tbody>
              {dbLoading ? <TableLoading cols={4} /> :
               databases.length === 0 ? <TableEmpty cols={4} message="No databases yet" /> :
               databases.map((d) => (
                <tr key={d.ID || d.id}>
                  <td><code>{d.DBName || d.db_name}</code></td>
                  <td>{d.SizeLimitMB || d.size_limit_mb} MB</td>
                  <td><span className="ui-badge">{d.Status || d.status}</span></td>
                  <td><button className="ui-button ui-button--danger" onClick={() => deleteDB(d.ID || d.id)}>Drop</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <div className="ui-card">
          <h2>Database Users</h2>
          <table className="table">
            <thead><tr><th>Username</th><th>Status</th><th /></tr></thead>
            <tbody>
              {dbUsers.length === 0 ? <TableEmpty cols={3} message="No users yet" /> :
               dbUsers.map((u) => (
                <tr key={u.ID || u.id}>
                  <td><code>{u.Username || u.username}</code></td>
                  <td><span className="ui-badge">{u.Status || u.status}</span></td>
                  <td><button className="ui-button ui-button--danger" onClick={() => deleteUser(u.ID || u.id)}>Drop</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>

      <div className="ui-card">
        <h2>Grant Access</h2>
        <form onSubmit={createGrant} style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap", alignItems: "end" }}>
          <label>Database
            <select className="ui-input" value={grantDbId} onChange={(e) => setGrantDbId(e.target.value)} required>
              <option value="">Select...</option>
              {databases.map((d) => <option key={d.ID || d.id} value={d.ID || d.id}>{d.DBName || d.db_name}</option>)}
            </select>
          </label>
          <label>User
            <select className="ui-input" value={grantUserId} onChange={(e) => setGrantUserId(e.target.value)} required>
              <option value="">Select...</option>
              {dbUsers.map((u) => <option key={u.ID || u.id} value={u.ID || u.id}>{u.Username || u.username}</option>)}
            </select>
          </label>
          <label>Privilege
            <select className="ui-input" value={grantPriv} onChange={(e) => setGrantPriv(e.target.value)}>
              <option value="ALL">ALL</option>
              <option value="SELECT">SELECT</option>
              <option value="INSERT">INSERT</option>
              <option value="UPDATE">UPDATE</option>
              <option value="DELETE">DELETE</option>
            </select>
          </label>
          <button type="submit" className="ui-button">Grant</button>
        </form>
      </div>
    </AppShell>
  );
}
