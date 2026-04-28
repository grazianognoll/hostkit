"use client";

import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AdminTenantsPage() {
  const [tenants, setTenants] = useState([]);
  const [clientName, setClientName] = useState("");
  const [linuxUser, setLinuxUser] = useState("");
  const [password, setPassword] = useState("");
  const [csrfToken, setCsrfToken] = useState("");
  const [status, setStatus] = useState("");

  useEffect(() => {
    loadTenants();
    const stored = document.cookie
      .split("; ")
      .find((c) => c.startsWith("hostkit_csrf="));
    if (stored) setCsrfToken(stored.split("=")[1]);
  }, []);

  async function loadTenants() {
    try {
      const res = await fetch(`${API}/api/admin/tenants`, { credentials: "include" });
      if (!res.ok) return;
      const data = await res.json();
      setTenants(data.tenants || []);
    } catch {
      /* ignore */
    }
  }

  async function handleCreate(e) {
    e.preventDefault();
    setStatus("");
    try {
      const res = await fetch(`${API}/api/admin/tenants`, {
        method: "POST",
        credentials: "include",
        headers: {
          "Content-Type": "application/json",
          "X-CSRF-Token": csrfToken,
        },
        body: JSON.stringify({
          client_name: clientName,
          linux_user: linuxUser,
          password,
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        setStatus(`Error: ${data.error}`);
        return;
      }
      setStatus(`Tenant created — Job #${data.job_id} queued`);
      setClientName("");
      setLinuxUser("");
      setPassword("");
      loadTenants();
    } catch (err) {
      setStatus(`Error: ${err.message}`);
    }
  }

  return (
    <AppShell title="Tenant Provisioning" subtitle="Create and manage tenants">
      <div className="grid-2">
        <div className="ui-card">
          <h2>Create Tenant</h2>
          <form onSubmit={handleCreate}>
            <label>
              Client Name
              <input
                className="ui-input"
                value={clientName}
                onChange={(e) => setClientName(e.target.value)}
                required
              />
            </label>
            <label>
              Linux User
              <input
                className="ui-input"
                value={linuxUser}
                onChange={(e) => setLinuxUser(e.target.value)}
                required
              />
            </label>
            <label>
              Password
              <input
                className="ui-input"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                required
                minLength={8}
              />
            </label>
            <button type="submit" className="ui-button">
              Create Tenant
            </button>
          </form>
          {status && <p className="status-text">{status}</p>}
        </div>

        <div className="ui-card">
          <h2>Tenants</h2>
          <button className="ui-button" onClick={loadTenants}>
            Refresh
          </button>
          <table className="table">
            <thead>
              <tr>
                <th>ID</th>
                <th>Client Name</th>
                <th>Linux User</th>
                <th>Status</th>
              </tr>
            </thead>
            <tbody>
              {(tenants || []).map((t) => (
                <tr key={t.ID || t.id}>
                  <td>{t.ID || t.id}</td>
                  <td>{t.ClientName || t.client_name}</td>
                  <td>{t.LinuxUser || t.linux_user}</td>
                  <td>
                    <span className="ui-badge">{t.Status || t.status}</span>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </AppShell>
  );
}
