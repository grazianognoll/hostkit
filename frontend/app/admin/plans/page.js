"use client";

import { useEffect, useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { adminRequest, limitLabel, Table, TenantSelect, useOperation } from "../../../components/admin-operations";
import { TenantPlan } from "../../../components/tenant-plan";
import { useCsrf } from "../../../hooks/use-csrf";

export default function PlansPage() {
  const csrf = useCsrf();
  const operation = useOperation();
  const [catalog, setCatalog] = useState([]);
  const [tenants, setTenants] = useState([]);
  const [editor, setEditor] = useState(null);
  const [tenant, setTenant] = useState("");
  const [assignment, setAssignment] = useState(null);
  const [assignmentError, setAssignmentError] = useState("");

  async function load() {
    const [plans, clients] = await Promise.all([adminRequest("/plans"), adminRequest("/tenants")]);
    setCatalog(plans.plans || []);
    setTenants(clients.tenants || []);
  }
  useEffect(() => { operation.run(load); }, []);
  useEffect(() => {
    let current = true;
    if (tenant) adminRequest(`/tenants/${tenant}/plan`).then((data) => {
      if (current) setAssignment({ tenant, data });
    }).catch((error) => {
      if (current) setAssignmentError(error.message);
    });
    return () => { current = false; };
  }, [tenant, catalog]);

  function save(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const limits = Object.fromEntries(Object.keys(editor.limits).map((key) => [key, Number(fields.get(key))]));
    const body = { name: fields.get("name"), slug: fields.get("slug"), active: editor.id === 1 || fields.has("active"),
      price_cents: Number(fields.get("price_cents")), currency: fields.get("currency"), interval: editor.stripe_price_id ? editor.interval : fields.get("interval"), stripe_price_id: fields.get("stripe_price_id"), limits };
    operation.run(async () => {
      await adminRequest(editor.id ? `/plans/${editor.id}` : "/plans", { method: editor.id ? "PUT" : "POST", csrf, body });
      setEditor(null);
      await load();
      return "Plan saved";
    });
  }

  return <AppShell title="Plans">
    <p role="status">{operation.status}</p>
    {catalog.length > 0 && <section className="ui-card">
      <h2>Plan catalog</h2>
      <button className="ui-button" onClick={() => setEditor({ active: true, limits: catalog.find((plan) => plan.id === 1).limits })}>New plan</button>
      <Table columns={["Name", "Slug", "State", "Price", "Stripe Price", "Actions"]} rows={catalog.map((plan) => [
        plan.id, plan.name, plan.slug, plan.active ? "Active" : "Inactive", `${plan.price_cents} cents ${plan.currency} • ${plan.interval}`, plan.stripe_price_id || "—",
        <div><button className="ui-button" onClick={() => setEditor(plan)}>Edit</button>
          {!plan.stripe_price_id && plan.interval !== "none" && <button className="ui-button" disabled={!csrf || operation.busy}
            onClick={() => operation.run(async () => {
              await adminRequest(`/plans/${plan.id}/stripe-sync`, { method: "POST", csrf });
              await load();
              return "Stripe price linked";
            })}>Sync to Stripe</button>}
          {plan.id !== 1 && !plan.stripe_price_id && <button className="ui-button" disabled={!csrf || operation.busy} onClick={() => {
            if (!window.confirm(`Delete plan ${plan.name}?`)) return;
            operation.run(async () => {
              await adminRequest(`/plans/${plan.id}`, { method: "DELETE", csrf });
              setEditor(null);
              await load();
              return "Plan deleted";
            });
          }}>Delete</button>}</div>,
      ])} />
    </section>}
    {editor && <section className="ui-card">
      <h2>{editor.id ? "Edit plan" : "New plan"}</h2>
      <form key={editor.id || "new"} onSubmit={save}>
        <label>Name <input className="ui-input" name="name" defaultValue={editor.name} maxLength="120" required /></label>
        <label>Slug <input className="ui-input" name="slug" defaultValue={editor.slug} readOnly={editor.id === 1} maxLength="63" required /></label>
        <label>Active <input name="active" type="checkbox" defaultChecked={editor.active} disabled={editor.id === 1} /></label>
        <label>Stripe Price ID <input className="ui-input" name="stripe_price_id" defaultValue={editor.stripe_price_id || ""} readOnly={!!editor.stripe_price_id} pattern="price_[A-Za-z0-9]+" /></label>
        <label>Price in minor units <input className="ui-input" name="price_cents" type="number" min="0" readOnly={!!editor.stripe_price_id} defaultValue={editor.price_cents ?? 0} required /></label>
        <label>Currency <input className="ui-input" name="currency" defaultValue={editor.currency || "USD"} pattern="[A-Z]{3}" readOnly={!!editor.stripe_price_id} required /></label>
        <label>Interval <select className="ui-input" name="interval" disabled={!!editor.stripe_price_id} defaultValue={editor.interval || "monthly"}>
          <option value="monthly">Monthly</option><option value="yearly">Yearly</option><option value="none">None</option>
        </select></label>
        {Object.entries(editor.limits).map(([key, value]) => <label key={key}>{limitLabel(key)}
          <input className="ui-input" name={key} type="number" min="0" defaultValue={value} required />
        </label>)}
        <button className="ui-button" disabled={!csrf || operation.busy}>Save plan</button>
        <button className="ui-button" type="button" onClick={() => setEditor(null)}>Cancel</button>
      </form>
    </section>}
    {catalog.length > 0 && <section className="ui-card">
      <h2>Tenant assignments</h2>
      <TenantSelect tenants={tenants} value={tenant} onChange={(id) => { setTenant(id); setAssignment(null); setAssignmentError(""); }} />
      {assignmentError && <p role="alert">{assignmentError}</p>}
      {assignment?.tenant === tenant && <TenantPlan key={tenant} tenant={tenant} data={assignment.data} catalog={catalog}
        onSaved={async () => {
          const data = await adminRequest(`/tenants/${tenant}/plan`);
          setAssignment((current) => current?.tenant === tenant ? { tenant, data } : current);
        }} />}
    </section>}
  </AppShell>;
}
