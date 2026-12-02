"use client";

import { Table } from "../../../components/ui/data";
import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";
import { useCsrf } from "../../../hooks/use-csrf";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AdminAgentsPage() {
  const csrfToken = useCsrf();
  const [agents, setAgents] = useState([]);
  const [tenants, setTenants] = useState([]);
  const [loading, setLoading] = useState(false);
  const [name, setName] = useState("");
  const [url, setUrl] = useState("");
  const [token, setToken] = useState("");
  const [assignTenantId, setAssignTenantId] = useState("");
  const [assignAgentId, setAssignAgentId] = useState("");
  const [status, setStatus] = useState("");

  useEffect(() => { loadAgents(); loadTenants(); }, []);

  async function loadAgents() {
    setLoading(true);
    try {
      const res = await fetch(`${API}/api/admin/agents`, { credentials: "include" });
      if (!res.ok) return;
      const data = await res.json();
      setAgents(data.agents || []);
    } catch { /* ignore */ }
    finally { setLoading(false); }
  }

  async function loadTenants() {
    try {
      const res = await fetch(`${API}/api/admin/tenants`, { credentials: "include" });
      if (!res.ok) return;
      const data = await res.json();
      setTenants(data.tenants || []);
    } catch { /* ignore */ }
  }

  async function handleCreate(e) {
    e.preventDefault(); setStatus("");
    const res = await fetch(`${API}/api/admin/agents`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ name, url, token }),
    });
    const data = await res.json();
    if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
    setStatus(`Agent "${name}" registered`);
    setName(""); setUrl(""); setToken("");
    loadAgents();
  }

  async function handleDelete(id) {
    const res = await fetch(`${API}/api/admin/agents/${id}`, {
      method: "DELETE", credentials: "include",
      headers: { "X-CSRF-Token": csrfToken },
    });
    if (!res.ok) { const d = await res.json(); setStatus(`Error: ${d.error}`); return; }
    setStatus("Agent removed");
    loadAgents();
  }

  async function handleAssign(e) {
    e.preventDefault(); setStatus("");
    const res = await fetch(`${API}/api/admin/tenants/assign-agent`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({
        tenant_id: parseInt(assignTenantId),
        agent_id: assignAgentId ? parseInt(assignAgentId) : null,
      }),
    });
    const data = await res.json();
    if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
    setStatus(`Tenant assigned to agent`);
    loadTenants();
  }

  return (
    <AppShell title="Agent Management" subtitle="Register hosting servers and assign tenants">
      <div className="grid-2">
        <div className="ui-card">
          <h2>Register Agent</h2>
          <form onSubmit={handleCreate}>
            <label>Name<input className="ui-input" value={name} onChange={(e) => setName(e.target.value)} placeholder="server-1" required /></label>
            <label>URL<input className="ui-input" value={url} onChange={(e) => setUrl(e.target.value)} placeholder="http://agent-1:8081" required /></label>
            <label>Token<input className="ui-input" type="password" value={token} onChange={(e) => setToken(e.target.value)} required /></label>
            <button type="submit" className="ui-button">Register</button>
          </form>
          {status && <p className="status-text">{status}</p>}
        </div>

        <div className="ui-card">
          <h2>Assign Tenant to Agent</h2>
          <form onSubmit={handleAssign}>
            <label>Tenant
              <select className="ui-input" value={assignTenantId} onChange={(e) => setAssignTenantId(e.target.value)} required>
                <option value="">Select tenant...</option>
                {tenants.map((t) => <option key={t.ID || t.id} value={t.ID || t.id}>{t.ClientName || t.client_name}</option>)}
              </select>
            </label>
            <label>Agent
              <select className="ui-input" value={assignAgentId} onChange={(e) => setAssignAgentId(e.target.value)}>
                <option value="">Default (legacy)</option>
                {agents.map((a) => <option key={a.id} value={a.id}>{a.name} — {a.url}</option>)}
              </select>
            </label>
            <button type="submit" className="ui-button">Assign</button>
          </form>
        </div>
      </div>

      <div className="ui-card" style={{ marginTop: "1rem" }}>
        <h2>Registered Agents</h2>
        <button className="ui-button" onClick={loadAgents}>Refresh</button>
        <Table label="Agents" style={{ marginTop: "0.5rem" }}>
          <thead><tr><th>ID</th><th>Name</th><th>URL</th><th>Status</th><th>Last Seen</th><th /></tr></thead>
          <tbody>
            {loading ? <TableLoading cols={6} /> :
             (agents || []).length === 0 ? <TableEmpty cols={6} message="No agents registered — using default" /> :
             agents.map((a) => (
              <tr key={a.id}>
                <td>{a.id}</td>
                <td>{a.name}</td>
                <td style={{ maxWidth: "200px", overflow: "hidden", textOverflow: "ellipsis" }}>{a.url}</td>
                <td><span className={`ui-badge ${a.status === "active" ? "" : "ui-badge--danger"}`}>{a.status}</span></td>
                <td>{a.last_seen_at ? new Date(a.last_seen_at).toLocaleString() : "never"}</td>
                <td><button className="ui-button ui-button--danger" onClick={() => handleDelete(a.id)}>Remove</button></td>
              </tr>
            ))}
          </tbody>
        </Table>
      </div>
    </AppShell>
  );
}
