"use client";

import { Table } from "../../../../components/ui/data";
import Link from "next/link";
import { useCallback, useEffect, useState } from "react";
import { AppShell } from "../../../../components/layout/app-shell";
import { useCsrf } from "../../../../hooks/use-csrf";

const API = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function MailDNSPage() {
  const csrf = useCsrf();
  const [provider, setProvider] = useState("manual");
  const [token, setToken] = useState("");
  const [settingsStatus, setSettingsStatus] = useState("");
  const [domain, setDomain] = useState(null);
  const [records, setRecords] = useState([]);
  const [errors, setErrors] = useState([]);
  const [busy, setBusy] = useState(false);
  const [copyStatus, setCopyStatus] = useState("");

  useEffect(() => {
    const id = new URLSearchParams(window.location.search).get("domain_id");
    fetch(`${API}/api/me/mailcow/domains`, { credentials: "include" })
      .then(async (res) => {
        if (!res.ok) throw new Error("Could not load mail domain");
        const { domains } = await res.json();
        const selected = (domains ?? []).find((item) => String(item.ID) === id);
        if (!selected) throw new Error("Mail domain not found");
        setProvider(selected.DNSProvider);
        setDomain(selected);
      })
      .catch((err) => setErrors([err.message]));
  }, []);

  const check = useCallback(async (publish) => {
    if (!domain || !csrf) return;
    setBusy(true);
    setErrors([]);
    try {
      const res = await fetch(`${API}/api/me/mailcow/dns?domain_id=${domain.ID}`, {
        method: "POST",
        credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
        body: JSON.stringify({ publish }),
      });
      const result = await res.json();
      if (!res.ok) throw new Error(result.error || "DNS check failed");
      setRecords(result.records ?? []);
      setErrors(result.publish_errors ?? []);
    } catch (err) {
      setErrors([err.message]);
    } finally {
      setBusy(false);
    }
  }, [csrf, domain]);

  useEffect(() => {
    if (domain?.MailcowActive && csrf) check(false);
  }, [check, csrf, domain]);

  async function saveDNS(event) {
    event.preventDefault();
    setSettingsStatus("");
    try {
      const res = await fetch(`${API}/api/me/mailcow/domains?domain_id=${domain.ID}`, {
        method: "PATCH",
        credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
        body: JSON.stringify({ dns_provider: provider, dns_token: token }),
      });
      const result = await res.json();
      if (!res.ok) throw new Error(result.error || "Could not save DNS settings");
      setToken("");
      setDomain(result.domain);
      setSettingsStatus("DNS settings saved");
    } catch (err) {
      setSettingsStatus(err.message);
    }
  }

  async function copy(value) {
    try {
      await navigator.clipboard.writeText(value);
      setCopyStatus("Copied");
    } catch {
      setCopyStatus("Clipboard unavailable. Select the text to copy it.");
    }
  }

  return (
    <AppShell title="Mail DNS" subtitle={domain?.DomainName}>
      <div className="ui-card">
        <Link href="/mail/domains">Mail domains</Link>
        {domain && !domain.MailcowActive && <p>Mail server provisioning is pending.</p>}
        {domain && (
          <form onSubmit={saveDNS}>
            <label>DNS provider
              <select className="ui-input" value={provider} onChange={(event) => { setProvider(event.target.value); setToken(""); }}>
                <option value="manual">Manual</option>
                <option value="cloudflare">Cloudflare</option>
              </select>
            </label>
            {provider === "cloudflare" && (
              <label>New API token (leave blank to use the operator token)
                <input className="ui-input" type="password" autoComplete="off" value={token} onChange={(event) => setToken(event.target.value)} />
              </label>
            )}
            <button className="ui-button" disabled={!csrf}>Save DNS settings</button>
            {settingsStatus && <p role="status">{settingsStatus}</p>}
          </form>
        )}
        {domain?.MailcowActive && (
          <div>
            <button className="ui-button" disabled={busy || !csrf} onClick={() => check(false)}>Check DNS</button>{" "}
            {domain.DNSProvider === "cloudflare" && (
              <button className="ui-button" disabled={busy || !csrf} onClick={() => check(true)}>Publish records</button>
            )}
          </div>
        )}
        {busy && <p role="status">Checking DNS…</p>}
        {errors.map((error, index) => <p role="alert" key={index}>{error}</p>)}
        {copyStatus && <p role="status">{copyStatus}</p>}
        {records.length > 0 && (
          <Table label="Recommended DNS records">
            <thead><tr><th>Type</th><th>Name</th><th>Expected</th><th>Actual</th><th>Status</th></tr></thead>
            <tbody>
              {records.map((record) => (
                <tr key={`${record.type}:${record.name}`}>
                  <td>{record.type}</td>
                  <td>{record.name} <button type="button" className="ui-button" onClick={() => copy(record.name)}>Copy name</button></td>
                  <td style={{ overflowWrap: "anywhere" }}>
                    {record.type === "MX" && `${record.priority} `}{record.content}{" "}
                    <button type="button" className="ui-button" onClick={() => copy(record.content)}>Copy value</button>
                  </td>
                  <td style={{ overflowWrap: "anywhere" }}>{record.actual.length ? record.actual.join(", ") : "—"}</td>
                  <td><span className={`ui-badge ${record.status === "ok" ? "" : "ui-badge--warning"}`}>{record.status}</span>{record.error && <p>{record.error}</p>}</td>
                </tr>
              ))}
            </tbody>
          </Table>
        )}
      </div>
    </AppShell>
  );
}
