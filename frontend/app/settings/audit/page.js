"use client";

import { Table } from "../../../components/ui/data";
import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AuditLogPage() {
  const [logs, setLogs] = useState([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => { loadLogs(); }, []);

  async function loadLogs() {
    setLoading(true); setError("");
    try {
      const res = await fetch(`${API}/api/me/audit-logs`, { credentials: "include" });
      if (!res.ok) {
        if (res.status === 401) { setError("Not logged in"); return; }
        setError("Failed to load audit logs");
        return;
      }
      const data = await res.json();
      setLogs(data.audit_logs || []);
    } catch (err) { setError(`Network error: ${err.message}`); }
    finally { setLoading(false); }
  }

  return (
    <AppShell title="Activity Log" subtitle="Recent actions on your account">
      <div className="ui-card">
        <button className="ui-button" onClick={loadLogs}>Refresh</button>
        {error && <p className="status-text">{error}</p>}
        <Table label="Activity log" style={{ marginTop: "0.75rem" }}>
          <thead>
            <tr>
              <th>Time</th>
              <th>Action</th>
              <th>Target</th>
              <th>Result</th>
            </tr>
          </thead>
          <tbody>
            {loading ? <TableLoading cols={4} /> :
             logs.length === 0 ? <TableEmpty cols={4} message="No activity yet" /> :
             logs.map((entry) => (
              <tr key={entry.ID || entry.id}>
                <td>{new Date(entry.CreatedAt || entry.created_at).toLocaleString()}</td>
                <td>{entry.Action || entry.action}</td>
                <td>{entry.Target || entry.target}</td>
                <td><span className={`ui-badge ${(entry.Result || entry.result) === "success" ? "" : "ui-badge--danger"}`}>{entry.Result || entry.result}</span></td>
              </tr>
            ))}
          </tbody>
        </Table>
      </div>
    </AppShell>
  );
}
