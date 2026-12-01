"use client";

import { adminRequest, limitLabel, Table, useOperation } from "./admin-operations";
import { useCsrf } from "../hooks/use-csrf";
import { changedOverrides, usageForLimit } from "../lib/tenant-plan.mjs";

export function TenantPlan({ tenant, data, catalog, onSaved }) {
  const csrf = useCsrf();
  const operation = useOperation();

  function save(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    operation.run(async () => {
      const overrides = changedOverrides(data.effective_limits, data.overrides, form);
      const planID = Number(form.get("plan_id"));
      if (planID === data.plan.id && !Object.keys(overrides).length) return "No changes to save";
      await adminRequest(`/tenants/${tenant}/plan`, { method: "PATCH", csrf, body: { plan_id: planID, overrides } });
      await onSaved();
      return "Tenant plan saved";
    });
  }

  return <section className="ui-card">
    <h2>Plan and effective limits</h2>
    <form key={JSON.stringify([tenant, data.plan.id, data.overrides])} onSubmit={save}>
      <label>Plan <select className="ui-input" name="plan_id" defaultValue={data.plan.id}>
        {catalog.filter((p) => p.active || p.id === data.plan.id).map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
      </select></label>
      <p>Clear an override to inherit the plan value. A dash indicates an unavailable or inapplicable measurement.</p>
      <Table columns={["Limit", "Effective", "Usage", "Override"]} rows={Object.entries(data.effective_limits).map(([key, value]) => [
        key, limitLabel(key), value, usageForLimit(key, data.usage)?.toLocaleString(undefined, { maximumFractionDigits: 2 }) ?? "—",
        <input className="ui-input" aria-label={`Override ${limitLabel(key)}`} name={key} type="number" min="0" step="1" defaultValue={data.overrides?.[key] ?? ""} />,
      ])} />
      <button className="ui-button" disabled={operation.busy || !csrf}>Save tenant plan</button>
    </form>
    <p role="status">{operation.status}</p>
  </section>;
}
