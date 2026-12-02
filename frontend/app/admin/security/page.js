"use client";

import { Table } from "../../../components/ui/data";
import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AdminSecurityReportPage() {
  const [data, setData] = useState(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => { load(); }, []);

  async function load() {
    setLoading(true);
    try {
      const res = await fetch(`${API}/api/admin/security-report`, { credentials: "include" });
      if (!res.ok) { setError("Failed to load security report"); return; }
      setData(await res.json());
    } catch (err) { setError(`Network error: ${err.message}`); }
    finally { setLoading(false); }
  }

  if (loading) return <AppShell title="Security Report"><p className="status-text">Loading...</p></AppShell>;
  if (error) return <AppShell title="Security Report"><p className="status-text">{error}</p></AppShell>;
  if (!data) return null;

  const s = data.summary || {};
  const avgColor = (s.avg_grade === "A" || s.avg_grade === "B") ? "" : "ui-badge--danger";

  return (
    <AppShell title="Security Report" subtitle="Security posture across all tenants">
      <div className="grid-2">
        <div className="ui-card" style={{ textAlign: "center", padding: "1.5rem" }}>
          <div style={{ fontSize: "2.5rem", fontWeight: "bold" }}>{s.avg_score}<span style={{ fontSize: "1rem", opacity: 0.5 }}>/100</span></div>
          <span className={`ui-badge ${avgColor}`} style={{ fontSize: "1.2rem" }}>Average: Grade {s.avg_grade}</span>
          <p className="status-text" style={{ marginTop: "0.5rem" }}>{s.total} tenants scored</p>
        </div>
        <div className="ui-card">
          <h2>Grade Distribution</h2>
          <Table label="Security summary">
            <tbody>
              <tr><td><span className="ui-badge">A</span></td><td>{s.grade_a || 0} tenants</td></tr>
              <tr><td><span className="ui-badge">B</span></td><td>{s.grade_b || 0} tenants</td></tr>
              <tr><td><span className="ui-badge ui-badge--warning">C</span></td><td>{s.grade_c || 0} tenants</td></tr>
              <tr><td><span className="ui-badge ui-badge--danger">D/F</span></td><td>{s.grade_d_f || 0} tenants</td></tr>
            </tbody>
          </Table>
        </div>
      </div>

      <div className="ui-card" style={{ marginTop: "1rem" }}>
        <h2>Per-Tenant Scores</h2>
        <button className="ui-button" onClick={load}>Refresh</button>
        <Table label="Tenant security scores" style={{ marginTop: "0.5rem" }}>
          <thead><tr><th>Tenant</th><th>Score</th><th>Grade</th><th>Status</th></tr></thead>
          <tbody>
            {loading ? <TableLoading cols={4} /> :
             (!data.tenants || data.tenants.length === 0) ? <TableEmpty cols={4} message="No tenants" /> :
             data.tenants.map((t) => (
              <tr key={t.tenant_id}>
                <td>{t.client_name}</td>
                <td>{t.score}/100</td>
                <td><span className={`ui-badge ${(t.grade === "A" || t.grade === "B") ? "" : (t.grade === "C" ? "ui-badge--warning" : "ui-badge--danger")}`}>{t.grade}</span></td>
                <td><span className="ui-badge">{t.status}</span></td>
              </tr>
            ))}
          </tbody>
        </Table>
      </div>
    </AppShell>
  );
}
