"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table, TenantSelect, useOperation } from "../../../components/admin-operations";
import { FilterSelect, Pagination } from "../../../components/admin-fields";
import { Button } from "../../../components/ui/button";
import { Disclosure, KeyValue } from "../../../components/ui/data";
import { useConfirm } from "../../../components/ui/dialog";
import { Alert, StatusPill } from "../../../components/ui/feedback";
import { Field, Select } from "../../../components/ui/field";
import { useApi, useMutation } from "../../../hooks/use-api";
import { filterJobs, humanizeJobResult, jobControls, jobIdentity, manualActions, paginate, wholeNumber, words } from "../../../lib/admin-data.mjs";

const path = "/api/admin/jobs";
const initialFilters = { status: "", type: "", tenant: "" };

export function JobsPanel() {
  const jobs = useApi(path, { interval: 5000 });
  const tenants = useApi("/api/admin/tenants");
  const [filters, setFilters] = useState(initialFilters);
  const [includeRemoved, setIncludeRemoved] = useState(false);
  const [selected, setSelected] = useState("");
  useEffect(() => {
    const id = new URLSearchParams(location.search).get("job");
    if (id && wholeNumber(id, { min: 1 })) setSelected(id);
  }, []);
  const detail = useApi(selected ? `${path}/${selected}` : null, { interval: 5000 });
  const [page, setPage] = useState(1);
  const entries = jobs.data?.jobs ?? [];
  const recent = entries.map(jobIdentity);
  const rowsById = new Map(entries.map((entry, index) => [recent[index].id, entry]));
  const visible = paginate(filterJobs(recent, { ...filters, includeRemoved, tenants: tenants.data?.tenants ?? [] }), page, 10);
  function update(key, value) { setPage(1); setFilters((current) => ({ ...current, [key]: value })); }
  return <div className="admin-stack">
    {selected && <AdminSection title={`Background task #${selected}`} actions={<Button variant="secondary" onClick={() => setSelected("")}>Close details</Button>}>
      <Resource resource={detail}>{(row) => {
        const job = jobIdentity(row);
        return <><p>{words(job.type)} <JobStatus status={job.status} /></p><JobResult result={job.result} />
          <JobActions row={row} onChanged={() => { detail.refresh(); jobs.refresh(); }} /></>;
      }}</Resource>
    </AdminSection>}
    <AdminSection title="Background tasks" id="recent-jobs">
      <Resource resource={jobs}>{() => <>
        <div className="admin-filters">
          <FilterSelect label="Status" value={filters.status} onChange={(value) => update("status", value)} empty="All statuses"
            options={[...new Set(recent.map((job) => job.status).filter(Boolean))].map((value) => value === "dead" ? [value, "Failed after retries"] : value)} />
          <FilterSelect label="Type" value={filters.type} onChange={(value) => update("type", value)} empty="All types"
            options={[...new Set(recent.map((job) => job.type).filter(Boolean))]} />
          <TenantSelect tenants={tenants.data?.tenants ?? []} value={filters.tenant} onChange={(value) => update("tenant", value)} empty="All customers" />
          <label className="check-field"><input type="checkbox" checked={includeRemoved} onChange={(event) => { setIncludeRemoved(event.target.checked); setPage(1); }} /> Show tasks for deleted customers</label>
        </div>
        <Table columns={["Task", "Type", "Customer", "Status", "Attempts", "Result", "Actions"]}
          empty={recent.length ? "No matching background tasks" : "No background tasks yet"}
          rows={visible.rows.map((job) => [`job-${job.id}`, <Link href={`/admin/jobs?job=${job.id}#job-${job.id}`} onClick={() => setSelected(String(job.id))}>#{job.id}</Link>,
            words(job.type), job.tenant, <JobStatus status={job.status} />, `${job.attempts ?? 0} of ${job.maxAttempts ?? "—"}`,
            <JobResult result={job.result} />, <JobActions row={rowsById.get(job.id)} onChanged={jobs.refresh} />])} />
        <Pagination {...visible} onPage={setPage} />
      </>}</Resource>
    </AdminSection>
    <Disclosure summary="Queue a background task"><ManualJob tenants={tenants.data?.tenants ?? []} onQueued={(id) => { jobs.refresh(); if (id) setSelected(String(id)); }} /></Disclosure>
  </div>;
}

export default function JobsPage() {
  return <AppShell title="Background tasks" subtitle="Monitor queued work, failures, and completed operations.">
    <JobsPanel />
  </AppShell>;
}

function JobStatus({ status }) {
  return status === "dead" ? <><StatusPill status="failed" /> <span className="ui-hint">Failed after retries</span></> :
    <StatusPill status={status} />;
}

function JobResult({ result }) {
  const { summary, detail, items, raw } = humanizeJobResult(result);
  return <div className="admin-stack">
    {summary && <span>{summary}{detail && <> <small>({detail})</small></>}</span>}
    {items && <KeyValue items={items} />}
    {raw && <Disclosure summary="Raw JSON"><pre>{raw}</pre></Disclosure>}
  </div>;
}

function JobActions({ row, onChanged }) {
  const { id } = jobIdentity(row);
  const action = jobControls(row)[0];
  const mutation = useMutation(action ? `${path}/${id}/${action}` : null);
  const operation = useOperation();
  const confirm = useConfirm();
  if (!action) return null;
  const label = action === "retry" ? "Retry task" : "Cancel task";
  return <Button size="sm" variant="secondary" loading={operation.busy} onClick={async () => {
    if (!(await confirm({ title: `${label} #${id}?`, confirmLabel: label,
      body: action === "retry" ? "This queues another attempt with the original input." : "This stops the pending task from running." }))) return;
    operation.run(async () => { await mutation.mutate(); onChanged(); return action === "retry" ? "Task queued for retry." : "Task canceled."; });
  }}>{label}</Button>;
}

function ManualJob({ tenants, onQueued }) {
  const mutation = useMutation(path);
  const operation = useOperation();
  const confirm = useConfirm();
  const [action, setAction] = useState("");
  const [tenant, setTenant] = useState("");
  const [quota, setQuota] = useState("");
  const [checked, setChecked] = useState(false);
  const tenantValid = wholeNumber(tenant, { min: 1 });
  async function submit(event) {
    event.preventDefault();
    setChecked(true);
    if (!action || !tenantValid) return;
    if (!(await confirm({ title: "Queue this task?", confirmLabel: "Queue task",
      body: `${manualActions[action]} for the selected customer.` }))) return;
    operation.run(async () => {
      const input = action === "set_disk_quota" && quota ? { disk_mb: Number(quota) } : {};
      const job = await mutation.mutate({ action, tenant_id: Number(tenant), input });
      setChecked(false); onQueued(job.id ?? job.ID);
      return "Task queued.";
    });
  }
  return <form className="admin-stack" noValidate onSubmit={submit}>
    <FilterSelect label="Action" value={action} onChange={setAction} empty="Select an action" options={Object.entries(manualActions)} />
    {checked && !action && <Alert tone="danger">Select an action.</Alert>}
    <TenantSelect required tenants={tenants} value={tenant} onChange={setTenant} />
    {checked && !tenantValid && <Alert tone="danger">Select a customer.</Alert>}
    {action === "set_disk_quota" && <Field label="Disk limit (MB)"><Select value={quota} onChange={(event) => setQuota(event.target.value)}>
      <option value="">Use the plan limit</option>
      {[1024, 5120, 10240, 20480].map((value) => <option key={value} value={value}>{value / 1024} GB</option>)}
    </Select></Field>}
    <div><Button type="submit" loading={operation.busy}>Review task</Button></div>
    {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
  </form>;
}
