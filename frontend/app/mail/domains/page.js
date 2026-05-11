"use client";

import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";
import { useCsrf } from "../../../hooks/use-csrf";
import { useJobStatus } from "../../../hooks/use-job-status";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function MailcowDomainsPage() {
  const csrfToken = useCsrf();
  const job = useJobStatus();
  const [domains, setDomains] = useState([]);
  const [loading, setLoading] = useState(false);
  const [domainName, setDomainName] = useState("");
  const [status, setStatus] = useState("");

  useEffect(() => { loadDomains(); }, []);

  async function loadDomains() {
    setLoading(true);
    try {
      const res = await fetch(`${API}/api/me/mailcow/domains`, { credentials: "include" });
      if (!res.ok) {
        if (res.status === 403) setStatus("Mailcow not enabled for this tenant");
        else if (res.status === 401) setStatus("Session expired — please log in again");
        return;
      }
      const data = await res.json();
      setDomains(data.domains || []);
      setStatus("");
    } catch (err) { setStatus(`Network error: ${err.message}`); }
    finally { setLoading(false); }
  }

  async function handleAdd(e) {
    e.preventDefault(); setStatus("");
    try {
      const res = await fetch(`${API}/api/me/mailcow/domains`, {
        method: "POST", credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
        body: JSON.stringify({ domain_name: domainName }),
      });
      const data = await res.json();
      if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
      job.trackJob(data.job_id);
      setDomainName(""); loadDomains();
    } catch (err) { setStatus(`Error: ${err.message}`); }
  }

  async function handleDelete(id) {
    try {
      const res = await fetch(`${API}/api/me/mailcow/domains?domain_id=${id}`, {
        method: "DELETE", credentials: "include",
        headers: { "X-CSRF-Token": csrfToken },
      });
      const data = await res.json();
      if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
      job.trackJob(data.job_id);
      loadDomains();
    } catch (err) { setStatus(`Error: ${err.message}`); }
  }

  return (
    <AppShell title="Mail Domains" subtitle="Manage mailcow domains">
      <div className="grid-2">
        <div className="ui-card">
          <h2>Add Mail Domain</h2>
          <form onSubmit={handleAdd}>
            <label>Domain Name<input className="ui-input" value={domainName} onChange={(e) => setDomainName(e.target.value)} placeholder="example.com" required /></label>
            <button type="submit" className="ui-button">Add Domain</button>
          </form>
          {status && <p className="status-text">{status}</p>}
          {job.jobLabel() && <p className="status-text">{job.jobLabel()}</p>}
        </div>
        <div className="ui-card">
          <h2>Mail Domains</h2>
          <button className="ui-button" onClick={loadDomains}>Refresh</button>
          <table className="table">
            <thead><tr><th>Domain</th><th>Mailboxes</th><th>Quota</th><th>Actions</th></tr></thead>
            <tbody>
              {loading ? <TableLoading cols={4} /> :
               (domains || []).length === 0 ? <TableEmpty cols={4} message="No mail domains yet" /> :
               domains.map((d) => (
                <tr key={d.ID || d.id}>
                  <td>{d.DomainName || d.domain_name}</td>
                  <td>max {d.MaxMailboxes || d.max_mailboxes}</td>
                  <td>{d.QuotaMB || d.quota_mb} MB</td>
                  <td><button className="ui-button ui-button--danger" onClick={() => handleDelete(d.ID || d.id)}>Remove</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </AppShell>
  );
}
