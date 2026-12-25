"use client";

import { useState } from "react";
import { AdminSection, Resource, Table } from "./admin-operations";
import { Button } from "./ui/button";
import { Dialog, useConfirm } from "./ui/dialog";
import { Disclosure } from "./ui/data";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";
import { PasswordInput } from "./ui/password-input";
import { Alert, StatusPill, useToast } from "./ui/feedback";
import { useApi, useMutation } from "../hooks/use-api";
import { generatePassword } from "../lib/password.mjs";
import { formatGB, formatMoney, minorUnits } from "../lib/format.mjs";
import { BrandingForm } from "./reseller-branding";
import { ResellerConnectPanel } from "./reseller-connect";

function slugify(value) {
  return value.trim().toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "").slice(0, 63);
}

export function Capacity({ label, used = 0, limit = 0, unit = "" }) {
  const max = limit > 0 ? limit : Math.max(used, 1);
  const pct = Math.min(100, Math.round((used / max) * 100));
  const shown = unit === "GB" ? `${formatGB(used)} / ${limit > 0 ? formatGB(limit) : "Unlimited"}` :
    `${used}${unit && ` ${unit}`} / ${limit > 0 ? `${limit}${unit && ` ${unit}`}` : "Unlimited"}`;
  return <div>
    <p>{label}: {shown}</p>
    <progress max={100} value={pct} aria-label={`${label} allocation`}>{pct}%</progress>
  </div>;
}

export function ResellerHome() {
  const overview = useApi("/api/reseller/overview");
  const customers = useApi("/api/reseller/customers");
  const connect = useApi("/api/reseller/connect");
  const [creatingCustomer, setCreatingCustomer] = useState(false);
  const plans = useApi("/api/reseller/plans");
  return <div className="admin-stack">
    <div className="admin-grid">
      <Resource resource={overview}>{({ usage, reseller }) => <>
        <div className="ui-card"><p className="ui-hint">Customers</p><p className="stat-value">{usage?.tenants ?? 0}</p>
          <p className="ui-hint">{reseller.display_name}</p></div>
        <div className="ui-card"><p className="ui-hint">Capacity used</p>
          <Capacity label="Disk" used={usage?.disk_mb} limit={reseller.max_disk_mb} unit="GB" /></div>
      </>}</Resource>
      <Resource resource={connect}>{(item) => <div className="ui-card"><p className="ui-hint">Payout status</p>
        <p className="stat-value">{item.payouts_enabled ? "Ready" : item.connect_available ? "Setup needed" : "Offline"}</p></div>}</Resource>
    </div>
    <AdminSection title="Customers" actions={<Button onClick={() => setCreatingCustomer(true)}>Add customer</Button>}>
      <CustomerTable customers={customers} />
    </AdminSection>
    {creatingCustomer && <CreateCustomer plans={plans.data?.plans ?? []} onClose={() => setCreatingCustomer(false)}
      onSaved={() => { setCreatingCustomer(false); customers.refresh(); overview.refresh(); }} />}
  </div>;
}

export function ResellerCustomers() {
  const customers = useApi("/api/reseller/customers");
  const plans = useApi("/api/reseller/plans");
  const [creatingCustomer, setCreatingCustomer] = useState(false);
  return <div className="admin-stack">
    <AdminSection title="Customers" actions={<Button onClick={() => setCreatingCustomer(true)}>Add customer</Button>}>
      <CustomerTable customers={customers} />
    </AdminSection>
    {creatingCustomer && <CreateCustomer plans={plans.data?.plans ?? []} onClose={() => setCreatingCustomer(false)}
      onSaved={() => { setCreatingCustomer(false); customers.refresh(); }} />}
  </div>;
}

function CustomerTable({ customers }) {
  return <Resource resource={customers}>{({ customers: rows = [] }) =>
    <Table columns={["Customer", "Status", "Actions"]} empty="No customers yet"
      rows={rows.map((row) => {
        const id = row.ID ?? row.id;
        const name = row.ClientName ?? row.client_name;
        const status = row.Status ?? row.status;
        return [id, name, <StatusPill status={status} />, <CustomerActions id={id} name={name} status={status} refresh={customers.refresh} />];
      })} />
  }</Resource>;
}

