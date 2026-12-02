"use client";

import { Table } from "../../../components/ui/data";
import { useState, useEffect, useRef } from "react";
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
  const job = useJobStatus({ scope: "me", maxAttempts: 150 });
  const [usage, setUsage] = useState(null);
  const [usageUnavailable, setUsageUnavailable] = useState(false);
  const [sites, setSites] = useState([]);
  const [sitesLoading, setSitesLoading] = useState(false);
  const [siteName, setSiteName] = useState("");
  const [runtime, setRuntime] = useState("static");
  const [version, setVersion] = useState("");
  const [editingSiteID, setEditingSiteID] = useState(null);
  const [selectedSiteID, setSelectedSiteID] = useState("");
  const selectedSite = useRef("");
  const [domains, setDomains] = useState([]);
  const [domainsLoading, setDomainsLoading] = useState(false);
  const [domainHost, setDomainHost] = useState("");
  const [containerStatus, setContainerStatus] = useState(null);
  const [status, setStatus] = useState("");

  useEffect(() => { loadSites(); loadUsage(); }, []);

  useEffect(() => {
    if (job.isTerminal) {
      loadSites().then((items) => {
        const siteID = selectedSite.current;
        if (siteID && items?.some((site) => String(site.ID) === siteID)) loadDomains(siteID, { quiet: true });
      });
    }
  // Refresh once when the tracked job reaches a terminal state.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [job.jobId, job.jobStatus]);

  useEffect(() => {
    if (!selectedSiteID) return;
    const domainTimer = setInterval(() => loadDomains(selectedSiteID, { quiet: true }), 30000);
    return () => clearInterval(domainTimer);
    // The interval is replaced whenever the selected site changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedSiteID]);

  useEffect(() => {
    if (!selectedSiteID) return;
    const controller = new AbortController();
    async function refreshStatus() {
      try {
        const response = await fetch(`${API_BASE}/api/me/sites/${selectedSiteID}/status`, {
          credentials: "include", signal: controller.signal,
        });
        const payload = await response.json();
        if (!controller.signal.aborted) setContainerStatus({
          siteID: selectedSiteID,
          ...(response.ok ? { containers: payload.containers } : { error: payload.error || "Container status unavailable" }),
        });
      } catch {
        if (!controller.signal.aborted) setContainerStatus({ siteID: selectedSiteID, error: "Container status unavailable" });
      }
    }
    refreshStatus();
    const interval = setInterval(refreshStatus, 15000);
    return () => { controller.abort(); clearInterval(interval); };
  }, [selectedSiteID, job.jobStatus]);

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
      const items = payload.items || [];
      setSites(items);
      if (selectedSite.current && !items.some((site) => String(site.ID) === selectedSite.current)) {
        selectedSite.current = "";
        setSelectedSiteID("");
        setDomains([]);
      }
      return items;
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

  function openSite(siteID) {
    const id = String(siteID);
    selectedSite.current = id;
    setSelectedSiteID(id);
    setDomains([]);
    loadDomains(id);
  }

  async function loadDomains(siteID, { quiet = false } = {}) {
    if (!quiet) setDomainsLoading(true);
    try {
      const response = await fetch(`${API_BASE}/api/me/sites/${siteID}/domains`, { credentials: "include" });
      const payload = await response.json();
      if (selectedSite.current !== siteID) return;
      if (!response.ok) {
        if (!quiet) setStatus(`Load domains failed: ${payload.error}`);
        return;
      }
      setDomains(payload.items || []);
    } catch (err) {
      if (!quiet && selectedSite.current === siteID) setStatus(`Network error: ${err.message}`);
    } finally {
      if (!quiet && (selectedSite.current === siteID || !selectedSite.current)) setDomainsLoading(false);
    }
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
    if (payload.job_id) job.trackJob(payload.job_id);
    await loadDomains(selectedSiteID);
  }

  async function checkDNS(domainID) {
    try {
      const response = await fetch(`${API_BASE}/api/me/domains/${domainID}/check`, {
        method: "POST", credentials: "include", headers: { "X-CSRF-Token": csrfToken },
      });
      const payload = await response.json();
      if (!response.ok) { setStatus(payload.error || "DNS check failed"); return; }
      if (payload.job_id) job.trackJob(payload.job_id);
      setStatus("");
      setDomains((items) => items.map((item) => item.ID === domainID ? payload.item : item));
    } catch {
      setStatus("DNS check failed");
    }
  }

  async function saveRouting(domainID, settings) {
    try {
      const response = await fetch(`${API_BASE}/api/me/domains/${domainID}/routing`, {
        method: "PATCH", credentials: "include",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
        body: JSON.stringify(settings),
      });
      if (response.status === 204) {
        setStatus("Routing settings saved.");
      } else {
        const payload = await response.json();
        if (!response.ok) return payload.error || "Save routing settings failed";
        if (payload.job_id) job.trackJob(payload.job_id);
      }
      await loadDomains(selectedSiteID);
      return "";
    } catch {
      return "Save routing settings failed";
    }
  }

  async function changeSite(site, operation) {
    if (operation === "delete" && !window.confirm(`Delete “${site.Name}” and take its domains offline?`)) return;
    const suffix = operation === "delete" ? "" : `/${operation}`;
    try {
      const response = await fetch(`${API_BASE}/api/me/sites/${site.ID}${suffix}`, {
        method: operation === "delete" ? "DELETE" : "POST",
        credentials: "include", headers: { "X-CSRF-Token": csrfToken },
      });
      const payload = await response.json();
      if (!response.ok) { setStatus(payload.error || "Site operation failed"); return; }
      setStatus("");
      job.trackJob(payload.job_id);
    } catch {
      setStatus("Site operation failed");
    }
  }

  async function copyChallenge(domain) {
    try {
      await navigator.clipboard.writeText(`_hostkit-challenge.${domain.Hostname} TXT hostkit-verify=${domain.VerificationToken}`);
      setStatus("TXT record copied.");
    } catch {
      setStatus("Could not copy the record. Select and copy the name and value shown.");
    }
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
          <Table label="Sites">
            <thead><tr><th>ID</th><th>Name</th><th>Webroot (SFTP)</th><th>Configured Runtime</th><th>Deployment</th><th /></tr></thead>
            <tbody>
              {sitesLoading ? <TableLoading cols={6} /> :
               sites.length === 0 ? <TableEmpty cols={6} message="No sites yet — create one above" /> :
               sites.map((site) => (
                <tr key={site.id || site.ID}>
                  <td>{site.id || site.ID}</td><td>{site.name || site.Name}</td><td>/sites/{site.id || site.ID}/public</td>
                  <td>{site.Runtime} {site.RuntimeVersion}</td>
                  <td><Badge>{site.DeploymentStatus === "legacy" ? "Existing site" : site.DeploymentStatus}</Badge></td>
                  <td>
                    <Button variant="secondary" onClick={() => editRuntime(site)}>Edit Runtime</Button>{" "}
                    <Button variant="secondary" onClick={() => openSite(site.ID)}>Open Site</Button>{" "}
                    <Button variant="secondary" onClick={() => changeSite(site, "deploy")}>{site.DeploymentStatus === "active" ? "Redeploy" : "Deploy"}</Button>{" "}
                    {site.DeploymentStatus === "stopped" ? (
                      <Button variant="secondary" onClick={() => changeSite(site, "start")}>Start</Button>
                    ) : site.DeploymentStatus !== "draft" && (
                      <Button variant="secondary" onClick={() => changeSite(site, "stop")}>Stop</Button>
                    )}{" "}
                    <Button variant="danger" onClick={() => changeSite(site, "delete")}>Delete</Button>
                  </td>
                </tr>
              ))}
            </tbody>
          </Table>
        </CardContent>
      </Card>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader><CardTitle>{sites.find((site) => String(site.ID) === selectedSiteID)?.Name || "Site details"}</CardTitle></CardHeader>
        <CardContent>
          {selectedSiteID && (
            <div>
              <h3>Containers</h3>
              {containerStatus?.siteID !== selectedSiteID ? <p>Loading container status…</p> :
                containerStatus.error ? <p role="status">{containerStatus.error}</p> :
                containerStatus.containers.length === 0 ? <p>No site containers found.</p> : (
                  <ul>
                    {containerStatus.containers.map((container) => (
                      <li key={container.Service}>
                        {container.Service} · {container.State}{container.Health ? ` · ${container.Health}` : ""}
                        {container.State === "exited" ? ` (exit ${container.ExitCode})` : ""}
                      </li>
                    ))}
                  </ul>
                )}
            </div>
          )}
          <h3>Domains</h3>
          <div style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
            <Input aria-label="Domain hostname" placeholder="example.com" value={domainHost} onChange={(e) => setDomainHost(e.target.value)} />
            <Button disabled={!selectedSiteID} onClick={addDomain}>Add Domain</Button>
          </div>
          <Table label="Domains for selected site" style={{ marginTop: "0.75rem" }}>
            <thead><tr><th>ID</th><th>Hostname</th><th>Status</th><th /></tr></thead>
            <tbody>
              {domainsLoading ? <TableLoading cols={4} /> :
               !selectedSiteID ? <TableEmpty cols={4} message="Select a site to view domains" /> :
               domains.length === 0 ? <TableEmpty cols={4} message="No domains yet" /> :
               domains.map((d) => (
                <tr key={d.id || d.ID}>
                  <td>{d.id || d.ID}</td><td>{d.hostname || d.Hostname}</td>
                  <td>
                    <Badge variant={d.VerificationStatus === "verified" ? "default" : "warning"}>{verificationLabel(d.VerificationStatus)}</Badge>
                    <p>DNS pointing: {pointingLabel(d.DNSStatus)}</p>
                    {d.VerificationStatus === "pending" && d.VerificationToken && (
                      <div>
                        <p>TXT name <code>_hostkit-challenge.{d.Hostname}</code></p>
                        <p>TXT value <code>hostkit-verify={d.VerificationToken}</code></p>
                        <Button variant="secondary" onClick={() => copyChallenge(d)}>Copy TXT Record</Button>
                        {d.ClaimExpiresAt > 0 && <p>Expires {new Date(d.ClaimExpiresAt * 1000).toLocaleString()}</p>}
                      </div>
                    )}
                    {d.VerificationStatus === "failed" && <p>Remove this claim and add the hostname again to start a new check.</p>}
                  </td>
                  <td>
                    <Button variant="secondary" onClick={() => checkDNS(d.ID)}>Check Now</Button>{" "}
                    <Button variant="danger" onClick={() => removeDomain(d.ID)}>Remove Domain</Button>
                    <details>
                      <summary>Redirect settings</summary>
                      <DomainRoutingForm
                        key={JSON.stringify(d.Settings)}
                        domain={d}
                        onSave={(settings) => saveRouting(d.ID, settings)}
                      />
                    </details>
                  </td>
                </tr>
              ))}
            </tbody>
          </Table>
          {status && <p className="status-text" role="status">{status}</p>}
          {job.jobLabel() && <p className="status-text">{job.jobLabel()}</p>}
        </CardContent>
      </Card>
    </AppShell>
  );
}

function formatMiB(bytes) {
  return (bytes / 1048576).toLocaleString(undefined, { maximumFractionDigits: 2 });
}


function verificationLabel(status) {
  return { verified: "Verified", pending: "Pending verification", failed: "Verification failed", revoking: "Removing routes" }[status] || status;
}

function pointingLabel(status) {
  return { pointing: "Pointing to this host", mismatch: "Address mismatch", unresolved: "Unresolved", unconfigured: "Public IPs not configured", unchecked: "Unchecked" }[status] || status;
}

function DomainRoutingForm({ domain, onSave }) {
  const [canonical, setCanonical] = useState(domain.Settings?.canonical || "");
  const [forceHTTPS, setForceHTTPS] = useState(domain.Settings?.force_https ?? true);
  const [redirects, setRedirects] = useState(domain.Settings?.redirects || []);
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);

  function changeRedirect(index, changes) {
    setRedirects((items) => items.map((item, i) => i === index ? { ...item, ...changes } : item));
  }

  return (
    <form onSubmit={async (event) => {
      event.preventDefault();
      setSaving(true);
      const message = await onSave({ canonical, force_https: forceHTTPS, redirects });
      setError(message);
      setSaving(false);
    }}>
      <label>
        <input type="checkbox" checked={forceHTTPS} onChange={(event) => setForceHTTPS(event.target.checked)} /> Force HTTPS
      </label>
      <label>Canonical hostname{" "}
        <select value={canonical} onChange={(event) => setCanonical(event.target.value)}>
          <option value="">Disabled</option>
          {domain.Hostname.startsWith("www.") ? <option value="apex">Redirect www to apex</option> :
            <option value="www">Redirect apex to www</option>}
        </select>
      </label>
      <p>Canonical redirects require both hostnames to be verified on this site.</p>
      {redirects.map((redirect, index) => (
        <div key={index}>
          <Input required aria-label={`Redirect ${index + 1} source path`} placeholder="/old-page" value={redirect.from}
            maxLength={512} onChange={(event) => changeRedirect(index, { from: event.target.value })} />
          <Input required type="url" aria-label={`Redirect ${index + 1} destination URL`} placeholder="https://example.com/new-page"
            value={redirect.to} maxLength={2048} onChange={(event) => changeRedirect(index, { to: event.target.value })} />
          <select aria-label={`Redirect ${index + 1} status code`} value={redirect.code}
            onChange={(event) => changeRedirect(index, { code: Number(event.target.value) })}>
            <option value={301}>301 Permanent</option>
            <option value={302}>302 Temporary</option>
          </select>{" "}
          <Button type="button" variant="secondary" onClick={() => setRedirects((items) => items.filter((_, i) => i !== index))}>Remove Redirect</Button>
        </div>
      ))}
      <Button type="button" variant="secondary" disabled={redirects.length >= 32}
        onClick={() => setRedirects((items) => [...items, { from: "", to: "", code: 301 }])}>Add Redirect</Button>{" "}
      <Button type="submit" disabled={saving}>Save Redirect Settings</Button>
      {error && <p role="alert">{error}</p>}
    </form>
  );
}
