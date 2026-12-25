"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table, TenantSelect, limitLabel, useOperation } from "../../../components/admin-operations";
import { AdminTenantPlan } from "../../../components/admin-tenant-plan";
import { Button } from "../../../components/ui/button";
import { Dialog, useConfirm } from "../../../components/ui/dialog";
import { Field, Select } from "../../../components/ui/field";
import { Alert, StatusPill } from "../../../components/ui/feedback";
import { Input } from "../../../components/ui/input";
import { useApi, useMutation } from "../../../hooks/use-api";
import { formatBytes, formatMoney, majorUnits, minorUnits } from "../../../lib/format.mjs";
import { validatePlan } from "../../../lib/admin-plans.mjs";

const path = "/api/admin/plans";

export default function PlansPage() {
  const catalog = useApi(path);
  const tenants = useApi("/api/admin/tenants");
  const [editor, setEditor] = useState(null);
  const [tenant, setTenant] = useState("");
  const defaults = catalog.data?.plans?.find((plan) => plan.id === 1)?.limits;
  return <AppShell title="Plans" subtitle="Manage plan prices, resource limits, and tenant assignments."
    actions={<Button disabled={!defaults} disabledReason="The default plan must be loaded first." onClick={() => setEditor({ active: true, limits: defaults })}>Create plan</Button>}>
    <div className="admin-stack">
      <AdminSection title="Plan catalog" actions={<Button variant="secondary" loading={catalog.refreshing} onClick={catalog.refresh}>Refresh</Button>}>
        <Resource resource={catalog}>{({ plans }) => <Table columns={["Plan", "Slug", "Status", "Price", "Stripe price", "Actions"]} empty="No plans yet"
          rows={(plans ?? []).map((plan) => [plan.id, plan.name, plan.slug, <StatusPill status={plan.active ? "active" : "inactive"} />,
            `${formatMoney(plan.price_cents, plan.currency)}${plan.interval === "none" ? "" : plan.interval === "yearly" ? " / year" : " / month"}`,
            plan.stripe_price_id, <PlanActions plan={plan} edit={() => setEditor(plan)} refresh={catalog.refresh} />])} />}</Resource>
      </AdminSection>
      <AdminSection title="Tenant assignments">
        <Resource resource={tenants}>{({ tenants }) => <TenantSelect tenants={tenants ?? []} value={tenant} onChange={setTenant} />}</Resource>
      </AdminSection>
      {tenant && <AdminTenantPlan key={tenant} tenant={tenant} plans={catalog} />}
      {editor && <PlanEditor plan={editor} close={() => setEditor(null)} onSaved={catalog.refresh} />}
    </div>
  </AppShell>;
}

function PlanActions({ plan, edit, refresh }) {
  const operation = useOperation();
  const confirm = useConfirm();
  const sync = useMutation(`${path}/${plan.id}/stripe-sync`);
  const remove = useMutation(`${path}/${plan.id}`, { method: "DELETE" });
  async function deletePlan() {
    if (!(await confirm({ title: `Delete ${plan.name}?`, confirmLabel: "Delete plan", danger: true,
      body: "This removes the plan from the catalog. Plans assigned to a tenant must be reassigned first." }))) return;
    operation.run(async () => {
      try { await remove.mutate(); }
      catch (error) {
        if (error.status === 409) throw new Error("This plan is in use. Assign its tenants to another plan before deleting it.");
        throw error;
      }
      refresh();
      return "Plan deleted.";
    });
  }
  return <div className="ui-actions">
    <Button size="sm" variant="secondary" onClick={edit}>Edit</Button>
    {!plan.stripe_price_id && plan.interval !== "none" && <Button size="sm" variant="secondary" loading={sync.loading}
      onClick={() => operation.run(async () => { await sync.mutate(); refresh(); return "Stripe price linked."; })}>Sync to Stripe</Button>}
    {plan.id !== 1 && !plan.stripe_price_id && <Button size="sm" variant="danger" loading={remove.loading} onClick={deletePlan}>Delete</Button>}
  </div>;
}

function PlanEditor({ plan, close, onSaved }) {
  const mutation = useMutation(plan.id ? `${path}/${plan.id}` : path, { method: plan.id ? "PUT" : "POST" });
  const operation = useOperation();
  const [errors, setErrors] = useState({});
  const linked = Boolean(plan.stripe_price_id);
  const limits = Object.keys(plan.limits);
  function save(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const errors = validatePlan(fields, limits);
    setErrors(errors);
    if (Object.keys(errors).length) return;
    operation.run(async () => {
      await mutation.mutate({
        name: fields.get("name"), slug: fields.get("slug"), active: plan.id === 1 || fields.has("active"),
        price_cents: minorUnits(fields.get("price"), fields.get("currency") || "USD"), currency: fields.get("currency"),
        interval: linked ? plan.interval : fields.get("interval"), stripe_price_id: fields.get("stripe_price_id"),
        limits: Object.fromEntries(limits.map((key) => [key, Number(fields.get(key))])),
      });
      onSaved(); close();
      return "Plan saved.";
    });
  }
  return <Dialog open className="admin-dialog" title={plan.id ? "Edit plan" : "Create plan"} onClose={() => !operation.busy && close()}>
    <form noValidate onSubmit={save}>
      <div className="admin-filters">
        <Field label="Name" required error={errors.name}><Input data-initial-focus name="name" defaultValue={plan.name} maxLength={120} /></Field>
        <Field label="Slug" required error={errors.slug}><Input name="slug" defaultValue={plan.slug} readOnly={plan.id === 1} maxLength={63} /></Field>
        <Field label="Active"><input name="active" type="checkbox" defaultChecked={plan.active} disabled={plan.id === 1} /></Field>
        <Field label="Stripe price ID" error={errors.stripe_price_id}><Input name="stripe_price_id" defaultValue={plan.stripe_price_id || ""} readOnly={linked} /></Field>
        <Field label="Price" hint="Enter the amount customers pay, such as 15.00." required error={errors.price_cents}>
          <Input name="price" type="number" min="0" step="0.01" defaultValue={majorUnits(plan.price_cents ?? 0, plan.currency || "USD")} readOnly={linked} />
        </Field>
        <Field label="Currency" required error={errors.currency}><Input name="currency" defaultValue={plan.currency || "USD"} readOnly={linked} /></Field>
        <Field label="Billing interval"><Select name="interval" disabled={linked} defaultValue={plan.interval || "monthly"}>
          <option value="monthly">Monthly</option><option value="yearly">Yearly</option><option value="none">None</option>
        </Select></Field>
      </div>
      <fieldset className="admin-filters">
        <legend>Resource limits</legend>
        {limits.map((key) => <Field key={key} label={limitLabel(key)} required error={errors[key]}
          hint={key.endsWith("_mb") && plan.limits[key] >= 1024 ? `Current default: ${formatBytes(plan.limits[key] * 1048576)}` : undefined}>
          <Input name={key} type="number" min="0" step="1" defaultValue={plan.limits[key]} />
        </Field>)}
      </fieldset>
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <div className="ui-actions"><Button variant="secondary" onClick={close} disabled={operation.busy}>Cancel</Button><Button type="submit" loading={operation.busy}>Save plan</Button></div>
    </form>
  </Dialog>;
}