export function ResellerPlans() {
  const plans = useApi("/api/reseller/plans");
  const [creatingPlan, setCreatingPlan] = useState(false);
  return <div className="admin-stack">
    <AdminSection title="Plans" actions={<Button onClick={() => setCreatingPlan(true)}>Create plan</Button>}>
      <Resource resource={plans}>{({ plans: rows = [] }) =>
        <Table columns={["Plan", "Price", "Status"]} empty="No reseller plans yet"
          rows={rows.map((plan) => [plan.id, plan.name, formatMoney(plan.price_cents ?? 0, plan.currency || "USD"),
            <StatusPill status={plan.active ? "active" : "inactive"} />])} />
      }</Resource>
    </AdminSection>
    {creatingPlan && <CreatePlan onClose={() => setCreatingPlan(false)} onSaved={() => { setCreatingPlan(false); plans.refresh(); }} />}
  </div>;
}

export function ResellerBranding() {
  const branding = useApi("/api/reseller/branding");
  return <AdminSection title="Branding">
    <Resource resource={branding}>{(item) => <BrandingForm initial={item} path="/api/reseller/branding" onSaved={branding.refresh} />}</Resource>
  </AdminSection>;
}

export function ResellerBilling() {
  const usage = useApi("/api/reseller/usage");
  const connect = useApi("/api/reseller/connect");
  const ledger = useApi("/api/reseller/connect/ledger");
  const overview = useApi("/api/reseller/overview");
  return <div className="admin-stack">
    <AdminSection title="Your limits">
      <Resource resource={overview}>{({ reseller, usage: allocated }) => <div className="admin-stack">
        <Capacity label="Customers" used={allocated?.tenants} limit={reseller.max_tenants} />
        <Capacity label="Disk" used={allocated?.disk_mb} limit={reseller.max_disk_mb} unit="GB" />
        <Capacity label="Memory" used={allocated?.ram_mb} limit={reseller.max_ram_mb} unit="GB" />
      </div>}</Resource>
    </AdminSection>
    <AdminSection title="Billing and payouts">
      <Resource resource={usage}>{(item) => <div className="admin-stack">
        <p>Active customers: {item.active_tenants ?? 0}. Suspended customers: {item.suspended_tenants ?? 0}.</p>
        <p>Wholesale rate: {formatMoney(item.wholesale_monthly_cents ?? 0, item.wholesale_currency || "USD")} / month.</p>
        <p>Billing mode: {item.billing_mode || "offline"}.</p>
      </div>}</Resource>
      <Resource resource={connect}>{(item) => <ResellerConnectPanel status={{ ...item, ledger: ledger.data?.ledger }}
        onboardPath="/api/reseller/connect/onboard" loginPath="/api/reseller/connect/login"
        onChanged={() => { connect.refresh(); ledger.refresh(); }} />}</Resource>
    </AdminSection>
  </div>;
}

export function ResellerKeys() {
  const keys = useApi("/api/reseller/api-keys");
  const [creatingKey, setCreatingKey] = useState(false);
  return <div className="admin-stack">
    <AdminSection title="API keys" actions={<Button onClick={() => setCreatingKey(true)}>Create API key</Button>}>
      <Resource resource={keys}>{({ items = [] }) =>
        <Table columns={["Name", "Prefix", "Status", "Actions"]} empty="No reseller API keys yet"
          rows={items.map((key) => [key.id, key.name, key.prefix, key.status, <RevokeKey id={key.id} refresh={keys.refresh} />])} />
      }</Resource>
    </AdminSection>
    {creatingKey && <CreateKey onClose={() => setCreatingKey(false)} onSaved={() => { setCreatingKey(false); keys.refresh(); }} />}
  </div>;
}

