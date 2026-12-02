"use client";

import { useState } from "react";
import Link from "next/link";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table, Updated, useOperation } from "../../../components/admin-operations";
import { HealthPill, RelativeTime } from "../../../components/admin-fields";
import { AuditViewer, DriftTable, ReconcileButton } from "../../../components/admin-activity";
import { Button } from "../../../components/ui/button";
import { KeyValue } from "../../../components/ui/data";
import { useConfirm } from "../../../components/ui/dialog";
import { Field } from "../../../components/ui/field";
import { StatusPill } from "../../../components/ui/feedback";
import { Input } from "../../../components/ui/input";
import { useApi, useMutation } from "../../../hooks/use-api";
import { healthState, wholeNumber, words } from "../../../lib/admin-data.mjs";

export default function HealthPage() {
  const [cursors, setCursors] = useState({});
  const [tenant, setTenant] = useState("");
  const [job, setJob] = useState(null);
  const resource = useApi(`/api/admin/health?${new URLSearchParams(cursors)}`, { interval: 10000 });
  function queued(id) { setJob(id); resource.refresh(); }
  return <AppShell title="Operations health" subtitle="Check service readiness, job recovery, and differences between expected and actual resources."
    actions={<Button variant="secondary" onClick={resource.refresh} loading={resource.refreshing}>Refresh</Button>}>
    <div className="admin-stack">
      {job && <p role="status"><Link href={`/admin/jobs?job=${job}#job-${job}`}>Track job #{job}</Link></p>}
      <Resource resource={resource}>{(health) => <>
        <Updated resource={resource} />
        <div className="admin-columns">
          <AdminSection title="Readiness">
            <KeyValue items={Object.entries(health.readiness?.checks ?? {}).map(([name, value]) =>
              [words(name), <><HealthPill value={value} /> {healthState(value) !== "ok" && healthState(value) !== "disabled" && `Check the ${name.replaceAll("_", " ")} service and its connection settings.`}</>])} />
          </AdminSection>
          <AdminSection title="Job queue">
            {health.sampled_at && <p>Sampled <RelativeTime value={health.sampled_at} />. Oldest queued job {Math.floor(health.oldest_queued_seconds)}s.</p>}
            <Table columns={["State", "Action", "Count"]} empty={health.sampled_at ? "Queue is empty" : "Collecting queue statistics"}
              rows={(health.queue ?? []).slice().sort((a, b) => a.state.localeCompare(b.state) || a.action.localeCompare(b.action))
                .map((job) => [`${job.state}/${job.action}`, <StatusPill status={job.state} />, words(job.action), job.count])} />
          </AdminSection>
        </div>
        <AdminSection title="Jobs that exhausted their attempts">
          <Table columns={["Job", "Tenant", "Action", "Attempts", "Recovery"]} empty="No jobs have exhausted their attempts"
            rows={(health.dead_letters ?? []).map((job) => [job.id, <Link href={`/admin/jobs?job=${job.id}#job-${job.id}`}>#{job.id}</Link>,
              job.tenant_id, words(job.action), job.attempts, job.retryable ? <RetryJob id={job.id} refresh={resource.refresh} /> : "Retry from the affected resource’s page."])} />
          <div className="ui-actions">
            {cursors.dead_before && <Button variant="secondary" onClick={() => setCursors(({ drift_before }) => drift_before ? { drift_before } : {})}>Newest jobs</Button>}
            {health.next_dead > 0 && <Button variant="secondary" onClick={() => setCursors({ ...cursors, dead_before: health.next_dead })}>Older jobs</Button>}
          </div>
        </AdminSection>
        <AdminSection title="Open drift">
          <div className="admin-filters">
            <Field label="Tenant ID" hint="Compare the tenant’s expected resources with the resources on its agent.">
              <Input type="number" min="1" value={tenant} onChange={(event) => setTenant(event.target.value)} />
            </Field>
            <div><ReconcileButton tenant={tenant} disabled={!wholeNumber(tenant, { min: 1 })} onQueued={queued} /></div>
          </div>
          <DriftTable items={health.drift ?? []} onQueued={queued} />
          <div className="ui-actions">
            {cursors.drift_before && <Button variant="secondary" onClick={() => setCursors(({ dead_before }) => dead_before ? { dead_before } : {})}>Newest drift</Button>}
            {health.next_drift > 0 && <Button variant="secondary" onClick={() => setCursors({ ...cursors, drift_before: health.next_drift })}>Older drift</Button>}
          </div>
        </AdminSection>
        <AdminSection title="Recent alerts">
          <Table columns={["Time", "Condition", "Resource", "Delivery"]} empty="No recent alerts" rows={(health.alerts ?? []).map((event, index) =>
            [`${event.at}/${event.name}/${index}`, <RelativeTime value={event.at} />, words(event.name), event.resource, <StatusPill status={event.delivery} />])} />
        </AdminSection>
      </>}</Resource>
      <AuditViewer />
    </div>
  </AppShell>;
}

function RetryJob({ id, refresh }) {
  const confirm = useConfirm();
  const operation = useOperation();
  const mutation = useMutation(`/api/admin/jobs/${id}/retry`);
  return <Button size="sm" variant="secondary" loading={operation.busy} onClick={async () => {
    if (!(await confirm({ title: `Retry job #${id}?`, confirmLabel: "Retry job", body: "This queues another attempt with the original job input." }))) return;
    operation.run(async () => { await mutation.mutate(); refresh(); return "Job queued for retry."; });
  }}>Retry job</Button>;
}
