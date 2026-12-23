"use client";

import Link from "next/link";
import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table } from "../../../components/admin-operations";
import { FilterSelect } from "../../../components/admin-fields";
import { Button } from "../../../components/ui/button";
import { Dialog } from "../../../components/ui/dialog";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { PasswordInput } from "../../../components/ui/password-input";
import { Alert, StatusPill, useToast } from "../../../components/ui/feedback";
import { useApi, useMutation } from "../../../hooks/use-api";
import { generatePassword } from "../../../lib/password.mjs";
import { filterTenants, tenantIdentity, validateTenant } from "../../../lib/admin-data.mjs";

const path = "/api/admin/tenants";

export default function TenantsPage() {
  const resource = useApi(path, { interval: 5000 });
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const [status, setStatus] = useState("");
  const [sort, setSort] = useState("ascending");
  const [jobId, setJobId] = useState(null);
  const create = <Button onClick={() => setOpen(true)}>Create tenant</Button>;
  return <AppShell title="Tenants" subtitle="Manage customer accounts and hosting services." actions={create}>
    <div className="admin-stack">
      {jobId && <Provisioning id={jobId} />}
      <AdminSection title="Tenant directory" actions={<Button variant="secondary" onClick={resource.refresh} loading={resource.refreshing}>Refresh</Button>}>
        <Resource resource={resource}>{({ tenants = [] }) => <>
          <div className="admin-filters">
            <Field label="Search tenants"><Input type="search" value={search} onChange={(event) => setSearch(event.target.value)} /></Field>
            <FilterSelect label="Status" value={status} onChange={setStatus} empty="All statuses"
              options={[...new Set(tenants.map((tenant) => tenantIdentity(tenant).status))]} />
            <FilterSelect label="Sort by" value={sort} onChange={setSort}
              options={[["ascending", "Name (A–Z)"], ["descending", "Name (Z–A)"], ["newest", "Newest first"]]} />
          </div>
          <Table columns={["Tenant", "ID", "System account", "Status"]}
            empty={tenants.length ? "No matching tenants" : "No tenants yet"}
            rows={filterTenants(tenants, { search, status, sort }).map(({ id, name, account, status }) =>
              [id, <Link href={`/admin/tenants/${id}`}>{name}</Link>, id, <code>{account}</code>, <StatusPill status={status} />])} />
        </>}</Resource>
      </AdminSection>
      {open && <CreateTenant onClose={() => setOpen(false)} onCreated={(id) => { setJobId(id); resource.refresh(); }} />}
    </div>
  </AppShell>;
}

function Provisioning({ id }) {
  const resource = useApi(`/api/admin/jobs/${id}`, { interval: 5000 });
  return <Resource resource={resource}>{(job) => <Alert>
    <Link href={`/admin/jobs?job=${id}#job-${id}`}>Tenant setup job #{id}</Link> <StatusPill status={job.Status ?? job.status} />
  </Alert>}</Resource>;
}

function CreateTenant({ onClose, onCreated }) {
  const mutation = useMutation(path);
  const toast = useToast();
  const [name, setName] = useState("");
  const [password, setPassword] = useState(generatePassword);
  const [address, setAddress] = useState("");
  const [emailSetup, setEmailSetup] = useState(false);
  const [nodeId, setNodeId] = useState("");
  const nodes = useApi("/api/admin/agents");
  const [checked, setChecked] = useState(false);
  const errors = checked ? validateTenant(name, password) : {};
  async function submit(event) {
    event.preventDefault();
    setChecked(true);
    const problems = validateTenant(name, password);
    if (problems.name || (emailSetup ? !address : problems.password)) return;
    try {
      const result = await mutation.mutate({ client_name: name, password: emailSetup ? "" : password, ...(address && { notification_email: address }), ...(nodeId && { node_id: Number(nodeId) }) });
      onCreated(result.job_id);
      toast("Tenant setup queued.");
    } catch { /* The form displays the mutation error. */ }
  }
  return <Dialog open className="admin-dialog" title={mutation.data && !emailSetup ? "Save the tenant password" : "Create tenant"} onClose={() => !mutation.loading && onClose()}>
    {mutation.data ? <div className="admin-stack">
      {emailSetup ? <Alert>The password setup email is queued. Check notification deliveries for its status.</Alert> : <>
        <Alert>Copy the initial password before closing. It is shown only here after creation.</Alert>
        <Field label="Initial password"><PasswordInput value={password.trim()} readOnly autoComplete="off" copy /></Field>
      </>}
      <Button onClick={onClose}>Done</Button>
    </div> : <form noValidate onSubmit={submit}>
      <Field label="Tenant name" error={errors.name} required><Input data-initial-focus value={name} onChange={(event) => setName(event.target.value)} /></Field>
      <Field label="Notification email" required={emailSetup} hint="Use a verified address. This address can receive password reset links."
        error={checked && (emailSetup && !address ? "Enter a notification email." : undefined)}>
        <Input type="email" maxLength={254} value={address} onChange={(event) => setAddress(event.target.value)} />
      </Field>
      <p><label><input type="checkbox" checked={emailSetup} onChange={(event) => setEmailSetup(event.target.checked)} /> Email a password setup link</label></p>
      <Field label="Hosting node" hint="Leave blank to place by remaining capacity, or use the local agent when no nodes are registered.">
        <select value={nodeId} onChange={(event) => setNodeId(event.target.value)}>
          <option value="">Automatic placement</option>
          {(nodes.data?.agents ?? []).filter((agent) => (agent.state || "enabled") === "enabled").map((agent) =>
            <option key={agent.id} value={agent.id}>{agent.name}</option>)}
        </select>
      </Field>
      {!emailSetup && <Field label="Initial password" hint="Use at least 12 characters with upper, lower, and a number, or generate a password." error={errors.password} required>
        <PasswordInput value={password} onChange={(event) => setPassword(event.target.value)} onGenerate={setPassword} copy strength autoComplete="new-password" />
      </Field>}
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <div className="ui-actions"><Button variant="secondary" onClick={onClose} disabled={mutation.loading}>Cancel</Button><Button type="submit" loading={mutation.loading}>Create tenant</Button></div>
    </form>}
  </Dialog>;
}
