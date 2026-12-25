"use client";

import { useEffect, useId, useMemo, useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { CustomerStatus, Identifier, Query, Rows, Section, Updated, useCustomerOperation } from "../../../components/customer-ui";
import { SiteDeployments } from "../../../components/site-deployments";
import { SiteWordPress } from "../../../components/site-wordpress";
import { SiteFiles } from "../../../components/site-files";
import { SiteEnvironment, SiteLogs, SitePHP } from "../../../components/site-operations";
import { Button } from "../../../components/ui/button";
import { Disclosure, EmptyState, KeyValue } from "../../../components/ui/data";
import { Dialog, useConfirm } from "../../../components/ui/dialog";
import { Field, Select } from "../../../components/ui/field";
import { Alert } from "../../../components/ui/feedback";
import { Input } from "../../../components/ui/input";
import { Tabs } from "../../../components/ui/tabs";
import { useApi } from "../../../hooks/use-api";
import { hostnameError, siteNameError } from "../../../lib/customer-validation.mjs";
import { domainStep, recentSiteJobs } from "../../../lib/customer-sites.mjs";
import { formatBytes, formatDate } from "../../../lib/format.mjs";

const endpoint = "/api/me/sites";
const emptySites = [];
const runtimes = { static: "Static files", php: "PHP", node: "Node.js" };
const versions = { php: ["8.4", "8.3", "8.2"], node: ["22"] };
const dnsLabels = { pointing: "Pointing to this host", mismatch: "Address mismatch", unresolved: "Unresolved",
  unconfigured: "Host addresses unavailable", unchecked: "Unchecked" };

export default function SitesPage() {
  const request = useApi(endpoint, { interval: 5000 });
  const usageRequest = useApi("/api/me/resource-usage", { interval: 30000 });
  const audit = useApi("/api/me/audit-logs", { interval: 15000 });
  function refresh() { request.refresh(); usageRequest.refresh(); audit.refresh(); }
  const operation = useCustomerOperation(refresh);
  const [selected, setSelected] = useState(null);
  const [editing, setEditing] = useState(null);
  const sites = request.data?.items || emptySites;
  const site = selected ? sites.find((item) => item.ID === selected) : null;
  useEffect(() => {
    const requested = Number(new URLSearchParams(location.search).get("site"));
    if (requested) setSelected(requested);
  }, []);
  const jobReferences = recentSiteJobs(audit.data?.audit_logs || [], sites.map(({ ID }) => ID));
  const jobIDs = [...new Set(jobReferences.values())].join(",");
  const jobPaths = useMemo(() => jobIDs ? jobIDs.split(",").map((id) => `/api/me/jobs/${id}`) : null, [jobIDs]);
  const jobRequest = useApi(jobPaths, { interval: 5000 });
  const jobs = new Map(jobRequest.data?.map((result, index) => [Number(jobIDs.split(",")[index]), result.value]) || []);
  const selectedJob = jobs.get(jobReferences.get(site?.ID));
  const lastFailure = ["failed", "dead"].includes(selectedJob?.status) ? selectedJob.error : "";
  const usage = usageRequest.data?.usage;
  const add = <Button onClick={() => setEditing({})} disabled={usage?.over_quota} disabledReason="Free disk space before adding a site.">Add site</Button>;
  return <AppShell title={site ? site.Name : "Websites"} subtitle="Manage your websites, domain ownership, and routing."
    actions={sites.length > 0 && <>{add}{sites.length > 1 && <Disclosure summary="⋯">
      <Button variant="secondary" loading={operation.busy} onClick={() => operation.run(endpoint + "/deploy", { message: "Website setup finished" })}>Publish all sites</Button>
    </Disclosure>}</>}>
    {operation.feedback}
    {!site && <Section title="Website storage">
      <Query request={usageRequest}>{usage && <>
        <p>{formatBytes(usage.disk_bytes)} used{usage.disk_limit_bytes > 0 && ` of ${formatBytes(usage.disk_limit_bytes)}`}</p>
        {usage.disk_limit_bytes > 0 && <progress className="disk-progress customer-progress" aria-label="Website disk usage"
          value={Math.min(usage.disk_bytes, usage.disk_limit_bytes)} max={usage.disk_limit_bytes} />}
        {usage.over_quota && <Alert tone="warning">Free disk space before adding a site.</Alert>}
      </>}</Query>
    </Section>}
    {!site && <Section title="Your websites">
      <Query request={request}>{sites.length ? <>
        <Rows label="Websites" columns={["Site", "Website type", "Status", "Actions"]} rows={sites.map((item) => {
          const job = jobs.get(jobReferences.get(item.ID));
          let state = item.DeploymentStatus === "active" ? "live" : item.DeploymentStatus === "legacy" ? "existing site" : item.DeploymentStatus;
          if (["queued", "pending", "running"].includes(job?.status)) state = "provisioning";
          if (["failed", "dead"].includes(job?.status)) state = "failed";
          return [
            item.ID, item.Name, `${runtimes[item.Runtime] || item.Runtime || "Static files"} ${item.RuntimeVersion || ""}`,
            <><CustomerStatus status={state} />{state === "failed" && job?.error && <Disclosure summary="Error details">{job.error}</Disclosure>}</>,
            <div className="ui-actions"><Button size="sm" variant="secondary" onClick={() => {
              setSelected(item.ID);
              history.replaceState(null, "", `/sites/domains?site=${item.ID}`);
            }}>Manage<span className="sr-only"> {item.Name}</span></Button>
              {state === "failed" && <Button size="sm" variant="secondary" loading={operation.busy} onClick={() =>
                operation.run(`${endpoint}/${item.ID}/deploy`, { message: "Site published" })}>Retry publishing</Button>}
            </div>,
          ];
        })} />
        <Updated request={request} />
      </> : <><Steps current={1} /><EmptyState title="No sites yet" text="Add a site to get a place for your files and connect a domain." action={add} /></>}</Query>
    </Section>}
    {site && <><p><Button variant="secondary" onClick={() => { setSelected(null); history.replaceState(null, "", "/sites/domains"); }}>Back to websites</Button></p>
      <SiteDetails key={site.ID} site={site} refresh={refresh} lastFailure={lastFailure} edit={() => setEditing(site)} /></>}
    {editing && <SiteForm key={editing.ID || "new"} site={editing} operation={operation} onClose={() => setEditing(null)} />}
  </AppShell>;
}

function SiteForm({ site, operation, onClose }) {
  const [name, setName] = useState(site.Name || "");
  const [runtime, setRuntime] = useState(site.Runtime || "static");
  const [version, setVersion] = useState(site.RuntimeVersion || "");
  const issue = site.ID ? "" : siteNameError(name);
  return <Dialog title={site.ID ? "Edit website type" : "Add site"} open onClose={onClose}>
    <form className="customer-form" onSubmit={async (event) => {
      event.preventDefault();
      if (!issue && await operation.run(site.ID ? `${endpoint}/${site.ID}` : endpoint, {
        method: site.ID ? "PATCH" : "POST", body: { ...(!site.ID && { name }), runtime, runtime_version: version },
        message: site.ID ? "Website type saved" : "Site added",
      })) onClose();
    }}>
      {!site.ID && <><Steps current={1} /><Field label="Site name" hint="Use a name you’ll recognize." error={name && issue} required>
        <Input data-initial-focus value={name} onChange={(event) => setName(event.target.value)} />
      </Field></>}
      <Field label="Website type" hint="Choose how your website runs. Static files are suitable for HTML, CSS, and browser JavaScript.">
        <Select value={runtime} onChange={(event) => {
          setRuntime(event.target.value); setVersion(versions[event.target.value]?.[0] || "");
        }}>
          {Object.entries(runtimes).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </Select>
      </Field>
      {versions[runtime] && <Field label="Version"><Select value={version || versions[runtime][0]} onChange={(event) => setVersion(event.target.value)}>
        {versions[runtime].map((number) => <option key={number}>{number}</option>)}
      </Select></Field>}
      {operation.errorFeedback}
      <Button type="submit" loading={operation.busy} disabled={Boolean(issue)} disabledReason={issue}>{site.ID ? "Save website type" : "Add site"}</Button>
    </form>
  </Dialog>;
}

function SiteDetails({ site, refresh, edit, lastFailure }) {
  const base = `${endpoint}/${site.ID}`;
  const [tab, setTab] = useState("Overview");
  const [advanced, setAdvanced] = useState("Environment");
  const domains = useApi(base + "/domains", { interval: 15000 });
  const status = useApi(base + "/status", { interval: 15000 });
  const [hostname, setHostname] = useState("");
  const [adding, setAdding] = useState(false);
  const [publishFailed, setPublishFailed] = useState(false);
  const confirm = useConfirm();
  const operation = useCustomerOperation(() => { refresh(); domains.refresh(); status.refresh(); });
  const items = domains.data?.items || [];
  const live = site.DeploymentStatus === "active";
  const publicDomain = live && items.find((domain) => domain.VerificationStatus === "verified" && domain.DNSStatus === "pointing");
  const issue = hostnameError(hostname, { verification: true });
  async function change(action) {
    if (action === "delete" && !await confirm({ title: "Delete site?",
      body: "This permanently removes the files in this site’s public folder and takes its domains offline.",
      confirmLabel: "Delete site", typeToConfirm: site.Name, danger: true })) return;
    if (action === "deploy") setPublishFailed(false);
    await operation.run(action === "delete" ? base : `${base}/${action}`, {
      method: action === "delete" ? "DELETE" : "POST",
      onFailure: action === "deploy" ? () => setPublishFailed(true) : undefined,
      message: { delete: "Site deleted", deploy: "Site published", start: "Site started", stop: "Site stopped", restart: "Site restarted" }[action],
    });
  }
  async function remove(domain) {
    if (!await confirm({ title: "Remove domain?", body: `Visitors using ${domain.Hostname} will no longer reach this site through that address.`,
      confirmLabel: "Remove domain", danger: true })) return;
    await operation.run(`${base}/domains?domain_id=${domain.ID}`, { method: "DELETE", message: "Domain removed" });
  }
  return <div className="customer-stack" id="customer-site-details" tabIndex={-1}>
    <Section title={site.Name}>
      {operation.feedback}
      {publicDomain && <div><a href={`https://${publicDomain.Hostname}`} target="_blank" rel="noreferrer">Open site (new tab)</a></div>}
      <Tabs label="Site details" onSelect={setTab} tabs={[
        { label: "Overview", content: <div className="customer-stack">
          {lastFailure && <><CustomerStatus status="failed" /><Disclosure summary="Latest operation error">{lastFailure}</Disclosure></>}
          <div className="ui-actions">
            <Button loading={operation.busy} onClick={() => change("deploy")}>{(publishFailed || lastFailure || site.DeploymentStatus === "failed") ? "Retry publishing" : live ? "Republish site" : "Publish site"}</Button>
            {live && <Button variant="secondary" loading={operation.busy} onClick={() => change("restart")}>Restart site</Button>}
            {site.DeploymentStatus === "stopped" ? <Button variant="secondary" loading={operation.busy} onClick={() => change("start")}>Start site</Button>
              : site.DeploymentStatus !== "draft" && <Button variant="secondary" loading={operation.busy} onClick={() => change("stop")}>Stop site</Button>}
          </div>
          <Query request={status} errorMessage="Couldn’t check whether the website services are running.">{status.data?.containers?.length
            ? <Rows label="Website services" columns={["Service", "State", "Health"]} rows={status.data.containers.map((service) =>
              [service.Service, service.Service, <CustomerStatus status={service.State} />, service.Health || (service.State === "exited" ? `Exit code ${service.ExitCode}` : "—")])} />
            : <p>No running services are listed for this site.</p>}
            <Updated request={status} />
          </Query>
        </div> },
        { label: "Domains", content: <div className="customer-stack">
          <Query request={domains}>{items.length ? <>
            <div><Button onClick={() => setAdding(true)}>Add domain</Button></div>
            {items.map((domain) => <Disclosure key={domain.ID} summary={<>{domain.Hostname} <span className="ui-hint">{domain.VerificationStatus === "verified" ? " · Verified" : " · Needs verification"}</span></>} open={items.length === 1 ? true : undefined}>
              <div className="customer-stack">
                <div className="ui-actions"><CustomerStatus status={domain.VerificationStatus} /><CustomerStatus status={dnsLabels[domain.DNSStatus] || domain.DNSStatus} /></div>
                <Steps current={domainStep(domain)} />
                {domain.VerificationStatus === "pending" && domain.VerificationToken && <>
                  <p>Add a TXT record at your DNS provider, then check DNS here.</p>
                  <KeyValue items={[
                    ["TXT name", <Identifier value={`_hostkit-challenge.${domain.Hostname}`} label="Copy TXT name" />],
                    ["TXT value", <Identifier value={`hostkit-verify=${domain.VerificationToken}`} label="Copy TXT value" />],
                  ]} />
                  {domain.ClaimExpiresAt > 0 && <p>Verification expires {formatDate(domain.ClaimExpiresAt * 1000)} (local time).</p>}
                </>}
                {domain.VerificationStatus === "failed" && <Alert tone="warning">Remove this domain and add it again to get a new TXT record.</Alert>}
                {domain.VerificationStatus === "verified" && domain.DNSStatus !== "pointing" &&
                  <p>Point the domain’s A or AAAA records to the public addresses provided by your host. Then check DNS again.</p>}
                <div className="ui-actions">
                  <Button size="sm" variant="secondary" loading={operation.busy} onClick={() => operation.run(
                    `/api/me/domains/${domain.ID}/check`, { message: "DNS check finished" },
                  )}>Check DNS</Button>
                  <Button size="sm" variant="danger" loading={operation.busy} onClick={() => remove(domain)}>Remove domain</Button>
                </div>
                <Disclosure summary="Routing and redirects"><DomainRoutingForm key={JSON.stringify(domain.Settings)}
                  domain={domain} onSave={async (body) => {
                    return operation.run(`/api/me/domains/${domain.ID}/routing`, { method: "PATCH", body, message: "Routing settings saved" });
                  }} errorFeedback={operation.errorFeedback} /></Disclosure>
              </div>
            </Disclosure>)}
            <Updated request={domains} />
          </> : <><Steps current={2} /><EmptyState title="No domains yet" text="Add a hostname to give visitors an address for this site."
            action={<Button onClick={() => setAdding(true)}>Add domain</Button>} /></>}</Query>
        </div> },
        { label: "Files", content: tab === "Files" && <SiteFiles base={base} /> },
        { label: "Deploy", content: tab === "Deploy" && <SiteDeployments base={base} /> },
        ...(site.Runtime === "php" ? [
          { label: "WordPress", content: tab === "WordPress" && <SiteWordPress base={base} live={live} siteName={site.Name} /> },
        ] : []),
        { label: "Advanced", content: <div className="customer-stack">
          <Tabs label="Advanced site settings" onSelect={setAdvanced} tabs={[
            { label: "Environment", content: <SiteEnvironment base={base} active={tab === "Advanced" && advanced === "Environment"} /> },
            { label: "Logs", content: <SiteLogs base={base} active={tab === "Advanced" && advanced === "Logs"} /> },
            ...(site.Runtime === "php" ? [{ label: "PHP", content: <SitePHP base={base} active={tab === "Advanced" && advanced === "PHP"} onSaved={refresh} /> }] : []),
            { label: "Website type", content: <div className="customer-stack">
              <KeyValue items={[["Public folder (SFTP)", <Identifier value={`/sites/${site.ID}/public`} />],
                ["Website type", `${runtimes[site.Runtime] || "Static files"} ${site.RuntimeVersion || ""}`]]} />
              <div className="ui-actions"><Button variant="secondary" onClick={edit}>Edit website type</Button>
                <Button variant="danger" loading={operation.busy} onClick={() => change("delete")}>Delete site</Button></div>
            </div> },
          ]} />
        </div> },
      ]} />
    </Section>
    {adding && <Dialog open title="Add domain" onClose={() => { setAdding(false); setHostname(""); }}>
      <form className="customer-form" onSubmit={async (event) => {
        event.preventDefault();
        if (!issue && await operation.run(base + "/domains", { body: { hostname }, message: "Domain added" })) {
          setAdding(false); setHostname("");
        }
      }}>
        <Field label="Hostname" hint="For example, example.com or www.example.com." error={hostname && issue} required>
          <Input data-initial-focus value={hostname} onChange={(event) => setHostname(event.target.value)} />
        </Field>
        {operation.errorFeedback}
        <Button type="submit" loading={operation.busy} disabled={Boolean(issue)} disabledReason={issue}>Add domain</Button>
      </form>
    </Dialog>}
  </div>;
}

function Steps({ current }) {
  return <ol className="customer-steps" aria-label="Domain setup progress">
    {["Add site", "Add domain", "Add DNS TXT record", "Verify", "Point DNS"].map((label, index) => (
      <li key={label} aria-current={current === index + 1 ? "step" : undefined}>
        {label}{index + 1 < current && <span className="sr-only"> (complete)</span>}
      </li>
    ))}
  </ol>;
}
function DomainRoutingForm({ domain, onSave, errorFeedback }) {
  const [canonical, setCanonical] = useState(domain.Settings?.canonical || "");
  const [forceHTTPS, setForceHTTPS] = useState(domain.Settings?.force_https ?? true);
  const [redirects, setRedirects] = useState(domain.Settings?.redirects || []);
  const httpsId = useId();
  const [saving, setSaving] = useState(false);

  function changeRedirect(index, changes) {
    setRedirects((items) => items.map((item, i) => i === index ? { ...item, ...changes } : item));
  }

  return (
    <form onSubmit={async (event) => {
      event.preventDefault();
      setSaving(true);
      await onSave({ canonical, force_https: forceHTTPS, redirects });
      setSaving(false);
    }}>
      <div className="check-field"><input id={httpsId} type="checkbox" checked={forceHTTPS} onChange={(event) => setForceHTTPS(event.target.checked)} /><label htmlFor={httpsId}>Force HTTPS</label></div>
      <Field label="Preferred hostname" hint="Both hostnames must be verified on this site.">
        <Select value={canonical} onChange={(event) => setCanonical(event.target.value)}>
          <option value="">Disabled</option>
          {domain.Hostname.startsWith("www.") ? <option value="apex">Redirect www to apex</option> :
            <option value="www">Redirect apex to www</option>}
        </Select>
      </Field>
      {redirects.map((redirect, index) => (
        <div className="customer-stack" key={index}>
          <Field required label={`Redirect ${index + 1} source path`} hint="For example, /old-page."><Input value={redirect.from}
            maxLength={512} onChange={(event) => changeRedirect(index, { from: event.target.value })} /></Field>
          <Field required label={`Redirect ${index + 1} destination URL`} hint="Use a full https:// or http:// URL."><Input type="url"
            value={redirect.to} maxLength={2048} onChange={(event) => changeRedirect(index, { to: event.target.value })} /></Field>
          <Field label={`Redirect ${index + 1} type`}><Select value={redirect.code}
            onChange={(event) => changeRedirect(index, { code: Number(event.target.value) })}>
            <option value={301}>301 Permanent</option>
            <option value={302}>302 Temporary</option>
          </Select></Field>
          <Button type="button" variant="secondary" onClick={() => setRedirects((items) => items.filter((_, i) => i !== index))}>Remove redirect</Button>
        </div>
      ))}
      <Button type="button" variant="secondary" disabled={redirects.length >= 32} disabledReason="A domain can have up to 32 redirects."
        onClick={() => setRedirects((items) => [...items, { from: "", to: "", code: 301 }])}>Add redirect</Button>{" "}
      {errorFeedback}
      <Button type="submit" loading={saving}>Save routing settings</Button>
    </form>
  );
}
