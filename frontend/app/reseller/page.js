"use client";

import { useState } from "react";
import { AppShell } from "../../components/layout/app-shell";
import { AdminSection, Resource, Table } from "../../components/admin-operations";
import { Button } from "../../components/ui/button";
import { Dialog } from "../../components/ui/dialog";
import { Field } from "../../components/ui/field";
import { Input } from "../../components/ui/input";
import { PasswordInput } from "../../components/ui/password-input";
import { Alert, StatusPill, useToast } from "../../components/ui/feedback";
import { useApi, useMutation } from "../../hooks/use-api";
import { generatePassword } from "../../lib/password.mjs";
import { BrandingForm } from "../../components/reseller-branding";
import { ResellerConnectPanel } from "../../components/reseller-connect";

export default function ResellerConsolePage() {
  const overview = useApi("/api/reseller/overview");
  const customers = useApi("/api/reseller/customers");
  const plans = useApi("/api/reseller/plans");
  const branding = useApi("/api/reseller/branding");
  const usage = useApi("/api/reseller/usage");
  const keys = useApi("/api/reseller/api-keys");
  const connect = useApi("/api/reseller/connect");
  const ledger = useApi("/api/reseller/connect/ledger");
  const [creatingCustomer, setCreatingCustomer] = useState(false);
  const [creatingPlan, setCreatingPlan] = useState(false);
  const [creatingKey, setCreatingKey] = useState(false);
  return <AppShell title="Reseller console" subtitle="Manage allocated capacity, customer accounts, and reseller plans.">
    <div className="admin-stack">
      <AdminSection title="Allocation capacity">
        <Resource resource={overview}>{({ reseller, usage }) => <div className="admin-stack">
          <p>{reseller.display_name} · <StatusPill status={reseller.status} /></p>
          <Capacity label="Tenants" used={usage?.tenants} limit={reseller.max_tenants} />
          <Capacity label="Disk" used={usage?.disk_mb} limit={reseller.max_disk_mb} unit="MiB" />
          <Capacity label="RAM" used={usage?.ram_mb} limit={reseller.max_ram_mb} unit="MiB" />
        </div>}</Resource>
      </AdminSection>
      <AdminSection title="Managed customers" actions={<Button onClick={() => setCreatingCustomer(true)}>Create customer</Button>}>
        <Resource resource={customers}>{({ customers: rows = [] }) =>
          <Table columns={["Customer", "Status", "Actions"]} empty="No customers yet"
            rows={rows.map((row) => {
              const id = row.ID ?? row.id;
              const name = row.ClientName ?? row.client_name;
              const status = row.Status ?? row.status;
              return [id, name, <StatusPill status={status} />, <CustomerActions id={id} status={status} refresh={customers.refresh} />];
            })} />
        }</Resource>
      </AdminSection>
      <AdminSection title="Reseller plans" actions={<Button onClick={() => setCreatingPlan(true)}>Create plan</Button>}>
        <Resource resource={plans}>{({ plans: rows = [] }) =>
          <Table columns={["Plan", "Slug", "Status"]} empty="No reseller plans yet"
            rows={rows.map((plan) => [plan.id, plan.name, plan.slug, <StatusPill status={plan.active ? "active" : "inactive"} />])} />
        }</Resource>
      </AdminSection>
      <AdminSection title="White-label branding">
        <Resource resource={branding}>{(item) => <BrandingForm initial={item} path="/api/reseller/branding" onSaved={branding.refresh} />}</Resource>
      </AdminSection>
      <AdminSection title="Usage and billing">
        <Resource resource={usage}>{(item) => <div className="admin-stack">
          <p>Active tenants: {item.active_tenants ?? 0}. Suspended tenants: {item.suspended_tenants ?? 0}.</p>
          <p>Allocated disk {item.allocated_disk_mb ?? 0} MiB of {item.committed_disk_mb > 0 ? `${item.committed_disk_mb} MiB` : "unlimited"}.</p>
          <p>Allocated RAM {item.allocated_ram_mb ?? 0} MiB of {item.committed_ram_mb > 0 ? `${item.committed_ram_mb} MiB` : "unlimited"}.</p>
          <p>Domains {item.allocated_domains ?? 0}. Mailboxes {item.allocated_mailboxes ?? 0}.</p>
          <p>Billing mode: {item.billing_mode || "offline"}. Wholesale rate: {item.wholesale_monthly_cents ?? 0} {item.wholesale_currency || "USD"} cents / month.</p>
        </div>}</Resource>
        <Resource resource={connect}>{(item) => <ResellerConnectPanel status={{ ...item, ledger: ledger.data?.ledger }} onboardPath="/api/reseller/connect/onboard" loginPath="/api/reseller/connect/login" onChanged={() => { connect.refresh(); ledger.refresh(); }} />}</Resource>
      </AdminSection>
      <AdminSection title="API keys" actions={<Button onClick={() => setCreatingKey(true)}>Create API key</Button>}>
        <Resource resource={keys}>{({ items = [] }) =>
          <Table columns={["Name", "Prefix", "Status", "Actions"]} empty="No reseller API keys yet"
            rows={items.map((key) => [key.id, key.name, key.prefix, key.status, <RevokeKey id={key.id} refresh={keys.refresh} />])} />
        }</Resource>
      </AdminSection>
      {creatingCustomer && <CreateCustomer plans={plans.data?.plans ?? []} onClose={() => setCreatingCustomer(false)} onSaved={() => { setCreatingCustomer(false); customers.refresh(); overview.refresh(); usage.refresh(); }} />}
      {creatingPlan && <CreatePlan onClose={() => setCreatingPlan(false)} onSaved={() => { setCreatingPlan(false); plans.refresh(); }} />}
      {creatingKey && <CreateKey onClose={() => setCreatingKey(false)} onSaved={() => { setCreatingKey(false); keys.refresh(); }} />}
    </div>
  </AppShell>;
}