function CustomerActions({ id, name, status, refresh }) {
  const mutation = useMutation(`/api/reseller/customers/${id}/suspend`);
  const unsuspend = useMutation(`/api/reseller/customers/${id}/unsuspend`);
  const close = useMutation(`/api/reseller/customers/${id}/close`);
  const toast = useToast();
  const confirm = useConfirm();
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
      : <Button size="sm" variant="secondary" onClick={async () => {
        if (!(await confirm({ title: `Suspend ${name}?`, confirmLabel: "Suspend", danger: true,
          body: "This customer’s hosting services will be paused until you unsuspend them." }))) return;
        run(mutation, "Customer suspended.");
      }}>Suspend</Button>}
    <Disclosure summary="⋯">
      <Button size="sm" variant="danger" onClick={async () => {
        if (!(await confirm({ title: `Close ${name}?`, confirmLabel: "Close customer", danger: true, typeToConfirm: name,
          body: "This requests closure of the customer account." }))) return;
        run(close, "Customer closure requested.");
      }}>Close</Button>
    </Disclosure>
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
  return <Dialog open title="Add customer" onClose={onClose}>
    <form className="admin-stack" onSubmit={submit}>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <Field label="Customer name"><Input value={name} onChange={(event) => setName(event.target.value)} required /></Field>
      <Field label="Password" hint="Copy this password and share it securely.">
        <PasswordInput value={password} onChange={(event) => setPassword(event.target.value)} onGenerate={setPassword} copy required />
      </Field>
      <Field label="Plan"><Select value={planId} onChange={(event) => setPlanId(event.target.value)} required>
        <option value="">Select a plan</option>
        {plans.map((plan) => <option key={plan.id} value={plan.id}>{plan.name}</option>)}
      </Select></Field>
      <Button type="submit" loading={mutation.loading}>Add customer</Button>
    </form>
  </Dialog>;
}

function CreatePlan({ onClose, onSaved }) {
  const mutation = useMutation("/api/reseller/plans");
  const toast = useToast();
  const [name, setName] = useState("");
  const [slug, setSlug] = useState("");
  const [slugTouched, setSlugTouched] = useState(false);
  const [price, setPrice] = useState("0");
  const [currency, setCurrency] = useState("USD");
  const [limits, setLimits] = useState({ max_sites: 2, max_disk_mb: 1024, max_memory_mb: 512, max_cpu_cores: 1, max_database_size_mb: 512, mailcow_quota_mb: 256 });
  async function submit(event) {
    event.preventDefault();
    try {
      await mutation.mutate({
        name, slug: slug || slugify(name), price_cents: minorUnits(price, currency), currency, interval: "monthly", limits,
      });
      toast("Plan saved.");
      onSaved();
    } catch { /* shown below */ }
  }
  return <Dialog open title="Create plan" onClose={onClose}>
    <form className="admin-stack" onSubmit={submit}>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <Field label="Plan name"><Input value={name} onChange={(event) => {
        setName(event.target.value);
        if (!slugTouched) setSlug(slugify(event.target.value));
      }} required /></Field>
      <Field label="Slug"><Input value={slug} onChange={(event) => { setSlugTouched(true); setSlug(event.target.value); }} required /></Field>
      <Field label="Monthly price"><Input type="number" min="0" step="0.01" value={price} onChange={(event) => setPrice(event.target.value)} /></Field>
      <Field label="Currency"><Input value={currency} onChange={(event) => setCurrency(event.target.value.toUpperCase())} /></Field>
      <Field label="Sites"><Input type="number" min="0" value={limits.max_sites} onChange={(event) => setLimits({ ...limits, max_sites: Number(event.target.value) })} /></Field>
      <Field label="Disk (GB)"><Input type="number" min="0" step="0.1" value={limits.max_disk_mb / 1024}
        onChange={(event) => setLimits({ ...limits, max_disk_mb: Math.round(Number(event.target.value) * 1024) })} /></Field>
      <Field label="Memory (GB)"><Input type="number" min="0" step="0.1" value={limits.max_memory_mb / 1024}
        onChange={(event) => setLimits({ ...limits, max_memory_mb: Math.round(Number(event.target.value) * 1024) })} /></Field>
      <Field label="CPU cores"><Input type="number" min="1" value={limits.max_cpu_cores} onChange={(event) => setLimits({ ...limits, max_cpu_cores: Number(event.target.value) })} /></Field>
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
