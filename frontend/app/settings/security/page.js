"use client";

import { Table } from "../../../components/ui/data";
import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function SecurityScorePage() {
  const [data, setData] = useState(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => { load(); }, []);

  async function load() {
    setLoading(true);
    try {
      const res = await fetch(`${API}/api/me/security-score`, { credentials: "include" });
      if (!res.ok) { setError("Failed to load security score"); return; }
      setData(await res.json());
    } catch (err) { setError(`Network error: ${err.message}`); }
    finally { setLoading(false); }
  }

  if (loading) return <AppShell title="Security Score"><p className="status-text">Loading...</p></AppShell>;
  if (error) return <AppShell title="Security Score"><p className="status-text">{error}</p></AppShell>;
  if (!data) return null;

  const gradeColor = (data.grade === "A" || data.grade === "B") ? "" : "ui-badge--danger";

  return (
    <AppShell title="Security Audit" subtitle="Detailed security posture for your account">
      <div className="ui-card" style={{ textAlign: "center", padding: "2rem 1rem" }}>
        <div style={{ fontSize: "3rem", fontWeight: "bold" }}>{data.score}<span style={{ fontSize: "1.2rem", opacity: 0.5 }}>/100</span></div>
        <span className={`ui-badge ${gradeColor}`} style={{ fontSize: "1.5rem" }}>Grade {data.grade}</span>
      </div>

      <div className="ui-card" style={{ marginTop: "1rem" }}>
        <h2>Security Checks</h2>
        <Table label="Security checks">
          <thead><tr><th>Check</th><th>Status</th><th>Detail</th><th>Points</th></tr></thead>
          <tbody>
            {(!data.checks || data.checks.length === 0) ? <TableEmpty cols={4} message="No checks available" /> :
             data.checks.map((c) => (
              <tr key={c.name}>
                <td>{c.name.replace(/_/g, " ")}</td>
                <td><span className={`ui-badge ${c.pass ? "" : "ui-badge--danger"}`}>{c.pass ? "PASS" : "FAIL"}</span></td>
                <td>{c.detail}</td>
                <td>{c.pass ? c.weight : 0}/{c.weight}</td>
              </tr>
            ))}
          </tbody>
        </Table>
      </div>

      <div className="ui-card" style={{ marginTop: "1rem" }}>
        <h2>How to improve</h2>
        <ul style={{ padding: "0 1.5rem" }}>
          {data.checks && data.checks.filter((c) => !c.pass).map((c) => (
            <li key={c.name} className="status-text" style={{ marginBottom: "0.5rem" }}>
              <strong>{c.name.replace(/_/g, " ")}</strong> (+{c.weight} pts) — {c.detail}
            </li>
          ))}
          {data.checks && data.checks.every((c) => c.pass) && (
            <li className="status-text">All checks passing — excellent security posture!</li>
          )}
        </ul>
      </div>
    </AppShell>
  );
}
