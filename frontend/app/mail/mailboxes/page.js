"use client";

import { Table } from "../../../components/ui/data";
import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";
import { useCsrf } from "../../../hooks/use-csrf";
import { useJobStatus } from "../../../hooks/use-job-status";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function MailMailboxesPage() {
  const csrfToken = useCsrf();
  const job = useJobStatus({ scope: "me" });
  const [mailboxes, setMailboxes] = useState([]);
  const [mbLoading, setMbLoading] = useState(false);
  const [domains, setDomains] = useState([]);
  const [selectedDomain, setSelectedDomain] = useState("");
  const [localPart, setLocalPart] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [password, setPassword] = useState("");
  const [resetMailbox, setResetMailbox] = useState(null);
  const [usage, setUsage] = useState({});
  const [quotaMb, setQuotaMb] = useState("256");
  const [status, setStatus] = useState("");

  useEffect(() => { loadMailboxes(); loadDomains(); }, []);
  useEffect(() => { if (job.jobStatus === "succeeded") loadMailboxes(); }, [job.jobStatus]);

  async function loadMailboxes() {
    setMbLoading(true);
    try {
      const res = await fetch(`${API}/api/me/mailcow/mailboxes`, { credentials: "include" });
      if (!res.ok) {
        if (res.status === 403) setStatus("Mail server is not enabled for this tenant");
        else if (res.status === 401) setStatus("Session expired — please log in again");
        return;
      }
      const data = await res.json();
      setMailboxes(data.mailboxes || []);
      setStatus("");
    } catch (err) { setStatus(`Network error: ${err.message}`); }
    finally { setMbLoading(false); }
  }

  async function loadDomains() {
    try {
      const res = await fetch(`${API}/api/me/mailcow/domains`, { credentials: "include" });
      if (!res.ok) return;
      const data = await res.json();
      setDomains(data.domains || []);
    } catch { /* domain dropdown load failure is non-critical */ }
  }

  async function handleCreate(e) {
    e.preventDefault(); setStatus("");
    try {
      const res = await fetch(`${API}/api/me/mailcow/mailboxes`, {
        method: "POST", credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
        body: JSON.stringify({
          mailcow_domain_id: parseInt(selectedDomain, 10),
          local_part: localPart, display_name: displayName,
          password, quota_mb: parseInt(quotaMb, 10) || 256,
        }),
      });
      const data = await res.json();
      if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
      job.trackJob(data.job_id);
      setLocalPart(""); setDisplayName(""); setPassword("");
      loadMailboxes();
    } catch (err) { setStatus(`Error: ${err.message}`); }
  }

  async function handleDelete(id) {
    try {
      const res = await fetch(`${API}/api/me/mailcow/mailboxes?mailbox_id=${id}`, {
        method: "DELETE", credentials: "include",
        headers: { "X-CSRF-Token": csrfToken },
      });
      const data = await res.json();
      if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
      job.trackJob(data.job_id);
      loadMailboxes();
    } catch (err) { setStatus(`Error: ${err.message}`); }
  }

  async function handleReset(event, mailboxID) {
    event.preventDefault();
    const password = new FormData(event.currentTarget).get("password");
    try {
      const res = await fetch(`${API}/api/me/mailcow/mailboxes`, {
        method: "PATCH", credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
        body: JSON.stringify({ mailbox_id: mailboxID, password }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Mailbox password reset failed");
      job.trackJob(data.job_id);
      setResetMailbox(null);
    } catch (err) { setStatus(err.message); }
  }

  async function loadUsage(id) {
    setUsage((current) => ({ ...current, [id]: "Loading…" }));
    try {
      const res = await fetch(`${API}/api/me/mailcow/usage?mailbox_id=${id}`, { credentials: "include" });
      const result = await res.json();
      if (!res.ok) throw new Error(result.error || "Usage unavailable");
      setUsage((current) => ({ ...current, [id]: `${(result.bytes / 1048576).toFixed(1)} MiB used` }));
    } catch (err) {
      setUsage((current) => ({ ...current, [id]: err.message }));
    }
  }

  return (
    <AppShell title="Mailboxes" subtitle="Manage mailboxes">
      <div className="grid-2">
        <div className="ui-card">
          <h2>Create Mailbox</h2>
          <form onSubmit={handleCreate}>
            <label>Mail Domain
              <select className="ui-input" value={selectedDomain} onChange={(e) => setSelectedDomain(e.target.value)} required>
                <option value="">Select domain...</option>
                {domains.filter((domain) => domain.MailcowActive).map((d) => <option key={d.ID || d.id} value={d.ID || d.id}>{d.DomainName || d.domain_name}</option>)}
              </select>
            </label>
            <label>Local Part<input className="ui-input" value={localPart} onChange={(e) => setLocalPart(e.target.value)} placeholder="admin" required /></label>
            <label>Display Name<input className="ui-input" value={displayName} onChange={(e) => setDisplayName(e.target.value)} placeholder="Admin User" /></label>
            <label>Password<input className="ui-input" type="password" value={password} onChange={(e) => setPassword(e.target.value)} required minLength={8} /></label>
            <label>Quota (MiB)<input className="ui-input" type="number" value={quotaMb} onChange={(e) => setQuotaMb(e.target.value)} /></label>
            <button type="submit" className="ui-button">Create Mailbox</button>
          </form>
          {status && <p className="status-text">{status}</p>}
          {job.jobLabel() && <p className="status-text">{job.jobLabel()}</p>}
        </div>
        <div className="ui-card">
          <h2>Mailboxes</h2>
          <button className="ui-button" onClick={loadMailboxes}>Refresh</button>
          <Table label="Mailboxes">
            <thead><tr><th>Address</th><th>Name</th><th>Quota</th><th>Status</th><th>Actions</th></tr></thead>
            <tbody>
              {mbLoading ? <TableLoading cols={5} /> :
               (mailboxes || []).length === 0 ? <TableEmpty cols={5} message="No mailboxes yet" /> :
               mailboxes.map((m) => (
                <tr key={m.ID || m.id}>
                  <td>{m.LocalPart}@{domains.find((domain) => domain.ID === m.MailcowDomainID)?.DomainName || "…"}</td>
                  <td>{m.DisplayName || m.display_name || "—"}</td>
                  <td>{m.QuotaMB || m.quota_mb} MiB{" "}
                    <button className="ui-button" onClick={() => loadUsage(m.ID || m.id)}>Check usage</button>
                    {usage[m.ID || m.id] && <p role="status">{usage[m.ID || m.id]}</p>}
                  </td>
                  <td><span className={`ui-badge ${(m.Active ?? m.active) ? "" : "ui-badge--danger"}`}>{(m.Active ?? m.active) ? "Active" : "Inactive"}</span></td>
                  <td>
                    {m.CredentialsResetRequired && <>
                      <p>Password reset required</p>
                      {resetMailbox === m.ID ? <form onSubmit={(event) => handleReset(event, m.ID)}>
                        <label>New password<input className="ui-input" name="password" type="password" autoComplete="new-password" minLength={8} required /></label>
                        <button className="ui-button" disabled={!csrfToken}>Save password</button>
                      </form> : <button className="ui-button" disabled={!csrfToken} onClick={() => setResetMailbox(m.ID)}>Reset password</button>}
                    </>}
                    <button className="ui-button ui-button--danger" onClick={() => handleDelete(m.ID || m.id)}>Delete</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </Table>
        </div>
      </div>
    </AppShell>
  );
}
