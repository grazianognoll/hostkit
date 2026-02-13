"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Button } from "../../../components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "../../../components/ui/card";
import { Input } from "../../../components/ui/input";
import { Badge } from "../../../components/ui/badge";

const API_BASE = process.env.NEXT_PUBLIC_API_BASE || "http://localhost:8080";

export default function SitesDomainsPage() {
  const [csrfToken, setCsrfToken] = useState("");
  const [sites, setSites] = useState([]);
  const [siteName, setSiteName] = useState("");
  const [selectedSiteID, setSelectedSiteID] = useState("");
  const [domains, setDomains] = useState([]);
  const [domainHost, setDomainHost] = useState("");
  const [dnsInfo, setDNSInfo] = useState(null);
  const [status, setStatus] = useState("");

  async function loadSites() {
    const response = await fetch(`${API_BASE}/api/me/sites`, { credentials: "include" });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Load sites failed: ${payload.error || "unknown error"}`);
      return;
    }
    setSites(payload.items || []);
    setStatus(`Loaded ${payload.items?.length || 0} sites`);
  }

  async function createSite() {
    const response = await fetch(`${API_BASE}/api/me/sites`, {
      method: "POST",
      credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ name: siteName })
    });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Create site failed: ${payload.error || "unknown error"}`);
      return;
    }
    setStatus(`Site created: ${payload.name}`);
    setSiteName("");
    await loadSites();
  }

  async function loadDomains(siteID) {
    const response = await fetch(`${API_BASE}/api/me/sites/${siteID}/domains`, { credentials: "include" });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Load domains failed: ${payload.error || "unknown error"}`);
      return;
    }
    setSelectedSiteID(String(siteID));
    setDomains(payload.items || []);
  }

  async function addDomain() {
    if (!selectedSiteID) {
      setStatus("Select a site first.");
      return;
    }
    const response = await fetch(`${API_BASE}/api/me/sites/${selectedSiteID}/domains`, {
      method: "POST",
      credentials: "include",
      headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
      body: JSON.stringify({ hostname: domainHost })
    });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Add domain failed: ${payload.error || "unknown error"}`);
      return;
    }
    setStatus(`Domain queued for routing update (job ${payload.job_id})`);
    setDomainHost("");
    await loadDomains(selectedSiteID);
  }

  async function removeDomain(domainID) {
    const response = await fetch(`${API_BASE}/api/me/sites/${selectedSiteID}/domains?domain_id=${domainID}`, {
      method: "DELETE",
      credentials: "include",
      headers: { "X-CSRF-Token": csrfToken }
    });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`Remove domain failed: ${payload.error || "unknown error"}`);
      return;
    }
    setStatus(`Domain removed, routing update queued (job ${payload.job_id})`);
    await loadDomains(selectedSiteID);
  }

  async function checkDNS(domainID) {
    const response = await fetch(`${API_BASE}/api/me/domains/${domainID}/dns-status`, {
      credentials: "include"
    });
    const payload = await response.json();
    if (!response.ok) {
      setStatus(`DNS check failed: ${payload.error || "unknown error"}`);
      return;
    }
    setDNSInfo(payload);
    setStatus(`DNS status for ${payload.hostname}: ${payload.dns_status} (warning only).`);
    await loadDomains(selectedSiteID);
  }

  return (
    <AppShell title="Sites & Domains" subtitle="Attach domains without activation blocking, then verify DNS status.">
      <Card>
        <CardHeader>
          <CardTitle>Site Management</CardTitle>
          <CardDescription>Create tenant sites, then attach domains to route traffic.</CardDescription>
        </CardHeader>
        <CardContent>
          <label>CSRF Token<Input value={csrfToken} onChange={(event) => setCsrfToken(event.target.value)} /></label>
          <div style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
            <Input placeholder="Site name" value={siteName} onChange={(event) => setSiteName(event.target.value)} />
            <Button onClick={createSite}>Create Site</Button>
            <Button variant="secondary" onClick={loadSites}>Refresh Sites</Button>
          </div>
        </CardContent>
      </Card>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader><CardTitle>Sites</CardTitle></CardHeader>
        <CardContent>
          <table className="table">
            <thead>
              <tr><th>ID</th><th>Name</th><th>Path</th><th /></tr>
            </thead>
            <tbody>
              {sites.map((site) => (
                <tr key={site.id}>
                  <td>{site.id}</td>
                  <td>{site.name}</td>
                  <td>{site.path}</td>
                  <td><Button variant="secondary" onClick={() => loadDomains(site.id)}>Manage Domains</Button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </CardContent>
      </Card>

      <Card style={{ marginTop: "1rem" }}>
        <CardHeader>
          <CardTitle>Domains for Site {selectedSiteID || "-"}</CardTitle>
        </CardHeader>
        <CardContent>
          <div style={{ display: "flex", gap: "0.5rem", flexWrap: "wrap" }}>
            <Input placeholder="example.com" value={domainHost} onChange={(event) => setDomainHost(event.target.value)} />
            <Button onClick={addDomain}>Add Domain</Button>
          </div>
          <table className="table" style={{ marginTop: "0.75rem" }}>
            <thead>
              <tr><th>ID</th><th>Hostname</th><th>Status</th><th /></tr>
            </thead>
            <tbody>
              {domains.map((domain) => (
                <tr key={domain.id}>
                  <td>{domain.id}</td>
                  <td>{domain.hostname}</td>
                  <td>
                    <Badge variant={domain.dns_status === "configured" ? "default" : "warning"}>
                      {domain.dns_status}
                    </Badge>
                  </td>
                  <td>
                    <Button variant="secondary" onClick={() => checkDNS(domain.id)}>Check DNS</Button>
                    <Button variant="danger" onClick={() => removeDomain(domain.id)} style={{ marginLeft: "0.4rem" }}>Delete</Button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {dnsInfo ? (
            <div style={{ marginTop: "0.75rem" }}>
              <p className="status-text">DNS setup instructions for <strong>{dnsInfo.hostname}</strong>:</p>
              <ul>
                {dnsInfo.dns_instructions?.steps?.map((step) => <li key={step} className="status-text">{step}</li>)}
              </ul>
            </div>
          ) : null}
          <p className="status-text">{status}</p>
        </CardContent>
      </Card>
    </AppShell>
  );
}
