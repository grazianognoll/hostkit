"use client";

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

export default function SitesDomainsPage() {
  const csrfToken = useCsrf();
  const job = useJobStatus();
  const [usage, setUsage] = useState(null);
  const [usageUnavailable, setUsageUnavailable] = useState(false);
  const [sites, setSites] = useState([]);
  const [sitesLoading, setSitesLoading] = useState(false);
  const [siteName, setSiteName] = useState("");
  const [runtime, setRuntime] = useState("static");
  const [version, setVersion] = useState("");
  const [editingSiteID, setEditingSiteID] = useState(null);
  const [selectedSiteID, setSelectedSiteID] = useState("");
  const [domains, setDomains] = useState([]);
  const [domainsLoading, setDomainsLoading] = useState(false);
  const [domainHost, setDomainHost] = useState("");
  const [dnsInfo, setDNSInfo] = useState(null);
  const [status, setStatus] = useState("");

  useEffect(() => { loadSites(); loadUsage(); }, []);

  async function loadUsage() {
    try {
      const response = await fetch(`${API_BASE}/api/me/resource-usage`, { credentials: "include" });
      if (!response.ok) throw new Error("Usage unavailable");
      const payload = await response.json();
      setUsage(payload.usage);
      setUsageUnavailable(false);
    } catch {
      setUsage(null);
      setUsageUnavailable(true);
    }
  }

  async function loadSites() {
    setSitesLoading(true);
    try {
      const response = await fetch(`${API_BASE}/api/me/sites`, { credentials: "include" });
      const payload = await response.json();
      if (!response.ok) { setStatus(`Load sites failed: ${payload.error}`); return; }
      setSites(payload.items || []);
      setStatus("");
    } catch (err) { setStatus(`Network error: ${err.message}`); }
    finally { setSitesLoading(false); }
  }

  async function saveSite() {
    setStatus("");
    const response = await fetch(`${API_BASE}/api/me/sites${editingSiteID ? `/${editingSiteID}` : ""}`, {
      method: editingSiteID ? "PATCH" : "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({
        ...(!editingSiteID && { name: siteName }),
        runtime, runtime_version: version
      })
    });
    if (!response.ok) {
      const payload = await response.json();
      setStatus(`Save site failed: ${payload.error}`);
      await loadUsage();
      return;
    }
    resetSiteForm();
    await Promise.all([loadSites(), loadUsage()]);
  }

  function resetSiteForm() {
    setEditingSiteID(null);
    setSiteName("");
    setRuntime("static");
    setVersion("");
  }

  function editRuntime(site) {
    setEditingSiteID(site.ID);
    setSiteName(site.Name);
    setRuntime(site.Runtime);
    setVersion(site.RuntimeVersion);
  }

  async function deploySites() {
    setStatus("");
    try {
      const response = await fetch(`${API_BASE}/api/me/sites/deploy`, {
        method: "POST", credentials: "include",
        headers: { "X-CSRF-Token": csrfToken }
      });
      const payload = await response.json();
      if (!response.ok) { setStatus(`Deployment failed: ${payload.error}`); return; }
      job.trackJob(payload.job_id);
    } catch (err) {
      setStatus(`Network error: ${err.message}`);
    }
  }

  async function loadDomains(siteID) {
    setDomainsLoading(true);
    try {
      const response = await fetch(`${API_BASE}/api/me/sites/${siteID}/domains`, { credentials: "include" });
      const payload = await response.json();
      if (!response.ok) { setStatus(`Load domains failed: ${payload.error}`); return; }
      setSelectedSiteID(String(siteID));
      setDomains(payload.items || []);
    } catch (err) { setStatus(`Network error: ${err.message}`); }
    finally { setDomainsLoading(false); }
  }

  async function addDomain() {
    if (!selectedSiteID) { setStatus("Select a site first."); return; }
    setStatus("");
    const response = await fetch(`${API_BASE}/api/me/sites/${selectedSiteID}/domains`, {
      method: "POST", credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ hostname: domainHost })
    });
    const payload = await response.json();
    if (!response.ok) { setStatus(`Add domain failed: ${payload.error}`); return; }
    job.trackJob(payload.job_id);
    setDomainHost("");
    await loadDomains(selectedSiteID);
  }

  async function removeDomain(domainID) {
    setStatus("");
    const response = await fetch(`${API_BASE}/api/me/sites/${selectedSiteID}/domains?domain_id=${domainID}`, {
      method: "DELETE", credentials: "include",
      headers: { "X-CSRF-Token": csrfToken }
    });
    const payload = await response.json();
    if (!response.ok) { setStatus(`Remove domain failed: ${payload.error}`); return; }
    job.trackJob(payload.job_id);
    await loadDomains(selectedSiteID);
  }

  async function checkDNS(domainID) {
    const response = await fetch(`${API_BASE}/api/me/domains/${domainID}/dns-status`, { credentials: "include" });
    const payload = await response.json();
    if (!response.ok) { setStatus(`DNS check failed: ${payload.error}`); return; }
    setDNSInfo(payload);
    await loadDomains(selectedSiteID);
  }

  return (
    <AppShell title="Sites & Domains" subtitle="Attach domains and verify DNS status.">
      <Card>
        <CardHeader>
          <CardTitle>Site Management</CardTitle>
          <CardDescription>Create tenant sites, then attach domains.</CardDescription>
        </CardHeader>
        <CardContent>
          {usage?.disk_limit_bytes > 0 && (
            <p role="status">
              Disk usage {formatMiB(usage.disk_bytes)} of {formatMiB(usage.disk_limit_bytes)} MiB.
              {usage.over_quota && " Disk limit reached. Free space to create a site."}
            </p>
          )}
          {usageUnavailable && <p role="status">Disk usage unavailable.</p>}
          <div style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
            <Input aria-label="Site name" placeholder="Site name" value={siteName} disabled={!!editingSiteID} onChange={(e) => setSiteName(e.target.value)} />
            <label>Runtime{" "}
              <select value={runtime} onChange={(e) => {
                const selected = e.target.value;
                setRuntime(selected);
                setVersion(selected === "php" ? "8.4" : selected === "node" ? "22" : "");
              }}>
                <option value="static">Static</option>
                <option value="php">PHP</option>
                <option value="node">Node.js</option>
              </select>
            </label>
            {runtime !== "static" && (
              <label>Version{" "}
                <select value={version} onChange={(e) => setVersion(e.target.value)}>
                  {(runtime === "php" ? ["8.4", "8.3", "8.2"] : ["22"]).map((option) => (
                    <option key={option} value={option}>{option}</option>
                  ))}
                </select>
              </label>
            )}
            <Button disabled={!editingSiteID && usage?.over_quota} onClick={saveSite}>{editingSiteID ? "Save Runtime" : "Create Site"}</Button>
            {editingSiteID && <Button variant="secondary" onClick={resetSiteForm}>Cancel</Button>}
            <Button variant="secondary" disabled={sites.length === 0} onClick={deploySites}>Deploy Sites</Button>
            <Button variant="secondary" onClick={() => { loadSites(); loadUsage(); }}>Refresh Sites</Button>
          </div>
        </CardContent>
      </Card>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader><CardTitle>Sites</CardTitle></CardHeader>
        <CardContent>
          <table className="table">
            <thead><tr><th>ID</th><th>Name</th><th>Webroot (SFTP)</th><th>Runtime</th><th /></tr></thead>
            <tbody>
              {sitesLoading ? <TableLoading cols={5} /> :
               sites.length === 0 ? <TableEmpty cols={5} message="No sites yet — create one above" /> :
               sites.map((site) => (
                <tr key={site.id || site.ID}>
                  <td>{site.id || site.ID}</td><td>{site.name || site.Name}</td><td>/sites/{site.id || site.ID}/public</td>
                  <td>{site.Runtime} {site.RuntimeVersion}</td>
                  <td>
                    <Button variant="secondary" onClick={() => editRuntime(site)}>Edit Runtime</Button>{" "}
                    <Button variant="secondary" onClick={() => loadDomains(site.id || site.ID)}>Manage Domains</Button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </CardContent>
      </Card>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader><CardTitle>Domains for Site {selectedSiteID || "—"}</CardTitle></CardHeader>
        <CardContent>
          <div style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
            <Input placeholder="example.com" value={domainHost} onChange={(e) => setDomainHost(e.target.value)} />
            <Button onClick={addDomain}>Add Domain</Button>
          </div>
          <table className="table" style={{ marginTop: "0.75rem" }}>
            <thead><tr><th>ID</th><th>Hostname</th><th>Status</th><th /></tr></thead>
            <tbody>
              {domainsLoading ? <TableLoading cols={4} /> :
               !selectedSiteID ? <TableEmpty cols={4} message="Select a site to view domains" /> :
               domains.length === 0 ? <TableEmpty cols={4} message="No domains yet" /> :
               domains.map((d) => (
                <tr key={d.id || d.ID}>
                  <td>{d.id || d.ID}</td><td>{d.hostname || d.Hostname}</td>
                  <td><Badge variant={d.Verified ? "default" : "warning"}>{d.Verified ? "Verified" : "Awaiting verification"}</Badge></td>
                  <td>
                    <Button variant="secondary" onClick={() => checkDNS(d.id || d.ID)}>Check DNS</Button>
                    <Button variant="danger" onClick={() => removeDomain(d.id || d.ID)} style={{ marginLeft: "0.4rem" }}>Delete</Button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {dnsInfo && (
            <div style={{ marginTop: "0.75rem" }}>
              <p className="status-text">DNS instructions for <strong>{dnsInfo.hostname}</strong>:</p>
              <ul>{dnsInfo.dns_instructions?.steps?.map((step) => <li key={step} className="status-text">{step}</li>)}</ul>
            </div>
          )}
          {status && <p className="status-text">{status}</p>}
          {job.jobLabel() && <p className="status-text">{job.jobLabel()}</p>}
        </CardContent>
      </Card>
    </AppShell>
  );
}

function formatMiB(bytes) {
  return (bytes / 1048576).toLocaleString(undefined, { maximumFractionDigits: 2 });
}
