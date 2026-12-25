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
import { Tabs } from "../../../components/ui/tabs";
import { Disclosure } from "../../../components/ui/data";
import { MigrationsPanel } from "../migrations/page";
import { useApi, useMutation } from "../../../hooks/use-api";
import { agentHealth, filterInventory, paginate, validateAgent } from "../../../lib/admin-data.mjs";
import { formatGB } from "../../../lib/format.mjs";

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
  const [open, setOpen] = useState(false);
  const [status, setStatus] = useState("");
  const [sort, setSort] = useState("name");
  const [page, setPage] = useState(1);
  return <AppShell title="Servers" subtitle="Manage hosting servers, capacity, and moves between servers."
    actions={<Button onClick={() => setOpen(true)}>Register server</Button>}>
    <Tabs label="Servers" tabs={[
      { label: "Servers", content: <div className="admin-stack">
        <AdminSection title="Registered servers">
          <Resource resource={agents}>{({ agents: items }) => {
            const rows = items ?? [];
            const visible = paginate(filterInventory(rows, { status, sort, dateField: "last_seen_at" }), page, 10);
            return <>
              <div className="admin-filters">
                <FilterSelect label="Status" empty="All statuses" value={status} onChange={(value) => { setStatus(value); setPage(1); }} options={[...new Set(rows.map((agent) => agent.state || agent.status))]} />
                <FilterSelect label="Sort by" value={sort} onChange={(value) => { setSort(value); setPage(1); }} options={[["name", "Name"], ["seen", "Last seen"]]} />
              </div>
              <Table columns={["Server", "State", "Health", "Capacity", "Actions"]} empty={rows.length ? "No matching servers" : "No servers registered. Customers use the default local server."}
                rows={visible.rows.map((agent) => [
                  agent.id,
                  <div className="admin-stack"><strong>{agent.name}</strong>
                    <Disclosure summary="Details">
                      <code>{agent.url}</code><CopyButton value={agent.url} label="Copy server URL" />
                      <span>{agent.region || "default"} · {agent.arch || "architecture unknown"} · {agent.host_mode || "mode unknown"}</span>
                      <span>{[agent.public_ipv4, agent.public_ipv6].filter(Boolean).join(" · ") || "No public IPs recorded"}</span>
                      <span>{agent.ingress_endpoint || "No ingress endpoint"} · backup {agent.backup_target_configured ? "configured" : "not configured"}</span>
                      <span>{agent.agent_build || "build unknown"} · protocol {agent.protocol_version || "1"}</span>
                      <span>Key {agent.signing_key_id || "default"}</span>
                      {agent.key_rotation_pending ? <StatusPill status="rotation pending" /> : <span>No staged key</span>}
                      {agent.last_seen_at ? <RelativeTime value={agent.last_seen_at} /> : "Never seen"}
                    </Disclosure></div>,
                  <StatusPill status={agent.state || agent.status} />,
                  agentHealth(agent) === "unknown" ? <StatusPill status="unknown" /> : <HealthPill value={agentHealth(agent)} />,
                  <div className="admin-stack">
                    <span>CPU {agent.reserved_cpu_millicores || 0} / {agent.capacity_cpu_millicores || "—"}</span>
                    <span>Memory {formatGB(agent.reserved_ram_mb)} / {formatGB(agent.capacity_ram_mb)}</span>
                    <span>Disk {formatGB(agent.reserved_disk_mb)} / {formatGB(agent.capacity_disk_mb)}</span>
                    <span>Customers {agent.reserved_tenants || 0} / {agent.capacity_max_tenants || "—"}</span>
                  </div>,
                  <NodeActions agent={agent} refresh={agents.refresh} />,
                ])} />
              <Pagination {...visible} onPage={setPage} />
            </>;
          }}</Resource>
        </AdminSection>
        {open && <Register close={() => setOpen(false)} refresh={agents.refresh} />}
      </div> },
      { label: "Move to another server", content: <MigrationsPanel /> },
    ]} />
  </AppShell>;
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
  return <Dialog open className="admin-dialog" title="Register server" onClose={() => !operation.busy && close()}>
    <form noValidate onSubmit={save}>
      <Field label="Name" required error={errors.name}><Input data-initial-focus value={fields.name} onChange={(event) => update("name", event.target.value)} /></Field>
      <Field label="Server URL" required error={errors.url}><Input type="url" value={fields.url} onChange={(event) => update("url", event.target.value)} /></Field>
      <Field label="Server token" required error={errors.token}><PasswordInput autoComplete="off" value={fields.token} onChange={(event) => update("token", event.target.value)} /></Field>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <div className="ui-actions"><Button variant="secondary" onClick={close} disabled={operation.busy}>Cancel</Button><Button type="submit" loading={operation.busy}>Register server</Button></div>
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
  const topology = useMutation(`${path}/${agent.id}/topology`);
  const [stageOpen, setStageOpen] = useState(false);
  const [topologyOpen, setTopologyOpen] = useState(false);
  const [token, setToken] = useState("");
  const [keyID, setKeyID] = useState("");
  const [fields, setFields] = useState({
    public_ipv4: agent.public_ipv4 || "", public_ipv6: agent.public_ipv6 || "",
    ingress_endpoint: agent.ingress_endpoint || "", backup_kind: agent.backup_target?.kind || "",
    backup_bucket: agent.backup_target?.bucket || "", backup_prefix: agent.backup_target?.prefix || "",
    backup_endpoint: agent.backup_target?.endpoint || "", backup_path: agent.backup_target?.path || "",
    access_key: "", secret_key: "",
  });
  async function setState(state) {
    operation.run(async () => { await stateMutation.mutate({ state }); refresh(); return `Node marked ${state}.`; });
  }
  return <div className="admin-stack">
    <div className="ui-actions">
      <Button size="sm" variant="secondary" onClick={() => setState("enabled")}>Enable</Button>
      <Button size="sm" variant="secondary" onClick={() => setState("draining")}>Drain</Button>
      <Disclosure summary="⋯">
        <div className="ui-actions">
          <Button size="sm" variant="secondary" onClick={() => setState("quarantined")}>Quarantine</Button>
          <Button size="sm" variant="secondary" onClick={() => setTopologyOpen(true)}>Topology</Button>
          <Button size="sm" variant="secondary" onClick={() => setStageOpen(true)}>Stage key</Button>
          <Button size="sm" variant="secondary" onClick={() => operation.run(async () => { await rotate.mutate({ action: "promote" }); refresh(); return "Staged key promoted."; })}>Promote</Button>
          <Button size="sm" variant="secondary" onClick={() => operation.run(async () => { await rotate.mutate({ action: "retire" }); refresh(); return "Previous key retired."; })}>Retire</Button>
          <Button size="sm" variant="danger" loading={remove.loading} onClick={async () => {
            if (!(await confirm({ title: `Remove ${agent.name}?`, confirmLabel: "Remove server", danger: true,
              body: "HostKit will remove this server from the registry. Check customer assignments before you continue so operations can reach their services." }))) return;
            operation.run(async () => { await remove.mutate(); refresh(); return "Server removed."; });
          }}>Remove</Button>
        </div>
      </Disclosure>
    </div>
    {topologyOpen && <Dialog open className="admin-dialog" title={`Topology for ${agent.name}`} onClose={() => setTopologyOpen(false)}>
      <form onSubmit={(event) => {
        event.preventDefault();
        operation.run(async () => {
          await topology.mutate({
            public_ipv4: fields.public_ipv4, public_ipv6: fields.public_ipv6, ingress_endpoint: fields.ingress_endpoint,
            backup_target: {
              kind: fields.backup_kind, bucket: fields.backup_bucket, prefix: fields.backup_prefix,
              endpoint: fields.backup_endpoint, path: fields.backup_path, access_key: fields.access_key, secret_key: fields.secret_key,
            },
          });
          setTopologyOpen(false); refresh();
          return "Node topology saved.";
        });
      }}>
        <Field label="Public IPv4"><Input value={fields.public_ipv4} onChange={(event) => setFields({ ...fields, public_ipv4: event.target.value })} /></Field>
        <Field label="Public IPv6"><Input value={fields.public_ipv6} onChange={(event) => setFields({ ...fields, public_ipv6: event.target.value })} /></Field>
        <Field label="Ingress endpoint"><Input value={fields.ingress_endpoint} onChange={(event) => setFields({ ...fields, ingress_endpoint: event.target.value })} /></Field>
        <Field label="Backup target kind"><Select value={fields.backup_kind} onChange={(event) => setFields({ ...fields, backup_kind: event.target.value })}>
          <option value="">Not configured</option><option value="local">Local path</option><option value="s3">S3-compatible</option>
        </Select></Field>
        {fields.backup_kind === "s3" && <>
          <Field label="Bucket"><Input value={fields.backup_bucket} onChange={(event) => setFields({ ...fields, backup_bucket: event.target.value })} /></Field>
          <Field label="Prefix"><Input value={fields.backup_prefix} onChange={(event) => setFields({ ...fields, backup_prefix: event.target.value })} /></Field>
          <Field label="Endpoint"><Input value={fields.backup_endpoint} onChange={(event) => setFields({ ...fields, backup_endpoint: event.target.value })} /></Field>
          <Field label="Access key"><PasswordInput autoComplete="off" value={fields.access_key} onChange={(event) => setFields({ ...fields, access_key: event.target.value })} /></Field>
          <Field label="Secret key"><PasswordInput autoComplete="off" value={fields.secret_key} onChange={(event) => setFields({ ...fields, secret_key: event.target.value })} /></Field>
        </>}
        {fields.backup_kind === "local" && <Field label="Local path"><Input value={fields.backup_path} onChange={(event) => setFields({ ...fields, backup_path: event.target.value })} /></Field>}
        <p>Backup secrets stay write-only. The panel only reports whether credentials are configured.</p>
        <div className="ui-actions"><Button variant="secondary" onClick={() => setTopologyOpen(false)}>Cancel</Button><Button type="submit">Save topology</Button></div>
      </form>
    </Dialog>}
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
