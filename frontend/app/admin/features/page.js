"use client";

import { Table } from "../../../components/ui/data";
import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";
import { useCsrf } from "../../../hooks/use-csrf";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AdminFeaturesPage() {
  const csrfToken = useCsrf();
  const [tenantId, setTenantId] = useState("");
  const [features, setFeatures] = useState([]);
  const [loading, setLoading] = useState(false);
  const [featureName, setFeatureName] = useState("");
  const [enabled, setEnabled] = useState(true);
  const [limitValue, setLimitValue] = useState("");
  const [status, setStatus] = useState("");

  async function loadFeatures() {
    if (!tenantId) return;
    setLoading(true); setStatus("");
    try {
      const res = await fetch(`${API}/api/admin/tenants/${tenantId}/features`, { credentials: "include" });
      if (!res.ok) { const data = await res.json(); setStatus(`Error: ${data.error}`); return; }
      const data = await res.json();
      setFeatures(data.features || []);
    } catch (err) { setStatus(`Error: ${err.message}`); }
    finally { setLoading(false); }
  }

  async function handleUpsert(e) {
    e.preventDefault();
    if (!tenantId || !featureName) return;
    setStatus("");
    const feature = { feature_name: featureName, enabled };
    if (limitValue !== "") feature.limit_value = parseInt(limitValue, 10);
    try {
      const res = await fetch(`${API}/api/admin/tenants/${tenantId}/features`, {
        method: "PATCH", credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
        body: JSON.stringify({ features: [feature] }),
      });
      const data = await res.json();
      if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
      setStatus("Feature toggle updated");
      setFeatureName(""); setLimitValue("");
      loadFeatures();
    } catch (err) { setStatus(`Error: ${err.message}`); }
  }

  return (
    <AppShell title="Feature Toggles" subtitle="Manage per-tenant features and limits">
      <div className="ui-card">
        <h2>Select Tenant</h2>
        <div style={{ display: "flex", gap: "0.5rem", alignItems: "end" }}>
          <label>Tenant ID<input className="ui-input" value={tenantId} onChange={(e) => setTenantId(e.target.value)} placeholder="1" /></label>
          <button className="ui-button" onClick={loadFeatures}>Load Features</button>
        </div>
      </div>
      <div className="grid-2">
        <div className="ui-card">
          <h2>Set Feature Toggle</h2>
          <form onSubmit={handleUpsert}>
            <label>Feature Name<input className="ui-input" value={featureName} onChange={(e) => setFeatureName(e.target.value)} placeholder="mailcow, max_sites, max_domains..." required /></label>
            <label className="ui-switch"><input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Enabled</label>
            <label>Limit Value (optional)<input className="ui-input" value={limitValue} onChange={(e) => setLimitValue(e.target.value)} placeholder="e.g. 10" type="number" /></label>
            <button type="submit" className="ui-button">Upsert Toggle</button>
          </form>
          {status && <p className="status-text">{status}</p>}
        </div>
        <div className="ui-card">
          <h2>Current Toggles</h2>
          <Table label="Feature toggles">
            <thead><tr><th>Feature</th><th>Enabled</th><th>Limit</th></tr></thead>
            <tbody>
              {loading ? <TableLoading cols={3} /> :
               (features || []).length === 0 ? <TableEmpty cols={3} message="No toggles set — load a tenant first" /> :
               features.map((f) => (
                <tr key={f.ID || f.id}>
                  <td>{f.FeatureName || f.feature_name}</td>
                  <td><span className={`ui-badge ${(f.Enabled ?? f.enabled) ? "" : "ui-badge--danger"}`}>{(f.Enabled ?? f.enabled) ? "ON" : "OFF"}</span></td>
                  <td>{f.LimitValue ?? f.limit_value ?? "—"}</td>
                </tr>
              ))}
            </tbody>
          </Table>
        </div>
      </div>
    </AppShell>
  );
}
