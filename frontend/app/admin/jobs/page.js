"use client";

import { Table } from "../../../components/ui/data";
import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Badge } from "../../../components/ui/badge";
import { Button } from "../../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../../components/ui/card";
import { Input } from "../../../components/ui/input";
import { Textarea } from "../../../components/ui/textarea";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";
import { useCsrf } from "../../../hooks/use-csrf";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AdminJobsPage() {
  const csrfToken = useCsrf();
  const [action, setAction] = useState("create_linux_user");
  const [tenantId, setTenantId] = useState("");
  const [input, setInput] = useState("{}");
  const [jobs, setJobs] = useState([]);
  const [loading, setLoading] = useState(false);
  const [status, setStatus] = useState("");

  useEffect(() => { loadJobs(); }, []);

  async function loadJobs() {
    setLoading(true);
    try {
      const response = await fetch(`${API_BASE}/api/admin/jobs`, { credentials: "include" });
      const payload = await response.json();
      if (!response.ok) { setStatus(`Load failed: ${payload.error}`); return; }
      setJobs(payload.jobs || []);
      setStatus("");
    } catch (err) { setStatus(`Network error: ${err.message}`); }
    finally { setLoading(false); }
  }

  async function enqueueJob() {
    const tenant = Number(tenantId);
    if (!Number.isSafeInteger(tenant) || tenant <= 0) { setStatus("Enter a valid tenant ID"); return; }
    let parsedInput;
    try { parsedInput = JSON.parse(input); } catch { setStatus("Input must be valid JSON"); return; }
    setStatus("");
    const response = await fetch(`${API_BASE}/api/admin/jobs`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ action, tenant_id: tenant, input: parsedInput })
    });
    const payload = await response.json();
    if (!response.ok) { setStatus(`Create failed: ${payload.error}`); return; }
    setStatus(`Job ${payload.id || payload.ID} queued`);
    await loadJobs();
  }

  return (
    <AppShell title="Admin Jobs" subtitle="Queue agent jobs and monitor lifecycle.">
      <Card>
        <CardHeader>
          <CardTitle>Job Enqueue</CardTitle>
          <CardDescription>Use this panel for controlled action execution.</CardDescription>
        </CardHeader>
        <CardContent>
          <label>Action<Input value={action} onChange={(e) => setAction(e.target.value)} /></label>
          <label>Tenant ID<Input type="number" min="1" step="1" value={tenantId} onChange={(e) => setTenantId(e.target.value)} /></label>
          <label>Input JSON<Textarea value={input} onChange={(e) => setInput(e.target.value)} /></label>
          <div style={{ display: "flex", gap: "0.6rem", flexWrap: "wrap" }}>
            <Button onClick={enqueueJob}>Queue Job</Button>
            <Button variant="secondary" onClick={loadJobs}>Refresh</Button>
          </div>
          {status && <p className="status-text" style={{ marginTop: "0.7rem" }}>{status}</p>}
        </CardContent>
      </Card>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader><CardTitle>Lifecycle</CardTitle></CardHeader>
        <CardContent>
          <Table label="Job lifecycle">
            <thead><tr><th>ID</th><th>Type</th><th>Status</th><th>Attempts</th><th>Error/Output</th></tr></thead>
            <tbody>
              {loading ? <TableLoading cols={5} /> :
               jobs.length === 0 ? <TableEmpty cols={5} message="No jobs yet" /> :
               jobs.map((j) => (
                <tr key={j.id || j.ID}>
                  <td>{j.id || j.ID}</td><td>{j.type || j.Type}</td>
                  <td><Badge variant={(j.status || j.Status) === "failed" ? "danger" : (j.status || j.Status) === "running" ? "warning" : "default"}>{j.status || j.Status}</Badge></td>
                  <td>{j.attempts || j.Attempts}/{j.max_attempts || j.MaxAttempts}</td>
                  <td>{j.error || j.Error || "—"}</td>
                </tr>
              ))}
            </tbody>
          </Table>
        </CardContent>
      </Card>
    </AppShell>
  );
}
