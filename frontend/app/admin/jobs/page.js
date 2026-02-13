"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Badge } from "../../../components/ui/badge";
import { Button } from "../../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../../components/ui/card";
import { Input } from "../../../components/ui/input";
import { Textarea } from "../../../components/ui/textarea";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AdminJobsPage() {
  const [csrfToken, setCsrfToken] = useState("");
  const [action, setAction] = useState("rotate_sftp_password");
  const [input, setInput] = useState('{"tenant":"client1"}');
  const [jobs, setJobs] = useState([]);
  const [status, setStatus] = useState("");

  async function loadJobs() {
    const response = await fetch(`${API_BASE}/api/admin/jobs`, { credentials: "include" });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Load failed: ${payload.error || "unknown error"}`);
      return;
    }
    setJobs(payload.jobs || []);
    setStatus(`Loaded ${payload.jobs?.length || 0} jobs`);
  }

  async function enqueueJob() {
    let parsedInput;
    try {
      parsedInput = JSON.parse(input);
    } catch (_error) {
      setStatus("Input must be valid JSON");
      return;
    }
    const response = await fetch(`${API_BASE}/api/admin/jobs`, {
      method: "POST",
      credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ action, input: parsedInput })
    });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Create failed: ${payload.error || "unknown error"}`);
      return;
    }
    setStatus(`Job ${payload.id} queued`);
    await loadJobs();
  }

  return (
    <AppShell title="Admin Jobs" subtitle="Queue allowlisted agent jobs and monitor retries.">
      <Card>
        <CardHeader>
          <CardTitle>Job Enqueue</CardTitle>
          <CardDescription>Use this panel for controlled action execution during testing.</CardDescription>
        </CardHeader>
        <CardContent>
          <label>CSRF Token<Input value={csrfToken} onChange={(event) => setCsrfToken(event.target.value)} /></label>
          <label>Action<Input value={action} onChange={(event) => setAction(event.target.value)} /></label>
          <label>Input JSON<Textarea value={input} onChange={(event) => setInput(event.target.value)} /></label>
          <div style={{ display: "flex", gap: "0.6rem", flexWrap: "wrap" }}>
            <Button onClick={enqueueJob}>Queue Job</Button>
            <Button variant="secondary" onClick={loadJobs}>Refresh</Button>
          </div>
          <p className="status-text" style={{ marginTop: "0.7rem" }}>{status}</p>
        </CardContent>
      </Card>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader>
          <CardTitle>Lifecycle</CardTitle>
        </CardHeader>
        <CardContent>
          <table className="table">
            <thead>
              <tr>
                <th>ID</th>
                <th>Type</th>
                <th>Status</th>
                <th>Attempts</th>
                <th>Error/Output</th>
              </tr>
            </thead>
            <tbody>
              {jobs.map((job) => (
                <tr key={job.id}>
                  <td>{job.id}</td>
                  <td>{job.type}</td>
                  <td>
                    <Badge variant={job.status === "failed" ? "danger" : job.status === "running" ? "warning" : "default"}>
                      {job.status}
                    </Badge>
                  </td>
                  <td>{job.attempts}/{job.max_attempts}</td>
                  <td>{job.error || "-"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </CardContent>
      </Card>
    </AppShell>
  );
}
