"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Button } from "../../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../../components/ui/card";
import { Input } from "../../../components/ui/input";
import { Badge } from "../../../components/ui/badge";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function EmailForwardingPage() {
  const [csrfToken, setCsrfToken] = useState("");
  const [rules, setRules] = useState([]);
  const [guidance, setGuidance] = useState(null);
  const [form, setForm] = useState({
    source: "",
    destination: "",
    enabled: true
  });
  const [status, setStatus] = useState("");

  async function loadRules() {
    const response = await fetch(`${API_BASE}/api/me/email-forwarding-rules`, {
      credentials: "include"
    });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Load failed: ${payload.error || "unknown error"}`);
      return;
    }
    setRules(payload.items || []);
    setGuidance(payload.dns_guidance || null);
    setStatus(`Loaded ${payload.items?.length || 0} forwarding rules`);
  }

  async function createRule() {
    const response = await fetch(`${API_BASE}/api/me/email-forwarding-rules`, {
      method: "POST",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        "X-CSRF-Token": csrfToken
      },
      body: JSON.stringify(form)
    });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Create failed: ${payload.error || "unknown error"}`);
      return;
    }
    setStatus(`Rule created and sync queued (job ${payload.job_id})`);
    setForm({ source: "", destination: "", enabled: true });
    await loadRules();
  }

  async function toggleRule(rule) {
    const response = await fetch(`${API_BASE}/api/me/email-forwarding-rules`, {
      method: "PATCH",
      credentials: "include",
      headers: {
        "Content-Type": "application/json",
        "X-CSRF-Token": csrfToken
      },
      body: JSON.stringify({
        rule_id: rule.id,
        enabled: !rule.enabled
      })
    });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Toggle failed: ${payload.error || "unknown error"}`);
      return;
    }
    setStatus(`Rule updated (job ${payload.job_id})`);
    await loadRules();
  }

  async function deleteRule(ruleID) {
    const response = await fetch(`${API_BASE}/api/me/email-forwarding-rules?rule_id=${ruleID}`, {
      method: "DELETE",
      credentials: "include",
      headers: {
        "X-CSRF-Token": csrfToken
      }
    });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Delete failed: ${payload.error || "unknown error"}`);
      return;
    }
    setStatus(`Rule deleted (job ${payload.job_id})`);
    await loadRules();
  }

  return (
    <AppShell title="Email Forwarding" subtitle="Self-hosted Postfix-style forwarding rules with safe reloads.">
      <Card>
        <CardHeader>
          <CardTitle>Forwarding Rules</CardTitle>
          <CardDescription>Create catch-all or mailbox redirects; updates are asynchronous jobs.</CardDescription>
        </CardHeader>
        <CardContent>
          <label>
            CSRF Token
            <Input value={csrfToken} onChange={(event) => setCsrfToken(event.target.value)} />
          </label>
          <label>
            Source (`user@domain.tld` or `@domain.tld`)
            <Input value={form.source} onChange={(event) => setForm({ ...form, source: event.target.value })} />
          </label>
          <label>
            Destination(s) comma-separated
            <Input value={form.destination} onChange={(event) => setForm({ ...form, destination: event.target.value })} />
          </label>
          <div style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
            <Button onClick={createRule}>Create Rule</Button>
            <Button variant="secondary" onClick={loadRules}>Refresh</Button>
          </div>
          <p className="status-text" style={{ marginTop: "0.75rem" }}>{status}</p>
        </CardContent>
      </Card>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader>
          <CardTitle>Configured Rules</CardTitle>
        </CardHeader>
        <CardContent>
          <table className="table">
            <thead>
              <tr>
                <th>ID</th>
                <th>Source</th>
                <th>Destination</th>
                <th>Status</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {rules.map((rule) => (
                <tr key={rule.id}>
                  <td>{rule.id}</td>
                  <td>{rule.source}</td>
                  <td>{rule.destination}</td>
                  <td>
                    <Badge variant={rule.enabled ? "default" : "warning"}>
                      {rule.enabled ? "enabled" : "disabled"}
                    </Badge>
                  </td>
                  <td>
                    <Button variant="secondary" onClick={() => toggleRule(rule)}>
                      {rule.enabled ? "Disable" : "Enable"}
                    </Button>
                    <Button variant="danger" onClick={() => deleteRule(rule.id)} style={{ marginLeft: "0.4rem" }}>
                      Delete
                    </Button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </CardContent>
      </Card>

      {guidance ? (
        <Card style={{ marginTop: "1rem" }}>
          <CardHeader>
            <CardTitle>DNS Guidance</CardTitle>
            <CardDescription>These checks are advisory only and do not block activation.</CardDescription>
          </CardHeader>
          <CardContent>
            <p className="status-text"><strong>MX:</strong> {guidance.mx}</p>
            <p className="status-text"><strong>SPF:</strong> {guidance.spf}</p>
            <p className="status-text"><strong>DKIM:</strong> {guidance.dkim}</p>
            <p className="status-text"><strong>DMARC:</strong> {guidance.dmarc}</p>
          </CardContent>
        </Card>
      ) : null}
    </AppShell>
  );
}
