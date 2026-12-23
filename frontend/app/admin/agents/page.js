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

function usageBar(reserved, capacity) {
  const used = Number(reserved) || 0;
  const total = Number(capacity) || 0;
  const pct = total > 0 ? Math.min(100, Math.round((used / total) * 100)) : 0;
  return <div className="admin-stack"><span>{used}{total ? ` / ${total}` : ""}</span>
    <div style={{ background: "var(--border, #ddd)", height: 6, borderRadius: 99 }}>
      <div style={{ width: `${pct}%`, height: 6, borderRadius: 99, background: "var(--accent, #2563eb)" }} />
    </div></div>;
}

export default function AgentsPage() {
  const agents = useApi(path, { interval: 10000 });
  const tenants = useApi("/api/admin/tenants");
  const [open, setOpen] = useState(false);
  const [status, setStatus] = useState("");
  const [sort, setSort] = useState("name");
  const [page, setPage] = useState(1);
  return <AppShell title="Agents" subtitle="Manage hosting nodes, capacity, draining, and signing-key rotation."
    actions={<Button onClick={() => setOpen(true)}>Register agent</Button>}>
    <div className="admin-stack">
      <AdminSection title="Registered nodes" actions={<Button variant="secondary" loading={agents.refreshing} onClick={agents.refresh}>Refresh</Button>}>
        <Resource resource={agents}>{({ agents: items }) => {
          const rows = items ?? [];
          const visible = paginate(filterInventory(rows, { status, sort, dateField: "last_seen_at" }), page, 10);
          return <>
            <div className="admin-filters">
              <FilterSelect label="Status" empty="All statuses" value={status} onChange={(value) => { setStatus(value); setPage(1); }} options={[...new Set(rows.map((agent) => agent.state || agent.status))]} />
              <FilterSelect label="Sort by" value={sort} onChange={(value) => { setSort(value); setPage(1); }} options={[["name", "Name"], ["seen", "Last seen"]]} />
            </div>
            <Table columns={["Node", "State", "Health", "Capacity", "Trust", "Actions"]} empty={rows.length ? "No matching agents" : "No agents registered. Tenants use the default local agent."}
              rows={visible.rows.map((agent) => [
                agent.id,
                <div className="admin-stack"><strong>{agent.name}</strong><code>{agent.url}</code><CopyButton value={agent.url} label="Copy agent URL" />
                  <span>{agent.region || "default"} · {agent.arch || "arch unknown"} · {agent.host_mode || "mode unknown"}</span>
                  <span>{[agent.public_ipv4, agent.public_ipv6].filter(Boolean).join(" · ") || "No public IPs recorded"}</span>
                  <span>{agent.agent_build || "build unknown"} · protocol {agent.protocol_version || "1"}</span></div>,
                <StatusPill status={agent.state || agent.status} />,
                agentHealth(agent) === "unknown" ? <StatusPill status="unknown" /> : <HealthPill value={agentHealth(agent)} />,
                <div className="admin-stack">
                  {usageBar(agent.reserved_cpu_millicores, agent.capacity_cpu_millicores)}
                  {usageBar(agent.reserved_ram_mb, agent.capacity_ram_mb)}
                  {usageBar(agent.reserved_disk_mb, agent.capacity_disk_mb)}
                  {usageBar(agent.reserved_tenants, agent.capacity_max_tenants)}
                </div>,
                <div className="admin-stack"><span>Key {agent.signing_key_id || "default"}</span>
                  {agent.key_rotation_pending ? <StatusPill status="rotation pending" /> : <span>No staged key</span>}
                  {agent.last_seen_at ? <RelativeTime value={agent.last_seen_at} /> : "Never seen"}</div>,
                <NodeActions agent={agent} refresh={agentsRefresh} />,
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
        <option value="">Default agent</option>{agents.filter((item) => (item.state || "enabled") === "enabled").map((item) => <option key={item.id} value={item.id}>{item.name}</option>)}
      </Select></Field>
    </div>
    {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
    <div><Button type="submit" loading={operation.busy}>Assign agent</Button></div>
  </form>;
}

function NodeActions({ agent, refresh }) {
  const stateMutation = useMutation(`${path}/${agent.id}/state`);
  const rotate = useMutation(`${path}/${agent.id}/rotate-key`);
  const remove = useMutation(`${path}/${agent.id}`, { method: "DELETE" });
  const operation = useOperation();
  const confirm = useConfirm();
  const [stageOpen, setStageOpen] = useState(false);
  const [token, setToken] = useState("");
  const [keyID, setKeyID] = useState("");
  async function setState(state) {
    operation.run(async () => { await stateMutation.mutate({ state }); refresh(); return `Node marked ${state}.`; });
  }
  return <div className="admin-stack">
    <div className="ui-actions">
      <Button size="sm" variant="secondary" onClick={() => setState("enabled")}>Enable</Button>
      <Button size="sm" variant="secondary" onClick={() => setState("draining")}>Drain</Button>
      <Button size="sm" variant="secondary" onClick={() => setState("quarantined")}>Quarantine</Button>
    </div>
    <div className="ui-actions">
      <Button size="sm" variant="secondary" onClick={() => setStageOpen(true)}>Stage key</Button>
      <Button size="sm" variant="secondary" onClick={() => operation.run(async () => { await rotate.mutate({ action: "promote" }); refresh(); return "Staged key promoted."; })}>Promote</Button>
      <Button size="sm" variant="secondary" onClick={() => operation.run(async () => { await rotate.mutate({ action: "retire" }); refresh(); return "Previous key retired."; })}>Retire</Button>
    </div>
    <Button size="sm" variant="danger" loading={remove.loading} onClick={async () => {
      if (!(await confirm({ title: `Remove ${agent.name}?`, confirmLabel: "Remove agent", danger: true,
        body: "HostKit will remove this agent from the registry. Check tenant assignments before you continue so operations can reach their services." }))) return;
      operation.run(async () => { await remove.mutate(); refresh(); return "Agent removed."; });
    }}>Remove</Button>
    {stageOpen && <Dialog open className="admin-dialog" title={`Stage a key for ${agent.name}`} onClose={() => setStageOpen(false)}>
      <form onSubmit={(event) => {
        event.preventDefault();
        operation.run(async () => {
          await rotate.mutate({ action: "stage", token, key_id: keyID });
          setToken(""); setKeyID(""); setStageOpen(false); refresh();
          return "Key staged. The current key remains valid until you promote.";
        });
      }}>
        <Field label="New key ID" required><Input value={keyID} onChange={(event) => setKeyID(event.target.value)} /></Field>
        <Field label="New agent token" required><PasswordInput autoComplete="off" value={token} onChange={(event) => setToken(event.target.value)} /></Field>
        <div className="ui-actions"><Button variant="secondary" onClick={() => setStageOpen(false)}>Cancel</Button><Button type="submit">Stage key</Button></div>
      </form>
    </Dialog>}
  </div>;
}
