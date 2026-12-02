"use client";

import { limitLabel } from "./admin-operations";
import { Rows, Section, useCustomerOperation } from "./customer-ui";
import { Button } from "./ui/button";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";
import { changedOverrides, usageForLimit } from "../lib/tenant-plan.mjs";

export function TenantPlan({ tenant, data, catalog, onSaved }) {
  const operation = useCustomerOperation(onSaved, "admin");
  const limits = Object.entries(data.effective_limits);
  async function save(event) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    const overrides = changedOverrides(data.effective_limits, data.overrides, values);
    const planID = Number(values.get("plan_id"));
    const assignPlan = planID !== data.plan.id || values.has("manual_billing");
    if (!assignPlan && !Object.keys(overrides).length) return;
    await operation.run(`/api/admin/tenants/${tenant}/plan`, {
      method: "PATCH", body: assignPlan ? { plan_id: planID, overrides } : { overrides }, message: "Tenant plan saved",
    });
  }

  return <Section title="Plan and effective limits">
    <form key={JSON.stringify([tenant, data.plan.id, data.overrides, data.billing?.provider])} onSubmit={save}>
      <Field label="Plan"><Select name="plan_id" defaultValue={data.plan.id}>
        {catalog.filter((plan) => plan.active || plan.id === data.plan.id).map((plan) =>
          <option key={plan.id} value={plan.id}>{plan.name}</option>)}
      </Select></Field>
      {data.billing?.provider === "stripe" && <Field label="Switch this tenant to manual billing"
        hint="Assigning a plan switches this tenant to manual billing. Manage existing subscriptions and charges in Stripe.">
        <input type="checkbox" name="manual_billing" />
      </Field>}
      <p className="ui-hint">Clear an override to use the plan value. A dash means a measurement is unavailable.</p>
      <Rows label="Plan limits" columns={["Limit", "Effective", "Usage", "Override"]} rows={limits.map(([key, value]) => [
        key, limitLabel(key), value, usageForLimit(key, data.usage)?.toLocaleString(undefined, { maximumFractionDigits: 2 }) ?? "—",
        <Input aria-label={`Override ${limitLabel(key)}`} name={key} type="number" min="0" step="1" defaultValue={data.overrides?.[key] ?? ""} />,
      ])} />
      <Button type="submit" loading={operation.busy}>Save tenant plan</Button>
    </form>
    {operation.feedback}
  </Section>;
}
