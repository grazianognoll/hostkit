"use client";

import { Table } from "../../../components/ui/data";
import Link from "next/link";
import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { TableEmpty, TableLoading } from "../../../components/ui/table-status";
import { useCsrf } from "../../../hooks/use-csrf";
import { useJobStatus } from "../../../hooks/use-job-status";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function MailDomainsPage() {
  const csrfToken = useCsrf();
  const job = useJobStatus({ scope: "me" });
  const [domains, setDomains] = useState([]);
  const [loading, setLoading] = useState(false);
  const [domainName, setDomainName] = useState("");
  const [dnsProvider, setDNSProvider] = useState("manual");
  const [dnsToken, setDNSToken] = useState("");
  const [status, setStatus] = useState("");

  useEffect(() => { loadDomains(); }, []);
  useEffect(() => { if (job.jobStatus === "succeeded") loadDomains(); }, [job.jobStatus]);

  async function loadDomains() {
    setLoading(true);
    try {
      const res = await fetch(`${API}/api/me/mailcow/domains`, { credentials: "include" });
      if (!res.ok) {
        if (res.status === 403) setStatus("Mail server is not enabled for this tenant");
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
        body: JSON.stringify({ domain_name: domainName, dns_provider: dnsProvider, dns_token: dnsProvider === "cloudflare" ? dnsToken : "" }),
      });
      const data = await res.json();
      if (!res.ok) { setStatus(`Error: ${data.error}`); return; }
      job.trackJob(data.job_id);
      setDomainName(""); setDNSToken(""); loadDomains();
    } catch (err) { setStatus(`Error: ${err.message}`); }
  }

  async function handleDelete(id) {
    if (!window.confirm("Remove this mail domain from the mail server? Delete its mailboxes first.")) return;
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
    <AppShell title="Mail Domains" subtitle="Manage domains">
      <div className="grid-2">
        <div className="ui-card">
          <h2>Add Mail Domain</h2>
          <p>Verify the hostname in <Link href="/sites/domains">Sites &amp; Domains</Link> first.</p>
          <form onSubmit={handleAdd}>
            <label>Domain Name<input className="ui-input" value={domainName} onChange={(e) => setDomainName(e.target.value)} placeholder="example.com" required /></label>
            <label>DNS provider
              <select className="ui-input" value={dnsProvider} onChange={(event) => { setDNSProvider(event.target.value); setDNSToken(""); }}>
                <option value="manual">Manual</option>
                <option value="cloudflare">Cloudflare</option>
              </select>
            </label>
            {dnsProvider === "cloudflare" && (
              <label>Cloudflare API token (optional)<input className="ui-input" type="password" autoComplete="off" value={dnsToken} onChange={(event) => setDNSToken(event.target.value)} /></label>
            )}
            <button type="submit" className="ui-button">Add Domain</button>
          </form>
          {status && <p className="status-text">{status}</p>}
          {job.jobLabel() && <p className="status-text">{job.jobLabel()}</p>}
        </div>
        <div className="ui-card">
          <h2>Mail Domains</h2>
          <button className="ui-button" onClick={loadDomains}>Refresh</button>
          <Table label="Mail domains">
            <thead><tr><th>Domain</th><th>Mailboxes</th><th>Quota</th><th>Status</th><th>Actions</th></tr></thead>
            <tbody>
              {loading ? <TableLoading cols={5} /> :
               (domains || []).length === 0 ? <TableEmpty cols={5} message="No mail domains yet" /> :
               domains.map((d) => (
                <tr key={d.ID || d.id}>
                  <td>{d.DomainName || d.domain_name}</td>
                  <td>max {d.MaxMailboxes || d.max_mailboxes}</td>
                  <td>{d.QuotaMB || d.quota_mb} MiB</td>
                  <td>{d.MailcowActive ? "Active" : "Pending"}</td>
                  <td>{d.MailcowActive && (
                    <>
                      <Link className="ui-button" href={`/mail/domains/dns?domain_id=${d.ID}`}>DNS records</Link>{" "}
                      <button className="ui-button ui-button--danger" onClick={() => handleDelete(d.ID)}>Remove</button>
                    </>
                  )}</td>
                </tr>
              ))}
            </tbody>
          </Table>
        </div>
      </div>
    </AppShell>
  );
}
