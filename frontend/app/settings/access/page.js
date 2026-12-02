"use client";

import { Table } from "../../../components/ui/data";
import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Button } from "../../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../../components/ui/card";
import { Input } from "../../../components/ui/input";
import { Switch } from "../../../components/ui/switch";
import { Textarea } from "../../../components/ui/textarea";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";
import { useCsrf } from "../../../hooks/use-csrf";
import { useJobStatus } from "../../../hooks/use-job-status";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function AccessSettingsPage() {
  const csrfToken = useCsrf();
  const job = useJobStatus();
  const [password, setPassword] = useState("");
  const [passwordAuthEnabled, setPasswordAuthEnabled] = useState(true);
  const [keys, setKeys] = useState([]);
  const [keysLoading, setKeysLoading] = useState(false);
  const [newKeyLabel, setNewKeyLabel] = useState("");
  const [newKeyBody, setNewKeyBody] = useState("");
  const [status, setStatus] = useState("");

  useEffect(() => { loadKeys(); }, []);

  async function loadKeys() {
    setKeysLoading(true);
    try {
      const response = await fetch(`${API_BASE}/api/me/ssh-keys`, { credentials: "include" });
      const payload = await response.json();
      if (!response.ok) {
        setStatus(`Load keys failed: ${payload.error || "unknown error"}`);
        return;
      }
      setKeys(payload.items || []);
      setStatus("");
    } catch (err) {
      setStatus(`Network error: ${err.message}`);
    } finally {
      setKeysLoading(false);
    }
  }

  async function rotateSFTPPassword() {
    setStatus("");
    const response = await fetch(`${API_BASE}/api/me/sftp/password`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ new_password: password })
    });
    const payload = await response.json();
    if (!response.ok) { setStatus(`Rotate password failed: ${payload.error}`); return; }
    job.trackJob(payload.job_id);
    setPassword("");
  }

  async function togglePasswordAuth() {
    setStatus("");
    const response = await fetch(`${API_BASE}/api/me/sftp/password-auth-toggle`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ enabled: passwordAuthEnabled })
    });
    const payload = await response.json();
    if (!response.ok) { setStatus(`Toggle failed: ${payload.error}`); return; }
    job.trackJob(payload.job_id);
  }

  async function addKey() {
    setStatus("");
    const response = await fetch(`${API_BASE}/api/me/ssh-keys`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ label: newKeyLabel, key_body: newKeyBody })
    });
    const payload = await response.json();
    if (!response.ok) { setStatus(`Add key failed: ${payload.error}`); return; }
    job.trackJob(payload.job_id);
    setNewKeyLabel(""); setNewKeyBody("");
    await loadKeys();
  }

  async function deleteKey(id) {
    setStatus("");
    const response = await fetch(`${API_BASE}/api/me/ssh-keys/${id}`, {
      method: "DELETE", credentials: "include",
      headers: { "X-CSRF-Token": csrfToken }
    });
    const payload = await response.json();
    if (!response.ok) { setStatus(`Delete key failed: ${payload.error}`); return; }
    job.trackJob(payload.job_id);
    await loadKeys();
  }

  return (
    <AppShell title="Access Settings" subtitle="Manage SFTP authentication mode and SSH keys.">
      <div className="grid-2">
        <Card>
          <CardHeader>
            <CardTitle>SFTP Security</CardTitle>
            <CardDescription>Rotate password and toggle password auth safely.</CardDescription>
          </CardHeader>
          <CardContent>
            <label>
              New SFTP Password
              <Input type="password" placeholder="At least 12 characters" value={password} onChange={(e) => setPassword(e.target.value)} />
            </label>
            <Button onClick={rotateSFTPPassword}>Rotate Password</Button>
            <div style={{ marginTop: "1rem", display: "flex", alignItems: "center", gap: "0.6rem" }}>
              <Switch checked={passwordAuthEnabled} onChange={setPasswordAuthEnabled} />
              <span>Password Authentication</span>
            </div>
            <Button onClick={togglePasswordAuth} variant="secondary" style={{ marginTop: "0.8rem" }}>Save Auth Mode</Button>
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle>SSH Keys</CardTitle>
            <CardDescription>Add or remove keys; changes queue sync jobs automatically.</CardDescription>
          </CardHeader>
          <CardContent>
            <Button onClick={loadKeys} variant="secondary">Refresh Keys</Button>
            <label>Label <Input value={newKeyLabel} onChange={(e) => setNewKeyLabel(e.target.value)} /></label>
            <label>Public Key <Textarea value={newKeyBody} onChange={(e) => setNewKeyBody(e.target.value)} /></label>
            <Button onClick={addKey}>Add Key</Button>
          </CardContent>
        </Card>
      </div>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader><CardTitle>Current Keys</CardTitle></CardHeader>
        <CardContent>
          <Table label="SSH keys">
            <thead><tr><th>ID</th><th>Label</th><th>Fingerprint</th><th /></tr></thead>
            <tbody>
              {keysLoading ? <TableLoading cols={4} /> :
               keys.length === 0 ? <TableEmpty cols={4} message="No SSH keys yet" /> :
               keys.map((item) => (
                <tr key={item.id || item.ID}>
                  <td>{item.id || item.ID}</td>
                  <td>{item.label || item.Label}</td>
                  <td>{item.fingerprint || item.Fingerprint}</td>
                  <td><Button variant="danger" onClick={() => deleteKey(item.id || item.ID)}>Delete</Button></td>
                </tr>
              ))}
            </tbody>
          </Table>
          {status && <p className="status-text" style={{ marginTop: "0.8rem" }}>{status}</p>}
          {job.jobLabel() && <p className="status-text" style={{ marginTop: "0.5rem" }}>{job.jobLabel()}</p>}
        </CardContent>
      </Card>
    </AppShell>
  );
}
