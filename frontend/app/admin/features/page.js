"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AdminFeaturesPage() {
  const [tenantId, setTenantId] = useState("");
  const [features, setFeatures] = useState([]);
  const [csrfToken, setCsrfToken] = useState("");
  const [featureName, setFeatureName] = useState("");
  const [enabled, setEnabled] = useState(true);
  const [limitValue, setLimitValue] = useState("");
  const [status, setStatus] = useState("");

  async function loadFeatures() {
    if (!tenantId) return;
    setStatus("");
    try {
      const res = await fetch(
        `${API}/api/admin/tenants/${tenantId}/features`,
        { credentials: "include" }
      );
      if (!res.ok) {
        const data = await res.json();
        setStatus(`Error: ${data.error}`);
        return;
      }
      const data = await res.json();
      setFeatures(data.features || []);
    } catch (err) {
      setStatus(`Error: ${err.message}`);
    }
  }

  async function handleUpsert(e) {
    e.preventDefault();
    if (!tenantId || !featureName) return;
    setStatus("");

    // Read CSRF from cookie if not yet set
    let csrf = csrfToken;
    if (!csrf) {
      const stored = document.cookie
        .split("; ")
        .find((c) => c.startsWith("hostkit_csrf="));
      if (stored) {
        csrf = stored.split("=")[1];
        setCsrfToken(csrf);
      }
    }

    const feature = {
      feature_name: featureName,
      enabled,
    };
    if (limitValue !== "") {
      feature.limit_value = parseInt(limitValue, 10);
    }

    try {
      const res = await fetch(
        `${API}/api/admin/tenants/${tenantId}/features`,
        {
          method: "PATCH",
          credentials: "include",
          headers: {
            "Content-Type": "application/json",
            "X-CSRF-Token": csrf,
          },
          body: JSON.stringify({ features: [feature] }),
        }
      );
      const data = await res.json();
      if (!res.ok) {
        setStatus(`Error: ${data.error}`);
        return;
      }
      setStatus("Feature toggle updated");
      setFeatureName("");
      setLimitValue("");
      loadFeatures();
    } catch (err) {
      setStatus(`Error: ${err.message}`);
    }
  }

  return (
    <AppShell title="Feature Toggles" subtitle="Manage per-tenant features">
      <div className="ui-card">
        <h2>Select Tenant</h2>
        <div style={{ display: "flex", gap: "0.5rem", alignItems: "end" }}>
          <label>
            Tenant ID
            <input
              className="ui-input"
              value={tenantId}
              onChange={(e) => setTenantId(e.target.value)}
              placeholder="1"
            />
          </label>
          <button className="ui-button" onClick={loadFeatures}>
            Load Features
          </button>
        </div>
      </div>

      <div className="grid-2">
        <div className="ui-card">
          <h2>Set Feature Toggle</h2>
          <form onSubmit={handleUpsert}>
            <label>
              Feature Name
              <input
                className="ui-input"
                value={featureName}
                onChange={(e) => setFeatureName(e.target.value)}
                placeholder="php, mysql, email_forwarding..."
                required
              />
            </label>
            <label className="ui-switch">
              <input
                type="checkbox"
                checked={enabled}
                onChange={(e) => setEnabled(e.target.checked)}
              />
              Enabled
            </label>
            <label>
              Limit Value (optional)
              <input
                className="ui-input"
                value={limitValue}
                onChange={(e) => setLimitValue(e.target.value)}
                placeholder="e.g. 512 for RAM MB"
                type="number"
              />
            </label>
            <button type="submit" className="ui-button">
              Upsert Toggle
            </button>
          </form>
          {status && <p className="status-text">{status}</p>}
        </div>

        <div className="ui-card">
          <h2>Current Toggles</h2>
          <table className="table">
            <thead>
              <tr>
                <th>Feature</th>
                <th>Enabled</th>
                <th>Limit</th>
              </tr>
            </thead>
            <tbody>
              {(features || []).map((f) => (
                <tr key={f.ID || f.id}>
                  <td>{f.FeatureName || f.feature_name}</td>
                  <td>
                    <span
                      className={`ui-badge ${(f.Enabled ?? f.enabled) ? "" : "ui-badge--danger"}`}
                    >
                      {(f.Enabled ?? f.enabled) ? "ON" : "OFF"}
                    </span>
                  </td>
                  <td>{f.LimitValue ?? f.limit_value ?? "—"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </AppShell>
  );
}
