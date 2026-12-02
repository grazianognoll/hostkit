"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table, TenantSelect, useOperation } from "../../../components/admin-operations";
import { FilterSelect, HealthPill, Pagination, RelativeTime } from "../../../components/admin-fields";
import { Button } from "../../../components/ui/button";
import { Dialog, useConfirm } from "../../../components/ui/dialog";
import { Alert, StatusPill } from "../../../components/ui/feedback";
import { Field, Select } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { CopyButton, PasswordInput } from "../../../components/ui/password-input";
import { useApi, useMutation } from "../../../hooks/use-api";
import { agentHealth, filterInventory, paginate, validateAgent } from "../../../lib/admin-data.mjs";

const path = "/api/admin/agents";
const initial = { name: "", url: "", token: "" };

export default function AgentsPage() {
  const agents = useApi(path, { interval: 10000 });
  const tenants = useApi("/api/admin/tenants");
  const [open, setOpen] = useState(false);
  const [status, setStatus] = useState("");
  const [sort, setSort] = useState("name");
  const [page, setPage] = useState(1);
  return <AppShell title="Agents" subtitle="Manage the hosting servers that run tenant operations."
    actions={<Button onClick={() => setOpen(true)}>Register agent</Button>}>
    <div className="admin-stack">
      <AdminSection title="Registered agents" actions={<Button variant="secondary" loading={agents.refreshing} onClick={agents.refresh}>Refresh</Button>}>
        <Resource resource={agents}>{({ agents: items }) => {
          const rows = items ?? [];
          const visible = paginate(filterInventory(rows, { status, sort, dateField: "last_seen_at" }), page, 10);
          return <>
            <div className="admin-filters">
              <FilterSelect label="Status" empty="All statuses" value={status} onChange={(value) => { setStatus(value); setPage(1); }} options={[...new Set(rows.map((agent) => agent.status))]} />
              <FilterSelect label="Sort by" value={sort} onChange={(value) => { setSort(value); setPage(1); }} options={[["name", "Name"], ["seen", "Last seen"]]} />
            </div>
            <Table columns={["Name", "URL", "Status", "Health", "Last seen", "Actions"]} empty={rows.length ? "No matching agents" : "No agents registered. Tenants use the default agent."}
              rows={visible.rows.map((agent) => [
                agent.id, agent.name, <div className="admin-stack"><code>{agent.url}</code><CopyButton value={agent.url} label="Copy agent URL" /></div>,
                <StatusPill status={agent.status} />, agentHealth(agent) === "unknown" ? <StatusPill status="unknown" /> : <HealthPill value={agentHealth(agent)} />, agent.last_seen_at ? <RelativeTime value={agent.last_seen_at} /> : "Never",
                <RemoveAgent agent={agent} refresh={agentsRefresh} />,
              ])} />
            <Pagination {...visible} onPage={setPage} />
          </>;
        }}</Resource>
      </AdminSection>
      <AdminSection title="Assign a tenant">
        <Resource resource={tenants}>{({ tenants: rows }) => <Resource resource={agents}>{({ agents: available }) =>
          <Assignment tenants={rows ?? []} agents={available ?? []} refresh={tenants.refresh} />
        }</Resource>}</Resource>
      </AdminSection>
      {open && <Register close={() => setOpen(false)} refresh={agents.refresh} />}
    </div>
  </AppShell>;

  function agentsRefresh() { agents.refresh(); tenants.refresh(); }
}

function Register({ close, refresh }) {
  const mutation = useMutation(path);
  const operation = useOperation();
  const [fields, setFields] = useState(initial);
  const [checked, setChecked] = useState(false);
  const errors = checked ? validateAgent(fields) : {};
  function update(key, value) { setFields((current) => ({ ...current, [key]: value })); }
  function save(event) {
    event.preventDefault();
    setChecked(true);
    if (Object.values(validateAgent(fields)).some(Boolean)) return;
    operation.run(async () => {
      await mutation.mutate(fields);
      refresh(); close();
      return "Agent registered.";
    });
  }
  return <Dialog open className="admin-dialog" title="Register agent" onClose={() => !operation.busy && close()}>
    <form noValidate onSubmit={save}>
      <Field label="Name" required error={errors.name}><Input data-initial-focus value={fields.name} onChange={(event) => update("name", event.target.value)} /></Field>
      <Field label="Agent URL" required error={errors.url}><Input type="url" value={fields.url} onChange={(event) => update("url", event.target.value)} /></Field>
      <Field label="Agent token" required error={errors.token}><PasswordInput autoComplete="off" value={fields.token} onChange={(event) => update("token", event.target.value)} /></Field>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <div className="ui-actions"><Button variant="secondary" onClick={close} disabled={operation.busy}>Cancel</Button><Button type="submit" loading={operation.busy}>Register agent</Button></div>
    </form>
  </Dialog>;
}

function Assignment({ tenants, agents, refresh }) {
  const mutation = useMutation("/api/admin/tenants/assign-agent");
  const operation = useOperation();
  const confirm = useConfirm();
  const [tenant, setTenant] = useState("");
  const [agent, setAgent] = useState("");
  async function submit(event) {
    event.preventDefault();
    if (!(await confirm({ title: "Change the hosting agent?", confirmLabel: "Assign agent",
      body: "Future operations for this tenant will go to the selected agent. Make sure the tenant’s services and files are available there." }))) return;
    operation.run(async () => {
      await mutation.mutate({ tenant_id: Number(tenant), agent_id: agent ? Number(agent) : null });
      refresh();
      return "Tenant assigned to agent.";
    });
  }
  return <form onSubmit={submit}>
    <div className="admin-filters">
      <TenantSelect required tenants={tenants} value={tenant} onChange={(id) => {
        setTenant(id);
        const row = tenants.find((row) => String(row.ID ?? row.id) === id);
        setAgent(String(row?.AgentID ?? row?.agent_id ?? ""));
      }} />
      <Field label="Hosting agent"><Select value={agent} onChange={(event) => setAgent(event.target.value)}>
        <option value="">Default agent</option>{agents.map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}
      </Select></Field>
    </div>
    {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
    <div><Button type="submit" loading={operation.busy}>Assign agent</Button></div>
  </form>;
}

function RemoveAgent({ agent, refresh }) {
  const mutation = useMutation(`${path}/${agent.id}`, { method: "DELETE" });
  const operation = useOperation();
  const confirm = useConfirm();
  return <Button size="sm" variant="danger" loading={operation.busy} onClick={async () => {
    if (!(await confirm({ title: `Remove ${agent.name}?`, confirmLabel: "Remove agent", danger: true,
      body: "HostKit will remove this agent from the registry. Check tenant assignments before you continue so operations can reach their services." }))) return;
    operation.run(async () => { await mutation.mutate(); refresh(); return "Agent removed."; });
  }}>Remove</Button>;
}
