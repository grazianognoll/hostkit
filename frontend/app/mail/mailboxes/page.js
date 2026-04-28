"use client";

import { useState, useEffect } from "react";
import { AppShell } from "../../../components/layout/app-shell";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function MailcowMailboxesPage() {
  const [mailboxes, setMailboxes] = useState([]);
  const [domains, setDomains] = useState([]);
  const [selectedDomain, setSelectedDomain] = useState("");
  const [localPart, setLocalPart] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [password, setPassword] = useState("");
  const [quotaMb, setQuotaMb] = useState("256");
  const [csrfToken, setCsrfToken] = useState("");
  const [status, setStatus] = useState("");

  useEffect(() => {
    loadMailboxes();
    loadDomains();
  }, []);

  async function loadMailboxes() {
    try {
      const res = await fetch(`${API}/api/me/mailcow/mailboxes`, {
        credentials: "include",
      });
      if (!res.ok) {
        if (res.status === 403) setStatus("Mailcow not enabled for this tenant");
        return;
      }
      const data = await res.json();
      setMailboxes(data.mailboxes || []);
    } catch {
      /* ignore */
    }
  }

  async function loadDomains() {
    try {
      const res = await fetch(`${API}/api/me/mailcow/domains`, {
        credentials: "include",
      });
      if (!res.ok) return;
      const data = await res.json();
      setDomains(data.domains || []);
    } catch {
      /* ignore */
    }
  }

  async function handleCreate(e) {
    e.preventDefault();
    setStatus("");
    try {
      const res = await fetch(`${API}/api/me/mailcow/mailboxes`, {
        method: "POST",
        credentials: "include",
        headers: {
          "Content-Type": "application/json",
          "X-CSRF-Token": csrfToken,
        },
        body: JSON.stringify({
          mailcow_domain_id: parseInt(selectedDomain, 10),
          local_part: localPart,
          display_name: displayName,
          password,
          quota_mb: parseInt(quotaMb, 10) || 256,
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        setStatus(`Error: ${data.error}`);
        return;
      }
      setStatus(`Mailbox created — Job #${data.job_id}`);
      setLocalPart("");
      setDisplayName("");
      setPassword("");
      loadMailboxes();
    } catch (err) {
      setStatus(`Error: ${err.message}`);
    }
  }

  async function handleDelete(id) {
    try {
      const res = await fetch(
        `${API}/api/me/mailcow/mailboxes?mailbox_id=${id}`,
        {
          method: "DELETE",
          credentials: "include",
          headers: { "X-CSRF-Token": csrfToken },
        }
      );
      const data = await res.json();
      if (!res.ok) {
        setStatus(`Error: ${data.error}`);
        return;
      }
      setStatus(`Mailbox deleted — Job #${data.job_id}`);
      loadMailboxes();
    } catch (err) {
      setStatus(`Error: ${err.message}`);
    }
  }

  return (
    <AppShell title="Mailboxes" subtitle="Manage mailcow mailboxes">
      <div className="grid-2">
        <div className="ui-card">
          <h2>Create Mailbox</h2>
          <label>
            CSRF Token
            <input
              className="ui-input"
              value={csrfToken}
              onChange={(e) => setCsrfToken(e.target.value)}
              placeholder="Paste from login response"
            />
          </label>
          <form onSubmit={handleCreate}>
            <label>
              Mail Domain
              <select
                className="ui-input"
                value={selectedDomain}
                onChange={(e) => setSelectedDomain(e.target.value)}
                required
              >
                <option value="">Select domain...</option>
                {(domains || []).map((d) => (
                  <option key={d.ID || d.id} value={d.ID || d.id}>
                    {d.DomainName || d.domain_name}
                  </option>
                ))}
              </select>
            </label>
            <label>
              Local Part
              <input
                className="ui-input"
                value={localPart}
                onChange={(e) => setLocalPart(e.target.value)}
                placeholder="admin"
                required
              />
            </label>
            <label>
              Display Name
              <input
                className="ui-input"
                value={displayName}
                onChange={(e) => setDisplayName(e.target.value)}
                placeholder="Admin User"
              />
            </label>
            <label>
              Password
              <input
                className="ui-input"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                required
                minLength={8}
              />
            </label>
            <label>
              Quota (MB)
              <input
                className="ui-input"
                type="number"
                value={quotaMb}
                onChange={(e) => setQuotaMb(e.target.value)}
              />
            </label>
            <button type="submit" className="ui-button">
              Create Mailbox
            </button>
          </form>
          {status && <p className="status-text">{status}</p>}
        </div>

        <div className="ui-card">
          <h2>Mailboxes</h2>
          <button className="ui-button" onClick={loadMailboxes}>
            Refresh
          </button>
          <table className="table">
            <thead>
              <tr>
                <th>Address</th>
                <th>Name</th>
                <th>Quota</th>
                <th>Status</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {(mailboxes || []).map((m) => (
                <tr key={m.ID || m.id}>
                  <td>{m.LocalPart || m.local_part}@...</td>
                  <td>{m.DisplayName || m.display_name || "—"}</td>
                  <td>{m.QuotaMB || m.quota_mb} MB</td>
                  <td>
                    <span
                      className={`ui-badge ${(m.Active ?? m.active) ? "" : "ui-badge--danger"}`}
                    >
                      {(m.Active ?? m.active) ? "Active" : "Inactive"}
                    </span>
                  </td>
                  <td>
                    <button
                      className="ui-button ui-button--danger"
                      onClick={() => handleDelete(m.ID || m.id)}
                    >
                      Delete
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </AppShell>
  );
}
