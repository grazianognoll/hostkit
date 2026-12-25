"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table, TenantSelect } from "../../../components/admin-operations";
import { Button } from "../../../components/ui/button";
import { Dialog } from "../../../components/ui/dialog";
import { Alert, StatusPill } from "../../../components/ui/feedback";
import { Field, Select } from "../../../components/ui/field";
import { useApi, useMutation } from "../../../hooks/use-api";

export function MigrationsPanel() {
  const migrations = useApi("/api/admin/migrations", { interval: 5000 });
  const tenants = useApi("/api/admin/tenants");
  const agents = useApi("/api/admin/agents");
  const [open, setOpen] = useState(false);
  return <div className="admin-stack">
    <AdminSection title="Moves to another server" actions={<Button onClick={() => setOpen(true)}>Move customer</Button>}>
      <Resource resource={migrations}>{({ migrations: rows = [] }) =>
        <Table columns={["Move", "Customer", "Servers", "Status", "Actions"]} empty="No server moves recorded."
          rows={rows.map((item) => [
            item.id,
            `#${item.id}`,
            `Customer ${item.tenant_id}`,
            `${item.source_node_id ?? "local"} → ${item.target_node_id}`,
            <div className="admin-stack"><StatusPill status={item.status} />{item.error ? <span>{item.error}</span> : null}</div>,
            <MigrationActions migration={item} refresh={migrations.refresh} />,
          ])} />
      }</Resource>
    </AdminSection>
    {open && <MigrateTenant tenants={tenants.data?.tenants ?? []} agents={agents.data?.agents ?? []} close={() => setOpen(false)} refresh={migrations.refresh} />}
  </div>;
}

export default function MigrationsPage() {
  return <AppShell title="Move to another server" subtitle="Stage a customer, verify the destination, then switch over or roll back.">
    <MigrationsPanel />
  </AppShell>;
}

function MigrationActions({ migration, refresh }) {
  const advance = useMutation(`/api/admin/migrations/${migration.id}/advance`);
  const rollback = useMutation(`/api/admin/migrations/${migration.id}/rollback`);
  const cancel = useMutation(`/api/admin/migrations/${migration.id}/cancel`);
  const terminal = ["completed", "rolled_back", "failed", "canceled"].includes(migration.status);
  if (terminal) return <span>—</span>;
  return <div className="ui-actions">
    <Button size="sm" variant="secondary" loading={advance.loading} onClick={async () => {
      await advance.mutate({ cutover: migration.status === "verifying" });
      refresh();
    }}>{migration.status === "verifying" ? "Switch over" : "Advance"}</Button>
    <Button size="sm" variant="secondary" loading={rollback.loading} onClick={async () => { await rollback.mutate({}); refresh(); }}>Rollback</Button>
    <Button size="sm" variant="danger" loading={cancel.loading} onClick={async () => { await cancel.mutate({}); refresh(); }}>Cancel</Button>
  </div>;
}

export function MigrateTenant({ tenants, agents, close, refresh, tenantId = "" }) {
  const [tenant, setTenant] = useState(String(tenantId || ""));
  const [node, setNode] = useState("");
  const mutation = useMutation(tenant ? `/api/admin/tenants/${tenant}/migrations` : "/api/admin/migrations");
  return <Dialog open className="admin-dialog" title="Move to another server" onClose={close}>
    <form onSubmit={async (event) => {
      event.preventDefault();
      await mutation.mutate({ target_node_id: Number(node), start: true });
      refresh?.();
      close();
    }}>
      <TenantSelect required tenants={tenants} value={tenant} onChange={setTenant} />
      <Field label="Target server" required>
        <Select value={node} onChange={(event) => setNode(event.target.value)}>
          <option value="">Select a node</option>
          {agents.filter((item) => (item.state || "enabled") === "enabled").map((item) =>
            <option key={item.id} value={item.id}>{item.name}</option>)}
        </Select>
      </Field>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <div className="ui-actions"><Button variant="secondary" onClick={close}>Cancel</Button><Button type="submit" loading={mutation.loading}>Start migration</Button></div>
    </form>
  </Dialog>;
}
