"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table } from "../../../components/admin-operations";
import { FilterSelect } from "../../../components/admin-fields";
import { Button } from "../../../components/ui/button";
import { Dialog } from "../../../components/ui/dialog";
import { Disclosure } from "../../../components/ui/data";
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
  const [query, setQuery] = useState("");
  const [status, setStatus] = useState("");
  const [sort, setSort] = useState("ascending");
  useEffect(() => { if (new URLSearchParams(location.search).get("add") === "1") setOpen(true); }, []);
  const create = <Button onClick={() => setOpen(true)}>Add customer</Button>;
  return <AppShell title="Customers" subtitle="Manage customer accounts and hosting services." actions={create}>
    <div className="admin-stack">
      <AdminSection title="Customer directory">
        <Resource resource={resource}>{({ tenants = [] }) => <>
          <div className="admin-filters">
            <Field label="Search customers"><Input type="search" value={query} onChange={(event) => setQuery(event.target.value)} /></Field>
            <FilterSelect label="Status" value={status} onChange={setStatus} empty="All statuses"
              options={[...new Set(tenants.map((tenant) => tenantIdentity(tenant).status))]} />
            <FilterSelect label="Sort by" value={sort} onChange={setSort}
              options={[["ascending", "Name (A–Z)"], ["descending", "Name (Z–A)"], ["newest", "Newest first"]]} />
          </div>
          <Table columns={["Customer", "Status"]}
            empty={tenants.length ? "No matching customers" : "No customers yet"}
            rows={filterTenants(tenants, { search: query, status, sort }).map(({ id, name, status }) =>
              [id, <Link href={`/admin/tenants/${id}`}>{name}</Link>, <StatusPill status={status} />])} />
        </>}</Resource>
      </AdminSection>
      {open && <CreateTenant onClose={() => setOpen(false)} />}
    </div>
  </AppShell>;
}

function CreateTenant({ onClose }) {
  const mutation = useMutation(path);
  const toast = useToast();
  const router = useRouter();
  const [name, setName] = useState("");
  const [password, setPassword] = useState(generatePassword);
  const [address, setAddress] = useState("");
  const [emailSetup, setEmailSetup] = useState(true);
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
      toast("Customer setup started.");
      const id = result.tenant?.ID ?? result.tenant?.id;
      if (id) router.push(`/admin/tenants/${id}`);
      else onClose();
    } catch { /* The form displays the mutation error. */ }
  }
  return <Dialog open className="admin-dialog" title="Add customer" onClose={() => !mutation.loading && onClose()}>
    <form noValidate onSubmit={submit}>
      <Field label="Customer name" error={errors.name} required><Input data-initial-focus value={name} onChange={(event) => setName(event.target.value)} /></Field>
      <Field label="Email" required={emailSetup} hint="We’ll email a password setup link to this address."
        error={checked && (emailSetup && !address ? "Enter an email address." : undefined)}>
        <Input type="email" maxLength={254} value={address} onChange={(event) => setAddress(event.target.value)} />
      </Field>
      <p><label><input type="checkbox" checked={emailSetup} onChange={(event) => setEmailSetup(event.target.checked)} /> Email a password setup link</label></p>
      <Disclosure summary="Advanced">
        <Field label="Server" hint="Leave blank to place by remaining capacity, or use the local server when none are registered.">
          <select value={nodeId} onChange={(event) => setNodeId(event.target.value)}>
            <option value="">Automatic placement</option>
            {(nodes.data?.agents ?? []).filter((agent) => (agent.state || "enabled") === "enabled").map((agent) =>
              <option key={agent.id} value={agent.id}>{agent.name}</option>)}
          </select>
        </Field>
        {!emailSetup && <Field label="Initial password" hint="Use at least 12 characters with upper, lower, and a number, or generate a password." error={errors.password} required>
          <PasswordInput value={password} onChange={(event) => setPassword(event.target.value)} onGenerate={setPassword} copy strength autoComplete="new-password" />
        </Field>}
      </Disclosure>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <div className="ui-actions"><Button variant="secondary" onClick={onClose} disabled={mutation.loading}>Cancel</Button><Button type="submit" loading={mutation.loading}>Add customer</Button></div>
    </form>
  </Dialog>;
}
