"use client";

import { useState } from "react";
import { useApi, useMutation } from "../hooks/use-api";
import { usageForLimit, changedOverrides } from "../lib/tenant-plan.mjs";
import { limitError } from "../lib/admin-plans.mjs";
import { formatBytes } from "../lib/format.mjs";
import { AdminSection, Resource, Table, limitLabel, useOperation } from "./admin-operations";
import { Button } from "./ui/button";
import { useConfirm } from "./ui/dialog";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";

export function AdminTenantPlan({ tenant, plans }) {
  const path = `/api/admin/tenants/${tenant}/plan`;
  const assignment = useApi(path);
  return <AdminSection title="Plan and limits">
    <Resource resource={plans}>{({ plans: catalog }) => <Resource resource={assignment}>{(data) =>
      <PlanForm key={JSON.stringify([data.plan.id, data.overrides, data.billing?.provider])}
        path={path} data={data} catalog={catalog ?? []} onSaved={assignment.refresh} />}
    </Resource>}</Resource>
  </AdminSection>;
}

function PlanForm({ path, data, catalog, onSaved }) {
  const mutation = useMutation(path, { method: "PATCH" });
  const operation = useOperation();
  const confirm = useConfirm();
  const [errors, setErrors] = useState({});

  async function save(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const fields = Object.keys(data.effective_limits);
    const errors = Object.fromEntries(fields.map((key) => [key, limitError(key, form.get(key) ?? "", true)]));
    setErrors(errors);
    if (Object.values(errors).some(Boolean)) return;
    const overrides = changedOverrides(data.effective_limits, data.overrides, form);
    const planID = Number(form.get("plan_id"));
    const assign = planID !== data.plan.id || form.has("manual_billing");
    if (assign && data.billing?.provider === "stripe" && !(await confirm({
      title: "Switch to manual billing?", confirmLabel: "Save tenant plan",
      body: "Assigning a plan switches this tenant to manual billing. Manage existing subscriptions and charges separately in Stripe.",
    }))) return;
    operation.run(async () => {
      if (!assign && !Object.keys(overrides).length) return "No changes to save.";
      await mutation.mutate(assign ? { plan_id: planID, overrides } : { overrides });
      onSaved();
      return "Tenant plan saved.";
    });
  }
  return <form noValidate onSubmit={save}>
    <Field label="Assigned plan" hint="Existing overrides stay in effect when you change plans.">
      <Select name="plan_id" defaultValue={data.plan.id}>
        {catalog.filter((plan) => plan.active || plan.id === data.plan.id).map((plan) => <option key={plan.id} value={plan.id}>{plan.name}</option>)}
      </Select>
    </Field>
    {data.billing?.provider === "stripe" && <Field label="Switch to manual billing"><input name="manual_billing" type="checkbox" /></Field>}
    <p>Clear an override to inherit the plan limit. Usage reflects the latest available measurement.</p>
    <Table columns={["Limit", "Effective", "Usage", "Override"]} rows={Object.entries(data.effective_limits).map(([key, value]) => [
      key, limitLabel(key), key.endsWith("_mb") ? formatBytes(value * 1048576) : value.toLocaleString(),
      usageForLimit(key, data.usage ?? {})?.toLocaleString(undefined, { maximumFractionDigits: 2 }) ?? "—",
      <Field label={`Override ${limitLabel(key)}`} error={errors[key]}>
        <Input name={key} type="number" min="0" step="1" defaultValue={data.overrides?.[key] ?? ""} />
      </Field>,
    ])} />
    <div><Button type="submit" loading={operation.busy}>Save tenant plan</Button></div>
  </form>;
}
