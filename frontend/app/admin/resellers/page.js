"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table } from "../../../components/admin-operations";
import { Button } from "../../../components/ui/button";
import { Dialog } from "../../../components/ui/dialog";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { PasswordInput } from "../../../components/ui/password-input";
import { Alert, StatusPill, useToast } from "../../../components/ui/feedback";
import { useApi, useMutation } from "../../../hooks/use-api";
import { generatePassword } from "../../../lib/password.mjs";

const path = "/api/admin/resellers";

export default function ResellersPage() {
  const resource = useApi(path);
  const [creating, setCreating] = useState(false);
  const [selected, setSelected] = useState(null);
  return <AppShell title="Resellers" subtitle="Sell capacity to reseller accounts and review their allocations."
    actions={<Button onClick={() => setCreating(true)}>Create reseller</Button>}>
    <div className="admin-stack">
      <AdminSection title="Reseller directory" actions={<Button variant="secondary" onClick={resource.refresh} loading={resource.refreshing}>Refresh</Button>}>
        <Resource resource={resource}>{({ resellers = [] }) =>
          <Table columns={["Reseller", "Status", "Customers", "Tenants", "Disk", "RAM", "Actions"]}
            empty="No resellers yet"
            rows={resellers.filter((row) => row.id !== "operator").map((row) => [row.id, row.display_name, <StatusPill status={row.status} />,
              row.customer_count ?? row.usage?.customer_count ?? 0,
              `${row.usage?.tenants ?? 0} / ${limitLabel(row.max_tenants)}`,
              `${row.usage?.disk_mb ?? 0} / ${limitLabel(row.max_disk_mb)} MiB`,
              `${row.usage?.ram_mb ?? 0} / ${limitLabel(row.max_ram_mb)} MiB`,
              <Button size="sm" variant="secondary" onClick={() => setSelected(row)}>Manage</Button>])} />
        }</Resource>
      </AdminSection>
      {creating && <ResellerEditor onClose={() => setCreating(false)} onSaved={() => { setCreating(false); resource.refresh(); }} />}
      {selected && <ResellerManager reseller={selected} onClose={() => setSelected(null)} onSaved={resource.refresh} />}
    </div>
  </AppShell>;
}

function limitLabel(value) {
  return value > 0 ? value : "Unlimited";
}

function ResellerEditor({ reseller, onClose, onSaved }) {
  const mutation = useMutation(reseller ? `${path}/${reseller.id}` : path);
  const toast = useToast();
  const [displayName, setDisplayName] = useState(reseller?.display_name ?? "");
  const [slug, setSlug] = useState(reseller?.slug ?? "");
  const [maxTenants, setMaxTenants] = useState(String(reseller?.max_tenants ?? 10));
  const [maxDisk, setMaxDisk] = useState(String(reseller?.max_disk_mb ?? 102400));
  const [maxRam, setMaxRam] = useState(String(reseller?.max_ram_mb ?? 16384));
  async function submit(event) {
    event.preventDefault();
    try {
      await mutation.mutate({
        display_name: displayName, slug, max_tenants: Number(maxTenants), max_disk_mb: Number(maxDisk), max_ram_mb: Number(maxRam),
        allowed_features: ["mysql", "mailcow", "wordpress"],
      }, reseller ? { method: "PATCH" } : undefined);
      toast(reseller ? "Reseller updated." : "Reseller created.");
      onSaved();
    } catch { /* The form displays the mutation error. */ }
  }
  return <Dialog open title={reseller ? "Edit reseller" : "Create reseller"} onClose={onClose}>
    <form className="admin-stack" onSubmit={submit}>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <Field label="Display name"><Input value={displayName} onChange={(event) => setDisplayName(event.target.value)} required /></Field>
      {!reseller && <Field label="Slug"><Input value={slug} onChange={(event) => setSlug(event.target.value)} required /></Field>}
      <Field label="Max tenants"><Input type="number" min="0" value={maxTenants} onChange={(event) => setMaxTenants(event.target.value)} /></Field>
      <Field label="Max disk (MiB)"><Input type="number" min="0" value={maxDisk} onChange={(event) => setMaxDisk(event.target.value)} /></Field>
      <Field label="Max RAM (MiB)"><Input type="number" min="0" value={maxRam} onChange={(event) => setMaxRam(event.target.value)} /></Field>
      <Button type="submit" loading={mutation.loading}>{reseller ? "Save reseller" : "Create reseller"}</Button>
    </form>
  </Dialog>;
}

function ResellerManager({ reseller, onClose, onSaved }) {
  const detail = useApi(`${path}/${reseller.id}`);
  const mutation = useMutation(`${path}/${reseller.id}`);
  const members = useMutation(`${path}/${reseller.id}/members`);
  const toast = useToast();
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState(generatePassword);
  const [editing, setEditing] = useState(false);
  async function setStatus(status) {
    try {
      await mutation.mutate({ status }, { method: "PATCH" });
      toast(status === "suspended" ? "Reseller suspended." : "Reseller activated.");
      detail.refresh();
      onSaved();
    } catch { /* shown below */ }
  }
  async function addMember(event) {
    event.preventDefault();
    try {
      await members.mutate({ username, password, role: "owner" });
      toast("Reseller user created.");
      setUsername("");
      detail.refresh();
    } catch { /* shown below */ }
  }
  return <Dialog open title={reseller.display_name} onClose={onClose}>
    <Resource resource={detail}>{({ reseller: current, members: roster = [], usage }) => <div className="admin-stack">
      {(mutation.error || members.error) && <Alert tone="danger">{(mutation.error || members.error).message}</Alert>}
      <p>Status: <StatusPill status={current.status} /></p>
      <p>Customers: {usage?.customer_count ?? 0}. Reserved tenants {usage?.tenants ?? 0} of {limitLabel(current.max_tenants)}.</p>
      <div className="ui-actions">
        <Button variant="secondary" onClick={() => setEditing(true)}>Edit allocation</Button>
        {current.status === "suspended"
          ? <Button onClick={() => setStatus("active")}>Activate</Button>
          : <Button variant="secondary" onClick={() => setStatus("suspended")}>Suspend</Button>}
      </div>
      <Table columns={["User", "Role"]} empty="No reseller users yet"
        rows={roster.map((member) => [member.user_id, member.username, member.role])} />
      <form className="admin-stack" onSubmit={addMember}>
        <Field label="New reseller username"><Input value={username} onChange={(event) => setUsername(event.target.value)} required /></Field>
        <Field label="Password"><PasswordInput value={password} onChange={(event) => setPassword(event.target.value)} required /></Field>
        <Button type="submit" loading={members.loading}>Add reseller user</Button>
      </form>
      {editing && <ResellerEditor reseller={current} onClose={() => setEditing(false)} onSaved={() => { setEditing(false); detail.refresh(); onSaved(); }} />}
    </div>}</Resource>
  </Dialog>;
}
