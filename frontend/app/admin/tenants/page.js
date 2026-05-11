"use client";

import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";
import { useCsrf } from "../../../hooks/use-csrf";
import { useJobStatus } from "../../../hooks/use-job-status";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AdminTenantsPage() {
  const csrfToken = useCsrf();
  const job = useJobStatus();
  const [tenants, setTenants] = useState([]);
  const [loading, setLoading] = useState(false);
  const [clientName, setClientName] = useState("");
  const [linuxUser, setLinuxUser] = useState("");
  const [password, setPassword] = useState("");
  const [status, setStatus] = useState("");

  useEffect(() => { loadTenants(); }, []);

  async function loadTenants() {
    setLoading(true);
    try {
      const res = await fetch(`${API}/api/admin/tenants`, { credentials: "include" });
      if (!res.ok) { setStatus("Failed to load tenants"); return; }
      const data = await res.json();
      setTenants(data.tenants || []);
      setStatus("");
    } catch (err) { setStatus(`Network error: ${err.message}`); }
    finally { setLoading(false); }
  }

  async function handleCreate(e) {
    e.preventDefault();
    setStatus("");
    try {
      const res = await fetch(`${API}/api/admin/tenants`, {
        method: "POST", credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
        body: JSON.stringify({ client_name: clientName, linux_user: linuxUser, password }),
      });
      const data = await res.json();
      if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
      job.trackJob(data.job_id);
      setClientName(""); setLinuxUser(""); setPassword("");
      loadTenants();
    } catch (err) { setStatus(`Error: ${err.message}`); }
  }

  return (
    <AppShell title="Tenant Provisioning" subtitle="Create and manage tenants">
      <div className="grid-2">
        <div className="ui-card">
          <h2>Create Tenant</h2>
          <form onSubmit={handleCreate}>
            <label>Client Name<input className="ui-input" value={clientName} onChange={(e) => setClientName(e.target.value)} required /></label>
            <label>Linux User<input className="ui-input" value={linuxUser} onChange={(e) => setLinuxUser(e.target.value)} required /></label>
            <label>Password<input className="ui-input" type="password" value={password} onChange={(e) => setPassword(e.target.value)} required minLength={8} /></label>
            <button type="submit" className="ui-button">Create Tenant</button>
          </form>
          {status && <p className="status-text">{status}</p>}
          {job.jobLabel() && <p className="status-text">{job.jobLabel()}</p>}
        </div>
        <div className="ui-card">
          <h2>Tenants</h2>
          <button className="ui-button" onClick={loadTenants}>Refresh</button>
          <table className="table">
            <thead><tr><th>ID</th><th>Client Name</th><th>Linux User</th><th>Status</th></tr></thead>
            <tbody>
              {loading ? <TableLoading cols={4} /> :
               (tenants || []).length === 0 ? <TableEmpty cols={4} message="No tenants yet" /> :
               tenants.map((t) => (
                <tr key={t.ID || t.id}>
                  <td>{t.ID || t.id}</td>
                  <td>{t.ClientName || t.client_name}</td>
                  <td>{t.LinuxUser || t.linux_user}</td>
                  <td><span className="ui-badge">{t.Status || t.status}</span></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </AppShell>
  );
}
