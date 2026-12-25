"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table } from "../../../components/admin-operations";
import { AdminLink, RelativeTime } from "../../../components/admin-fields";
import { Button } from "../../../components/ui/button";
import { Dialog } from "../../../components/ui/dialog";
import { Alert, StatusPill } from "../../../components/ui/feedback";
import { Input } from "../../../components/ui/input";
import { useApi, useMutation } from "../../../hooks/use-api";
import { CPanelSources } from "./source";
import { CPanelCutover } from "./dns";
import { Disclosure } from "../../../components/ui/data";
import { formatBytes } from "../../../lib/format.mjs";

const endpoint = "/api/admin/cpanel-imports";

export default function CPanelImportsPage() {
  const imports = useApi(endpoint, { interval: 10000 });
  const [selection, select] = useState(null);
  const [parts, setParts] = useState([]);
  const [operation, setOperation] = useState(null);
  const [planID, setPlanID] = useState("");
  const [restoreMySQL, setRestoreMySQL] = useState(false);
  const [restoreMail, setRestoreMail] = useState(false);
  const [restoreCron, setRestoreCron] = useState(false);
  const [restoreTLS, setRestoreTLS] = useState(false);
  const detail = useApi(selection ? `${endpoint}/${selection}` : null, { interval: 5000 });
  const upload = useMutation(endpoint);
  const pull = useMutation(`${endpoint}/pull`);
  const change = useMutation(`${endpoint}/${selection}/${operation}`);

  async function stage(event) {
    event.preventDefault();
    const form = event.currentTarget;
    const body = new FormData();
    parts.forEach((file) => body.append("archive", file));
    try {
      const saved = await upload.mutate(body);
      form.reset();
      setParts([]);
      select(saved.id);
      imports.refresh();
    } catch {}
  }

  async function fetchBackup(event) {
    event.preventDefault();
    const form = event.currentTarget;
    try {
      const saved = await pull.mutate({ account: new FormData(form).get("account") });
      form.reset();
      select(saved.id);
      imports.refresh();
    } catch {}
  }

  async function apply(event) {
    event.preventDefault();
    const body = {};
    if (operation === "confirm") {
      body.plan_id = Number(planID) || 0;
      if (restoreMySQL) body.confirm_restore_mysql = true;
      if (restoreMail) body.confirm_restore_mail = true;
      if (restoreTLS) body.confirm_restore_tls = true;
      if (restoreCron) body.confirm_restore_cron = true;
      if (!restoreMySQL && !restoreMail && !restoreTLS && !restoreCron) body.confirm_web_only = true;
    }
    try {
      await change.mutate(body);
      detail.refresh();
      imports.refresh();
      setOperation(null);
      setPlanID("");
      setRestoreMySQL(false);
      setRestoreMail(false);
      setRestoreTLS(false); setRestoreCron(false);
    } catch {}
  }

  return <AppShell title="Import from cPanel" subtitle="Get a backup, review the plan, then import and switch DNS.">
    <div className="admin-stack">
      <ol className="admin-stack" aria-label="Import steps">
        <li>1. Get backup</li>
        <li>2. Review plan</li>
        <li>3. Import and switch DNS</li>
      </ol>
      <AdminSection title="1. Get backup">
        <form onSubmit={stage} className="admin-stack">
          <label htmlFor="cpanel-archive">Archive or split parts</label>
          <Input id="cpanel-archive" type="file" multiple required disabled={upload.loading}
            aria-describedby="cpanel-parts"
            onChange={(event) => setParts(Array.from(event.target.files).sort((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0))} />
          <div id="cpanel-parts">
            Sign in again before uploading if your session is older than ten minutes. Split parts are joined in filename order.
            {parts.length > 1 && <ol>{parts.map((part, index) => <li key={`${index}-${part.name}`}>{part.name}</li>)}</ol>}
          </div>
          {upload.error && <Alert tone="danger">{upload.error.message}</Alert>}
          <div><Button type="submit" loading={upload.loading}>Upload and plan</Button></div>
        </form>
      </AdminSection>
      <Disclosure summary="Advanced">
        <AdminSection title="Pull from cPanel over SSH">
          <form onSubmit={fetchBackup} className="admin-stack">
            <label htmlFor="cpanel-account">Account on the configured source</label>
            <Input id="cpanel-account" name="account" required maxLength={32} pattern="[a-z][a-z0-9]{0,31}" />
            {pull.error && <Alert tone="danger">{pull.error.message}</Alert>}
            <div><Button type="submit" loading={pull.loading}>Pull and plan</Button></div>
          </form>
        </AdminSection>
        <CPanelSources onImport={(id) => { select(id); imports.refresh(); }} />
      </Disclosure>
      <AdminSection title="2. Review plan">
        <Resource resource={imports}>{({ items }) => <Table columns={["Import", "Created", "Status", "Action"]}
          empty="No saved imports"
          rows={items.map((row) => [row.id, row.id, <RelativeTime value={row.created_at} />, <StatusPill status={row.job_status || row.status} />,
            <Button size="sm" variant="secondary" onClick={() => select(row.id)}>Review plan</Button>])} />}</Resource>
      </AdminSection>
      {selection && <AdminSection title="Import plan">
        <Resource resource={detail}>{(item) => <>
          <PlanInventory plan={item.plan} />
          <Inventory title="Restore follow-up" items={item.restore_report} />
          {item.job_id && <div className="admin-stack">
            <div><StatusPill status={item.job_status} /> {item.checkpoint} of {item.steps} steps complete</div>
            <div role="status">{item.job_detail}</div>
            <div><AdminLink href="/admin/jobs">Open background tasks</AdminLink></div>
          </div>}
          <div className="admin-actions">
            {item.status === "planned" && <Button disabled={Boolean(item.plan?.conflicts?.length)} onClick={() => { setRestoreMySQL(false); setRestoreMail(false); setRestoreTLS(false); setRestoreCron(false); setOperation("confirm"); }}>Import draft websites</Button>}
            {(item.status === "planned" || item.job_status === "pending") &&
              <Button variant="secondary" onClick={() => setOperation("cancel")}>Cancel import</Button>}
            {item.status === "queued" && item.job_status === "dead" &&
              <Button variant="secondary" onClick={() => setOperation("resume")}>Resume import</Button>}
          </div>
        </>}</Resource>
      </AdminSection>}
      {detail.data?.job_status === "succeeded" && <AdminSection title="3. Import and switch DNS"><CPanelCutover key={detail.data.id} item={detail.data} endpoint={endpoint} /></AdminSection>}
      {operation && <Dialog open title={{ confirm: "Import draft websites", cancel: "Cancel cPanel import", resume: "Resume cPanel import" }[operation]}
        onClose={() => { if (!change.loading) setOperation(null); }}>
        <form onSubmit={apply} className="admin-stack">
          {operation === "confirm" && <>
            <p>HostKit will create a tenant and copy the website files into draft sites. Review DNS before cutover. HostKit can issue TLS certificates through ACME after DNS points to it.</p>
            {Boolean(detail.data?.plan?.databases?.length || detail.data?.plan?.database_users?.length) &&
              <label><input type="checkbox" checked={restoreMySQL} onChange={(event) => setRestoreMySQL(event.target.checked)} /> Restore archived MySQL databases and users</label>}
            {Boolean(detail.data?.plan?.mailboxes?.length || detail.data?.plan?.forwarders?.length) &&
              <label><input type="checkbox" checked={restoreMail} onChange={(event) => setRestoreMail(event.target.checked)} /> Restore archived mailboxes, messages and forwarders</label>}
            {restoreMail && <p>Mail provisioning enables local delivery before public DNS cutover.</p>}
            {Boolean(detail.data?.plan?.certificates?.length) &&
              <label><input type="checkbox" checked={restoreTLS} onChange={(event) => setRestoreTLS(event.target.checked)} /> Use a compatible archived TLS certificate when the hostname is verified</label>}
            {detail.data?.plan?.cron && <label><input type="checkbox" checked={restoreCron} onChange={(event) => setRestoreCron(event.target.checked)} /> Import compatible crontab entries as disabled jobs</label>}
            <label htmlFor="cpanel-plan">HostKit service plan ID (optional)</label>
            <Input id="cpanel-plan" type="number" min="1" step="1" value={planID} onChange={(event) => setPlanID(event.target.value)} />
          </>}
          {operation === "cancel" && <p>Cancel a plan or pending job. If provisioning already started, its resources are kept for review.</p>}
          {operation === "resume" && <p>Resume from the first incomplete step.</p>}
          {change.error && <Alert tone="danger">{change.error.message}</Alert>}
          <div><Button type="submit" loading={change.loading}>Confirm</Button></div>
        </form>
      </Dialog>}
    </div>
  </AppShell>;
}

function PlanInventory({ plan }) {
  if (!plan) return null;
  return <div className="admin-stack">
    <p>{plan.tenant_suggestion} · {plan.version ? `Archive version ${plan.version}` : "Archive version unavailable"}
      {plan.quota_bytes > 0 && ` · Source quota ${formatBytes(plan.quota_bytes)}`}</p>
    {plan.conflicts?.length > 0 && <Alert tone="danger"><Inventory title="Conflicts" items={plan.conflicts} /></Alert>}
    <Inventory title="Warnings" items={plan.warnings} />
    <Inventory title="Unsupported and manual work" items={plan.unsupported} />
    <Table columns={["Domain", "Type", "Document root", "Runtime"]} empty="No websites found"
      rows={(plan.domains ?? []).map((domain) => [domain.name, domain.name, domain.kind, domain.docroot, `${domain.runtime} ${domain.runtime_version ?? ""}`])} />
    <Inventory title="MySQL databases" items={plan.databases} />
    <Inventory title="MySQL users" items={plan.database_users?.map((user) => [user, plan.database_user_schemes?.[user]].filter(Boolean).join(" · "))} />
    <Inventory title="Mailboxes" items={plan.mailboxes?.map((box) => [box.address, box.password_scheme, box.maildir && "Maildir"].filter(Boolean).join(" · "))} />
    <Inventory title="Forwarders" items={plan.forwarders?.map((rule) => `${rule.source} → ${rule.destination}`)} />
    <Inventory title="Suggested database names" items={mappings(plan.database_mapping)} />
    <Inventory title="Suggested database users" items={mappings(plan.database_user_mapping)} />
    <Inventory title="Suggested mailbox addresses" items={mappings(plan.mailbox_mapping)} />
    {plan.cron && <p>The backup contains a crontab for operator review.</p>}
    <Inventory title="Certificate and key locations" items={plan.certificates} />
    {plan.zones?.map((zone) => <details key={zone.name}>
      <summary>DNS records for {zone.name}</summary>
      {zone.manual_records?.length > 0 && <Table columns={["Name", "Type", "TTL", "Priority", "Value"]}
        rows={zone.manual_records.map((record, index) => [index, record.name, record.type, record.ttl ?? 0, record.type === "MX" ? record.priority ?? 0 : "", record.content])} />}
      <Inventory title="Original zone records" items={zone.records} />
    </details>)}
  </div>;
}

function Inventory({ title, items }) {
  if (!items?.length) return null;
  return <div><h3>{title}</h3><ul>{items.map((item, index) => <li key={index}>{item}</li>)}</ul></div>;
}

function mappings(values) {
  return Object.entries(values ?? {}).map(([source, target]) => `${source} → ${target}`);
}
