"use client";

import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AdminDashboardPage() {
  const [data, setData] = useState(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => { loadDashboard(); }, []);

  async function loadDashboard() {
    setLoading(true);
    try {
      const res = await fetch(`${API}/api/admin/dashboard`, { credentials: "include" });
      if (!res.ok) {
        if (res.status === 401) { setError("Not logged in"); return; }
        if (res.status === 403) { setError("Admin access required"); return; }
        setError("Failed to load dashboard");
        return;
      }
      setData(await res.json());
      setError("");
    } catch (err) { setError(`Network error: ${err.message}`); }
    finally { setLoading(false); }
  }

  if (loading) return <AppShell title="Admin Dashboard"><p className="status-text">Loading...</p></AppShell>;
  if (error) return <AppShell title="Admin Dashboard"><p className="status-text">{error}</p></AppShell>;
  if (!data) return null;

  const t = data.tenants || {};
  const j = data.jobs || {};
  const h = data.health || {};

  return (
    <AppShell title="Admin Dashboard" subtitle="System overview at a glance">
      <div className="grid-2">
        <div className="ui-card">
          <h2>Tenants</h2>
          <table className="table">
            <tbody>
              <tr><td><strong>Total</strong></td><td>{t.total || 0}</td></tr>
              <tr><td><strong>Active</strong></td><td><span className="ui-badge">{t.active || 0}</span></td></tr>
              <tr><td><strong>Suspended</strong></td><td><span className="ui-badge ui-badge--danger">{t.suspended || 0}</span></td></tr>
              <tr><td><strong>Provisioning</strong></td><td><span className="ui-badge ui-badge--warning">{t.provisioning || 0}</span></td></tr>
            </tbody>
          </table>
        </div>

        <div className="ui-card">
          <h2>System Health</h2>
          <table className="table">
            <tbody>
              <tr>
                <td><strong>Database</strong></td>
                <td><span className={`ui-badge ${h.database ? "" : "ui-badge--danger"}`}>{h.database ? "OK" : "Unreachable"}</span></td>
              </tr>
              {h.mail && (
                <tr>
                  <td><strong>Mailcow</strong></td>
                  <td>
                    <span className={`ui-badge ${h.mail.status === "ok" ? "" : "ui-badge--warning"}`}>{h.mail.status}</span>{" "}
                    {h.mail.version}
                    {Object.entries(h.mail.checks || {}).filter(([, value]) => value !== "ok").map(([check, detail]) => (
                      <p key={check}>{check} · {detail}</p>
                    ))}
                  </td>
                </tr>
              )}
              {data.last_backup ? (
                <tr>
                  <td><strong>Last Backup</strong></td>
                  <td>{new Date(data.last_backup.created_at).toLocaleString()} — <span className="ui-badge">{data.last_backup.status}</span></td>
                </tr>
              ) : (
                <tr><td><strong>Last Backup</strong></td><td><span className="ui-badge ui-badge--danger">None</span></td></tr>
              )}
            </tbody>
          </table>
        </div>
      </div>

      <div className="grid-2">
        <div className="ui-card">
          <h2>Jobs</h2>
          <table className="table">
            <tbody>
              <tr><td><strong>Pending</strong></td><td><span className="ui-badge ui-badge--warning">{j.pending || 0}</span></td></tr>
              <tr><td><strong>Running</strong></td><td><span className="ui-badge ui-badge--warning">{j.running || 0}</span></td></tr>
              <tr><td><strong>Succeeded</strong></td><td><span className="ui-badge">{j.succeeded || 0}</span></td></tr>
              <tr><td><strong>Failed</strong></td><td><span className="ui-badge ui-badge--danger">{j.failed || 0}</span></td></tr>
            </tbody>
          </table>
        </div>

        <div className="ui-card">
          <h2>Recent Failures</h2>
          {(j.recent_failed || []).length === 0 ? (
            <p className="status-text" style={{ opacity: 0.6 }}>No recent failures</p>
          ) : (
            <table className="table">
              <thead><tr><th>ID</th><th>Type</th><th>Error</th></tr></thead>
              <tbody>
                {(j.recent_failed || []).map((f) => (
                  <tr key={f.id}>
                    <td>{f.id}</td>
                    <td>{f.type}</td>
                    <td style={{ maxWidth: "200px", overflow: "hidden", textOverflow: "ellipsis" }}>{f.error || "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      </div>

      {data.security && (
        <div className="ui-card" style={{ marginTop: "1rem" }}>
          <h2>Security Posture</h2>
          <div style={{ display: "flex", gap: "2rem", alignItems: "center", flexWrap: "wrap" }}>
            <div style={{ textAlign: "center" }}>
              <div style={{ fontSize: "2rem", fontWeight: "bold" }}>{data.security.avg_score}</div>
              <span className={`ui-badge ${(data.security.avg_grade === "A" || data.security.avg_grade === "B") ? "" : "ui-badge--danger"}`}>
                Avg Grade {data.security.avg_grade}
              </span>
            </div>
            <div>
              <p className="status-text"><span className="ui-badge">A</span> {data.security.tenants_grade_a || 0} tenants</p>
              <p className="status-text"><span className="ui-badge ui-badge--danger">At risk (D/F)</span> {data.security.tenants_at_risk || 0} tenants</p>
            </div>
            <a href="/admin/security" className="ui-button">Full Security Report</a>
          </div>
        </div>
      )}

      <div style={{ marginTop: "1rem", display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
        <a href="/admin/tenants" className="ui-button">Manage Tenants</a>
        <a href="/admin/jobs" className="ui-button">View Jobs</a>
        <a href="/admin/features" className="ui-button">Feature Toggles</a>
        <a href="/admin/security" className="ui-button">Security Report</a>
        <button className="ui-button" onClick={loadDashboard}>Refresh</button>
      </div>
    </AppShell>
  );
}
