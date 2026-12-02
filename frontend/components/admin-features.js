"use client";

import Link from "next/link";
import { useState } from "react";
import { useApi, useMutation } from "../hooks/use-api";
import { wholeNumber } from "../lib/admin-data.mjs";
import { AdminSection, Resource, limitLabel } from "./admin-operations";
import { Button } from "./ui/button";
import { EmptyState, Disclosure } from "./ui/data";
import { Alert, useToast } from "./ui/feedback";
import { Field } from "./ui/field";
import { Input } from "./ui/input";
import { Switch } from "./ui/switch";

const featureLabels = { mailcow: "Hosted email", php: "PHP", mysql: "MySQL", postgres: "PostgreSQL" };

const descriptions = {
  mailcow: "Allows this tenant to manage hosted email domains and mailboxes.",
  php: "Controls access to PHP hosting for this tenant.",
  mysql: "Controls access to MySQL databases.",
  postgres: "Controls access to PostgreSQL databases.",
};

export function AdminFeatures({ tenant }) {
  const path = `/api/admin/tenants/${tenant}/features`;
  const resource = useApi(path);
  const mutation = useMutation(path, { method: "PATCH" });
  const toast = useToast();
  const [pending, setPending] = useState(null);
  const [name, setName] = useState("");
  const [limit, setLimit] = useState("");
  const [enabled, setEnabled] = useState(true);
  const [errors, setErrors] = useState({});
  const [jobs, setJobs] = useState([]);
  const [committed, setCommitted] = useState(null);

  async function save(feature, reset = false) {
    if (pending) return;
    setPending(feature);
    try {
      const data = await mutation.mutate({ features: [feature] });
      setCommitted({ feature, updatedAt: resource.updatedAt });
      setJobs([data?.quota_job_id, data?.container_limits_job_id].filter(Boolean));
      resource.refresh();
      toast("Feature settings updated.");
      if (reset) { setName(""); setLimit(""); setEnabled(true); }
    } catch (error) {
      toast(error.message, "danger");
    } finally {
      setPending(null);
    }
  }

  function submit(event) {
    event.preventDefault();
    const errors = { name: name.trim() ? "" : "Enter the feature name.",
      limit: limit && !wholeNumber(limit) ? "Enter a nonnegative whole number." : "" };
    setErrors(errors);
    if (Object.values(errors).some(Boolean)) return;
    save({ feature_name: name.trim(), enabled, ...(limit && { limit_value: Number(limit) }) }, true);
  }

  return <AdminSection title="Tenant features" actions={<Button variant="secondary" loading={resource.refreshing} onClick={resource.refresh}>Refresh</Button>}>
    <Resource resource={resource}>{({ features }) => <>
      {!features?.length && <EmptyState title="No explicit features configured" text="Add a feature or manage resource limits on the tenant’s plan." />}
      {(features ?? []).map((row) => {
        const name = row.FeatureName ?? row.feature_name;
        const label = featureLabels[name] ?? limitLabel(name);
        const override = pending?.feature_name === name ? pending : committed?.updatedAt === resource.updatedAt && committed?.feature.feature_name === name ? committed.feature : null;
        const enabled = override?.enabled ?? row.Enabled ?? row.enabled;
        const limit = override?.limit_value ?? row.LimitValue ?? row.limit_value;
        return <div className="admin-switch-row" key={name}>
          <div><strong>{label}</strong>
            <p className="ui-hint">{descriptions[name] ?? (limit != null ? "Sets a tenant-specific resource limit." : "Controls whether this capability is available to the tenant.")}</p>
            {limit != null && <p>Limit {limit}</p>}
          </div>
          <Switch aria-label={label} checked={Boolean(enabled)} disabled={Boolean(pending)}
            onChange={(enabled) => save({ feature_name: name, enabled, ...(limit != null && { limit_value: limit }) })} />
        </div>;
      })}
      {!!jobs.length && <div className="ui-actions" role="status">{jobs.map((id) =>
        <Link key={id} href={`/admin/jobs?job=${id}#job-${id}`}>Track settings job #{id}</Link>)}</div>}
      {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
      <Disclosure summary="Add or edit a feature">
        <form noValidate onSubmit={submit}>
          <Field label="Feature name" hint="Use the API feature name, such as mailcow." error={errors.name} required>
            <Input value={name} onChange={(event) => setName(event.target.value)} />
          </Field>
          <Field label="Enabled"><input type="checkbox" checked={enabled} onChange={(event) => setEnabled(event.target.checked)} /></Field>
          <Field label="Limit value" hint="Leave blank for a feature without a numeric limit." error={errors.limit}>
            <Input type="number" min="0" step="1" value={limit} onChange={(event) => setLimit(event.target.value)} />
          </Field>
          <div><Button type="submit" loading={mutation.loading}>Save feature</Button></div>
        </form>
      </Disclosure>
    </>}</Resource>
  </AdminSection>;
}