function Capacity({ label, used = 0, limit = 0, unit = "" }) {
  const max = limit > 0 ? limit : Math.max(used, 1);
  const pct = Math.min(100, Math.round((used / max) * 100));
  return <div>
    <p>{label}: {used}{unit && ` ${unit}`} / {limit > 0 ? `${limit}${unit && ` ${unit}`}` : "Unlimited"}</p>
    <progress max={100} value={pct} aria-label={`${label} allocation`}>{pct}%</progress>
  </div>;
}

function CustomerActions({ id, status, refresh }) {
  const mutation = useMutation(`/api/reseller/customers/${id}/suspend`);
  const unsuspend = useMutation(`/api/reseller/customers/${id}/unsuspend`);
  const close = useMutation(`/api/reseller/customers/${id}/close`);
  const toast = useToast();
  async function run(action, message) {
    try {
      await action.mutate({});
      toast(message);
      refresh();
    } catch { /* mutation error is stored on the hook */ }
  }
  return <div className="ui-actions">
    {status === "suspended"
      ? <Button size="sm" variant="secondary" onClick={() => run(unsuspend, "Customer unsuspended.")}>Unsuspend</Button>
      : <Button size="sm" variant="secondary" onClick={() => run(mutation, "Customer suspended.")}>Suspend</Button>}
    <Button size="sm" variant="secondary" onClick={() => run(close, "Customer closure requested.")}>Close</Button>
  </div>;
}

function CreateCustomer({ plans, onClose, onSaved }) {
  const mutation = useMutation("/api/reseller/customers");
  const toast = useToast();
  const [name, setName] = useState("");
  const [password, setPassword] = useState(generatePassword);
  const [planId, setPlanId] = useState(plans[0]?.id ? String(plans[0].id) : "");
  async function submit(event) {
    event.preventDefault();
    try {
      await mutation.mutate({ client_name: name, password, plan_id: Number(planId) });
      toast("Customer setup queued.");
      onSaved();
    } catch { /* shown below */ }
  }
  return <Dialog open title="Create customer" onClose={onClose}>
    <form className="admin-stack" onSubmit={submit}>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <Field label="Customer name"><Input value={name} onChange={(event) => setName(event.target.value)} required /></Field>
      <Field label="Password"><PasswordInput value={password} onChange={(event) => setPassword(event.target.value)} required /></Field>
      <Field label="Plan"><Input value={planId} onChange={(event) => setPlanId(event.target.value)} required /></Field>
      <Button type="submit" loading={mutation.loading}>Create customer</Button>
    </form>
  </Dialog>;
}

function CreatePlan({ onClose, onSaved }) {
  const mutation = useMutation("/api/reseller/plans");
  const toast = useToast();
  const [name, setName] = useState("");
  const [slug, setSlug] = useState("");
  async function submit(event) {
    event.preventDefault();
    try {
      await mutation.mutate({
        name, slug, price_cents: 0, currency: "USD", interval: "monthly",
        limits: { max_sites: 2, max_disk_mb: 1024, max_memory_mb: 512, max_cpu_cores: 1, max_database_size_mb: 512, mailcow_quota_mb: 256 },
      });
      toast("Plan saved.");
      onSaved();
    } catch { /* shown below */ }
  }
  return <Dialog open title="Create plan" onClose={onClose}>
    <form className="admin-stack" onSubmit={submit}>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <Field label="Plan name"><Input value={name} onChange={(event) => setName(event.target.value)} required /></Field>
      <Field label="Slug"><Input value={slug} onChange={(event) => setSlug(event.target.value)} required /></Field>
      <Button type="submit" loading={mutation.loading}>Create plan</Button>
    </form>
  </Dialog>;
}

function CreateKey({ onClose, onSaved }) {
  const mutation = useMutation("/api/reseller/api-keys");
  const toast = useToast();
  const [name, setName] = useState("");
  const [password, setPassword] = useState("");
  const [secret, setSecret] = useState("");
  async function submit(event) {
    event.preventDefault();
    try {
      const created = await mutation.mutate({ name, scopes: ["reseller:read"], current_password: password });
      setSecret(created.secret || "");
      toast("API key created. Copy the secret now.");
      onSaved();
    } catch { /* shown below */ }
  }
  return <Dialog open title="Create API key" onClose={onClose}>
    <form className="admin-stack" onSubmit={submit}>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      {secret && <Alert tone="info">Copy this key now: {secret}</Alert>}
      <Field label="Key name"><Input value={name} onChange={(event) => setName(event.target.value)} required /></Field>
      <Field label="Current password"><PasswordInput value={password} onChange={(event) => setPassword(event.target.value)} required /></Field>
      <Button type="submit" loading={mutation.loading}>Create key</Button>
    </form>
  </Dialog>;
}

function RevokeKey({ id, refresh }) {
  const mutation = useMutation(`/api/reseller/api-keys/${id}`, { method: "DELETE" });
  const toast = useToast();
  return <Button size="sm" variant="secondary" loading={mutation.loading} onClick={async () => {
    try { await mutation.mutate(); toast("API key revoked."); refresh(); } catch { /* stored on hook */ }
  }}>Revoke</Button>;
}
