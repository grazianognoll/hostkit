"use client";

import { useState } from "react";
import Link from "next/link";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table, TenantSelect, useOperation } from "../../../components/admin-operations";
import { HealthPill, RelativeTime } from "../../../components/admin-fields";
import { AuditViewer, DriftTable, ReconcileButton } from "../../../components/admin-activity";
import { JobsPanel } from "../jobs/page";
import { Button } from "../../../components/ui/button";
import { KeyValue } from "../../../components/ui/data";
import { useConfirm } from "../../../components/ui/dialog";
import { StatusPill } from "../../../components/ui/feedback";
import { Tabs } from "../../../components/ui/tabs";
import { useApi, useMutation } from "../../../hooks/use-api";
import { healthState, words } from "../../../lib/admin-data.mjs";

export default function HealthPage() {
  const [cursors, setCursors] = useState({});
  const [tenant, setTenant] = useState("");
  const [job, setJob] = useState(null);
  const tenants = useApi("/api/admin/tenants");
  const resource = useApi(`/api/admin/health?${new URLSearchParams(cursors)}`, { interval: 10000 });
  function queued(id) { setJob(id); resource.refresh(); }
  return <AppShell title="System health" subtitle="Check service readiness, failed background tasks, and out-of-sync resources.">
    <Tabs label="System health" tabs={[
      { label: "Overview", content: <div className="admin-stack">
        {job && <p role="status"><Link href={`/admin/jobs?job=${job}#job-${job}`}>Track background task #{job}</Link></p>}
        <Resource resource={resource}>{(health) => <>
          <div className="admin-columns">
            <AdminSection title="Readiness">
              <KeyValue items={Object.entries(health.readiness?.checks ?? {}).map(([name, value]) =>
                [words(name), <><HealthPill value={value} /> {healthState(value) !== "ok" && healthState(value) !== "disabled" && `Check the ${name.replaceAll("_", " ")} service and its connection settings.`}</>])} />
            </AdminSection>
            <AdminSection title="Task queue">
              {health.sampled_at && <p>Sampled <RelativeTime value={health.sampled_at} />. Oldest queued task {Math.floor(health.oldest_queued_seconds)}s.</p>}
              <Table columns={["State", "Action", "Count"]} empty={health.sampled_at ? "Queue is empty" : "Collecting queue statistics"}
                rows={(health.queue ?? []).slice().sort((a, b) => a.state.localeCompare(b.state) || a.action.localeCompare(b.action))
                  .map((item) => [`${item.state}/${item.action}`, <StatusPill status={item.state} />, words(item.action), item.count])} />
            </AdminSection>
          </div>
          <AdminSection title="Tasks that failed after retries">
            <Table columns={["Task", "Customer", "Action", "Attempts", "Recovery"]} empty="No tasks have failed after retries"
              rows={(health.dead_letters ?? []).map((item) => [item.id, <Link href={`/admin/jobs?job=${item.id}#job-${item.id}`}>#{item.id}</Link>,
                item.tenant_id, words(item.action), item.attempts, item.retryable ? <RetryJob id={item.id} refresh={resource.refresh} /> : "Retry from the affected resource’s page."])} />
            <div className="ui-actions">
              {cursors.dead_before && <Button variant="secondary" onClick={() => setCursors(({ drift_before }) => drift_before ? { drift_before } : {})}>Newest tasks</Button>}
              {health.next_dead > 0 && <Button variant="secondary" onClick={() => setCursors({ ...cursors, dead_before: health.next_dead })}>Older tasks</Button>}
            </div>
          </AdminSection>
          <AdminSection title="Out-of-sync resources">
            <div className="admin-filters">
              <TenantSelect tenants={tenants.data?.tenants ?? []} value={tenant} onChange={setTenant} />
              <div><ReconcileButton tenant={tenant} disabled={!tenant} onQueued={queued} /></div>
            </div>
            <DriftTable items={health.drift ?? []} onQueued={queued} />
            <div className="ui-actions">
              {cursors.drift_before && <Button variant="secondary" onClick={() => setCursors(({ dead_before }) => dead_before ? { dead_before } : {})}>Newest items</Button>}
              {health.next_drift > 0 && <Button variant="secondary" onClick={() => setCursors({ ...cursors, drift_before: health.next_drift })}>Older items</Button>}
            </div>
          </AdminSection>
          <AdminSection title="Recent alerts">
            <Table columns={["Time", "Condition", "Resource", "Delivery"]} empty="No recent alerts" rows={(health.alerts ?? []).map((event, index) =>
              [`${event.at}/${event.name}/${index}`, <RelativeTime value={event.at} />, words(event.name), event.resource, <StatusPill status={event.delivery} />])} />
          </AdminSection>
        </>}</Resource>
      </div> },
      { label: "Background tasks", content: <JobsPanel /> },
      { label: "Audit", content: <AuditViewer /> },
    ]} />
  </AppShell>;
}

function RetryJob({ id, refresh }) {
  const confirm = useConfirm();
  const operation = useOperation();
  const mutation = useMutation(`/api/admin/jobs/${id}/retry`);
  return <Button size="sm" variant="secondary" loading={operation.busy} onClick={async () => {
    if (!(await confirm({ title: `Retry task #${id}?`, confirmLabel: "Retry task", body: "This queues another attempt with the original input." }))) return;
    operation.run(async () => { await mutation.mutate(); refresh(); return "Task queued for retry."; });
  }}>Retry task</Button>;
}
