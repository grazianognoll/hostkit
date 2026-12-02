"use client";

import { Table } from "../../../components/ui/data";
import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Button } from "../../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../../components/ui/card";
import { Input } from "../../../components/ui/input";
import { Badge } from "../../../components/ui/badge";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";
import { useCsrf } from "../../../hooks/use-csrf";
import { useJobStatus } from "../../../hooks/use-job-status";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function EmailForwardingPage() {
  const csrfToken = useCsrf();
  const job = useJobStatus();
  const [rules, setRules] = useState([]);
  const [rulesLoading, setRulesLoading] = useState(false);
  const [guidance, setGuidance] = useState(null);
  const [form, setForm] = useState({ source: "", destination: "", enabled: true });
  const [status, setStatus] = useState("");

  useEffect(() => { loadRules(); }, []);

  async function loadRules() {
    setRulesLoading(true);
    try {
      const response = await fetch(`${API_BASE}/api/me/email-forwarding-rules`, { credentials: "include" });
      const payload = await response.json();
      if (!response.ok) { setStatus(`Load failed: ${payload.error}`); return; }
      setRules(payload.items || []);
      setGuidance(payload.dns_guidance || null);
      setStatus("");
    } catch (err) { setStatus(`Network error: ${err.message}`); }
    finally { setRulesLoading(false); }
  }

  async function createRule() {
    setStatus("");
    const response = await fetch(`${API_BASE}/api/me/email-forwarding-rules`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify(form)
    });
    const payload = await response.json();
    if (!response.ok) { setStatus(`Create failed: ${payload.error}`); return; }
    job.trackJob(payload.job_id);
    setForm({ source: "", destination: "", enabled: true });
    await loadRules();
  }

  async function toggleRule(rule) {
    setStatus("");
    const response = await fetch(`${API_BASE}/api/me/email-forwarding-rules`, {
      method: "PATCH", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ rule_id: rule.id || rule.ID, enabled: !(rule.enabled ?? rule.Enabled) })
    });
    const payload = await response.json();
    if (!response.ok) { setStatus(`Toggle failed: ${payload.error}`); return; }
    job.trackJob(payload.job_id);
    await loadRules();
  }

  async function deleteRule(ruleID) {
    setStatus("");
    const response = await fetch(`${API_BASE}/api/me/email-forwarding-rules?rule_id=${ruleID}`, {
      method: "DELETE", credentials: "include",
      headers: { "X-CSRF-Token": csrfToken }
    });
    const payload = await response.json();
    if (!response.ok) { setStatus(`Delete failed: ${payload.error}`); return; }
    job.trackJob(payload.job_id);
    await loadRules();
  }

  return (
    <AppShell title="Email Forwarding" subtitle="Manage forwarding rules synced to the mail server.">
      <Card>
        <CardHeader>
          <CardTitle>Forwarding Rules</CardTitle>
          <CardDescription>Create catch-all or mailbox redirects; updates are asynchronous jobs.</CardDescription>
        </CardHeader>
        <CardContent>
          <label>Source (`user@domain.tld` or `@domain.tld`)<Input value={form.source} onChange={(e) => setForm({ ...form, source: e.target.value })} /></label>
          <label>Destination(s) comma-separated<Input value={form.destination} onChange={(e) => setForm({ ...form, destination: e.target.value })} /></label>
          <div style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
            <Button onClick={createRule}>Create Rule</Button>
            <Button variant="secondary" onClick={loadRules}>Refresh</Button>
          </div>
          {status && <p className="status-text" style={{ marginTop: "0.75rem" }}>{status}</p>}
          {job.jobLabel() && <p className="status-text" style={{ marginTop: "0.5rem" }}>{job.jobLabel()}</p>}
        </CardContent>
      </Card>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader><CardTitle>Configured Rules</CardTitle></CardHeader>
        <CardContent>
          <Table label="Forwarding rules">
            <thead><tr><th>ID</th><th>Source</th><th>Destination</th><th>Status</th><th /></tr></thead>
            <tbody>
              {rulesLoading ? <TableLoading cols={5} /> :
               rules.length === 0 ? <TableEmpty cols={5} message="No forwarding rules yet" /> :
               rules.map((rule) => (
                <tr key={rule.id || rule.ID}>
                  <td>{rule.id || rule.ID}</td><td>{rule.source || rule.Source}</td><td>{rule.destination || rule.Destination}</td>
                  <td><Badge variant={(rule.enabled ?? rule.Enabled) ? "default" : "warning"}>{(rule.enabled ?? rule.Enabled) ? "enabled" : "disabled"}</Badge></td>
                  <td>
                    <Button variant="secondary" onClick={() => toggleRule(rule)}>{(rule.enabled ?? rule.Enabled) ? "Disable" : "Enable"}</Button>
                    <Button variant="danger" onClick={() => deleteRule(rule.id || rule.ID)} style={{ marginLeft: "0.4rem" }}>Delete</Button>
                  </td>
                </tr>
              ))}
            </tbody>
          </Table>
        </CardContent>
      </Card>

      {guidance && (
        <Card style={{ marginTop: "1rem" }}>
          <CardHeader><CardTitle>DNS Guidance</CardTitle><CardDescription>Advisory only — does not block activation.</CardDescription></CardHeader>
          <CardContent>
            <p className="status-text"><strong>MX:</strong> {guidance.mx}</p>
            <p className="status-text"><strong>SPF:</strong> {guidance.spf}</p>
            <p className="status-text"><strong>DKIM:</strong> {guidance.dkim}</p>
            <p className="status-text"><strong>DMARC:</strong> {guidance.dmarc}</p>
          </CardContent>
        </Card>
      )}
    </AppShell>
  );
}
