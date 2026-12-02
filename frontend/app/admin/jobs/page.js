"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table, Updated, useOperation } from "../../../components/admin-operations";
import { FilterSelect, Pagination } from "../../../components/admin-fields";
import { Button } from "../../../components/ui/button";
import { Disclosure, KeyValue } from "../../../components/ui/data";
import { useConfirm } from "../../../components/ui/dialog";
import { Alert, StatusPill } from "../../../components/ui/feedback";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { Textarea } from "../../../components/ui/textarea";
import { useApi, useMutation } from "../../../hooks/use-api";
import { filterJobs, humanizeJobResult, jobControls, jobIdentity, manualActions, paginate, parseJobInput, wholeNumber, words } from "../../../lib/admin-data.mjs";

const path = "/api/admin/jobs";
const initialFilters = { status: "", type: "", tenant: "" };

export default function JobsPage() {
  const jobs = useApi(path, { interval: 5000 });
  const [filters, setFilters] = useState(initialFilters);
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
  const visible = paginate(filterJobs(recent, filters), page, 10);
  function update(key, value) { setPage(1); setFilters((current) => ({ ...current, [key]: value })); }
  return <AppShell title="Jobs" subtitle="Monitor queued work, failures, and completed operations."
    actions={<Button variant="secondary" onClick={jobs.refresh} loading={jobs.refreshing}>Refresh</Button>}>
    <div className="admin-stack">
      {selected && <AdminSection title={`Job #${selected}`} actions={<Button variant="secondary" onClick={() => setSelected("")}>Close job details</Button>}>
        <Resource resource={detail}>{(row) => {
          const job = jobIdentity(row);
          return <><p>{words(job.type)} <JobStatus status={job.status} /></p><JobResult result={job.result} />
            <JobActions row={row} onChanged={() => { detail.refresh(); jobs.refresh(); }} /></>;
        }}</Resource>
      </AdminSection>}
      <AdminSection title="Recent jobs" id="recent-jobs">
        <Resource resource={jobs}>{() => <>
          <div className="admin-filters">
            {Object.keys(initialFilters).map((key) => <FilterSelect key={key} label={words(key)} value={filters[key]} onChange={(value) => update(key, value)}
              empty={`All ${key === "status" ? "statuses" : key + "s"}`} options={[...new Set(recent.map((job) => job[key]).filter((value) => value != null))].map(String).sort().map((value) => value === "dead" ? [value, "Exhausted retries"] : value)} />)}
          </div>
          <Table columns={["Job", "Type", "Tenant", "Status", "Attempts", "Result", "Actions"]}
            empty={recent.length ? "No matching jobs" : "No jobs yet"}
            rows={visible.rows.map((job) => [`job-${job.id}`, <Link href={`/admin/jobs?job=${job.id}#job-${job.id}`} onClick={() => setSelected(String(job.id))}>#{job.id}</Link>,
              words(job.type), job.tenant, <JobStatus status={job.status} />, `${job.attempts ?? 0} of ${job.maxAttempts ?? "—"}`,
              <JobResult result={job.result} />, <JobActions row={rowsById.get(job.id)} onChanged={jobs.refresh} />])} />
          <Pagination {...visible} onPage={setPage} />
          <Updated resource={jobs} />
        </>}</Resource>
      </AdminSection>
      <Disclosure summary="Advanced: queue a job manually"><ManualJob onQueued={(id) => { jobs.refresh(); if (id) setSelected(String(id)); }} /></Disclosure>
    </div>
  </AppShell>;
}

function JobStatus({ status }) {
  return status === "dead" ? <><StatusPill status="failed" /> <span className="ui-hint">Attempts exhausted</span></> :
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
  const label = action === "retry" ? "Retry job" : "Cancel job";
  return <Button size="sm" variant="secondary" loading={operation.busy} onClick={async () => {
    if (!(await confirm({ title: `${label} #${id}?`, confirmLabel: label,
      body: action === "retry" ? "This queues another attempt with the original job input." : "This stops the pending job from running." }))) return;
    operation.run(async () => { await mutation.mutate(); onChanged(); return action === "retry" ? "Job queued for retry." : "Job canceled."; });
  }}>{label}</Button>;
}

function ManualJob({ onQueued }) {
  const mutation = useMutation(path);
  const operation = useOperation();
  const confirm = useConfirm();
  const [action, setAction] = useState("");
  const [tenant, setTenant] = useState("");
  const [input, setInput] = useState("{}");
  const [checked, setChecked] = useState(false);
  const parsed = parseJobInput(input);
  const tenantValid = wholeNumber(tenant, { min: 1 });
  async function submit(event) {
    event.preventDefault();
    setChecked(true);
    if (!action || !tenantValid || parsed.error) return;
    if (!(await confirm({ title: "Queue this job?", confirmLabel: "Queue job",
      body: `${manualActions[action]} for tenant #${tenant}. The hosting agent will run it when a worker is available.` }))) return;
    operation.run(async () => {
      const job = await mutation.mutate({ action, tenant_id: Number(tenant), input: parsed.input });
      setInput("{}"); setChecked(false); onQueued(job.id ?? job.ID);
      return "Job queued.";
    });
  }
  return <form className="admin-stack" noValidate onSubmit={submit}>
    <FilterSelect label="Action" value={action} onChange={setAction} empty="Select an action" options={Object.entries(manualActions)} />
    {checked && !action && <Alert tone="danger">Select an action.</Alert>}
    <Field label="Tenant ID" required error={checked && !tenantValid && "Enter a positive whole number."}>
      <Input value={tenant} inputMode="numeric" onChange={(event) => setTenant(event.target.value)} />
    </Field>
    <Field label="Input JSON" required hint="Enter a JSON object with the parameters for this action." error={checked && parsed.error}>
      <Textarea value={input} onChange={(event) => setInput(event.target.value)} />
    </Field>
    <div><Button type="submit" loading={operation.busy}>Review job</Button></div>
    {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
  </form>;
}
